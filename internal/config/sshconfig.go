package config

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type sshHostBlock struct {
	patterns []string
	values   map[string][]string
}

// SSHConfigFile represents a parsed OpenSSH client config (~/.ssh/config).
type SSHConfigFile struct {
	blocks []sshHostBlock
}

// LoadSSHConfig parses an OpenSSH config file (with Include support).
func LoadSSHConfig(path string) (*SSHConfigFile, error) {
	if path == "" {
		return nil, nil
	}
	path = ExpandPath(path)
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	f := &SSHConfigFile{}
	visited := map[string]bool{}
	if err := f.parseFile(path, visited); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *SSHConfigFile) parseFile(path string, visited map[string]bool) error {
	abs, err := filepath.Abs(path)
	if err == nil {
		if visited[abs] {
			return nil
		}
		visited[abs] = true
	}

	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()

	baseDir := filepath.Dir(path)
	var current *sshHostBlock

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// Strip inline comments outside quotes.
		if idx := indexUnquotedComment(line); idx >= 0 {
			line = strings.TrimSpace(line[:idx])
			if line == "" {
				continue
			}
		}

		key, val := splitSSHDirective(line)
		if key == "" || val == "" {
			continue
		}
		lkey := strings.ToLower(key)

		if lkey == "include" {
			for _, pat := range strings.Fields(val) {
				pat = ExpandPath(strings.Trim(pat, `"`))
				if !filepath.IsAbs(pat) {
					pat = filepath.Join(baseDir, pat)
				}
				matches, _ := filepath.Glob(pat)
				for _, m := range matches {
					_ = f.parseFile(m, visited)
				}
			}
			continue
		}

		if lkey == "host" {
			f.blocks = append(f.blocks, sshHostBlock{
				patterns: strings.Fields(val),
				values:   map[string][]string{},
			})
			current = &f.blocks[len(f.blocks)-1]
			continue
		}

		if lkey == "match" {
			// Stop attaching subsequent directives to previous Host block.
			current = nil
			continue
		}

		if current == nil {
			// Global directives before any Host block apply to all hosts.
			f.blocks = append(f.blocks, sshHostBlock{
				patterns: []string{"*"},
				values:   map[string][]string{},
			})
			current = &f.blocks[len(f.blocks)-1]
		}
		current.values[lkey] = append(current.values[lkey], strings.Trim(val, `"`))
	}
	return scanner.Err()
}

// ConcreteAliases returns non-wildcard Host aliases defined in ~/.ssh/config.
func (f *SSHConfigFile) ConcreteAliases() []string {
	seen := map[string]bool{}
	var out []string
	for _, b := range f.blocks {
		for _, p := range b.patterns {
			if strings.HasPrefix(p, "!") || strings.ContainsAny(p, "*?") {
				continue
			}
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// Resolve resolves an alias according to OpenSSH first-match-wins semantics.
func (f *SSHConfigFile) Resolve(alias string) (HostConfig, bool) {
	if f == nil || alias == "" {
		return HostConfig{}, false
	}

	var matchedConcrete bool
	merged := map[string]string{}
	var identities []string

	for _, b := range f.blocks {
		if !matchHostPatterns(alias, b.patterns) {
			continue
		}
		for _, p := range b.patterns {
			if p == alias {
				matchedConcrete = true
			}
		}
		for k, vals := range b.values {
			if len(vals) == 0 {
				continue
			}
			if k == "identityfile" {
				identities = append(identities, vals...)
				continue
			}
			if _, exists := merged[k]; !exists {
				merged[k] = vals[0]
			}
		}
	}

	if !matchedConcrete {
		return HostConfig{}, false
	}

	hc := HostConfig{
		Host:      merged["hostname"],
		Username:  merged["user"],
		ProxyJump: merged["proxyjump"],
	}
	if hc.Host == "" {
		hc.Host = alias
	}
	if p, err := strconv.Atoi(merged["port"]); err == nil && p > 0 {
		hc.Port = p
	} else {
		hc.Port = 22
	}
	for _, id := range identities {
		expanded := ExpandPath(id)
		if _, err := os.Stat(expanded); err == nil {
			hc.PrivateKeyPath = expanded
			break
		}
	}
	if hc.PrivateKeyPath == "" && len(identities) > 0 {
		hc.PrivateKeyPath = ExpandPath(identities[0])
	}
	return hc, true
}

func matchHostPatterns(alias string, patterns []string) bool {
	matched := false
	for _, p := range patterns {
		neg := strings.HasPrefix(p, "!")
		pat := p
		if neg {
			pat = p[1:]
		}
		ok := wildcardMatch(pat, alias)
		if neg && ok {
			return false
		}
		if !neg && ok {
			matched = true
		}
	}
	return matched
}

func wildcardMatch(pattern, s string) bool {
	if pattern == "*" {
		return true
	}
	ok, err := filepath.Match(pattern, s)
	return err == nil && ok
}

func splitSSHDirective(line string) (string, string) {
	if idx := strings.IndexAny(line, " \t="); idx > 0 {
		key := strings.TrimSpace(line[:idx])
		rest := strings.TrimSpace(line[idx+1:])
		rest = strings.TrimLeft(rest, "= \t")
		return key, rest
	}
	return "", ""
}

func indexUnquotedComment(s string) int {
	inQuote := false
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '"':
			inQuote = !inQuote
		case '#':
			if !inQuote {
				return i
			}
		}
	}
	return -1
}
