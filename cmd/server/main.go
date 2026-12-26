// @title AxiomEngine API
// @version 1.0
// @description Graph-guided adaptive study plans using a configurable provider.
// @BasePath /
// @securityDefinitions.apikey InternalToken
// @in header
// @name X-Internal-Token
// @description Shared mode internal token.
// @securityDefinitions.apikey BearerAuth
// @in header
// @name Authorization
// @description Enter Bearer followed by a space and the signed access token for verified mode. Shared mode also accepts its internal token in this header.

// Package main starts the reasoning service or runs its health probe.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/llm"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		os.Exit(1)
	}
}

const usage = `usage: axiom-server [command]

Without a command, axiom-server serves the HTTP API.

commands:
  check-model     make one model call and print whether the model fits
  healthcheck     probe the HTTP API on this host and exit
  mcp             serve the MCP tools over stdio
  mcp-http        serve the MCP tools over protected HTTP
  validate-graph  check the graph file given as argument
  version         print the version of this build and exit
  help            print this text
`

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return runHTTP(args, stdout)
	}
	switch args[0] {
	case "help", "-h", "--help":
		_, err := io.WriteString(stdout, usage)
		return err
	case "version", "--version":
		if len(args) == 1 {
			_, err := fmt.Fprintln(stdout, buildVersion())
			return err
		}
	case "validate-graph":
		return runValidateGraph(args[1:], stdout)
	case "check-model":
		return runCheckModel(args[1:], stdout)
	case "mcp":
		return runMCP(args[1:])
	case "mcp-http":
		return runMCPHTTP(args[1:], stdout)
	case "healthcheck":
		if len(args) == 1 {
			return runHTTP(args, stdout)
		}
	}
	err := fmt.Errorf("unknown command %q", strings.Join(args, " "))
	_, _ = fmt.Fprintf(os.Stderr, "axiom-server: %v\n\n%s", err, usage)
	return err
}

func runHTTP(args []string, stdout io.Writer) (err error) {
	var level slog.LevelVar
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(stdout, &slog.HandlerOptions{Level: &level})))
	slog.SetDefault(logger)
	defer func() {
		if err != nil {
			logger.Error("server.failed", "error", err)
		}
	}()
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	if cfg.LLM.Provider == "aws-bedrock" {
		if err := config.ValidateAWSRetry(os.LookupEnv); err != nil {
			return err
		}
	}
	level.Set(cfg.LogLevel)
	if len(args) > 0 {
		return server.Healthcheck(context.Background(), cfg.HealthcheckAddress())
	}
	traces, err := prepareTracing(cfg, logger)
	if err != nil {
		return err
	}
	var reload *graphReload
	defer func() {
		if shutdownErr := finishServing(reload, traces); err == nil {
			err = shutdownErr
		}
	}()
	curriculum, err := loadServingCurriculum(cfg)
	if err != nil {
		return err
	}
	reload = startGraphReload(cfg, curriculum, logger)
	logStartup(logger, cfg, curriculum.Current().Graph(), os.Getenv, os.ReadFile, os.Environ(), startupHTTP)
	deps := server.Dependencies{Curriculum: curriculum, Planner: llm.NewForVersion(buildVersion(), cfg.LLM), Logger: logger}
	if reload != nil {
		deps.GraphReloadCounts = reload.counts
	}
	app, err := server.NewWithError(cfg, deps)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	signals := notifyShutdown(cfg)
	defer signal.Stop(signals)
	go func() {
		select {
		case sig := <-signals:
			// Restore signal defaults before announcing shutdown or closing the listener.
			restoreSignals(signals, sig)
			traces.setDeadline(time.Now().Add(cfg.ShutdownDrainDelay).Add(cfg.ShutdownTimeout))
			reload.stop()
			logger.Info("server.shutdown_started", "signal", sig.String(), "timeout", cfg.ShutdownTimeout.String())
			cancel()
		case <-ctx.Done():
		}
	}()
	return server.Run(ctx, app, cfg.ListenAddress(), cfg.ShutdownTimeout)
}

// startupCommand is the command that writes the startup record.
type startupCommand int

const (
	startupHTTP startupCommand = iota
	startupStdio
	startupRemote
)

// logStartup writes the startup record with the settings that the command
// uses. The stdio command ignores those of callers over a network. The remote
// MCP command ignores the ones that only the HTTP API reads.
func logStartup(logger *slog.Logger, cfg config.Config, g *graph.InMemoryGraph, getenv func(string) string, readFile func(string) ([]byte, error), environ []string, command startupCommand) {
	only := func(show bool, attrs []any) []any {
		if show {
			return attrs
		}
		return nil
	}
	httpOnly := func(attrs ...any) []any { return only(command == startupHTTP, attrs) }
	network := func(attrs ...any) []any { return only(command != startupStdio, attrs) }
	auth := "token"
	switch {
	case cfg.AuthDisabled:
		auth = "disabled"
	case cfg.VerifiedAuth != nil && cfg.VerifiedAuth.AllowsUntyped():
		auth = "verified+untyped"
	case cfg.VerifiedAuth != nil:
		auth = "verified"
	case cfg.InternalTokenPrevious != "":
		auth = "token+previous"
	}
	source := "embedded"
	if cfg.GraphFile != "" {
		source = "file"
	}
	regionSource := ""
	if cfg.LLM.Provider == "aws-bedrock" {
		if cfg.LLM.BedrockRegion != "" {
			regionSource = "AWS_REGION"
		} else {
			regionSource = config.AWSRegionSource(getenv, readFile)
		}
	}
	logger.Info("server.started", slices.Concat(
		[]any{"version", buildVersion()},
		httpOnly("port", cfg.Port), network("auth", auth),
		[]any{"llm_provider", cfg.LLM.Provider, "llm_model", cfg.LLM.Model},
		httpOnly("swagger_enabled", cfg.SwaggerEnabled),
		network("metrics_enabled", cfg.MetricsEnabled, "rate_limit_max", cfg.RateLimitMax, "rate_limit_window", cfg.RateLimitWindow.String()),
		[]any{"request_timeout", cfg.RequestTimeout.String(), "llm_timeout", cfg.LLMTimeout.String(),
			"llm_queue_timeout", cfg.LLMQueueTimeout.String(), "shutdown_timeout", cfg.ShutdownTimeout.String()},
		httpOnly("shutdown_drain_delay", cfg.ShutdownDrainDelay.String()),
		[]any{"llm_max_concurrency", cfg.LLMMaxConcurrency, "llm_max_output_tokens", cfg.LLM.OutputTokens(), "llm_reasoning_effort", cfg.LLM.Effort(), "max_failed_topics", cfg.MaxFailedTopics},
		httpOnly("cors_origins_count", len(cfg.CORSAllowedOrigins)), network("trusted_proxies_count", len(cfg.TrustedProxies)),
		[]any{"graph_source", source, "graph_tuples", len(g.All()), "approved_links", g.ApprovedLinkCount(), "approved_explanations", g.ApprovedExplanationCount(),
			"aws_region_source", regionSource})...)
	if cfg.LLM.Provider == "aws-bedrock" && regionSource == "" {
		metadata := "enabled"
		if getenv("AWS_EC2_METADATA_DISABLED") == "true" {
			metadata = "disabled"
		}
		logger.Warn("llm.region.unresolved", "instance_metadata", metadata,
			"detail", "instance metadata may still supply a region")
	}
	if cfg.LLM.PlaintextAPIKey() {
		logger.Warn("llm.api_key.plaintext", "setting", "LLM_BASE_URL")
	}
	if names := unusedSettings(environ); len(names) > 0 {
		logger.Warn("settings.unused", "names", names)
	}
}

// unusedSettings returns the sorted names of the variables that belonged to the model
// library of earlier versions.
func unusedSettings(environ []string) []string {
	var names []string
	for _, entry := range environ {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "BAML_") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
