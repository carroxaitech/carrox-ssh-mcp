package osadapter

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

type RemoteOS string

const (
	OSUnknown RemoteOS = "unknown"
	OSLinux   RemoteOS = "linux"
	OSDarwin  RemoteOS = "darwin"
	OSWindows RemoteOS = "windows"
	OSPOSIX   RemoteOS = "posix"
)

type RemoteShell string

const (
	ShellUnknown    RemoteShell = "unknown"
	ShellPOSIX      RemoteShell = "sh"
	ShellBash       RemoteShell = "bash"
	ShellZsh        RemoteShell = "zsh"
	ShellCmd        RemoteShell = "cmd"
	ShellPowerShell RemoteShell = "powershell"
)

type RemoteProfile struct {
	OS       RemoteOS    `json:"os"`
	Shell    RemoteShell `json:"shell"`
	Detected bool        `json:"detected"`
}

func DefaultProfile(osHint, shellHint string) RemoteProfile {
	p := RemoteProfile{OS: OSUnknown, Shell: ShellUnknown}
	switch strings.ToLower(strings.TrimSpace(osHint)) {
	case "linux":
		p.OS = OSLinux
	case "darwin", "macos":
		p.OS = OSDarwin
	case "windows", "win":
		p.OS = OSWindows
	case "posix":
		p.OS = OSPOSIX
	}
	switch strings.ToLower(strings.TrimSpace(shellHint)) {
	case "sh":
		p.Shell = ShellPOSIX
	case "bash":
		p.Shell = ShellBash
	case "zsh":
		p.Shell = ShellZsh
	case "cmd":
		p.Shell = ShellCmd
	case "powershell", "pwsh":
		p.Shell = ShellPowerShell
	}
	if p.OS != OSUnknown && p.Shell == ShellUnknown {
		if p.OS == OSWindows {
			p.Shell = ShellCmd
		} else {
			p.Shell = ShellPOSIX
		}
	}
	return p
}

// DetectProfile performs a lightweight cross-OS probe on a newly established SSH client.
func DetectProfile(ctx context.Context, client *ssh.Client, osHint, shellHint string) RemoteProfile {
	p := DefaultProfile(osHint, shellHint)
	if p.OS != OSUnknown && p.Shell != ShellUnknown {
		p.Detected = true
		return p
	}

	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Try POSIX uname first.
	if out, err := runQuickProbe(probeCtx, client, "uname -s 2>/dev/null || echo __NON_POSIX__"); err == nil {
		line := strings.TrimSpace(out)
		switch {
		case strings.Contains(line, "Linux"):
			p.OS = OSLinux
			if p.Shell == ShellUnknown {
				p.Shell = ShellPOSIX
			}
			p.Detected = true
			return p
		case strings.Contains(line, "Darwin"):
			p.OS = OSDarwin
			if p.Shell == ShellUnknown {
				p.Shell = ShellPOSIX
			}
			p.Detected = true
			return p
		case strings.Contains(line, "BSD"), strings.Contains(line, "SunOS"), strings.Contains(line, "AIX"):
			p.OS = OSPOSIX
			if p.Shell == ShellUnknown {
				p.Shell = ShellPOSIX
			}
			p.Detected = true
			return p
		}
	}

	// Fallback probe for Windows OpenSSH (cmd vs PowerShell).
	if out, err := runQuickProbe(probeCtx, client, "echo %COMSPEC% $PSVersionTable.PSEdition"); err == nil {
		lower := strings.ToLower(out)
		if strings.Contains(lower, "cmd.exe") {
			p.OS = OSWindows
			p.Shell = ShellCmd
			p.Detected = true
			return p
		}
		if strings.Contains(lower, "desktop") || strings.Contains(lower, "core") {
			p.OS = OSWindows
			p.Shell = ShellPowerShell
			p.Detected = true
			return p
		}
	}

	if p.OS == OSUnknown {
		p.OS = OSPOSIX
	}
	if p.Shell == ShellUnknown {
		p.Shell = ShellPOSIX
	}
	return p
}

func runQuickProbe(ctx context.Context, client *ssh.Client, cmd string) (string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", err
	}
	defer sess.Close()

	var stdout bytes.Buffer
	sess.Stdout = &stdout

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(cmd)
	}()

	select {
	case <-ctx.Done():
		_ = sess.Close()
		return "", ctx.Err()
	case err := <-done:
		return stdout.String(), err
	}
}

// WrapWorkingDir wraps a command with a safe directory change for the remote shell.
func WrapWorkingDir(command, workingDir string, profile RemoteProfile) string {
	dir := strings.TrimSpace(workingDir)
	if dir == "" {
		return command
	}
	switch {
	case profile.OS == OSWindows && profile.Shell == ShellPowerShell:
		escaped := strings.ReplaceAll(dir, "'", "''")
		return fmt.Sprintf("Set-Location -LiteralPath '%s'; %s", escaped, command)
	case profile.OS == OSWindows:
		escaped := strings.ReplaceAll(dir, `"`, `\"`)
		return fmt.Sprintf(`cd /d "%s" && %s`, escaped, command)
	default:
		return fmt.Sprintf("cd %s && %s", POSIXQuote(dir), command)
	}
}

// POSIXQuote safely single-quotes a string for POSIX shells.
func POSIXQuote(s string) string {
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// PrepareSudo rewrites a leading `sudo` command to read the password from stdin
// instead of exposing it on the command line or shell history.
func PrepareSudo(command, sudoPassword string, profile RemoteProfile) (finalCmd string, stdinPayload string) {
	if sudoPassword == "" || profile.OS == OSWindows {
		return command, ""
	}
	trimmed := strings.TrimSpace(command)
	if !strings.HasPrefix(trimmed, "sudo ") && !strings.HasPrefix(trimmed, "sudo\t") {
		return command, ""
	}
	rest := strings.TrimSpace(trimmed[4:])
	if rest == "" {
		return command, ""
	}
	return "sudo -S -p '' " + rest, sudoPassword + "\n"
}

// NormalizeRemotePath normalizes SFTP remote paths using POSIX forward slashes.
func NormalizeRemotePath(p string) string {
	if p == "" {
		return "."
	}
	p = strings.ReplaceAll(p, `\`, "/")
	return path.Clean(p)
}

// JoinRemotePath joins SFTP path segments using POSIX forward slashes.
func JoinRemotePath(elem ...string) string {
	cleaned := make([]string, len(elem))
	for i, e := range elem {
		cleaned[i] = strings.ReplaceAll(e, `\`, "/")
	}
	return path.Join(cleaned...)
}

// DirRemotePath returns the parent directory of a POSIX remote path.
func DirRemotePath(p string) string {
	return path.Dir(NormalizeRemotePath(p))
}
