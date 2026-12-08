package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/ActiveState/vt10x"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/osadapter"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sshconn"
	"golang.org/x/crypto/ssh"
)

type Status struct {
	IsActive        bool      `json:"is_active"`
	TerminalType    string    `json:"terminal_type"`
	Rows            uint16    `json:"rows"`
	Cols            uint16    `json:"cols"`
	LastReadTime    time.Time `json:"last_read_time"`
	LastWriteTime   time.Time `json:"last_write_time"`
	UnreadLines     int       `json:"unread_lines"`
	BufferedLines   int       `json:"buffered_lines"`
	BufferCapacity  int       `json:"buffer_capacity"`
	HasUnreadOutput bool      `json:"has_unread_output"`
}

// lineRing is a thread-safe circular buffer of output lines with read cursor tracking.
type lineRing struct {
	mu      sync.Mutex
	lines   []string
	cap     int
	total   int64 // total lines pushed
	readPos int64 // total index up to which ReadAllUnread has consumed
}

func newLineRing(capacity int) *lineRing {
	if capacity <= 0 {
		capacity = 10000
	}
	return &lineRing{
		lines: make([]string, 0, min(capacity, 256)),
		cap:   capacity,
	}
}

func (r *lineRing) Push(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.total++
	if len(r.lines) >= r.cap {
		copy(r.lines, r.lines[1:])
		r.lines[len(r.lines)-1] = line
	} else {
		r.lines = append(r.lines, line)
	}
	earliest := r.total - int64(len(r.lines))
	if r.readPos < earliest {
		r.readPos = earliest
	}
}

func (r *lineRing) LatestLines(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n <= 0 || len(r.lines) == 0 {
		return nil
	}
	if n > len(r.lines) {
		n = len(r.lines)
	}
	out := make([]string, n)
	copy(out, r.lines[len(r.lines)-n:])
	r.readPos = r.total
	return out
}

func (r *lineRing) AllUnread() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readPos >= r.total || len(r.lines) == 0 {
		return nil
	}
	earliest := r.total - int64(len(r.lines))
	start := int(r.readPos - earliest)
	if start < 0 {
		start = 0
	}
	out := make([]string, len(r.lines)-start)
	copy(out, r.lines[start:])
	r.readPos = r.total
	return out
}

func (r *lineRing) LatestBytes(maxBytes int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if maxBytes <= 0 || len(r.lines) == 0 {
		return ""
	}
	var parts []string
	size := 0
	for i := len(r.lines) - 1; i >= 0; i-- {
		line := r.lines[i]
		if size+len(line)+1 > maxBytes {
			rem := maxBytes - size
			if rem > 0 && len(line) >= rem {
				parts = append(parts, line[len(line)-rem:])
			}
			break
		}
		parts = append(parts, line)
		size += len(line) + 1
	}
	// Reverse parts.
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}
	r.readPos = r.total
	return strings.Join(parts, "\n")
}

func (r *lineRing) Stats() (buffered, unread, capacity int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	buffered = len(r.lines)
	unread = int(r.total - r.readPos)
	if unread < 0 {
		unread = 0
	}
	return buffered, unread, r.cap
}

// InteractiveShell manages an interactive PTY shell with thread-safe VT100 snapshots.
// It NEVER injects synthetic heartbeats into stdin; liveness relies purely on SSH protocol keepalive.
type InteractiveShell struct {
	sshSess *ssh.Session
	stdin   io.WriteCloser
	term    string

	mu            sync.Mutex
	rows          uint16
	cols          uint16
	active        bool
	lastReadTime  time.Time
	lastWriteTime time.Time

	vtMu    sync.Mutex
	vtState *vt10x.State
	vt      *vt10x.VT

	ring      *lineRing
	closeOnce sync.Once
	doneCh    chan struct{}
}

func Start(ctx context.Context, sess *sshconn.Session, rows, cols uint16, workingDir string) (*InteractiveShell, error) {
	if rows == 0 {
		rows = 40
	}
	if cols == 0 {
		cols = 160
	}

	sshSess, err := sess.NewSSHSession(ctx)
	if err != nil {
		return nil, fmt.Errorf("create ssh session: %w", err)
	}

	termType := "xterm-256color"
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sshSess.RequestPty(termType, int(rows), int(cols), modes); err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("request pty: %w", err)
	}

	stdin, err := sshSess.StdinPipe()
	if err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := sshSess.StdoutPipe()
	if err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr, err := sshSess.StderrPipe()
	if err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("stderr pipe: %w", err)
	}

	if err := sshSess.Shell(); err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("start shell: %w", err)
	}

	vtState := &vt10x.State{}
	vt, err := vt10x.New(vtState, nil, nil)
	if err != nil {
		_ = sshSess.Close()
		return nil, fmt.Errorf("init vt10x emulator: %w", err)
	}
	vtState.WriteString("", int(rows), int(cols))

	sh := &InteractiveShell{
		sshSess: sshSess,
		stdin:   stdin,
		term:    termType,
		rows:    rows,
		cols:    cols,
		active:  true,
		vtState: vtState,
		vt:      vt,
		ring:    newLineRing(10000),
		doneCh:  make(chan struct{}),
	}

	sess.SetShell(sh)

	// Start concurrent readers for both stdout and stderr.
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		sh.readStream(stdout)
	}()
	go func() {
		defer wg.Done()
		sh.readStream(stderr)
	}()

	go func() {
		_ = sshSess.Wait()
		wg.Wait()
		sh.mu.Lock()
		sh.active = false
		sh.mu.Unlock()
	}()

	if strings.TrimSpace(workingDir) != "" {
		profile := sess.Profile()
		var cdCmd string
		switch {
		case profile.OS == osadapter.OSWindows && profile.Shell == osadapter.ShellPowerShell:
			cdCmd = fmt.Sprintf("Set-Location -LiteralPath '%s'\r", strings.ReplaceAll(workingDir, "'", "''"))
		case profile.OS == osadapter.OSWindows:
			cdCmd = fmt.Sprintf("cd /d \"%s\"\r", workingDir)
		default:
			cdCmd = fmt.Sprintf("cd %s\n", osadapter.POSIXQuote(workingDir))
		}
		_ = sh.WriteInput(cdCmd)
	}

	return sh, nil
}

func (sh *InteractiveShell) readStream(r io.Reader) {
	buf := make([]byte, 8192)
	var pending bytes.Buffer

	for {
		n, err := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]

			// Feed VT100 emulator under dedicated mutex (fixes original Data Race).
			sh.vtMu.Lock()
			_, _ = sh.vt.Write(chunk)
			sh.vtMu.Unlock()

			// Properly split lines without dropping or duplicating across chunks.
			for _, b := range chunk {
				if b == '\n' {
					line := stripANSISimple(strings.TrimRight(pending.String(), "\r"))
					pending.Reset()
					if strings.TrimSpace(line) != "" {
						sh.ring.Push(line)
					}
				} else {
					pending.WriteByte(b)
				}
			}

			sh.mu.Lock()
			sh.lastReadTime = time.Now()
			sh.mu.Unlock()
		}
		if err != nil {
			if pending.Len() > 0 {
				line := stripANSISimple(strings.TrimRight(pending.String(), "\r"))
				if strings.TrimSpace(line) != "" {
					sh.ring.Push(line)
				}
			}
			return
		}
	}
}

func (sh *InteractiveShell) WriteInput(input string) error {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if !sh.active || sh.stdin == nil {
		return errors.New("shell session is not active")
	}
	_, err := io.WriteString(sh.stdin, input)
	if err == nil {
		sh.lastWriteTime = time.Now()
	}
	return err
}

func (sh *InteractiveShell) WriteSpecialKey(key string) error {
	var seq []byte
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "ctrl+c", "sigint":
		seq = []byte{0x03}
	case "ctrl+d", "eof":
		seq = []byte{0x04}
	case "ctrl+z", "sigtstp":
		seq = []byte{0x1A}
	case "ctrl+l", "clear":
		seq = []byte{0x0C}
	case "enter", "return":
		seq = []byte{0x0D}
	case "tab":
		seq = []byte{0x09}
	case "esc", "escape":
		seq = []byte{0x1B}
	case "backspace":
		seq = []byte{0x7F}
	case "up":
		seq = []byte{0x1B, '[', 'A'}
	case "down":
		seq = []byte{0x1B, '[', 'B'}
	case "right":
		seq = []byte{0x1B, '[', 'C'}
	case "left":
		seq = []byte{0x1B, '[', 'D'}
	case "home":
		seq = []byte{0x1B, '[', 'H'}
	case "end":
		seq = []byte{0x1B, '[', 'F'}
	case "pageup":
		seq = []byte{0x1B, '[', '5', '~'}
	case "pagedown":
		seq = []byte{0x1B, '[', '6', '~'}
	default:
		return fmt.Errorf("unsupported special_char %q", key)
	}

	sh.mu.Lock()
	defer sh.mu.Unlock()
	if !sh.active || sh.stdin == nil {
		return errors.New("shell session is not active")
	}
	_, err := sh.stdin.Write(seq)
	if err == nil {
		sh.lastWriteTime = time.Now()
	}
	return err
}

func (sh *InteractiveShell) ReadOutput(strategy string, limit int) (string, error) {
	switch strings.ToLower(strings.TrimSpace(strategy)) {
	case "", "latest_lines":
		if limit <= 0 {
			limit = 50
		}
		return strings.Join(sh.ring.LatestLines(limit), "\n"), nil
	case "all_unread":
		return strings.Join(sh.ring.AllUnread(), "\n"), nil
	case "latest_bytes":
		if limit <= 0 {
			limit = 8192
		}
		return sh.ring.LatestBytes(limit), nil
	default:
		return "", fmt.Errorf("invalid strategy %q (use latest_lines, all_unread, or latest_bytes)", strategy)
	}
}

func (sh *InteractiveShell) Snapshot() (screen string, cursorX, cursorY, cols, rows int) {
	sh.vtMu.Lock()
	defer sh.vtMu.Unlock()

	sh.vtState.Lock()
	defer sh.vtState.Unlock()

	rows, cols = sh.vtState.Size()
	cursorX, cursorY = sh.vtState.Cursor()

	var sb strings.Builder
	for y := 0; y < rows; y++ {
		var row strings.Builder
		for x := 0; x < cols; x++ {
			ch, _, _ := sh.vtState.Cell(x, y)
			if ch == 0 {
				row.WriteRune(' ')
			} else {
				row.WriteRune(ch)
			}
		}
		sb.WriteString(strings.TrimRight(row.String(), " "))
		if y < rows-1 {
			sb.WriteByte('\n')
		}
	}
	return sb.String(), cursorX, cursorY, cols, rows
}

func (sh *InteractiveShell) Resize(rows, cols uint16) error {
	if rows == 0 || cols == 0 {
		return errors.New("rows and cols must be > 0")
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if !sh.active || sh.sshSess == nil {
		return errors.New("shell session is not active")
	}
	if err := sh.sshSess.WindowChange(int(rows), int(cols)); err != nil {
		return err
	}
	sh.rows = rows
	sh.cols = cols

	sh.vtMu.Lock()
	sh.vtState.Lock()
	sh.vtState.WriteString("", int(rows), int(cols))
	sh.vtState.Unlock()
	sh.vtMu.Unlock()
	return nil
}

func (sh *InteractiveShell) Status() Status {
	sh.mu.Lock()
	st := Status{
		IsActive:      sh.active,
		TerminalType:  sh.term,
		Rows:          sh.rows,
		Cols:          sh.cols,
		LastReadTime:  sh.lastReadTime,
		LastWriteTime: sh.lastWriteTime,
	}
	sh.mu.Unlock()

	buffered, unread, capLines := sh.ring.Stats()
	st.BufferedLines = buffered
	st.UnreadLines = unread
	st.BufferCapacity = capLines
	st.HasUnreadOutput = unread > 0
	return st
}

func (sh *InteractiveShell) Close() error {
	var err error
	sh.closeOnce.Do(func() {
		close(sh.doneCh)
		sh.mu.Lock()
		sh.active = false
		if sh.stdin != nil {
			_ = sh.stdin.Close()
		}
		if sh.sshSess != nil {
			err = sh.sshSess.Close()
		}
		sh.mu.Unlock()
	})
	return err
}

// stripANSISimple removes CSI/OSC/ESC control sequences for clean plain-text line buffering.
func stripANSISimple(s string) string {
	var out strings.Builder
	out.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] == 0x1b && i+1 < len(s) {
			next := s[i+1]
			if next == '[' { // CSI
				i += 2
				for i < len(s) && !(s[i] >= 0x40 && s[i] <= 0x7e) {
					i++
				}
				if i < len(s) {
					i++
				}
				continue
			}
			if next == ']' { // OSC
				i += 2
				for i < len(s) {
					if s[i] == 0x07 {
						i++
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i += 2
						break
					}
					i++
				}
				continue
			}
			i += 2
			continue
		}
		if s[i] == '\t' || s[i] >= 0x20 {
			out.WriteByte(s[i])
		}
		i++
	}
	return out.String()
}
