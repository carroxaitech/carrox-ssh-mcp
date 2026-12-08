package osadapter

import (
	"strings"
	"testing"
)

func TestWrapWorkingDir(t *testing.T) {
	linux := RemoteProfile{OS: OSLinux, Shell: ShellPOSIX}
	got := WrapWorkingDir("ls -la", "/var/my dir/a'b", linux)
	want := `cd '/var/my dir/a'\''b' && ls -la`
	if got != want {
		t.Fatalf("linux wrap mismatch:\n got: %s\nwant: %s", got, want)
	}

	winCmd := RemoteProfile{OS: OSWindows, Shell: ShellCmd}
	got = WrapWorkingDir("dir", `D:\My Project`, winCmd)
	if got != `cd /d "D:\My Project" && dir` {
		t.Fatalf("win cmd wrap mismatch: %s", got)
	}

	winPS := RemoteProfile{OS: OSWindows, Shell: ShellPowerShell}
	got = WrapWorkingDir("Get-ChildItem", `D:\O'Reilly`, winPS)
	if got != `Set-Location -LiteralPath 'D:\O''Reilly'; Get-ChildItem` {
		t.Fatalf("win ps wrap mismatch: %s", got)
	}
}

func TestPrepareSudo(t *testing.T) {
	linux := RemoteProfile{OS: OSLinux, Shell: ShellPOSIX}
	cmd, stdin := PrepareSudo("sudo systemctl restart nginx", "p@ss'word!", linux)
	if strings.Contains(cmd, "p@ss") {
		t.Fatalf("password leaked into command line: %s", cmd)
	}
	if cmd != "sudo -S -p '' systemctl restart nginx" {
		t.Fatalf("unexpected sudo cmd: %s", cmd)
	}
	if stdin != "p@ss'word!\n" {
		t.Fatalf("unexpected stdin payload: %q", stdin)
	}

	win := RemoteProfile{OS: OSWindows, Shell: ShellCmd}
	cmd2, stdin2 := PrepareSudo("sudo whoami", "secret", win)
	if cmd2 != "sudo whoami" || stdin2 != "" {
		t.Fatalf("sudo should not rewrite on windows")
	}
}

func TestRemotePaths(t *testing.T) {
	if got := NormalizeRemotePath(`\var\log\nginx\`); got != "/var/log/nginx" {
		t.Fatalf("unexpected normalized path: %s", got)
	}
	if got := JoinRemotePath("/var/log", `sub\file.txt`); got != "/var/log/sub/file.txt" {
		t.Fatalf("unexpected joined path: %s", got)
	}
}
