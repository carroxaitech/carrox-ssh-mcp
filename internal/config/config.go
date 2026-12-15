package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

// Duration wraps time.Duration for human-readable YAML marshaling/unmarshaling.
type Duration time.Duration

func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	var s string
	if err := value.Decode(&s); err == nil {
		if s == "" {
			*d = 0
			return nil
		}
		parsed, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("invalid duration %q: %w", s, err)
		}
		*d = Duration(parsed)
		return nil
	}
	var ns int64
	if err := value.Decode(&ns); err != nil {
		return err
	}
	*d = Duration(time.Duration(ns))
	return nil
}

func (d Duration) MarshalYAML() (any, error) {
	return time.Duration(d).String(), nil
}

func (d Duration) Std() time.Duration {
	return time.Duration(d)
}

type Config struct {
	Server  ServerConfig          `yaml:"server"`
	SSH     SSHConfig             `yaml:"ssh"`
	Session SessionConfig         `yaml:"session"`
	Jobs    JobsConfig            `yaml:"jobs"`
	SFTP    SFTPConfig            `yaml:"sftp"`
	Logging LoggingConfig         `yaml:"logging"`
	Hosts   map[string]HostConfig `yaml:"hosts"`
}

type ServerConfig struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

type SSHConfig struct {
	DefaultPort       int      `yaml:"default_port"`
	ConnectTimeout    Duration `yaml:"connect_timeout"`
	KeepAliveInterval Duration `yaml:"keepalive_interval"`
	KeepAliveMaxFails int      `yaml:"keepalive_max_fails"`
	HostKeyPolicy     string   `yaml:"host_key_policy"` // strict | accept-new | off
	KnownHostsPath    string   `yaml:"known_hosts_path"`
	SSHConfigPath     string   `yaml:"ssh_config_path"`
	ProxyURL          string   `yaml:"proxy_url,omitempty"` // socks5://... or http://...
}

type SessionConfig struct {
	MaxSessions        int      `yaml:"max_sessions"`
	MaxSessionsPerHost int      `yaml:"max_sessions_per_host"`
	IdleTimeout        Duration `yaml:"idle_timeout"`
	SessionTimeout     Duration `yaml:"session_timeout"`
	CleanupInterval    Duration `yaml:"cleanup_interval"`
	AutoReconnect      bool     `yaml:"auto_reconnect"`
}

type JobsConfig struct {
	DefaultWaitSeconds int      `yaml:"default_wait_seconds"`
	DefaultTimeout     Duration `yaml:"default_timeout"`
	MaxActivePerSess   int      `yaml:"max_active_per_session"`
	MaxOutputBytes     int      `yaml:"max_output_bytes"`
	RingBufferBytes    int      `yaml:"ring_buffer_bytes"`
	RetentionTTL       Duration `yaml:"retention_ttl"`
	GracePeriod        Duration `yaml:"grace_period"`
}

type SFTPConfig struct {
	MaxFileSize     int64    `yaml:"max_file_size"`
	MaxTextBytes    int64    `yaml:"max_text_bytes"`
	TransferTimeout Duration `yaml:"transfer_timeout"`
}

type LoggingConfig struct {
	Level string `yaml:"level"` // debug | info | warn | error
}

type HostConfig struct {
	Host           string `yaml:"host"`
	Port           int    `yaml:"port,omitempty"`
	Username       string `yaml:"username"`
	Password       string `yaml:"password,omitempty"`
	PrivateKeyPath string `yaml:"private_key_path,omitempty"`
	Passphrase     string `yaml:"passphrase,omitempty"`
	ProxyJump      string `yaml:"proxy_jump,omitempty"`
	ProxyURL       string `yaml:"proxy_url,omitempty"`
	OS             string `yaml:"os,omitempty"`    // auto | linux | darwin | windows
	Shell          string `yaml:"shell,omitempty"` // auto | sh | bash | powershell | cmd
	Description    string `yaml:"description,omitempty"`
}

func DefaultConfig() *Config {
	home, _ := os.UserHomeDir()
	knownHosts := ""
	sshCfg := ""
	if home != "" {
		knownHosts = filepath.Join(home, ".ssh", "known_hosts")
		sshCfg = filepath.Join(home, ".ssh", "config")
	}

	return &Config{
		Server: ServerConfig{
			Name:    "carrox-ssh-mcp",
			Version: "1.0.2",
		},
		SSH: SSHConfig{
			DefaultPort:       22,
			ConnectTimeout:    Duration(15 * time.Second),
			KeepAliveInterval: Duration(30 * time.Second),
			KeepAliveMaxFails: 3,
			HostKeyPolicy:     "accept-new",
			KnownHostsPath:    knownHosts,
			SSHConfigPath:     sshCfg,
		},
		Session: SessionConfig{
			MaxSessions:        50,
			MaxSessionsPerHost: 10,
			IdleTimeout:        Duration(15 * time.Minute),
			SessionTimeout:     Duration(60 * time.Minute),
			CleanupInterval:    Duration(1 * time.Minute),
			AutoReconnect:      true,
		},
		Jobs: JobsConfig{
			DefaultWaitSeconds: 15,
			DefaultTimeout:     Duration(0), // 0 = no hard kill unless specified; detach after wait_seconds
			MaxActivePerSess:   5,
			MaxOutputBytes:     128 * 1024,
			RingBufferBytes:    2 * 1024 * 1024,
			RetentionTTL:       Duration(30 * time.Minute),
			GracePeriod:        Duration(2 * time.Second),
		},
		SFTP: SFTPConfig{
			MaxFileSize:     1024 * 1024 * 1024, // 1GB
			MaxTextBytes:    2 * 1024 * 1024,    // 2MB
			TransferTimeout: Duration(5 * time.Minute),
		},
		Logging: LoggingConfig{
			Level: "info",
		},
		Hosts: map[string]HostConfig{},
	}
}

// ExpandPath expands leading ~ to the user's home directory.
func ExpandPath(p string) string {
	if p == "" {
		return p
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			if p == "~" {
				return home
			}
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// Load resolves and loads config from explicit path, env, standard locations, or generates default.
func Load(explicitPath string) (*Config, string, error) {
	cfg := DefaultConfig()

	path := explicitPath
	if path == "" {
		path = os.Getenv("CARROX_SSH_MCP_CONFIG")
	}
	if path == "" {
		home, _ := os.UserHomeDir()
		candidates := []string{
			".carrox-ssh-mcp.yaml",
		}
		if home != "" {
			candidates = append(candidates,
				filepath.Join(home, ".carrox-ssh-mcp", "config.yaml"),
				filepath.Join(home, ".carrox-ssh-mcp.yaml"),
			)
		}
		for _, c := range candidates {
			if _, err := os.Stat(c); err == nil {
				path = c
				break
			}
		}
		if path == "" && home != "" {
			path = filepath.Join(home, ".carrox-ssh-mcp", "config.yaml")
			if err := writeConfigAtomic(path, cfg); err != nil {
				// Fall back to in-memory defaults without failing startup.
				return applyEnvOverrides(cfg), "", nil
			}
		}
	}

	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, "", fmt.Errorf("read config %s: %w", path, err)
		}
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, "", fmt.Errorf("parse config %s: %w", path, err)
		}
	}

	if cfg.Hosts == nil {
		cfg.Hosts = map[string]HostConfig{}
	}
	applyEnvOverrides(cfg)
	cfg.SSH.KnownHostsPath = ExpandPath(cfg.SSH.KnownHostsPath)
	cfg.SSH.SSHConfigPath = ExpandPath(cfg.SSH.SSHConfigPath)
	return cfg, path, nil
}

func applyEnvOverrides(cfg *Config) *Config {
	if v := os.Getenv("CARROX_SSH_MCP_LOG_LEVEL"); v != "" {
		cfg.Logging.Level = v
	}
	if v := os.Getenv("CARROX_SSH_MCP_HOST_KEY_POLICY"); v != "" {
		cfg.SSH.HostKeyPolicy = v
	}
	if v := os.Getenv("CARROX_SSH_MCP_PROXY_URL"); v != "" {
		cfg.SSH.ProxyURL = v
	}
	return cfg
}

func writeConfigAtomic(path string, cfg *Config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// HostManager provides thread-safe host profile management with atomic persistence.
type HostManager struct {
	mu          sync.RWMutex
	hosts       map[string]HostConfig
	legacyHosts map[string]HostConfig // read-only fallback from ~/.sshmcp/config.yaml
	configPath  string
	sshConfig   *SSHConfigFile
}

func NewHostManager(hosts map[string]HostConfig, configPath string, sshConfigPath string) *HostManager {
	cp := make(map[string]HostConfig, len(hosts))
	for k, v := range hosts {
		cp[k] = v
	}
	sshCfg, _ := LoadSSHConfig(sshConfigPath)
	legacy := loadLegacySSHMCPHosts()
	return &HostManager{
		hosts:       cp,
		legacyHosts: legacy,
		configPath:  configPath,
		sshConfig:   sshCfg,
	}
}

func loadLegacySSHMCPHosts() map[string]HostConfig {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	p := filepath.Join(home, ".sshmcp", "config.yaml")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var doc struct {
		Hosts map[string]HostConfig `yaml:"hosts"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil || len(doc.Hosts) == 0 {
		return nil
	}
	return doc.Hosts
}

// HostEntry pairs a HostConfig with its origin ("config" or "legacy_sshmcp").
type HostEntry struct {
	Config HostConfig
	Source string
}

func (hm *HostManager) ConfigPath() string {
	hm.mu.RLock()
	defer hm.mu.RUnlock()
	return hm.configPath
}

func (hm *HostManager) List() map[string]HostConfig {
	hm.mu.RLock()
	defer hm.mu.RUnlock()
	out := make(map[string]HostConfig, len(hm.hosts)+len(hm.legacyHosts))
	for k, v := range hm.legacyHosts {
		out[k] = v
	}
	for k, v := range hm.hosts {
		out[k] = v
	}
	return out
}

func (hm *HostManager) ListWithSource() map[string]HostEntry {
	hm.mu.RLock()
	defer hm.mu.RUnlock()
	out := make(map[string]HostEntry, len(hm.hosts)+len(hm.legacyHosts))
	for k, v := range hm.legacyHosts {
		out[k] = HostEntry{Config: v, Source: "legacy_sshmcp"}
	}
	for k, v := range hm.hosts {
		out[k] = HostEntry{Config: v, Source: "config"}
	}
	return out
}

func (hm *HostManager) ListSSHConfigAliases() []string {
	hm.mu.RLock()
	defer hm.mu.RUnlock()
	if hm.sshConfig == nil {
		return nil
	}
	return hm.sshConfig.ConcreteAliases()
}

// Resolve looks up a host alias in saved YAML hosts, legacy ~/.sshmcp/config.yaml, then ~/.ssh/config.
func (hm *HostManager) Resolve(name string) (HostConfig, string, bool) {
	hm.mu.RLock()
	defer hm.mu.RUnlock()

	if h, ok := hm.hosts[name]; ok {
		return h, "config", true
	}
	if h, ok := hm.legacyHosts[name]; ok {
		return h, "legacy_sshmcp", true
	}
	if hm.sshConfig != nil {
		if h, ok := hm.sshConfig.Resolve(name); ok {
			return h, "ssh_config", true
		}
	}
	return HostConfig{}, "", false
}

func (hm *HostManager) Save(name string, hc HostConfig, overwrite bool) error {
	hm.mu.Lock()
	defer hm.mu.Unlock()

	if name == "" {
		return fmt.Errorf("host name is required")
	}
	if hc.Host == "" {
		return fmt.Errorf("host address is required")
	}
	if hc.Username == "" {
		return fmt.Errorf("username is required")
	}
	if hc.Port <= 0 {
		hc.Port = 22
	}

	prev, existed := hm.hosts[name]
	if existed && !overwrite {
		return fmt.Errorf("host %q already exists (set overwrite=true to replace)", name)
	}
	hm.hosts[name] = hc

	if err := hm.persistLocked(); err != nil {
		if existed {
			hm.hosts[name] = prev
		} else {
			delete(hm.hosts, name)
		}
		return err
	}
	return nil
}

func (hm *HostManager) Remove(name string) error {
	hm.mu.Lock()
	defer hm.mu.Unlock()

	prev, existed := hm.hosts[name]
	if !existed {
		return fmt.Errorf("host %q not found", name)
	}
	delete(hm.hosts, name)

	if err := hm.persistLocked(); err != nil {
		// Proper rollback restores previous entry rather than zero struct.
		hm.hosts[name] = prev
		return err
	}
	return nil
}

func (hm *HostManager) persistLocked() error {
	if hm.configPath == "" {
		return nil
	}
	var root map[string]any
	if data, err := os.ReadFile(hm.configPath); err == nil {
		_ = yaml.Unmarshal(data, &root)
	}
	if root == nil {
		root = map[string]any{}
	}
	root["hosts"] = hm.hosts

	out, err := yaml.Marshal(root)
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(hm.configPath), 0o700); err != nil {
		return fmt.Errorf("mkdir config dir: %w", err)
	}
	tmp := hm.configPath + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return fmt.Errorf("write temp config: %w", err)
	}
	if err := os.Rename(tmp, hm.configPath); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}
	return nil
}
