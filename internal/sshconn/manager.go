package sshconn

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/osadapter"
	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

type SessionState string

const (
	StateActive       SessionState = "active"
	StateDisconnected SessionState = "disconnected"
	StateClosed       SessionState = "closed"
)

type HistoryEntry struct {
	Command   string        `json:"command"`
	ExitCode  int           `json:"exit_code"`
	Duration  time.Duration `json:"duration"`
	Timestamp time.Time     `json:"timestamp"`
	Success   bool          `json:"success"`
	Source    string        `json:"source"` // exec | batch | shell
}

// ShellHandle abstracts the interactive shell owned by a session to avoid import cycles.
type ShellHandle interface {
	Close() error
}

// Session represents a managed SSH connection with fine-grained locking:
// metaMu protects lightweight metadata ONLY and is NEVER held during network I/O.
type Session struct {
	ID       string
	Alias    string
	Host     string
	Port     int
	Username string

	metaMu         sync.RWMutex
	state          SessionState
	client         *ssh.Client
	closers        []io.Closer
	profile        osadapter.RemoteProfile
	dialOpts       DialOptions
	createdAt      time.Time
	lastUsedAt     time.Time
	expiresAt      time.Time
	lastKeepAlive  time.Time
	keepAliveFails int
	history        []HistoryEntry
	shell          ShellHandle

	sftpMu     sync.Mutex
	sftpClient *sftp.Client

	reconnMu sync.Mutex
	stopCh   chan struct{}
	stopOnce sync.Once
	logger   *slog.Logger
	autoRec  bool
}

func (s *Session) Touch() {
	s.metaMu.Lock()
	s.lastUsedAt = time.Now()
	s.metaMu.Unlock()
}

func (s *Session) Profile() osadapter.RemoteProfile {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.profile
}

func (s *Session) SudoPassword() string {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.dialOpts.SudoPassword
}

func (s *Session) State() SessionState {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.state
}

type SessionSnapshot struct {
	ID             string                  `json:"session_id"`
	Alias          string                  `json:"alias"`
	Host           string                  `json:"host"`
	Port           int                     `json:"port"`
	Username       string                  `json:"username"`
	State          SessionState            `json:"state"`
	Profile        osadapter.RemoteProfile `json:"profile"`
	CreatedAt      time.Time               `json:"created_at"`
	LastUsedAt     time.Time               `json:"last_used_at"`
	LastKeepAlive  time.Time               `json:"last_keepalive"`
	KeepAliveFails int                     `json:"keepalive_fails"`
	HasShell       bool                    `json:"has_shell"`
	HasSFTP        bool                    `json:"has_sftp"`
}

func (s *Session) Snapshot() SessionSnapshot {
	s.metaMu.RLock()
	snap := SessionSnapshot{
		ID:             s.ID,
		Alias:          s.Alias,
		Host:           s.Host,
		Port:           s.Port,
		Username:       s.Username,
		State:          s.state,
		Profile:        s.profile,
		CreatedAt:      s.createdAt,
		LastUsedAt:     s.lastUsedAt,
		LastKeepAlive:  s.lastKeepAlive,
		KeepAliveFails: s.keepAliveFails,
		HasShell:       s.shell != nil,
	}
	s.metaMu.RUnlock()

	s.sftpMu.Lock()
	snap.HasSFTP = s.sftpClient != nil
	s.sftpMu.Unlock()
	return snap
}

func (s *Session) SetShell(sh ShellHandle) {
	s.metaMu.Lock()
	old := s.shell
	s.shell = sh
	s.metaMu.Unlock()
	if old != nil && old != sh {
		_ = old.Close()
	}
}

func (s *Session) GetShell() ShellHandle {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()
	return s.shell
}

func (s *Session) AddHistory(entry HistoryEntry) {
	s.metaMu.Lock()
	defer s.metaMu.Unlock()
	const maxHistory = 200
	s.history = append(s.history, entry)
	if len(s.history) > maxHistory {
		s.history = s.history[len(s.history)-maxHistory:]
	}
}

func (s *Session) History(limit int, source string) []HistoryEntry {
	s.metaMu.RLock()
	defer s.metaMu.RUnlock()

	var filtered []HistoryEntry
	for _, h := range s.history {
		if source != "" && h.Source != source {
			continue
		}
		filtered = append(filtered, h)
	}
	if limit > 0 && len(filtered) > limit {
		filtered = filtered[len(filtered)-limit:]
	}
	out := make([]HistoryEntry, len(filtered))
	copy(out, filtered)
	return out
}

// Client returns the active *ssh.Client, reconnecting transparently if disconnected and auto_reconnect is enabled.
func (s *Session) Client(ctx context.Context) (*ssh.Client, error) {
	s.metaMu.RLock()
	st := s.state
	cl := s.client
	s.metaMu.RUnlock()

	if st == StateClosed {
		return nil, errors.New("session is closed")
	}
	if st == StateActive && cl != nil {
		s.Touch()
		return cl, nil
	}
	if !s.autoRec {
		return nil, errors.New("session is disconnected (auto_reconnect disabled)")
	}
	return s.Reconnect(ctx)
}

// NewSSHSession opens a new SSH channel session, with single-shot pre-flight reconnect if needed.
func (s *Session) NewSSHSession(ctx context.Context) (*ssh.Session, error) {
	cl, err := s.Client(ctx)
	if err != nil {
		return nil, err
	}
	sess, err := cl.NewSession()
	if err == nil {
		return sess, nil
	}
	if !s.autoRec {
		return nil, err
	}
	cl, recErr := s.Reconnect(ctx)
	if recErr != nil {
		return nil, fmt.Errorf("open session failed (%v) and reconnect failed: %w", err, recErr)
	}
	return cl.NewSession()
}

// Reconnect re-establishes the underlying SSH connection without holding metaMu during network dial.
func (s *Session) Reconnect(ctx context.Context) (*ssh.Client, error) {
	s.reconnMu.Lock()
	defer s.reconnMu.Unlock()

	s.metaMu.RLock()
	if s.state == StateClosed {
		s.metaMu.RUnlock()
		return nil, errors.New("session is closed")
	}
	opts := s.dialOpts
	s.metaMu.RUnlock()

	newClient, newClosers, err := Dial(ctx, opts)
	if err != nil {
		return nil, err
	}

	s.metaMu.Lock()
	if s.state == StateClosed {
		s.metaMu.Unlock()
		_ = newClient.Close()
		closeAll(newClosers)
		return nil, errors.New("session closed during reconnect")
	}
	oldClient := s.client
	oldClosers := s.closers
	s.client = newClient
	s.closers = newClosers
	s.state = StateActive
	s.keepAliveFails = 0
	s.lastKeepAlive = time.Now()
	s.lastUsedAt = time.Now()
	s.metaMu.Unlock()

	// Reset cached SFTP client so next SFTP call binds to the fresh SSH client.
	s.sftpMu.Lock()
	oldSFTP := s.sftpClient
	s.sftpClient = nil
	s.sftpMu.Unlock()

	if oldSFTP != nil {
		_ = oldSFTP.Close()
	}
	if oldClient != nil {
		_ = oldClient.Close()
	}
	closeAll(oldClosers)

	if s.logger != nil {
		s.logger.Info("reconnected ssh session", "alias", s.Alias, "host", s.Host)
	}
	return newClient, nil
}

// GetSFTP lazily creates and caches an *sftp.Client without blocking non-SFTP operations.
func (s *Session) GetSFTP(ctx context.Context) (*sftp.Client, error) {
	s.sftpMu.Lock()
	defer s.sftpMu.Unlock()

	if s.sftpClient != nil {
		// Quick lightweight liveness check on existing client.
		if _, err := s.sftpClient.Getwd(); err == nil {
			s.Touch()
			return s.sftpClient, nil
		}
		_ = s.sftpClient.Close()
		s.sftpClient = nil
	}

	cl, err := s.Client(ctx)
	if err != nil {
		return nil, err
	}
	sc, err := sftp.NewClient(cl)
	if err != nil {
		return nil, fmt.Errorf("SFTP subsystem unavailable on remote host: %w", err)
	}
	s.sftpClient = sc
	s.Touch()
	return sc, nil
}

func (s *Session) startKeepAlive(interval time.Duration, maxFails int) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	if maxFails <= 0 {
		maxFails = 3
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.metaMu.RLock()
			st := s.state
			cl := s.client
			s.metaMu.RUnlock()

			if st == StateClosed || cl == nil {
				return
			}

			// Protocol-level keepalive (works on Linux, macOS, Windows, embedded; never touches PTY stdin).
			errCh := make(chan error, 1)
			go func(c *ssh.Client) {
				_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
				errCh <- err
			}(cl)

			var err error
			select {
			case <-s.stopCh:
				return
			case err = <-errCh:
			case <-time.After(10 * time.Second):
				err = errors.New("keepalive response timeout")
			}

			s.metaMu.Lock()
			if s.state == StateClosed {
				s.metaMu.Unlock()
				return
			}
			if err != nil {
				s.keepAliveFails++
				if s.keepAliveFails >= maxFails {
					s.state = StateDisconnected
				}
			} else {
				s.keepAliveFails = 0
				s.lastKeepAlive = time.Now()
				if s.state == StateDisconnected {
					s.state = StateActive
				}
			}
			s.metaMu.Unlock()
		}
	}
}

func (s *Session) Close() error {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})

	s.metaMu.Lock()
	if s.state == StateClosed {
		s.metaMu.Unlock()
		return nil
	}
	s.state = StateClosed
	sh := s.shell
	s.shell = nil
	cl := s.client
	s.client = nil
	closers := s.closers
	s.closers = nil
	s.metaMu.Unlock()

	s.sftpMu.Lock()
	sc := s.sftpClient
	s.sftpClient = nil
	s.sftpMu.Unlock()

	if sh != nil {
		_ = sh.Close()
	}
	if sc != nil {
		_ = sc.Close()
	}
	if cl != nil {
		_ = cl.Close()
	}
	closeAll(closers)
	return nil
}

// Manager manages all active SSH sessions.
type Manager struct {
	mu       sync.RWMutex
	sessions map[string]*Session // keyed by UUID
	cfg      *config.Config
	logger   *slog.Logger
	done     chan struct{}
	wg       sync.WaitGroup
	onRemove func(sessionID string)
}

func NewManager(cfg *config.Config, logger *slog.Logger) *Manager {
	m := &Manager{
		sessions: make(map[string]*Session),
		cfg:      cfg,
		logger:   logger,
		done:     make(chan struct{}),
	}
	m.wg.Add(1)
	go m.cleanupLoop()
	return m
}

func (m *Manager) SetOnRemove(fn func(sessionID string)) {
	m.mu.Lock()
	m.onRemove = fn
	m.mu.Unlock()
}

func (m *Manager) Create(ctx context.Context, opts DialOptions, alias string) (*Session, error) {
	m.mu.Lock()
	if len(m.sessions) >= m.cfg.Session.MaxSessions {
		m.mu.Unlock()
		return nil, fmt.Errorf("maximum sessions limit reached (%d)", m.cfg.Session.MaxSessions)
	}
	hostCount := 0
	var existing *Session
	for _, s := range m.sessions {
		if s.Host == opts.Host {
			hostCount++
		}
		if alias != "" && s.Alias == alias {
			existing = s
		}
	}
	if hostCount >= m.cfg.Session.MaxSessionsPerHost {
		m.mu.Unlock()
		return nil, fmt.Errorf("maximum sessions per host reached (%d for %s)", m.cfg.Session.MaxSessionsPerHost, opts.Host)
	}
	if existing != nil {
		if existing.State() == StateActive {
			m.mu.Unlock()
			return nil, fmt.Errorf("alias %q is already in use by active session %s (%s:%d)", alias, existing.ID, existing.Host, existing.Port)
		}
		delete(m.sessions, existing.ID)
		m.mu.Unlock()
		_ = existing.Close()
	} else {
		m.mu.Unlock()
	}

	if opts.Port <= 0 {
		opts.Port = m.cfg.SSH.DefaultPort
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = m.cfg.SSH.ConnectTimeout.Std()
	}
	if opts.HostKeyPolicy == "" {
		opts.HostKeyPolicy = m.cfg.SSH.HostKeyPolicy
	}
	if opts.KnownHostsPath == "" {
		opts.KnownHostsPath = m.cfg.SSH.KnownHostsPath
	}
	if opts.ProxyURL == "" {
		opts.ProxyURL = m.cfg.SSH.ProxyURL
	}

	client, closers, err := Dial(ctx, opts)
	if err != nil {
		return nil, err
	}

	profile := osadapter.DetectProfile(ctx, client, opts.OSHint, opts.ShellHint)

	now := time.Now()
	sessID := uuid.New().String()

	m.mu.Lock()
	if alias == "" {
		alias = m.generateAliasLocked()
	}
	sess := &Session{
		ID:            sessID,
		Alias:         alias,
		Host:          opts.Host,
		Port:          opts.Port,
		Username:      opts.Username,
		state:         StateActive,
		client:        client,
		closers:       closers,
		profile:       profile,
		dialOpts:      opts,
		createdAt:     now,
		lastUsedAt:    now,
		expiresAt:     now.Add(m.cfg.Session.SessionTimeout.Std()),
		lastKeepAlive: now,
		stopCh:        make(chan struct{}),
		logger:        m.logger,
		autoRec:       m.cfg.Session.AutoReconnect,
	}
	m.sessions[sessID] = sess
	m.mu.Unlock()

	go sess.startKeepAlive(m.cfg.SSH.KeepAliveInterval.Std(), m.cfg.SSH.KeepAliveMaxFails)

	if m.logger != nil {
		m.logger.Info("ssh session connected",
			"session_id", sessID,
			"alias", alias,
			"host", opts.Host,
			"port", opts.Port,
			"remote_os", profile.OS,
			"remote_shell", profile.Shell,
		)
	}
	return sess, nil
}

func (m *Manager) generateAliasLocked() string {
	for i := 1; i <= 1000; i++ {
		cand := fmt.Sprintf("s%d", i)
		used := false
		for _, s := range m.sessions {
			if s.Alias == cand {
				used = true
				break
			}
		}
		if !used {
			return cand
		}
	}
	return "s-" + uuid.New().String()[:8]
}

// Get resolves a session by either UUID or alias.
func (m *Manager) Get(idOrAlias string) (*Session, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if s, ok := m.sessions[idOrAlias]; ok {
		if s.State() == StateClosed {
			return nil, fmt.Errorf("session %q is closed", idOrAlias)
		}
		s.Touch()
		return s, nil
	}
	for _, s := range m.sessions {
		if s.Alias == idOrAlias && s.State() != StateClosed {
			s.Touch()
			return s, nil
		}
	}
	return nil, fmt.Errorf("session not found: %s", idOrAlias)
}

// Remove closes and removes a session by UUID or alias.
func (m *Manager) Remove(idOrAlias string) error {
	m.mu.Lock()
	var target *Session
	if s, ok := m.sessions[idOrAlias]; ok {
		target = s
	} else {
		for _, s := range m.sessions {
			if s.Alias == idOrAlias {
				target = s
				break
			}
		}
	}
	if target == nil {
		m.mu.Unlock()
		return fmt.Errorf("session not found: %s", idOrAlias)
	}
	delete(m.sessions, target.ID)
	cb := m.onRemove
	m.mu.Unlock()

	if cb != nil {
		cb(target.ID)
	}
	return target.Close()
}

func (m *Manager) List() []SessionSnapshot {
	m.mu.RLock()
	list := make([]*Session, 0, len(m.sessions))
	for _, s := range m.sessions {
		list = append(list, s)
	}
	m.mu.RUnlock()

	out := make([]SessionSnapshot, 0, len(list))
	for _, s := range list {
		snap := s.Snapshot()
		if snap.State != StateClosed {
			out = append(out, snap)
		}
	}
	return out
}

func (m *Manager) cleanupLoop() {
	defer m.wg.Done()
	interval := m.cfg.Session.CleanupInterval.Std()
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-m.done:
			return
		case <-ticker.C:
			m.cleanupExpired()
		}
	}
}

func (m *Manager) cleanupExpired() {
	now := time.Now()
	idleLimit := m.cfg.Session.IdleTimeout.Std()

	m.mu.RLock()
	var toRemove []string
	for id, s := range m.sessions {
		snap := s.Snapshot()
		idle := idleLimit > 0 && now.Sub(snap.LastUsedAt) > idleLimit
		expired := !s.expiresAt.IsZero() && now.After(s.expiresAt)
		if idle || expired {
			toRemove = append(toRemove, id)
		}
	}
	m.mu.RUnlock()

	for _, id := range toRemove {
		_ = m.Remove(id)
	}
}

func (m *Manager) Close() {
	close(m.done)
	m.wg.Wait()

	m.mu.Lock()
	all := make([]*Session, 0, len(m.sessions))
	for id, s := range m.sessions {
		all = append(all, s)
		delete(m.sessions, id)
	}
	m.mu.Unlock()

	for _, s := range all {
		_ = s.Close()
	}
}
