package sshconn

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
	"golang.org/x/net/proxy"
)

type DialOptions struct {
	Host           string
	Port           int
	Username       string
	AuthType       string // auto | password | private_key | ssh_agent | keyboard
	Password       string
	PrivateKey     string // file path or inline PEM
	Passphrase     string
	SudoPassword   string
	ProxyJump      string
	ProxyURL       string
	OSHint         string
	ShellHint      string
	ConnectTimeout time.Duration
	HostKeyPolicy  string // strict | accept-new | off
	KnownHostsPath string

	ResolveJump func(alias string) (*DialOptions, error)
}

var knownHostsMu sync.Mutex

// Dial establishes an SSH client with support for context cancellation,
// TCP keepalive, SOCKS5/HTTP proxy, ProxyJump, SSH Agent, and known_hosts policy.
func Dial(ctx context.Context, opts DialOptions) (*ssh.Client, []io.Closer, error) {
	if opts.Host == "" {
		return nil, nil, errors.New("host is required")
	}
	if opts.Username == "" {
		return nil, nil, errors.New("username is required")
	}
	if opts.Port <= 0 {
		opts.Port = 22
	}
	if opts.ConnectTimeout <= 0 {
		opts.ConnectTimeout = 15 * time.Second
	}

	dialCtx, cancel := context.WithTimeout(ctx, opts.ConnectTimeout)
	defer cancel()

	authMethods, closers, err := buildAuthMethods(opts)
	if err != nil {
		closeAll(closers)
		return nil, nil, err
	}

	hostKeyCB, err := buildHostKeyCallback(opts.HostKeyPolicy, opts.KnownHostsPath)
	if err != nil {
		closeAll(closers)
		return nil, nil, err
	}

	sshCfg := &ssh.ClientConfig{
		User:            opts.Username,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCB,
		Timeout:         opts.ConnectTimeout,
	}

	addr := net.JoinHostPort(opts.Host, strconv.Itoa(opts.Port))

	var rawConn net.Conn
	if strings.TrimSpace(opts.ProxyJump) != "" {
		jumpClient, jumpClosers, err := dialJumpChain(dialCtx, opts.ProxyJump, opts)
		if err != nil {
			closeAll(closers)
			return nil, nil, fmt.Errorf("proxy jump %q: %w", opts.ProxyJump, err)
		}
		closers = append(closers, jumpClosers...)
		closers = append(closers, jumpClient)

		rawConn, err = dialViaJump(dialCtx, jumpClient, addr)
		if err != nil {
			closeAll(closers)
			return nil, nil, fmt.Errorf("dial %s via jump host: %w", addr, err)
		}
	} else {
		rawConn, err = dialNetwork(dialCtx, addr, opts.ProxyURL)
		if err != nil {
			closeAll(closers)
			return nil, nil, fmt.Errorf("dial %s: %w", addr, err)
		}
	}

	if tcpConn, ok := rawConn.(*net.TCPConn); ok {
		_ = tcpConn.SetKeepAlive(true)
		_ = tcpConn.SetKeepAlivePeriod(30 * time.Second)
	}

	// Enforce context cancellation during SSH handshake.
	stopWatch := context.AfterFunc(dialCtx, func() {
		_ = rawConn.Close()
	})

	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, sshCfg)
	stopWatch()
	if err != nil {
		_ = rawConn.Close()
		closeAll(closers)
		if dialCtx.Err() != nil {
			return nil, nil, fmt.Errorf("ssh handshake %s: %w", addr, dialCtx.Err())
		}
		return nil, nil, fmt.Errorf("ssh handshake %s: %w", addr, err)
	}

	return ssh.NewClient(c, chans, reqs), closers, nil
}

func dialJumpChain(ctx context.Context, chain string, base DialOptions) (*ssh.Client, []io.Closer, error) {
	hops := strings.Split(chain, ",")
	var allClosers []io.Closer
	var currentClient *ssh.Client

	for _, rawHop := range hops {
		hop := strings.TrimSpace(rawHop)
		if hop == "" {
			continue
		}
		hopOpts, err := parseJumpHop(hop, base)
		if err != nil {
			closeAll(allClosers)
			return nil, nil, err
		}
		hopOpts.ProxyJump = ""
		hopOpts.ConnectTimeout = base.ConnectTimeout
		hopOpts.HostKeyPolicy = base.HostKeyPolicy
		hopOpts.KnownHostsPath = base.KnownHostsPath

		if currentClient == nil {
			c, cl, err := Dial(ctx, *hopOpts)
			if err != nil {
				closeAll(allClosers)
				return nil, nil, err
			}
			currentClient = c
			allClosers = append(allClosers, cl...)
		} else {
			authMethods, cl, err := buildAuthMethods(*hopOpts)
			if err != nil {
				closeAll(allClosers)
				return nil, nil, err
			}
			allClosers = append(allClosers, cl...)
			hk, err := buildHostKeyCallback(hopOpts.HostKeyPolicy, hopOpts.KnownHostsPath)
			if err != nil {
				closeAll(allClosers)
				return nil, nil, err
			}
			addr := net.JoinHostPort(hopOpts.Host, strconv.Itoa(hopOpts.Port))
			conn, err := dialViaJump(ctx, currentClient, addr)
			if err != nil {
				closeAll(allClosers)
				return nil, nil, err
			}
			cc, chans, reqs, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
				User:            hopOpts.Username,
				Auth:            authMethods,
				HostKeyCallback: hk,
				Timeout:         hopOpts.ConnectTimeout,
			})
			if err != nil {
				_ = conn.Close()
				closeAll(allClosers)
				return nil, nil, err
			}
			allClosers = append(allClosers, currentClient)
			currentClient = ssh.NewClient(cc, chans, reqs)
		}
	}
	if currentClient == nil {
		return nil, nil, errors.New("empty ProxyJump chain")
	}
	return currentClient, allClosers, nil
}

func parseJumpHop(hop string, base DialOptions) (*DialOptions, error) {
	if base.ResolveJump != nil {
		if resolved, err := base.ResolveJump(hop); err == nil && resolved != nil {
			return resolved, nil
		}
	}
	opts := &DialOptions{
		Username: base.Username,
		Port:     22,
		AuthType: "auto",
		ProxyURL: base.ProxyURL,
	}
	rest := hop
	if at := strings.LastIndex(rest, "@"); at >= 0 {
		opts.Username = rest[:at]
		rest = rest[at+1:]
	}
	if h, p, err := net.SplitHostPort(rest); err == nil {
		opts.Host = h
		if pn, err := strconv.Atoi(p); err == nil && pn > 0 {
			opts.Port = pn
		}
	} else {
		opts.Host = rest
	}
	if opts.Host == "" {
		return nil, fmt.Errorf("invalid jump host %q", hop)
	}
	return opts, nil
}

func dialViaJump(ctx context.Context, jump *ssh.Client, addr string) (net.Conn, error) {
	type res struct {
		conn net.Conn
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := jump.Dial("tcp", addr)
		ch <- res{c, err}
	}()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-ch:
		return r.conn, r.err
	}
}

func dialNetwork(ctx context.Context, addr, proxyURL string) (net.Conn, error) {
	if strings.TrimSpace(proxyURL) == "" {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("parse proxy_url: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if u.User != nil {
			pwd, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: pwd}
		}
		dialer, err := proxy.SOCKS5("tcp", u.Host, auth, &net.Dialer{})
		if err != nil {
			return nil, fmt.Errorf("create socks5 dialer: %w", err)
		}
		if ctxDialer, ok := dialer.(proxy.ContextDialer); ok {
			return ctxDialer.DialContext(ctx, "tcp", addr)
		}
		return dialer.Dial("tcp", addr)

	case "http", "https":
		return dialHTTPConnect(ctx, u, addr)

	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (use socks5:// or http://)", u.Scheme)
	}
}

func dialHTTPConnect(ctx context.Context, proxyURL *url.URL, targetAddr string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", proxyURL.Host)
	if err != nil {
		return nil, fmt.Errorf("dial http proxy %s: %w", proxyURL.Host, err)
	}

	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: targetAddr},
		Host:   targetAddr,
		Header: make(http.Header),
	}
	if proxyURL.User != nil {
		creds := proxyURL.User.String()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(creds)))
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
		defer func() { _ = conn.SetDeadline(time.Time{}) }()
	}
	if err := req.Write(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("write CONNECT request: %w", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("read CONNECT response: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_ = conn.Close()
		return nil, fmt.Errorf("http proxy CONNECT failed: %s", resp.Status)
	}
	return conn, nil
}

func buildAuthMethods(opts DialOptions) ([]ssh.AuthMethod, []io.Closer, error) {
	authType := strings.ToLower(strings.TrimSpace(opts.AuthType))
	if authType == "" {
		authType = "auto"
	}

	var methods []ssh.AuthMethod
	var closers []io.Closer

	addPrivateKey := func() error {
		if strings.TrimSpace(opts.PrivateKey) == "" {
			return errors.New("private_key is required for private_key auth")
		}
		signer, err := parsePrivateKey(opts.PrivateKey, opts.Passphrase)
		if err != nil {
			return err
		}
		methods = append(methods, ssh.PublicKeys(signer))
		return nil
	}

	addAgent := func() error {
		m, cl, err := dialSSHAgent(3 * time.Second)
		if err != nil {
			return err
		}
		methods = append(methods, m)
		if cl != nil {
			closers = append(closers, cl)
		}
		return nil
	}

	addPassword := func() error {
		if opts.Password == "" {
			return errors.New("password is required for password auth")
		}
		methods = append(methods, ssh.Password(opts.Password))
		methods = append(methods, ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			ans := make([]string, len(questions))
			for i := range ans {
				ans[i] = opts.Password
			}
			return ans, nil
		}))
		return nil
	}

	switch authType {
	case "password":
		if err := addPassword(); err != nil {
			return nil, closers, err
		}
	case "private_key":
		if err := addPrivateKey(); err != nil {
			return nil, closers, err
		}
	case "ssh_agent":
		if err := addAgent(); err != nil {
			return nil, closers, err
		}
	case "keyboard":
		if err := addPassword(); err != nil {
			return nil, closers, err
		}
	case "auto":
		if strings.TrimSpace(opts.PrivateKey) != "" {
			if err := addPrivateKey(); err != nil {
				return nil, closers, err
			}
		}
		if opts.Password != "" {
			_ = addPassword()
		}
		if len(methods) == 0 {
			if err := addAgent(); err != nil {
				return nil, closers, fmt.Errorf("no credentials provided and ssh agent unavailable: %w", err)
			}
		} else {
			// Also attach agent opportunistically if available.
			_ = addAgent()
		}
	default:
		return nil, closers, fmt.Errorf("unsupported auth_type %q", opts.AuthType)
	}

	return methods, closers, nil
}

func parsePrivateKey(keyOrPath, passphrase string) (ssh.Signer, error) {
	var raw []byte
	var err error
	expanded := config.ExpandPath(strings.TrimSpace(keyOrPath))
	if strings.Contains(keyOrPath, "BEGIN ") {
		raw = []byte(keyOrPath)
	} else if info, statErr := os.Stat(expanded); statErr == nil && !info.IsDir() {
		raw, err = os.ReadFile(expanded)
		if err != nil {
			return nil, fmt.Errorf("read private key %s: %w", expanded, err)
		}
	} else {
		return nil, fmt.Errorf("private key file not found: %s", expanded)
	}

	if passphrase != "" {
		return ssh.ParsePrivateKeyWithPassphrase(raw, []byte(passphrase))
	}
	return ssh.ParsePrivateKey(raw)
}

func buildHostKeyCallback(policy, knownHostsPath string) (ssh.HostKeyCallback, error) {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "off", "insecure":
		return ssh.InsecureIgnoreHostKey(), nil

	case "strict":
		if knownHostsPath == "" {
			return nil, errors.New("known_hosts_path is required when host_key_policy=strict")
		}
		return knownhosts.New(knownHostsPath)

	case "", "accept-new":
		if knownHostsPath == "" {
			return ssh.InsecureIgnoreHostKey(), nil
		}
		return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			knownHostsMu.Lock()
			defer knownHostsMu.Unlock()

			if err := os.MkdirAll(filepath.Dir(knownHostsPath), 0o700); err != nil {
				return err
			}
			if _, err := os.Stat(knownHostsPath); os.IsNotExist(err) {
				if err := os.WriteFile(knownHostsPath, nil, 0o600); err != nil {
					return err
				}
			}

			cb, err := knownhosts.New(knownHostsPath)
			if err != nil {
				return fmt.Errorf("load known_hosts %s: %w", knownHostsPath, err)
			}
			err = cb(hostname, remote, key)
			if err == nil {
				return nil
			}
			var keyErr *knownhosts.KeyError
			if errors.As(err, &keyErr) && len(keyErr.Want) == 0 {
				// Host not yet known -> accept and persist.
				line := knownhosts.Line([]string{knownhosts.Normalize(hostname)}, key) + "\n"
				f, openErr := os.OpenFile(knownHostsPath, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o600)
				if openErr != nil {
					return fmt.Errorf("append known_hosts: %w", openErr)
				}
				_, writeErr := f.WriteString(line)
				_ = f.Close()
				return writeErr
			}
			return fmt.Errorf("host key mismatch for %s (possible MITM or reinstalled server; update %s or set host_key_policy=off): %w", hostname, knownHostsPath, err)
		}, nil

	default:
		return nil, fmt.Errorf("unsupported host_key_policy %q (use strict, accept-new, or off)", policy)
	}
}

func closeAll(closers []io.Closer) {
	for i := len(closers) - 1; i >= 0; i-- {
		if closers[i] != nil {
			_ = closers[i].Close()
		}
	}
}
