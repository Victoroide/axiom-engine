package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/llm"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

func runMCP(args []string) (err error) {
	var level slog.LevelVar
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: &level})))
	slog.SetDefault(logger)
	defer func() {
		if err != nil {
			logger.Error("server.failed", "error", err)
		}
	}()
	if len(args) != 0 {
		return fmt.Errorf("usage: axiom-server mcp")
	}
	if err := config.ValidateBAMLLog(os.LookupEnv); err != nil {
		return err
	}
	cfg, err := config.LoadMCP(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.LLM.Provider == "aws-bedrock" {
		if err := config.ValidateAWSRetry(os.LookupEnv); err != nil {
			return err
		}
	}
	level.Set(cfg.LogLevel)
	traces, err := prepareTracing(cfg, logger)
	if err != nil {
		return err
	}
	var reload *graphReload
	var gracefulShutdown bool
	defer func() {
		if shutdownErr := finishServing(reload, traces); err == nil {
			err = shutdownErr
		}
		if gracefulShutdown && err == nil {
			logger.Info("server.shutdown_completed")
		}
	}()
	curriculum, err := loadServingCurriculum(cfg)
	if err != nil {
		return err
	}
	reload = startGraphReload(cfg, curriculum, logger)
	logStartupRecord(logger, cfg, curriculum.Current().Graph(), os.Getenv, os.ReadFile, startupStdio)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	lifecycle := mcpserver.NewLifecycle(ctx)
	defer lifecycle.Cancel()
	s := mcpserver.NewWithCurriculum(cfg, curriculum, llm.New(cfg.LLM), logger, buildVersion())
	s.AddReceivingMiddleware(lifecycle.Middleware)
	signals := make(chan os.Signal, 3) // Two hangups leave room for a SIGTERM.
	notifyShutdown(signals, cfg)
	defer signal.Stop(signals)
	session, err := s.Connect(ctx, &mcp.StdioTransport{}, nil)
	if err != nil {
		return err
	}
	stopped := make(chan error, 1)
	go func() { stopped <- session.Wait() }()
	select {
	case err := <-stopped:
		return sessionError(err)
	case sig := <-signals:
		// Restore defaults before announcing shutdown; preserve a queued second signal.
		restoreSignals(signals, sig)
		deadline := time.Now().Add(cfg.ShutdownTimeout)
		reload.stop()
		traces.setDeadline(deadline)
		timer := time.NewTimer(time.Until(deadline))
		defer timer.Stop()
		drained := lifecycle.StopAccepting()
		logger.Info("server.shutdown_started", "signal", sig.String(), "timeout", cfg.ShutdownTimeout.String())
		select {
		case <-drained:
			lifecycle.Cancel()
			closed := make(chan error, 1)
			go func() { closed <- session.Close() }()
			select {
			case err := <-closed:
				if time.Now().Before(deadline) {
					if err != nil {
						return sessionError(err)
					}
					gracefulShutdown = true
					return nil
				}
			case <-timer.C:
			}
		case <-timer.C:
		}
		lifecycle.Cancel()
		// Closing can wait on stdout; return so the entry point exits without
		// appending another protocol frame to a possibly incomplete response.
		return fmt.Errorf("shutdown: %w", context.DeadlineExceeded)
	}
}

// sessionError keeps the first 128 characters of an error of the MCP library.
func sessionError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%.128s", err.Error())
}

// releaseVersion is set at link time by the image build, whose source has no
// version control data for the Go toolchain to read.
var releaseVersion string

func buildVersion() string {
	if releaseVersion != "" {
		return releaseVersion
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
