package jobs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/osadapter"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sshconn"
	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

type JobState string

const (
	JobRunning   JobState = "running"
	JobCompleted JobState = "completed"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
	JobTimedOut  JobState = "timed_out"
)

// byteRing is a thread-safe bounded byte buffer with monotonic byte offsets.
type byteRing struct {
	mu           sync.Mutex
	buf          []byte
	cap          int
	totalWritten int64
	notifyCh     chan struct{}
}

func newByteRing(capacity int) *byteRing {
	if capacity <= 0 {
		capacity = 2 * 1024 * 1024
	}
	return &byteRing{
		cap:      capacity,
		notifyCh: make(chan struct{}),
	}
}

func (r *byteRing) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.mu.Lock()
	r.totalWritten += int64(len(p))
	if len(p) >= r.cap {
		r.buf = append(r.buf[:0], p[len(p)-r.cap:]...)
	} else {
		overflow := len(r.buf) + len(p) - r.cap
		if overflow > 0 {
			r.buf = append(r.buf[overflow:], p...)
		} else {
			r.buf = append(r.buf, p...)
		}
	}
	// Wake any long-polling waiters.
	close(r.notifyCh)
	r.notifyCh = make(chan struct{})
	r.mu.Unlock()
	return len(p), nil
}

func (r *byteRing) ReadFrom(offset int64, maxBytes int) (chunk string, nextOffset int64, dropped int64, total int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	total = r.totalWritten
	earliest := total - int64(len(r.buf))
	if offset < earliest {
		dropped = earliest - offset
		offset = earliest
	}
	if offset >= total {
		return "", total, dropped, total
	}
	startIdx := int(offset - earliest)
	avail := r.buf[startIdx:]
	if maxBytes > 0 && len(avail) > maxBytes {
		avail = avail[:maxBytes]
	}
	return string(avail), offset + int64(len(avail)), dropped, total
}

func (r *byteRing) Tail(maxBytes int) (string, int64) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.buf) == 0 {
		return "", r.totalWritten
	}
	if maxBytes <= 0 || len(r.buf) <= maxBytes {
		return string(r.buf), r.totalWritten
	}
	return string(r.buf[len(r.buf)-maxBytes:]), r.totalWritten
}

func (r *byteRing) WaitChan() <-chan struct{} {
	r.mu.Lock()
	ch := r.notifyCh
	r.mu.Unlock()
	return ch
}

type ExecRequest struct {
	Command     string
	WorkingDir  string
	WaitSeconds int           // 0 = use config default; >0 = wait before detach
	Timeout     time.Duration // 0 = no hard timeout; >0 = hard timeout
	IdleTimeout time.Duration // 0 = disabled; >0 = detect silent hang
	Background  bool          // true = detach immediately
	OnTimeout   string        // "detach" (default) | "kill"
	MaxBytes    int           // max output bytes returned in a single call
}

type ExecResult struct {
	JobID        string        `json:"job_id"`
	State        JobState      `json:"state"`
	ExitCode     int           `json:"exit_code"`
	Stdout       string        `json:"stdout"`
	Stderr       string        `json:"stderr"`
	CombinedTail string        `json:"combined_tail,omitempty"`
	Duration     time.Duration `json:"duration"`
	IdleFor      time.Duration `json:"idle_for"`
	Truncated    bool          `json:"truncated"`
	TotalBytes   int64         `json:"total_bytes"`
	NextOffset   int64         `json:"next_offset"`
	ErrorMessage string        `json:"error_message,omitempty"`
}

type JobSnapshot struct {
	JobID        string        `json:"job_id"`
	SessionID    string        `json:"session_id"`
	SessionAlias string        `json:"session_alias"`
	Command      string        `json:"command"`
	State        JobState      `json:"state"`
	ExitCode     int           `json:"exit_code"`
	StartedAt    time.Time     `json:"started_at"`
	FinishedAt   time.Time     `json:"finished_at,omitempty"`
	Duration     time.Duration `json:"duration"`
	IdleFor      time.Duration `json:"idle_for"`
	TotalBytes   int64         `json:"total_bytes"`
	ErrorMessage string        `json:"error_message,omitempty"`
}

type OutputChunk struct {
	JobID        string        `json:"job_id"`
	State        JobState      `json:"state"`
	ExitCode     int           `json:"exit_code"`
	Output       string        `json:"output"`
	NextOffset   int64         `json:"next_offset"`
	DroppedBytes int64         `json:"dropped_bytes"`
	TotalBytes   int64         `json:"total_bytes"`
	IdleFor      time.Duration `json:"idle_for"`
	Duration     time.Duration `json:"duration"`
	ErrorMessage string        `json:"error_message,omitempty"`
}

type Job struct {
	ID           string
	SessionID    string
	SessionAlias string
	Command      string

	sshSess *ssh.Session
	stdout  *byteRing
	stderr  *byteRing
	merged  *byteRing

	mu           sync.RWMutex
	state        JobState
	exitCode     int
	errMsg       string
	startedAt    time.Time
	finishedAt   time.Time
	lastOutputAt time.Time

	doneCh   chan struct{}
	cancelMu sync.Mutex
	grace    time.Duration
}

func (j *Job) markOutput() {
	j.mu.Lock()
	j.lastOutputAt = time.Now()
	j.mu.Unlock()
}

func (j *Job) Snapshot() JobSnapshot {
	j.mu.RLock()
	defer j.mu.RUnlock()
	now := time.Now()
	end := now
	if !j.finishedAt.IsZero() {
		end = j.finishedAt
	}
	_, _, _, total := j.merged.ReadFrom(0, 0)
	return JobSnapshot{
		JobID:        j.ID,
		SessionID:    j.SessionID,
		SessionAlias: j.SessionAlias,
		Command:      j.Command,
		State:        j.state,
		ExitCode:     j.exitCode,
		StartedAt:    j.startedAt,
		FinishedAt:   j.finishedAt,
		Duration:     end.Sub(j.startedAt),
		IdleFor:      now.Sub(j.lastOutputAt),
		TotalBytes:   total,
		ErrorMessage: j.errMsg,
	}
}

// Cancel performs staged graceful termination: SIGINT -> SIGTERM -> grace -> SIGKILL -> channel close.
func (j *Job) Cancel(reason JobState, msg string) {
	j.cancelMu.Lock()
	defer j.cancelMu.Unlock()

	select {
	case <-j.doneCh:
		return
	default:
	}

	j.mu.Lock()
	if j.state == JobRunning {
		j.state = reason
		j.errMsg = msg
	}
	j.mu.Unlock()

	if j.sshSess != nil {
		_ = j.sshSess.Signal(ssh.SIGINT)
		_ = j.sshSess.Signal(ssh.SIGTERM)
	}

	grace := j.grace
	if grace <= 0 {
		grace = 2 * time.Second
	}

	select {
	case <-j.doneCh:
		return
	case <-time.After(grace):
	}

	if j.sshSess != nil {
		_ = j.sshSess.Signal(ssh.SIGKILL)
		_ = j.sshSess.Close()
	}

	select {
	case <-j.doneCh:
	case <-time.After(2 * time.Second):
	}
}

type Manager struct {
	mu   sync.RWMutex
	jobs map[string]*Job
	cfg  config.JobsConfig
	done chan struct{}
	wg   sync.WaitGroup
}

func NewManager(cfg config.JobsConfig) *Manager {
	m := &Manager{
		jobs: make(map[string]*Job),
		cfg:  cfg,
		done: make(chan struct{}),
	}
	m.wg.Add(1)
	go m.gcLoop()
	return m
}

func (m *Manager) activeCountForSession(sessionID string) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	count := 0
	for _, j := range m.jobs {
		if j.SessionID == sessionID {
			j.mu.RLock()
			if j.state == JobRunning {
				count++
			}
			j.mu.RUnlock()
		}
	}
	return count
}

// Execute starts a command as a managed Job with Wait-then-Detach semantics.
func (m *Manager) Execute(ctx context.Context, sess *sshconn.Session, req ExecRequest) (*ExecResult, error) {
	if strings.TrimSpace(req.Command) == "" {
		return nil, errors.New("command is required")
	}

	maxActive := m.cfg.MaxActivePerSess
	if maxActive <= 0 {
		maxActive = 5
	}
	if active := m.activeCountForSession(sess.ID); active >= maxActive {
		return nil, fmt.Errorf("too many active jobs on session %s (%d/%d); inspect with ssh_job_list or cancel one with ssh_job_cancel", sess.Alias, active, maxActive)
	}

	profile := sess.Profile()
	finalCmd, stdinPayload := osadapter.PrepareSudo(req.Command, sess.SudoPassword(), profile)
	if req.WorkingDir != "" {
		finalCmd = osadapter.WrapWorkingDir(finalCmd, req.WorkingDir, profile)
	}

	sshSess, err := sess.NewSSHSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("create ssh session: %w", err)
	}

	stdoutPipe, err := sshSess.StdoutPipe()
	if err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderrPipe, err := sshSess.StderrPipe()
	if err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	var stdinPipe io.WriteCloser
	if stdinPayload != "" {
		stdinPipe, err = sshSess.StdinPipe()
		if err != nil {
			_ = sshSess.Close()
			return nil, fmt.Errorf("stdin pipe: %w", err)
		}
	}

	ringCap := m.cfg.RingBufferBytes
	if ringCap <= 0 {
		ringCap = 2 * 1024 * 1024
	}
	now := time.Now()
	job := &Job{
		ID:           "job-" + uuid.New().String()[:8],
		SessionID:    sess.ID,
		SessionAlias: sess.Alias,
		Command:      req.Command,
		sshSess:      sshSess,
		stdout:       newByteRing(ringCap),
		stderr:       newByteRing(ringCap / 2),
		merged:       newByteRing(ringCap),
		state:        JobRunning,
		exitCode:     -1,
		startedAt:    now,
		lastOutputAt: now,
		doneCh:       make(chan struct{}),
		grace:        m.cfg.GracePeriod.Std(),
	}

	if err := sshSess.Start(finalCmd); err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("start remote command: %w", err)
	}

	if stdinPipe != nil {
		go func() {
			_, _ = io.WriteString(stdinPipe, stdinPayload)
			_ = stdinPipe.Close()
		}()
	}

	m.mu.Lock()
	m.jobs[job.ID] = job
	m.mu.Unlock()

	// Pump stdout/stderr concurrently and wait for process exit.
	go func() {
		defer close(job.doneCh)
		defer func() { _ = sshSess.Close() }()

		var ioWG sync.WaitGroup
		ioWG.Add(2)
		go func() {
			defer ioWG.Done()
			pumpStream(stdoutPipe, job.stdout, job.merged, job.markOutput)
		}()
		go func() {
			defer ioWG.Done()
			pumpStream(stderrPipe, job.stderr, job.merged, job.markOutput)
		}()

		waitErr := sshSess.Wait()
		ioWG.Wait()

		end := time.Now()
		exitCode := 0
		finalState := JobCompleted
		errMsg := ""
		if waitErr != nil {
			var exitErr *ssh.ExitError
			if errors.As(waitErr, &exitErr) {
				exitCode = exitErr.ExitStatus()
				finalState = JobFailed
			} else {
				exitCode = -1
				finalState = JobFailed
				errMsg = waitErr.Error()
			}
		}

		job.mu.Lock()
		job.finishedAt = end
		job.exitCode = exitCode
		// Preserve cancelled/timed_out state if already set by Cancel().
		if job.state == JobRunning {
			job.state = finalState
			job.errMsg = errMsg
		}
		finalRecordedExit := job.exitCode
		job.mu.Unlock()

		sess.AddHistory(sshconn.HistoryEntry{
			Command:   req.Command,
			ExitCode:  finalRecordedExit,
			Duration:  end.Sub(job.startedAt),
			Timestamp: job.startedAt,
			Success:   finalRecordedExit == 0,
			Source:    "exec",
		})
	}()

	// Optional hard timeout watcher (lives for the full lifetime of the job).
	hardTimeout := req.Timeout
	if hardTimeout <= 0 {
		hardTimeout = m.cfg.DefaultTimeout.Std()
	}
	if hardTimeout > 0 {
		go func() {
			select {
			case <-job.doneCh:
			case <-time.After(hardTimeout):
				job.Cancel(JobTimedOut, fmt.Sprintf("hard timeout reached (%s)", hardTimeout))
			}
		}()
	}

	maxBytes := req.MaxBytes
	if maxBytes <= 0 {
		maxBytes = m.cfg.MaxOutputBytes
	}
	if maxBytes <= 0 {
		maxBytes = 128 * 1024
	}

	if req.Background {
		return m.buildResult(job, maxBytes), nil
	}

	waitSec := req.WaitSeconds
	if waitSec <= 0 {
		waitSec = m.cfg.DefaultWaitSeconds
	}
	if waitSec <= 0 {
		waitSec = 15
	}
	waitDur := time.Duration(waitSec) * time.Second
	if hardTimeout > 0 && hardTimeout < waitDur {
		waitDur = hardTimeout
	}

	onTimeout := strings.ToLower(strings.TrimSpace(req.OnTimeout))
	if onTimeout == "" {
		onTimeout = "detach"
	}

	waitTimer := time.NewTimer(waitDur)
	defer waitTimer.Stop()

	var idleTicker *time.Ticker
	var idleCh <-chan time.Time
	if req.IdleTimeout > 0 {
		idleTicker = time.NewTicker(500 * time.Millisecond)
		defer idleTicker.Stop()
		idleCh = idleTicker.C
	}

	for {
		select {
		case <-job.doneCh:
			return m.buildResult(job, maxBytes), nil

		case <-ctx.Done():
			// MCP client cancelled the tool call -> gracefully terminate the command!
			job.Cancel(JobCancelled, "cancelled by MCP client")
			return m.buildResult(job, maxBytes), nil

		case <-idleCh:
			snap := job.Snapshot()
			if snap.IdleFor >= req.IdleTimeout {
				if onTimeout == "kill" {
					job.Cancel(JobTimedOut, fmt.Sprintf("no output for %s (possible interactive prompt)", req.IdleTimeout))
				}
				res := m.buildResult(job, maxBytes)
				if res.ErrorMessage == "" {
					res.ErrorMessage = fmt.Sprintf("no output for %s; command detached as background job (may be waiting for input or heavy compute)", snap.IdleFor.Round(time.Second))
				}
				return res, nil
			}

		case <-waitTimer.C:
			if onTimeout == "kill" {
				job.Cancel(JobTimedOut, fmt.Sprintf("timeout after %s", waitDur))
			}
			return m.buildResult(job, maxBytes), nil
		}
	}
}

func (m *Manager) buildResult(job *Job, maxBytes int) *ExecResult {
	snap := job.Snapshot()
	stdout, stdoutTotal := job.stdout.Tail(maxBytes)
	stderr, stderrTotal := job.stderr.Tail(maxBytes / 2)
	tail, mergedTotal := job.merged.Tail(maxBytes)

	truncated := stdoutTotal > int64(len(stdout)) || stderrTotal > int64(len(stderr))
	res := &ExecResult{
		JobID:        job.ID,
		State:        snap.State,
		ExitCode:     snap.ExitCode,
		Stdout:       stdout,
		Stderr:       stderr,
		Duration:     snap.Duration,
		IdleFor:      snap.IdleFor,
		Truncated:    truncated,
		TotalBytes:   mergedTotal,
		NextOffset:   mergedTotal,
		ErrorMessage: snap.ErrorMessage,
	}
	if snap.State == JobRunning {
		res.CombinedTail = tail
	}
	return res
}

// GetOutput reads incremental output from a job, optionally long-polling up to waitSeconds.
func (m *Manager) GetOutput(ctx context.Context, jobID string, offset int64, maxBytes int, waitSeconds int) (*OutputChunk, error) {
	m.mu.RLock()
	job, ok := m.jobs[jobID]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("job not found: %s", jobID)
	}

	if maxBytes <= 0 {
		maxBytes = m.cfg.MaxOutputBytes
	}
	if maxBytes <= 0 {
		maxBytes = 128 * 1024
	}

	if waitSeconds > 0 {
		deadline := time.NewTimer(time.Duration(waitSeconds) * time.Second)
		defer deadline.Stop()

		for {
			chunk, next, dropped, total := job.merged.ReadFrom(offset, maxBytes)
			if len(chunk) > 0 || dropped > 0 {
				snap := job.Snapshot()
				return &OutputChunk{
					JobID:        job.ID,
					State:        snap.State,
					ExitCode:     snap.ExitCode,
					Output:       chunk,
					NextOffset:   next,
					DroppedBytes: dropped,
					TotalBytes:   total,
					IdleFor:      snap.IdleFor,
					Duration:     snap.Duration,
					ErrorMessage: snap.ErrorMessage,
				}, nil
			}
			select {
			case <-job.doneCh:
				// Process finished; fall through to final read below.
				goto finalRead
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-deadline.C:
				goto finalRead
			case <-job.merged.WaitChan():
			}
		}
	}

finalRead:
	chunk, next, dropped, total := job.merged.ReadFrom(offset, maxBytes)
	snap := job.Snapshot()
	return &OutputChunk{
		JobID:        job.ID,
		State:        snap.State,
		ExitCode:     snap.ExitCode,
		Output:       chunk,
		NextOffset:   next,
		DroppedBytes: dropped,
		TotalBytes:   total,
		IdleFor:      snap.IdleFor,
		Duration:     snap.Duration,
		ErrorMessage: snap.ErrorMessage,
	}, nil
}

func (m *Manager) Cancel(jobID string) (*JobSnapshot, error) {
	m.mu.RLock()
	job, ok := m.jobs[jobID]
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("job not found: %s", jobID)
	}
	job.Cancel(JobCancelled, "cancelled via ssh_job_cancel")
	snap := job.Snapshot()
	return &snap, nil
}

func (m *Manager) CancelSession(sessionID string) {
	m.mu.RLock()
	var targets []*Job
	for _, j := range m.jobs {
		if j.SessionID == sessionID {
			targets = append(targets, j)
		}
	}
	m.mu.RUnlock()

	for _, j := range targets {
		j.Cancel(JobCancelled, "parent session closed")
	}
}

func (m *Manager) List(sessionID string) []JobSnapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]JobSnapshot, 0, len(m.jobs))
	for _, j := range m.jobs {
		if sessionID != "" && j.SessionID != sessionID && j.SessionAlias != sessionID {
			continue
		}
		out = append(out, j.Snapshot())
	}
	return out
}

func (m *Manager) gcLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	ttl := m.cfg.RetentionTTL.Std()
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}

	for {
		select {
		case <-m.done:
			return
		case <-ticker.C:
			now := time.Now()
			m.mu.Lock()
			for id, j := range m.jobs {
				j.mu.RLock()
				finished := !j.finishedAt.IsZero() && now.Sub(j.finishedAt) > ttl
				j.mu.RUnlock()
				if finished {
					delete(m.jobs, id)
				}
			}
			m.mu.Unlock()
		}
	}
}

func (m *Manager) Close() {
	close(m.done)
	m.wg.Wait()

	m.mu.RLock()
	all := make([]*Job, 0, len(m.jobs))
	for _, j := range m.jobs {
		all = append(all, j)
	}
	m.mu.RUnlock()

	for _, j := range all {
		j.Cancel(JobCancelled, "server shutting down")
	}
}

func pumpStream(r io.Reader, primary, merged *byteRing, onData func()) {
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			_, _ = primary.Write(chunk)
			_, _ = merged.Write(chunk)
			if onData != nil {
				onData()
			}
		}
		if err != nil {
			return
		}
	}
}
