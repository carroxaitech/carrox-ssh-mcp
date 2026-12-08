package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/carroxaitech/carrox-ssh-mcp/internal/config"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/jobs"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/mcpserver"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/sshconn"
	"github.com/carroxaitech/carrox-ssh-mcp/internal/transport"
)

const appVersion = "1.0.0"

func main() {
	// Isolate stdout IMMEDIATELY before any library or startup code can write to it.
	protoOut := transport.IsolateStdout()

	var configPath string
	var showVersion bool
	flag.StringVar(&configPath, "config", "", "Path to YAML config file")
	flag.BoolVar(&showVersion, "version", false, "Print version and exit")
	flag.Parse()

	if showVersion {
		_, _ = fmt.Fprintf(protoOut, "carrox-ssh-mcp %s\n", appVersion)
		return
	}

	cfg, resolvedPath, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "carrox-ssh-mcp: failed to load config: %v\n", err)
		os.Exit(1)
	}
	cfg.Server.Version = appVersion

	logger := newLogger(cfg.Logging.Level)
	logger.Info("starting carrox-ssh-mcp", "version", appVersion, "config", resolvedPath)

	hostMgr := config.NewHostManager(cfg.Hosts, resolvedPath, cfg.SSH.SSHConfigPath)
	sessionMgr := sshconn.NewManager(cfg, logger)
	jobMgr := jobs.NewManager(cfg.Jobs)
	sessionMgr.SetOnRemove(jobMgr.CancelSession)

	defer func() {
		jobMgr.Close()
		sessionMgr.Close()
	}()

	srv := mcpserver.New(cfg, hostMgr, sessionMgr, jobMgr, logger)

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := srv.RunStdio(ctx, os.Stdin, protoOut); err != nil && ctx.Err() == nil {
		logger.Error("mcp server exited with error", "error", err)
		os.Exit(1)
	}
	logger.Info("carrox-ssh-mcp shutdown complete")
}

func newLogger(level string) *slog.Logger {
	lvl := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		lvl = slog.LevelDebug
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))
}
