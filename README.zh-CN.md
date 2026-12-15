<div align="center">

# carrox-ssh-mcp

轻量、单文件的**本地 SSH / SFTP MCP Server**（Go 编写），面向 **Windows**、**macOS**、**Linux** 下的各类 AI 编程客户端。

[![Release](https://img.shields.io/github/v/release/carroxaitech/carrox-ssh-mcp?style=flat-square)](https://github.com/carroxaitech/carrox-ssh-mcp/releases/latest)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg?style=flat-square)](./LICENSE)
[![Platform](https://img.shields.io/badge/Platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey?style=flat-square)](#获取与编译)

[English](./README.md) | **简体中文**

</div>

---

## 核心特点与优势

- **单文件零依赖**：纯 Go 实现（`CGO_ENABLED=0`），产物约 10 MB，冷启动约 15 ms，支持 Windows / macOS / Linux 全平台独立运行。
- **全客户端协议兼容**：自动识别 `Content-Length` 帧头（Codex）与 NDJSON（Claude Code、Antigravity、Cursor、Grok CLI、Gemini CLI），启动即隔离 `stdout`，日志强制走 `stderr`，彻底杜绝协议流污染。
- **快慢分离的 Job 执行引擎（Wait-then-Detach）**：短命令同步返回输出与退出码；编译、安装等长耗时任务自动转入后台托管，支持 `ssh_job_output` 增量长轮询、`ssh_job_cancel` 阶梯优雅终止（`SIGINT/SIGTERM -> SIGKILL`）、静默卡死检测与输出大小保护。
- **多操作系统自动适配**：本机跨三端运行，同时自动探测远端系统与 Shell（`Linux`、`macOS`、`Windows cmd / PowerShell`），安全处理 `working_dir` 路径转义、`stdin` 管道 `sudo` 注入与 POSIX SFTP 路径。
- **完整认证与网络能力**：支持密码、私钥（文件或 PEM 原文，含加密私钥）、SSH Agent（Windows Named Pipe 与 Unix Socket）、`~/.ssh/config` 自动解析、`ProxyJump` 跳板机、SOCKS5/HTTP 代理，以及 `known_hosts` 策略（`accept-new` / `strict` / `off`）。
- **懒加载 SFTP 与文本直读直写**：SFTP 按需初始化（不影响禁用 SFTP 的嵌入式/受限主机），提供原子写入 `sftp_write_text` 与按行切片读取 `sftp_read_text`。
- **线程安全的交互式终端**：内置 VT100 屏幕快照（`ssh_terminal_snapshot`），采用纯 SSH 协议层保活，无侵入式假心跳。

## 工具清单（共 25 个）

| 分类 | 工具 |
|------|------|
| **连接与会话** | `ssh_connect`, `ssh_disconnect`, `ssh_list_sessions` |
| **命令与异步任务** | `ssh_exec`, `ssh_exec_batch`, `ssh_job_list`, `ssh_job_output`, `ssh_job_cancel` |
| **交互式 PTY** | `ssh_shell`, `ssh_write_input`, `ssh_read_output`, `ssh_terminal_snapshot`, `ssh_resize_pty`, `ssh_shell_status` |
| **SFTP 与文本读写** | `sftp_upload`, `sftp_download`, `sftp_read_text`, `sftp_write_text`, `sftp_list_dir`, `sftp_mkdir`, `sftp_delete` |
| **主机与历史** | `ssh_list_hosts`, `ssh_save_host`, `ssh_remove_host`, `ssh_history` |

## 获取与编译

可直接前往 [Releases](https://github.com/carroxaitech/carrox-ssh-mcp/releases) 下载对应平台的预编译二进制，或通过 Go 安装/编译：

```bash
# 编译当前平台
go build -trimpath -ldflags="-s -w" -o bin/carrox-ssh-mcp ./cmd/carrox-ssh-mcp

# 或直接通过 Go 安装
go install github.com/carroxaitech/carrox-ssh-mcp/cmd/carrox-ssh-mcp@latest
```

一键交叉编译全 5 平台（Windows / Linux / macOS）：
- PowerShell：`.\scripts\build.ps1`
- Bash：`./scripts/build.sh`

## 各端配置方式

将示例中的 `/path/to/carrox-ssh-mcp` 替换为实际二进制路径（Windows 下建议使用正斜杠，例如 `C:/tools/carrox-ssh-mcp.exe`）。

### Claude Code
配置文件：`~/.claude.json`（添加至顶层 `mcpServers`）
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
配置文件：`~/.gemini/config/mcp_config.json`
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
配置文件：`~/.cursor/mcp.json`（或项目级 `.cursor/mcp.json`）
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
配置文件：`~/.grok/config.toml`
```toml
[mcp_servers.carrox-ssh-mcp]
command = "/path/to/carrox-ssh-mcp"
args = []
enabled = true
```

### Codex
配置文件：`~/.codex/config.toml`
```toml
[mcp_servers.carrox-ssh-mcp]
command = "/path/to/carrox-ssh-mcp"
args = []
```

### Gemini CLI
配置文件：`~/.gemini/settings.json`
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

## 配置文件与环境变量

首次运行会在 `~/.carrox-ssh-mcp/config.yaml` 自动生成默认配置（权限 `0600`），同时可直接复用 `~/.ssh/config` 中已有的主机别名。

| 参数 / 环境变量 | 说明 |
|----------------|------|
| `--config <path>` / `CARROX_SSH_MCP_CONFIG` | 指定自定义 YAML 配置文件路径 |
| `CARROX_SSH_MCP_PROXY_URL` | 全局代理（`socks5://127.0.0.1:10808` 或 `http://...`） |
| `CARROX_SSH_MCP_HOST_KEY_POLICY` | 主机指纹策略：`accept-new`（默认）、`strict` 或 `off` |
| `CARROX_SSH_MCP_LOG_LEVEL` | 日志级别：`debug`、`info`（默认）、`warn`、`error`（始终输出至 `stderr`） |

## 开源协议

[MIT](./LICENSE)
