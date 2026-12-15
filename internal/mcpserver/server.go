package mcpserver

import (
	"context"
	"io"
	"log/slog"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/jobs"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sftpops"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sshconn"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/transport"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type Server struct {
	mcp      *sdkmcp.Server
	cfg      *config.Config
	hosts    *config.HostManager
	sessions *sshconn.Manager
	jobs     *jobs.Manager
	sftp     *sftpops.Service
	logger   *slog.Logger
}

func New(cfg *config.Config, hosts *config.HostManager, sessions *sshconn.Manager, jobMgr *jobs.Manager, logger *slog.Logger) *Server {
	s := &Server{
		mcp: sdkmcp.NewServer(&sdkmcp.Implementation{
			Name:    cfg.Server.Name,
			Version: cfg.Server.Version,
		}, nil),
		cfg:      cfg,
		hosts:    hosts,
		sessions: sessions,
		jobs:     jobMgr,
		sftp:     sftpops.NewService(cfg.SFTP),
		logger:   logger,
	}
	s.registerTools()
	return s
}

func (s *Server) RunStdio(ctx context.Context, in io.Reader, out io.Writer) error {
	return s.mcp.Run(ctx, &transport.AutoStdioTransport{In: in, Out: out})
}

func (s *Server) MCPServer() *sdkmcp.Server {
	return s.mcp
}

func (s *Server) registerTools() {
	// 1. Session & Connection Management
	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_connect",
		Description: "Connect to a remote SSH host (supports saved host profiles, ~/.ssh/config aliases, password, private_key, ssh_agent, proxy_jump, and socks5/http proxy_url). Automatically detects remote OS/shell.",
	}, s.handleSSHConnect)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_disconnect",
		Description: "Close an SSH session by session_id or alias and cancel any running background jobs on it.",
	}, s.handleSSHDisconnect)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_list_sessions",
		Description: "List all active SSH sessions with alias, remote OS/shell profile, keepalive status, and SFTP/Shell state.",
	}, s.handleSSHListSessions)

	// 2. Command & Unified Job Execution
	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_exec",
		Description: "Execute a command on a remote host using Wait-then-Detach: fast commands return synchronously with exit code; long-running commands automatically detach into a background job (returning job_id + tail output) so you can observe with ssh_job_output or stop with ssh_job_cancel.",
	}, s.handleSSHExec)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_exec_batch",
		Description: "Execute multiple independent commands sequentially on a remote session.",
	}, s.handleSSHExecBatch)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_job_list",
		Description: "List running and recent background command jobs (optionally filtered by session_id/alias).",
	}, s.handleSSHJobList)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_job_output",
		Description: "Read incremental output from a background job by byte offset, with optional long-poll wait_seconds.",
	}, s.handleSSHJobOutput)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_job_cancel",
		Description: "Gracefully terminate a running background job (SIGINT/SIGTERM -> grace -> SIGKILL + channel close).",
	}, s.handleSSHJobCancel)

	// 3. Interactive PTY Shell & VT100 Snapshots
	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_shell",
		Description: "Start an interactive PTY shell session for TUI programs (htop, vim, gdb, tmux). For normal commands prefer ssh_exec.",
	}, s.handleSSHShell)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_write_input",
		Description: "Write text input or special control keys (ctrl+c, ctrl+d, enter, esc, up/down/left/right) to an interactive shell.",
	}, s.handleSSHWriteInput)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_read_output",
		Description: "Read buffered text output from an interactive shell (latest_lines, all_unread, latest_bytes).",
	}, s.handleSSHReadOutput)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_terminal_snapshot",
		Description: "Capture the current VT100 terminal screen snapshot and cursor position of an interactive shell.",
	}, s.handleSSHTerminalSnapshot)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_resize_pty",
		Description: "Resize the PTY window dimensions (rows, cols) of an interactive shell.",
	}, s.handleSSHResizePty)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_shell_status",
		Description: "Check the status, terminal size, and unread buffer statistics of an interactive shell.",
	}, s.handleSSHShellStatus)

	// 4. SFTP File & Direct Text Operations
	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_upload",
		Description: "Upload a local file or directory to a remote host over lazily initialized SFTP.",
	}, s.handleSFTPUpload)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_download",
		Description: "Download a remote file or directory to the local machine over SFTP.",
	}, s.handleSFTPDownload)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_read_text",
		Description: "Read a remote text file directly (with optional start_line / max_lines slicing) without creating local temp files.",
	}, s.handleSFTPReadText)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_write_text",
		Description: "Write text content directly to a remote file (supports atomic temp+rename writes).",
	}, s.handleSFTPWriteText)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_list_dir",
		Description: "List files and directories at a remote path over SFTP.",
	}, s.handleSFTPListDir)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_mkdir",
		Description: "Create a directory on the remote host over SFTP.",
	}, s.handleSFTPMkdir)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "sftp_delete",
		Description: "Delete a remote file or directory over SFTP.",
	}, s.handleSFTPDelete)

	// 5. Hosts & Command History
	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_list_hosts",
		Description: "List saved host profiles from local config.yaml (with auth type and source: config or legacy ~/.sshmcp) as well as aliases discovered in ~/.ssh/config.",
	}, s.handleSSHListHosts)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_save_host",
		Description: "Save or update a named SSH host profile in local config.yaml (machine-local cache only; does not replace project inventory docs). Set overwrite=true when updating an existing profile's password or port.",
	}, s.handleSSHSaveHost)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_remove_host",
		Description: "Remove a saved SSH host profile from config.yaml.",
	}, s.handleSSHRemoveHost)

	sdkmcp.AddTool(s.mcp, &sdkmcp.Tool{
		Name:        "ssh_history",
		Description: "View recent command execution history for a session.",
	}, s.handleSSHHistory)
}
