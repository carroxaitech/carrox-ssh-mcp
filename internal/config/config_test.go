package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSSHConfigResolve(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config")
	content := `
Host prod-*
    User deploy
    Port 2222
    ProxyJump bastion

Host prod-web
    HostName 10.0.0.10
    IdentityFile ~/.ssh/id_ed25519

Host *
    User fallback
    Port 22
`
	if err := os.WriteFile(cfgPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	f, err := LoadSSHConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadSSHConfig failed: %v", err)
	}

	hc, ok := f.Resolve("prod-web")
	if !ok {
		t.Fatalf("expected prod-web to resolve")
	}
	if hc.Host != "10.0.0.10" || hc.Username != "deploy" || hc.Port != 2222 || hc.ProxyJump != "bastion" {
		t.Fatalf("unexpected resolved host config: %+v", hc)
	}
}

func TestHostManagerAtomicSaveRemove(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	hm := NewHostManager(nil, cfgPath, "")

	err := hm.Save("vps1", HostConfig{Host: "1.2.3.4", Username: "root", Password: "secret"}, false)
	if err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if err := hm.Save("vps1", HostConfig{Host: "1.2.3.5", Username: "root"}, false); err == nil {
		t.Fatalf("expected duplicate save error when overwrite=false")
	}
	if err := hm.Save("vps1", HostConfig{Host: "1.2.3.5", Username: "root"}, true); err != nil {
		t.Fatalf("overwrite Save failed: %v", err)
	}

	hc, src, ok := hm.Resolve("vps1")
	if !ok || src != "config" || hc.Host != "1.2.3.5" {
		t.Fatalf("unexpected resolve: %+v %s %v", hc, src, ok)
	}
	if hm.ConfigPath() != cfgPath {
		t.Fatalf("unexpected ConfigPath: %s", hm.ConfigPath())
	}
	withSrc := hm.ListWithSource()
	if entry, ok := withSrc["vps1"]; !ok || entry.Source != "config" || entry.Config.Host != "1.2.3.5" {
		t.Fatalf("unexpected ListWithSource entry: %+v %v", entry, ok)
	}

	if err := hm.Remove("vps1"); err != nil {
		t.Fatalf("Remove failed: %v", err)
	}
	if _, _, ok := hm.Resolve("vps1"); ok {
		t.Fatalf("expected vps1 to be removed")
	}
}
