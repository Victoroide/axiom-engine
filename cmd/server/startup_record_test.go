package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func recordKeys(t *testing.T, line string) []string {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(line))
	if _, err := decoder.Token(); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
	var keys []string
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key.(string))
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestStdioStartupRecordHasOnlyStdioSettings(t *testing.T) {
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "AXIOM_") {
			env = append(env, entry)
		}
	}
	cmd := serverCommand(t.Context(), append(env, "BAML_LOG=off", "AWS_REGION=us-east-1", "BEDROCK_REQUIRE_EXPLICIT_REGION=false"), "mcp")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr // The input is closed, so the command stops after its startup record.
	if err := cmd.Run(); err != nil {
		t.Fatalf("%v: %s", err, stderr.String())
	}
	line, _, _ := strings.Cut(stderr.String(), "\n")
	want := []string{
		"time", "level", "msg", "llm_provider", "llm_model", "request_timeout", "llm_timeout",
		"llm_queue_timeout", "shutdown_timeout", "llm_max_concurrency", "max_failed_topics",
		"graph_source", "graph_tuples", "baml_version", "aws_region_source",
	}
	if got := recordKeys(t, line); !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
}

func TestHTTPStartupRecordKeepsItsFields(t *testing.T) {
	cfg := config.Config{LLM: config.LLM{Provider: "ollama", Model: "local"}, Port: "8081", RateLimitWindow: time.Second}
	var output bytes.Buffer
	logStartup(slog.New(slog.NewJSONHandler(&output, nil)), cfg, graph.NewInMemoryGraph(), os.Getenv, os.ReadFile)
	want := []string{
		"time", "level", "msg", "port", "auth", "llm_provider", "llm_model", "swagger_enabled", "metrics_enabled",
		"rate_limit_max", "rate_limit_window", "request_timeout", "llm_timeout", "llm_queue_timeout",
		"shutdown_timeout", "shutdown_drain_delay", "llm_max_concurrency", "max_failed_topics",
		"cors_origins_count", "trusted_proxies_count", "graph_source", "graph_tuples", "baml_version", "aws_region_source",
	}
	if got := recordKeys(t, strings.TrimSpace(output.String())); !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
}
