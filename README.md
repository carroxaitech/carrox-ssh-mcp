# carrox-ssh-mcp

Lightweight, single-binary **local SSH / SFTP MCP Server** written in Go — built for AI coding agents across Windows, macOS, and Linux.

## Why carrox-ssh-mcp

- **Zero-Dependency Single Binary**: Pure Go (`CGO_ENABLED=0`), ~10 MB binary, ~15 ms cold start, cross-compiles for Windows / macOS / Linux.
- **Universal MCP Client Compatibility**: Auto-detects both `Content-Length` framing (Codex) and NDJSON (Claude Code, Antigravity, Cursor, Grok, Gemini CLI), with strict `stdout` isolation so logs never corrupt JSON-RPC.
- **Wait-then-Detach Job Engine**: Fast commands return synchronously with exit code; long-running builds/scripts automatically detach into background jobs (`ssh_job_output` long-poll + `ssh_job_cancel` staged `SIGINT/SIGTERM -> SIGKILL` termination) with idle-hang detection and output size guards.
- **Cross-OS Ready**: Runs on Windows / macOS / Linux and auto-detects remote OS & shell (`Linux`, `macOS`, `Windows cmd / PowerShell`) for safe `working_dir` quoting, `stdin`-piped `sudo`, and POSIX SFTP paths.
- **Complete Auth & Network Support**: Password, Private Key (file/PEM + passphrase), SSH Agent (Windows Named Pipe & Unix Socket), `~/.ssh/config` auto-resolution, `ProxyJump`, SOCKS5/HTTP proxy, and `known_hosts` (`accept-new` / `strict` / `off`).
- **Lazy SFTP + Direct Text I/O**: SFTP initializes on demand (never breaks SSH on restricted/embedded hosts), with atomic `sftp_write_text` and line-sliced `sftp_read_text`.
- **Clean Interactive PTY**: Thread-safe VT100 screen snapshots (`ssh_terminal_snapshot`) with pure SSH protocol keepalive (no intrusive fake stdin heartbeats).

## Tool Overview (25 Tools)

| Category | Tools |
|----------|-------|
| **Connection & Session** | `ssh_connect`, `ssh_disconnect`, `ssh_list_sessions` |
| **Command & Async Jobs** | `ssh_exec`, `ssh_exec_batch`, `ssh_job_list`, `ssh_job_output`, `ssh_job_cancel` |
| **Interactive PTY** | `ssh_shell`, `ssh_write_input`, `ssh_read_output`, `ssh_terminal_snapshot`, `ssh_resize_pty`, `ssh_shell_status` |
| **SFTP & Direct Text** | `sftp_upload`, `sftp_download`, `sftp_read_text`, `sftp_write_text`, `sftp_list_dir`, `sftp_mkdir`, `sftp_delete` |
| **Hosts & History** | `ssh_list_hosts`, `ssh_save_host`, `ssh_remove_host`, `ssh_history` |

## Build & Install

```bash
# Build for current platform
go build -trimpath -ldflags="-s -w" -o bin/carrox-ssh-mcp ./cmd/carrox-ssh-mcp

# Or install directly via Go
go install github.com/carroxaitech/carrox-ssh-mcp/cmd/carrox-ssh-mcp@latest
```

Cross-compile all 5 platforms (Windows / Linux / macOS):
- PowerShell: `.\scripts\build.ps1`
- Bash: `./scripts/build.sh`

## Client Configuration

Replace `/path/to/carrox-ssh-mcp` with your actual binary path (on Windows use forward slashes, e.g. `C:/tools/carrox-ssh-mcp.exe`).

### Claude Code
Config file: `~/.claude.json` (add inside top-level `mcpServers`)
```json
{
  "mcpServers": {
    "carrox-ssh-mcp": {
      "type": "stdio",
      "command": "/path/to/carrox-ssh-mcp",
      "args": [],
      "env": {}
    }
  }
}
```

### Antigravity (AGY)
Config file: `~/.gemini/config/mcp_config.json`
```json
{
  "mcpServers": {
    "carrox-ssh-mcp": {
      "command": "/path/to/carrox-ssh-mcp",
      "args": [],
      "disabled": false
    }
  }
}
```

### Cursor / Cursor Agent
Config file: `~/.cursor/mcp.json` (or project `.cursor/mcp.json`)
```json
{
  "mcpServers": {
    "carrox-ssh-mcp": {
      "command": "/path/to/carrox-ssh-mcp",
      "args": []
    }
  }
}
```

### Grok CLI
Config file: `~/.grok/config.toml`
```toml
[mcp_servers.carrox-ssh-mcp]
command = "/path/to/carrox-ssh-mcp"
args = []
enabled = true
```

### Codex
Config file: `~/.codex/config.toml`
```toml
[mcp_servers.carrox-ssh-mcp]
command = "/path/to/carrox-ssh-mcp"
args = []
```

### Gemini CLI
Config file: `~/.gemini/settings.json`
```json
{
  "mcpServers": {
    "carrox-ssh-mcp": {
      "command": "/path/to/carrox-ssh-mcp",
      "args": []
    }
  }
}
```

## Configuration & Environment Variables

On first run, a default config file is created at `~/.carrox-ssh-mcp/config.yaml` (mode `0600`). You can also reuse existing `~/.ssh/config` aliases directly.

| Flag / Env | Description |
|------------|-------------|
| `--config <path>` / `CARROX_SSH_MCP_CONFIG` | Custom YAML config path |
| `CARROX_SSH_MCP_PROXY_URL` | Global proxy (`socks5://127.0.0.1:10808` or `http://...`) |
| `CARROX_SSH_MCP_HOST_KEY_POLICY` | `accept-new` (default), `strict`, or `off` |
| `CARROX_SSH_MCP_LOG_LEVEL` | `debug`, `info` (default), `warn`, `error` (always logs to `stderr`) |

## License

[MIT](./LICENSE)
