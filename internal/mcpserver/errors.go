package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type ErrorCode string

const (
	ErrInvalidArgs      ErrorCode = "ERR_INVALID_ARGS"
	ErrSessionNotFound  ErrorCode = "ERR_SESSION_NOT_FOUND"
	ErrJobNotFound      ErrorCode = "ERR_JOB_NOT_FOUND"
	ErrAuthFailed       ErrorCode = "ERR_AUTH_FAILED"
	ErrHostUnreachable  ErrorCode = "ERR_HOST_UNREACHABLE"
	ErrHostKeyMismatch  ErrorCode = "ERR_HOST_KEY_MISMATCH"
	ErrTimeout          ErrorCode = "ERR_TIMEOUT"
	ErrCancelled        ErrorCode = "ERR_CANCELLED"
	ErrSFTPUnavailable  ErrorCode = "ERR_SFTP_UNAVAILABLE"
	ErrConnectionLost   ErrorCode = "ERR_CONNECTION_LOST"
	ErrInternal         ErrorCode = "ERR_INTERNAL"
)

func classifyError(err error) (ErrorCode, string) {
	if err == nil {
		return "", ""
	}
	if errors.Is(err, context.Canceled) {
		return ErrCancelled, "The operation was cancelled."
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout, "Increase timeout/wait_seconds or run with background=true and inspect via ssh_job_output."
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrTimeout, "Network timed out; verify host/port reachability or configure proxy_url."
	}

	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "unable to authenticate"), strings.Contains(msg, "permission denied"), strings.Contains(msg, "handshake failed"):
		return ErrAuthFailed, "Verify username, password, private_key, passphrase, or SSH agent."
	case strings.Contains(msg, "host key mismatch"):
		return ErrHostKeyMismatch, "Server host key changed. Verify the host fingerprint, update known_hosts, or set host_key_policy=off."
	case strings.Contains(msg, "connection refused"), strings.Contains(msg, "no such host"), strings.Contains(msg, "network is unreachable"):
		return ErrHostUnreachable, "Verify host address, port, firewall, or proxy_url/proxy_jump."
	case strings.Contains(msg, "sftp subsystem unavailable"):
		return ErrSFTPUnavailable, "Remote host does not expose SFTP; use ssh_exec instead."
	case strings.Contains(msg, "session not found"):
		return ErrSessionNotFound, "Call ssh_list_sessions to check active sessions or ssh_connect to create one."
	case strings.Contains(msg, "job not found"):
		return ErrJobNotFound, "Call ssh_job_list to see available jobs."
	case strings.Contains(msg, "eof"), strings.Contains(msg, "broken pipe"), strings.Contains(msg, "reset by peer"):
		return ErrConnectionLost, "Underlying SSH connection dropped; reconnect with ssh_connect."
	default:
		return ErrInternal, ""
	}
}

func toolError(code ErrorCode, err error, customHint string) *sdkmcp.CallToolResult {
	detectedCode, detectedHint := classifyError(err)
	if code == "" {
		code = detectedCode
	}
	hint := customHint
	if hint == "" {
		hint = detectedHint
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[%s] %v", code, err)
	if hint != "" {
		fmt.Fprintf(&sb, "\nHint: %s", hint)
	}
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: sb.String()}},
		IsError: true,
	}
}

func toolText(text string) *sdkmcp.CallToolResult {
	return &sdkmcp.CallToolResult{
		Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: text}},
	}
}
