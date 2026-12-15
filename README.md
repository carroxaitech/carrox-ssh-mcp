<div align="center">

# carrox-ssh-mcp

Lightweight, single-binary **local SSH / SFTP MCP Server** written in Go — built for AI coding clients across **Windows**, **macOS**, and **Linux**.

[![Release](https://img.shields.io/github/v/release/carroxaitech/carrox-ssh-mcp?style=flat-square)](https://github.com/carroxaitech/carrox-ssh-mcp/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg?style=flat-square)](./LICENSE)
[![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey?style=flat-square)](#installation--build)

**English** | [简体中文](./README.zh-CN.md)

</div>

---

## Key Features

- **Single Binary, Zero Dependencies**: Pure Go (`CGO_ENABLED=0`), ~10 MB binary, ~15 ms cold start, standalone across Windows / macOS / Linux.
- **Universal MCP Framing Compatibility**: Auto-detects both `Content-Length` framing (Codex) and NDJSON (Claude Code, Antigravity, Cursor, Grok CLI, Gemini CLI). Isolates `stdout` on startup and routes all logs strictly to `stderr` to prevent protocol stream corruption.
- **Wait-then-Detach Job Engine**: Short commands return output and exit code synchronously; long-running builds/installs automatically detach into background jobs with incremental long-polling (`ssh_job_output`), staged graceful cancellation (`SIGINT/SIGTERM -> SIGKILL` via `ssh_job_cancel`), idle-hang detection, and output size guards.
- **Cross-OS Auto-Adaptation**: Runs on Windows/macOS/Linux locally while auto-detecting remote OS & shell (`Linux`, `macOS`, `Windows cmd / PowerShell`), safely handling `working_dir` escaping, `stdin`-piped `sudo`, and POSIX SFTP paths.
- **Full Auth & Networking Stack**: Supports passwords, private keys (file or inline PEM, including encrypted keys), SSH Agent (Windows Named Pipe & Unix Socket), `~/.ssh/config` parsing, `ProxyJump` bastion hosts, SOCKS5/HTTP proxies, and configurable `known_hosts` policies (`accept-new` / `strict` / `off`).
- **Lazy SFTP & Direct Text I/O**: Initializes SFTP on demand (so restricted/embedded hosts without SFTP still work), providing atomic `sftp_write_text` and line-sliced `sftp_read_text`.
- **Thread-Safe Interactive PTY**: Built-in VT100 terminal screen snapshots (`ssh_terminal_snapshot`) with pure SSH-layer keepalives (no intrusive fake keystrokes).

## Tool Reference (25 Tools)

| Category | Tools |
| --- | --- |
| **Connections & Sessions** | `ssh_connect`, `ssh_disconnect`, `ssh_list_sessions` |
| **Commands & Async Jobs** | `ssh_exec`, `ssh_exec_batch`, `ssh_job_list`, `ssh_job_output`, `ssh_job_cancel` |
| **Interactive PTY** | `ssh_shell`, `ssh_write_input`, `ssh_read_output`, `ssh_terminal_snapshot`, `ssh_resize_pty`, `ssh_shell_status` |
| **SFTP & Text I/O** | `sftp_upload`, `sftp_download`, `sftp_read_text`, `sftp_write_text`, `sftp_list_dir`, `sftp_mkdir`, `sftp_delete` |
| **Hosts & History** | `ssh_list_hosts`, `ssh_save_host`, `ssh_remove_host`, `ssh_history` |

## Installation & Build

Download prebuilt binaries from [Releases](https://github.com/carroxaitech/carrox-ssh-mcp/releases), or install/build with Go:

```bash
# Build for current platform
go build -trimpath -ldflags="-s -w" -o bin/carrox-ssh-mcp ./cmd/carrox-ssh-mcp

# Or install directly via Go
go install github.com/carroxaitech/carrox-ssh-mcp/cmd/carrox-ssh-mcp@latest
```

Cross-compile for all 5 targets (Windows / Linux / macOS):
- PowerShell: `.\scripts\build.ps1`
- Bash: `./scripts/build.sh`

## Client Configuration

Replace `/path/to/carrox-ssh-mcp` with the actual binary path (on Windows, forward slashes like `C:/tools/carrox-ssh-mcp.exe` are recommended).

### Claude Code
Config file: `~/.claude.json` (under top-level `mcpServers`)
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
Config file: `~/.cursor/mcp.json` (or project-level `.cursor/mcp.json`)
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

On first run, a default config file is created at `~/.carrox-ssh-mcp/config.yaml` (mode `0600`). Existing host aliases in `~/.ssh/config` are also reused automatically.

| Flag / Environment Variable | Description |
| --- | --- |
| `--config <path>` / `CARROX_SSH_MCP_CONFIG` | Custom YAML config file path |
| `CARROX_SSH_MCP_PROXY_URL` | Global proxy (`socks5://127.0.0.1:10808` or `http://...`) |
| `CARROX_SSH_MCP_HOST_KEY_POLICY` | Host key policy: `accept-new` (default), `strict`, or `off` |
| `CARROX_SSH_MCP_LOG_LEVEL` | Log level: `debug`, `info` (default), `warn`, `error` (always written to `stderr`) |

## License

[MIT](./LICENSE)
