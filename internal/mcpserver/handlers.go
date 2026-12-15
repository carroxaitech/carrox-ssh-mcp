package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/jobs"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/shell"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sshconn"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// --- Input Structs ---

type sshConnectArgs struct {
	Hostname      string `json:"hostname,omitempty" jsonschema:"Predefined host name from config.yaml or ~/.ssh/config"`
	Host          string `json:"host,omitempty" jsonschema:"Remote host IP or domain"`
	Port          int    `json:"port,omitempty" jsonschema:"SSH port (default 22)"`
	Username      string `json:"username,omitempty" jsonschema:"SSH username"`
	AuthType      string `json:"auth_type,omitempty" jsonschema:"Authentication type: auto, password, private_key, ssh_agent, keyboard"`
	Password      string `json:"password,omitempty" jsonschema:"SSH password"`
	PrivateKey    string `json:"private_key,omitempty" jsonschema:"Private key file path or inline PEM"`
	Passphrase    string `json:"passphrase,omitempty" jsonschema:"Private key passphrase"`
	SudoPassword  string `json:"sudo_password,omitempty" jsonschema:"Optional sudo password injected safely via stdin"`
	ProxyJump     string `json:"proxy_jump,omitempty" jsonschema:"Optional jump host chain (e.g. bastion or user@host:22)"`
	ProxyURL      string `json:"proxy_url,omitempty" jsonschema:"Optional proxy URL (socks5://127.0.0.1:10808 or http://127.0.0.1:10808)"`
	HostKeyPolicy string `json:"host_key_policy,omitempty" jsonschema:"Optional override; omit to use server default (accept-new). Only pass strict or off when explicitly required"`
	OSHint        string `json:"os_hint,omitempty" jsonschema:"Optional remote OS hint: auto, linux, darwin, windows"`
	ShellHint     string `json:"shell_hint,omitempty" jsonschema:"Optional remote shell hint: auto, sh, bash, powershell, cmd"`
	Alias         string `json:"alias,omitempty" jsonschema:"Short memorable session alias"`
	Timeout       int    `json:"timeout,omitempty" jsonschema:"Connect timeout in seconds (default 15)"`
}

type sshDisconnectArgs struct {
	SessionID string `json:"session_id" jsonschema:"Session ID or alias to disconnect"`
}

type emptyArgs struct{}

type sshExecArgs struct {
	SessionID   string `json:"session_id" jsonschema:"Session ID or alias"`
	Command     string `json:"command" jsonschema:"Command to execute"`
	WorkingDir  string `json:"working_dir,omitempty" jsonschema:"Optional working directory (cross-OS safe)"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"Seconds to wait synchronously before detaching into a background job (default 15)"`
	Timeout     int    `json:"timeout,omitempty" jsonschema:"Optional hard timeout in seconds (0 = no hard kill; relies on wait_seconds + detach)"`
	IdleTimeout int    `json:"idle_timeout,omitempty" jsonschema:"Optional idle no-output timeout in seconds to detect interactive hangs"`
	Background  bool   `json:"background,omitempty" jsonschema:"Immediately run in background and return job_id"`
	OnTimeout   string `json:"on_timeout,omitempty" jsonschema:"Action when wait_seconds/idle_timeout expires: detach (default) or kill"`
	MaxBytes    int    `json:"max_bytes,omitempty" jsonschema:"Max output bytes returned in this call (default 131072)"`
}

type sshExecBatchArgs struct {
	SessionID   string   `json:"session_id" jsonschema:"Session ID or alias"`
	Commands    []string `json:"commands" jsonschema:"List of commands to run sequentially"`
	WorkingDir  string   `json:"working_dir,omitempty" jsonschema:"Optional working directory"`
	StopOnError bool     `json:"stop_on_error,omitempty" jsonschema:"Stop remaining commands if a command exits non-zero"`
	Timeout     int      `json:"timeout,omitempty" jsonschema:"Per-command hard timeout in seconds (default 30)"`
	Compact     bool     `json:"compact,omitempty" jsonschema:"Return concise summary only"`
}

type sshJobListArgs struct {
	SessionID string `json:"session_id,omitempty" jsonschema:"Optional session ID or alias filter"`
}

type sshJobOutputArgs struct {
	JobID       string `json:"job_id" jsonschema:"Job ID returned by ssh_exec"`
	Offset      int64  `json:"offset,omitempty" jsonschema:"Byte offset to read from (default 0)"`
	MaxBytes    int    `json:"max_bytes,omitempty" jsonschema:"Max bytes to return (default 131072)"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"Long-poll wait in seconds for new output or completion (default 0)"`
}

type sshJobCancelArgs struct {
	JobID string `json:"job_id" jsonschema:"Job ID to terminate"`
}

type sshShellArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	Rows       int    `json:"rows,omitempty" jsonschema:"Terminal rows (default 40)"`
	Cols       int    `json:"cols,omitempty" jsonschema:"Terminal cols (default 160)"`
	WorkingDir string `json:"working_dir,omitempty" jsonschema:"Optional initial directory"`
}

type sshWriteInputArgs struct {
	SessionID   string `json:"session_id" jsonschema:"Session ID or alias"`
	Input       string `json:"input,omitempty" jsonschema:"Text input to send to the shell"`
	SpecialChar string `json:"special_char,omitempty" jsonschema:"Special key: ctrl+c, ctrl+d, ctrl+z, ctrl+l, enter, tab, esc, backspace, up, down, left, right, home, end, pageup, pagedown"`
}

type sshReadOutputArgs struct {
	SessionID string `json:"session_id" jsonschema:"Session ID or alias"`
	Strategy  string `json:"strategy,omitempty" jsonschema:"latest_lines (default), all_unread, or latest_bytes"`
	Limit     int    `json:"limit,omitempty" jsonschema:"Line count or byte count limit"`
}

type sshTerminalSnapshotArgs struct {
	SessionID         string `json:"session_id" jsonschema:"Session ID or alias"`
	IncludeCursorInfo bool   `json:"include_cursor_info,omitempty" jsonschema:"Include cursor coordinates and terminal dimensions"`
}

type sshResizePtyArgs struct {
	SessionID string `json:"session_id" jsonschema:"Session ID or alias"`
	Rows      int    `json:"rows" jsonschema:"New terminal rows"`
	Cols      int    `json:"cols" jsonschema:"New terminal cols"`
}

type sshShellStatusArgs struct {
	SessionID string `json:"session_id" jsonschema:"Session ID or alias"`
}

type sftpUploadArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	LocalPath  string `json:"local_path" jsonschema:"Local file or directory path"`
	RemotePath string `json:"remote_path" jsonschema:"Remote destination path (POSIX /)"`
	CreateDirs bool   `json:"create_dirs,omitempty" jsonschema:"Create parent remote directories if missing"`
	Overwrite  bool   `json:"overwrite,omitempty" jsonschema:"Overwrite existing remote file(s)"`
}

type sftpDownloadArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	RemotePath string `json:"remote_path" jsonschema:"Remote file or directory path"`
	LocalPath  string `json:"local_path" jsonschema:"Local destination path"`
	CreateDirs bool   `json:"create_dirs,omitempty" jsonschema:"Create parent local directories if missing"`
	Overwrite  bool   `json:"overwrite,omitempty" jsonschema:"Overwrite existing local file(s)"`
}

type sftpReadTextArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	RemotePath string `json:"remote_path" jsonschema:"Remote text file path"`
	StartLine  int    `json:"start_line,omitempty" jsonschema:"1-based starting line number (default 1)"`
	MaxLines   int    `json:"max_lines,omitempty" jsonschema:"Maximum lines to return (0 = all within max_bytes)"`
	MaxBytes   int64  `json:"max_bytes,omitempty" jsonschema:"Maximum bytes to read (default 2MB)"`
}

type sftpWriteTextArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	RemotePath string `json:"remote_path" jsonschema:"Remote text file path"`
	Content    string `json:"content" jsonschema:"UTF-8 text content to write"`
	CreateDirs bool   `json:"create_dirs,omitempty" jsonschema:"Create parent remote directories if missing"`
	Overwrite  bool   `json:"overwrite,omitempty" jsonschema:"Overwrite existing file (default false)"`
	Atomic     bool   `json:"atomic,omitempty" jsonschema:"Write to temporary file and rename atomically (recommended)"`
}

type sftpListDirArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	RemotePath string `json:"remote_path" jsonschema:"Remote directory path"`
	Recursive  bool   `json:"recursive,omitempty" jsonschema:"Recursively list subdirectories"`
	MaxEntries int    `json:"max_entries,omitempty" jsonschema:"Maximum entries to return (default 500)"`
}

type sftpMkdirArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	RemotePath string `json:"remote_path" jsonschema:"Remote directory path to create"`
	Recursive  bool   `json:"recursive,omitempty" jsonschema:"Create parent directories recursively"`
}

type sftpDeleteArgs struct {
	SessionID  string `json:"session_id" jsonschema:"Session ID or alias"`
	RemotePath string `json:"remote_path" jsonschema:"Remote file or directory path"`
	Recursive  bool   `json:"recursive,omitempty" jsonschema:"Recursively delete directory contents"`
}

type sshSaveHostArgs struct {
	Name           string `json:"name" jsonschema:"Host profile alias"`
	Host           string `json:"host" jsonschema:"Host IP or domain"`
	Port           int    `json:"port,omitempty" jsonschema:"SSH port (default 22)"`
	Username       string `json:"username" jsonschema:"SSH username"`
	Password       string `json:"password,omitempty" jsonschema:"Optional SSH password"`
	PrivateKeyPath string `json:"private_key_path,omitempty" jsonschema:"Optional private key path"`
	ProxyJump      string `json:"proxy_jump,omitempty" jsonschema:"Optional jump host"`
	ProxyURL       string `json:"proxy_url,omitempty" jsonschema:"Optional proxy URL"`
	OS             string `json:"os,omitempty" jsonschema:"Optional OS hint: auto, linux, darwin, windows"`
	Shell          string `json:"shell,omitempty" jsonschema:"Optional shell hint: auto, sh, bash, powershell, cmd"`
	Description    string `json:"description,omitempty" jsonschema:"Description"`
	Overwrite      bool   `json:"overwrite,omitempty" jsonschema:"Set true to replace/update an existing host profile (e.g. after password or port change)"`
}

type sshRemoveHostArgs struct {
	Name string `json:"name" jsonschema:"Host profile name to remove"`
}

type sshHistoryArgs struct {
	SessionID string `json:"session_id" jsonschema:"Session ID or alias"`
	Limit     int    `json:"limit,omitempty" jsonschema:"Max recent entries to return"`
	Source    string `json:"source,omitempty" jsonschema:"Filter by source: exec, batch, shell"`
}

// --- Handlers ---

func (s *Server) handleSSHConnect(ctx context.Context, _ *sdkmcp.CallToolRequest, args sshConnectArgs) (*sdkmcp.CallToolResult, any, error) {
	opts := sshconn.DialOptions{
		Host:          args.Host,
		Port:          args.Port,
		Username:      args.Username,
		AuthType:      args.AuthType,
		Password:      args.Password,
		PrivateKey:    args.PrivateKey,
		Passphrase:    args.Passphrase,
		SudoPassword:  args.SudoPassword,
		ProxyJump:     args.ProxyJump,
		ProxyURL:      args.ProxyURL,
		HostKeyPolicy: args.HostKeyPolicy,
		OSHint:        args.OSHint,
		ShellHint:     args.ShellHint,
		ResolveJump: func(alias string) (*sshconn.DialOptions, error) {
			hc, _, ok := s.hosts.Resolve(alias)
			if !ok {
				return nil, fmt.Errorf("jump host %q not found", alias)
			}
			return &sshconn.DialOptions{
				Host:       hc.Host,
				Port:       hc.Port,
				Username:   hc.Username,
				AuthType:   "auto",
				Password:   hc.Password,
				PrivateKey: hc.PrivateKeyPath,
				Passphrase: hc.Passphrase,
				ProxyURL:   hc.ProxyURL,
			}, nil
		},
	}

	if args.Timeout > 0 {
		opts.ConnectTimeout = time.Duration(args.Timeout) * time.Second
	}

	if args.Hostname != "" {
		hc, _, ok := s.hosts.Resolve(args.Hostname)
		if !ok {
			return toolError(ErrInvalidArgs, fmt.Errorf("host profile %q not found in config.yaml or ~/.ssh/config", args.Hostname), "Use ssh_list_hosts to inspect available profiles."), nil, nil
		}
		if opts.Host == "" {
			opts.Host = hc.Host
		}
		if opts.Port == 0 {
			opts.Port = hc.Port
		}
		if opts.Username == "" {
			opts.Username = hc.Username
		}
		if opts.Password == "" {
			opts.Password = hc.Password
		}
		if opts.PrivateKey == "" {
			opts.PrivateKey = hc.PrivateKeyPath
		}
		if opts.Passphrase == "" {
			opts.Passphrase = hc.Passphrase
		}
		if opts.ProxyJump == "" {
			opts.ProxyJump = hc.ProxyJump
		}
		if opts.ProxyURL == "" {
			opts.ProxyURL = hc.ProxyURL
		}
		if opts.OSHint == "" {
			opts.OSHint = hc.OS
		}
		if opts.ShellHint == "" {
			opts.ShellHint = hc.Shell
		}
		if args.Alias == "" {
			args.Alias = args.Hostname
		}
	}

	if opts.Host == "" {
		return toolError(ErrInvalidArgs, errors.New("host or hostname is required"), ""), nil, nil
	}
	if opts.Username == "" {
		return toolError(ErrInvalidArgs, errors.New("username is required"), ""), nil, nil
	}

	sess, err := s.sessions.Create(ctx, opts, args.Alias)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}

	snap := sess.Snapshot()
	out := fmt.Sprintf(
		"Connected to %s@%s:%d\nSession ID: %s\nAlias: %s\nRemote OS: %s (shell: %s)\nSFTP: lazy (initialized on first SFTP call)",
		snap.Username, snap.Host, snap.Port, snap.ID, snap.Alias, snap.Profile.OS, snap.Profile.Shell,
	)
	return toolText(out), nil, nil
}

func (s *Server) handleSSHDisconnect(_ context.Context, _ *sdkmcp.CallToolRequest, args sshDisconnectArgs) (*sdkmcp.CallToolResult, any, error) {
	if args.SessionID == "" {
		return toolError(ErrInvalidArgs, errors.New("session_id is required"), ""), nil, nil
	}
	if err := s.sessions.Remove(args.SessionID); err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Session %s disconnected and associated jobs cancelled.", args.SessionID)), nil, nil
}

func (s *Server) handleSSHListSessions(_ context.Context, _ *sdkmcp.CallToolRequest, _ emptyArgs) (*sdkmcp.CallToolResult, any, error) {
	list := s.sessions.List()
	if len(list) == 0 {
		return toolText("No active SSH sessions."), nil, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Active sessions (%d):\n\n", len(list))
	for _, snap := range list {
		fmt.Fprintf(&sb, "- Alias: %s | ID: %s\n", snap.Alias, snap.ID)
		fmt.Fprintf(&sb, "  Target: %s@%s:%d (%s/%s)\n", snap.Username, snap.Host, snap.Port, snap.Profile.OS, snap.Profile.Shell)
		fmt.Fprintf(&sb, "  State: %s | Shell: %v | SFTP: %v | KeepAliveFails: %d\n", snap.State, snap.HasShell, snap.HasSFTP, snap.KeepAliveFails)
		fmt.Fprintf(&sb, "  LastUsed: %s\n\n", snap.LastUsedAt.Format(time.RFC3339))
	}
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSSHExec(ctx context.Context, _ *sdkmcp.CallToolRequest, args sshExecArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}

	req := jobs.ExecRequest{
		Command:     args.Command,
		WorkingDir:  args.WorkingDir,
		WaitSeconds: args.WaitSeconds,
		Timeout:     time.Duration(args.Timeout) * time.Second,
		IdleTimeout: time.Duration(args.IdleTimeout) * time.Second,
		Background:  args.Background,
		OnTimeout:   args.OnTimeout,
		MaxBytes:    args.MaxBytes,
	}

	res, err := s.jobs.Execute(ctx, sess, req)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "Job ID: %s\nState: %s\n", res.JobID, res.State)
	if res.State == jobs.JobRunning {
		fmt.Fprintf(&sb, "Duration: %s | IdleFor: %s | TotalBytes: %d | NextOffset: %d\n",
			res.Duration.Round(time.Millisecond), res.IdleFor.Round(time.Millisecond), res.TotalBytes, res.NextOffset)
		if res.ErrorMessage != "" {
			fmt.Fprintf(&sb, "Notice: %s\n", res.ErrorMessage)
		}
		if res.CombinedTail != "" {
			fmt.Fprintf(&sb, "\n--- OUTPUT TAIL ---\n%s\n", res.CombinedTail)
		}
		fmt.Fprintf(&sb, "\nCommand is still running in background. Use ssh_job_output(job_id=%q, offset=%d, wait_seconds=10) to observe or ssh_job_cancel(job_id=%q) to stop.",
			res.JobID, res.NextOffset, res.JobID)
		return toolText(sb.String()), nil, nil
	}

	fmt.Fprintf(&sb, "Exit Code: %d\nDuration: %s\n", res.ExitCode, res.Duration.Round(time.Millisecond))
	if res.ErrorMessage != "" {
		fmt.Fprintf(&sb, "Error: %s\n", res.ErrorMessage)
	}
	if res.Truncated {
		fmt.Fprintf(&sb, "Note: Output truncated to tail (%d total bytes).\n", res.TotalBytes)
	}
	if res.Stdout != "" {
		fmt.Fprintf(&sb, "\nSTDOUT:\n%s\n", res.Stdout)
	}
	if res.Stderr != "" {
		fmt.Fprintf(&sb, "\nSTDERR:\n%s\n", res.Stderr)
	}
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSSHExecBatch(ctx context.Context, _ *sdkmcp.CallToolRequest, args sshExecBatchArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	if len(args.Commands) == 0 {
		return toolError(ErrInvalidArgs, errors.New("commands list cannot be empty"), ""), nil, nil
	}
	perTimeout := 30 * time.Second
	if args.Timeout > 0 {
		perTimeout = time.Duration(args.Timeout) * time.Second
	}

	var sb strings.Builder
	success, failed := 0, 0
	for i, cmd := range args.Commands {
		res, err := s.jobs.Execute(ctx, sess, jobs.ExecRequest{
			Command:     cmd,
			WorkingDir:  args.WorkingDir,
			WaitSeconds: int(perTimeout.Seconds()),
			Timeout:     perTimeout,
			OnTimeout:   "kill",
		})
		if err != nil {
			failed++
			fmt.Fprintf(&sb, "[%d/%d] FAILED: %s\nError: %v\n\n", i+1, len(args.Commands), cmd, err)
			if args.StopOnError {
				break
			}
			continue
		}
		if res.ExitCode == 0 && res.State == jobs.JobCompleted {
			success++
		} else {
			failed++
		}
		if !args.Compact {
			fmt.Fprintf(&sb, "[%d/%d] %s (exit=%d, state=%s, %s)\n", i+1, len(args.Commands), cmd, res.ExitCode, res.State, res.Duration.Round(time.Millisecond))
			if res.Stdout != "" {
				fmt.Fprintf(&sb, "STDOUT:\n%s\n", res.Stdout)
			}
			if res.Stderr != "" {
				fmt.Fprintf(&sb, "STDERR:\n%s\n", res.Stderr)
			}
			sb.WriteByte('\n')
		}
		if args.StopOnError && (res.ExitCode != 0 || res.State != jobs.JobCompleted) {
			break
		}
	}

	header := fmt.Sprintf("Batch summary: total=%d, success=%d, failed=%d\n\n", len(args.Commands), success, failed)
	return toolText(header + sb.String()), nil, nil
}

func (s *Server) handleSSHJobList(_ context.Context, _ *sdkmcp.CallToolRequest, args sshJobListArgs) (*sdkmcp.CallToolResult, any, error) {
	list := s.jobs.List(args.SessionID)
	if len(list) == 0 {
		return toolText("No jobs found."), nil, nil
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].StartedAt.After(list[j].StartedAt)
	})
	var sb strings.Builder
	fmt.Fprintf(&sb, "Jobs (%d):\n\n", len(list))
	for _, j := range list {
		fmt.Fprintf(&sb, "- %s [%s] session=%s exit=%d duration=%s idle=%s bytes=%d\n  cmd: %s\n",
			j.JobID, j.State, j.SessionAlias, j.ExitCode, j.Duration.Round(time.Millisecond), j.IdleFor.Round(time.Second), j.TotalBytes, j.Command)
		if j.ErrorMessage != "" {
			fmt.Fprintf(&sb, "  note: %s\n", j.ErrorMessage)
		}
	}
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSSHJobOutput(ctx context.Context, _ *sdkmcp.CallToolRequest, args sshJobOutputArgs) (*sdkmcp.CallToolResult, any, error) {
	chunk, err := s.jobs.GetOutput(ctx, args.JobID, args.Offset, args.MaxBytes, args.WaitSeconds)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Job ID: %s\nState: %s | Exit Code: %d | Duration: %s | IdleFor: %s\nOffset: %d -> %d (TotalBytes: %d, Dropped: %d)\n",
		chunk.JobID, chunk.State, chunk.ExitCode, chunk.Duration.Round(time.Millisecond), chunk.IdleFor.Round(time.Second),
		args.Offset, chunk.NextOffset, chunk.TotalBytes, chunk.DroppedBytes)
	if chunk.ErrorMessage != "" {
		fmt.Fprintf(&sb, "Error: %s\n", chunk.ErrorMessage)
	}
	if chunk.Output != "" {
		fmt.Fprintf(&sb, "\n--- OUTPUT ---\n%s\n", chunk.Output)
	} else {
		sb.WriteString("\n(no new output)\n")
	}
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSSHJobCancel(_ context.Context, _ *sdkmcp.CallToolRequest, args sshJobCancelArgs) (*sdkmcp.CallToolResult, any, error) {
	snap, err := s.jobs.Cancel(args.JobID)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Job %s terminated. Final state: %s (exit=%d, duration=%s)",
		snap.JobID, snap.State, snap.ExitCode, snap.Duration.Round(time.Millisecond))), nil, nil
}

func (s *Server) handleSSHShell(ctx context.Context, _ *sdkmcp.CallToolRequest, args sshShellArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	sh, err := shell.Start(ctx, sess, uint16(args.Rows), uint16(args.Cols), args.WorkingDir)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	st := sh.Status()
	return toolText(fmt.Sprintf("Interactive PTY shell started on session %s (%dx%d, %s).\nUse ssh_write_input, ssh_terminal_snapshot, or ssh_read_output.",
		sess.Alias, st.Cols, st.Rows, st.TerminalType)), nil, nil
}

func getInteractiveShell(sess *sshconn.Session) (*shell.InteractiveShell, error) {
	h := sess.GetShell()
	if h == nil {
		return nil, errors.New("no active interactive shell on this session (call ssh_shell first)")
	}
	sh, ok := h.(*shell.InteractiveShell)
	if !ok {
		return nil, errors.New("unexpected shell handle type")
	}
	return sh, nil
}

func (s *Server) handleSSHWriteInput(_ context.Context, _ *sdkmcp.CallToolRequest, args sshWriteInputArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	sh, err := getInteractiveShell(sess)
	if err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	if args.SpecialChar != "" {
		if err := sh.WriteSpecialKey(args.SpecialChar); err != nil {
			return toolError(ErrInvalidArgs, err, ""), nil, nil
		}
		return toolText(fmt.Sprintf("Sent special key %q to %s.", args.SpecialChar, sess.Alias)), nil, nil
	}
	if err := sh.WriteInput(args.Input); err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Sent %d bytes to %s.", len(args.Input), sess.Alias)), nil, nil
}

func (s *Server) handleSSHReadOutput(_ context.Context, _ *sdkmcp.CallToolRequest, args sshReadOutputArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	sh, err := getInteractiveShell(sess)
	if err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	out, err := sh.ReadOutput(args.Strategy, args.Limit)
	if err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	if out == "" {
		return toolText("(no output)"), nil, nil
	}
	return toolText(out), nil, nil
}

func (s *Server) handleSSHTerminalSnapshot(_ context.Context, _ *sdkmcp.CallToolRequest, args sshTerminalSnapshotArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	sh, err := getInteractiveShell(sess)
	if err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	screen, cx, cy, cols, rows := sh.Snapshot()
	var sb strings.Builder
	if args.IncludeCursorInfo {
		fmt.Fprintf(&sb, "Terminal Size: %dx%d | Cursor: (%d, %d)\n", cols, rows, cx, cy)
	}
	fmt.Fprintf(&sb, "```\n%s\n```", screen)
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSSHResizePty(_ context.Context, _ *sdkmcp.CallToolRequest, args sshResizePtyArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	sh, err := getInteractiveShell(sess)
	if err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	if err := sh.Resize(uint16(args.Rows), uint16(args.Cols)); err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Resized PTY on %s to %dx%d.", sess.Alias, args.Cols, args.Rows)), nil, nil
}

func (s *Server) handleSSHShellStatus(_ context.Context, _ *sdkmcp.CallToolRequest, args sshShellStatusArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	sh, err := getInteractiveShell(sess)
	if err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	st := sh.Status()
	return toolText(fmt.Sprintf("Shell Status (%s):\nActive: %v\nTerminal: %s (%dx%d)\nBuffered Lines: %d/%d (Unread: %d)\nLastRead: %s\nLastWrite: %s",
		sess.Alias, st.IsActive, st.TerminalType, st.Cols, st.Rows, st.BufferedLines, st.BufferCapacity, st.UnreadLines,
		formatOptionalTime(st.LastReadTime), formatOptionalTime(st.LastWriteTime))), nil, nil
}

func (s *Server) handleSFTPUpload(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpUploadArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	res, err := s.sftp.Upload(ctx, sess, args.LocalPath, args.RemotePath, args.CreateDirs, args.Overwrite)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Uploaded %d file(s), %d bytes in %s\nLocal: %s\nRemote: %s",
		res.FilesTransferred, res.BytesTransferred, res.Duration.Round(time.Millisecond), res.LocalPath, res.RemotePath)), nil, nil
}

func (s *Server) handleSFTPDownload(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpDownloadArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	res, err := s.sftp.Download(ctx, sess, args.RemotePath, args.LocalPath, args.CreateDirs, args.Overwrite)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Downloaded %d file(s), %d bytes in %s\nRemote: %s\nLocal: %s",
		res.FilesTransferred, res.BytesTransferred, res.Duration.Round(time.Millisecond), res.RemotePath, res.LocalPath)), nil, nil
}

func (s *Server) handleSFTPReadText(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpReadTextArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	res, err := s.sftp.ReadText(ctx, sess, args.RemotePath, args.StartLine, args.MaxLines, args.MaxBytes)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	header := fmt.Sprintf("File: %s | Lines %d-%d of %d | Size: %d bytes | Truncated: %v\n\n",
		res.RemotePath, res.StartLine, res.EndLine, res.TotalLines, res.TotalBytes, res.Truncated)
	return toolText(header + res.Content), nil, nil
}

func (s *Server) handleSFTPWriteText(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpWriteTextArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	n, err := s.sftp.WriteText(ctx, sess, args.RemotePath, args.Content, args.CreateDirs, args.Overwrite, args.Atomic)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Wrote %d bytes to %s (atomic=%v).", n, args.RemotePath, args.Atomic)), nil, nil
}

func (s *Server) handleSFTPListDir(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpListDirArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	entries, truncated, err := s.sftp.ListDir(ctx, sess, args.RemotePath, args.Recursive, args.MaxEntries)
	if err != nil {
		return toolError("", err, ""), nil, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Directory: %s (%d entries, truncated=%v)\n\n", args.RemotePath, len(entries), truncated)
	for _, e := range entries {
		fmt.Fprintf(&sb, "- %s (%s, %d bytes, %s)\n", e.Path, e.Type, e.Size, e.Mode)
	}
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSFTPMkdir(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpMkdirArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	if err := s.sftp.Mkdir(ctx, sess, args.RemotePath, args.Recursive); err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Created remote directory: %s", args.RemotePath)), nil, nil
}

func (s *Server) handleSFTPDelete(ctx context.Context, _ *sdkmcp.CallToolRequest, args sftpDeleteArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	if err := s.sftp.Delete(ctx, sess, args.RemotePath, args.Recursive); err != nil {
		return toolError("", err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Deleted remote path: %s", args.RemotePath)), nil, nil
}

func (s *Server) handleSSHListHosts(_ context.Context, _ *sdkmcp.CallToolRequest, _ emptyArgs) (*sdkmcp.CallToolResult, any, error) {
	saved := s.hosts.ListWithSource()
	sshAliases := s.hosts.ListSSHConfigAliases()

	var sb strings.Builder
	fmt.Fprintf(&sb, "Saved hosts (%d):\n", len(saved))
	names := make([]string, 0, len(saved))
	for k := range saved {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := saved[name]
		h := entry.Config
		port := h.Port
		if port == 0 {
			port = 22
		}
		auth := "default"
		if h.Password != "" && h.PrivateKeyPath != "" {
			auth = "password+private_key"
		} else if h.Password != "" {
			auth = "password"
		} else if h.PrivateKeyPath != "" {
			auth = "private_key"
		}
		source := entry.Source
		if source == "legacy_sshmcp" {
			source = "legacy ~/.sshmcp"
		}
		fmt.Fprintf(&sb, "- %s: %s@%s:%d [auth=%s, source=%s]", name, h.Username, h.Host, port, auth, source)
		if h.Description != "" {
			fmt.Fprintf(&sb, " (%s)", h.Description)
		}
		sb.WriteByte('\n')
	}

	if len(sshAliases) > 0 {
		fmt.Fprintf(&sb, "\n~/.ssh/config aliases (%d):\n", len(sshAliases))
		for _, a := range sshAliases {
			fmt.Fprintf(&sb, "- %s\n", a)
		}
	}
	return toolText(sb.String()), nil, nil
}

func (s *Server) handleSSHSaveHost(_ context.Context, _ *sdkmcp.CallToolRequest, args sshSaveHostArgs) (*sdkmcp.CallToolResult, any, error) {
	hc := config.HostConfig{
		Host:           args.Host,
		Port:           args.Port,
		Username:       args.Username,
		Password:       args.Password,
		PrivateKeyPath: args.PrivateKeyPath,
		ProxyJump:      args.ProxyJump,
		ProxyURL:       args.ProxyURL,
		OS:             args.OS,
		Shell:          args.Shell,
		Description:    args.Description,
	}
	if err := s.hosts.Save(args.Name, hc, args.Overwrite); err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	cfgPath := s.hosts.ConfigPath()
	if cfgPath == "" {
		cfgPath = "in-memory only (no config file)"
	}
	return toolText(fmt.Sprintf(
		"Saved host profile %q (%s@%s:%d).\nLocal config only: %s (machine-local cache; does not replace project inventory docs).",
		args.Name, hc.Username, hc.Host, max(hc.Port, 22), cfgPath,
	)), nil, nil
}

func (s *Server) handleSSHRemoveHost(_ context.Context, _ *sdkmcp.CallToolRequest, args sshRemoveHostArgs) (*sdkmcp.CallToolResult, any, error) {
	if err := s.hosts.Remove(args.Name); err != nil {
		return toolError(ErrInvalidArgs, err, ""), nil, nil
	}
	return toolText(fmt.Sprintf("Removed host profile %q.", args.Name)), nil, nil
}

func (s *Server) handleSSHHistory(_ context.Context, _ *sdkmcp.CallToolRequest, args sshHistoryArgs) (*sdkmcp.CallToolResult, any, error) {
	sess, err := s.sessions.Get(args.SessionID)
	if err != nil {
		return toolError(ErrSessionNotFound, err, ""), nil, nil
	}
	entries := sess.History(args.Limit, args.Source)
	if len(entries) == 0 {
		return toolText("No command history recorded yet."), nil, nil
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Command History (%d):\n\n", len(entries))
	for i, e := range entries {
		mark := "OK"
		if !e.Success {
			mark = "FAIL"
		}
		fmt.Fprintf(&sb, "%d. [%s] %s (exit=%d, %s, %s)\n", i+1, mark, e.Command, e.ExitCode, e.Duration.Round(time.Millisecond), e.Timestamp.Format(time.RFC3339))
	}
	return toolText(sb.String()), nil, nil
}

func formatOptionalTime(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Format(time.RFC3339)
}
