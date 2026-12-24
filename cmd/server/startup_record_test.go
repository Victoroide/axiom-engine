package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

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
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("BEDROCK_REQUIRE_EXPLICIT_REGION", "false")
	// The input is closed, so the command stops after its startup record.
	_, stderr, code := runEntryPoint(t, "mcp")
	if code != 0 {
		t.Fatalf("exit code %d: %s", code, stderr)
	}
	line, _, _ := strings.Cut(stderr, "\n")
	want := []string{
		"time", "level", "msg", "version", "llm_provider", "llm_model", "request_timeout", "llm_timeout",
		"llm_queue_timeout", "shutdown_timeout", "llm_max_concurrency", "llm_max_output_tokens", "llm_reasoning_effort", "max_failed_topics",
		"graph_source", "graph_tuples", "approved_links", "approved_explanations", "baml_version", "aws_region_source",
	}
	if got := recordKeys(t, line); !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
}

func TestHTTPStartupRecordKeepsItsFields(t *testing.T) {
	cfg := config.Config{LLM: config.LLM{Provider: "ollama", Model: "local"}, Port: "8081", RateLimitWindow: time.Second}
	var output bytes.Buffer
	logStartup(slog.New(slog.NewJSONHandler(&output, nil)), cfg, graph.NewInMemoryGraph(), os.Getenv, os.ReadFile, startupHTTP)
	want := []string{
		"time", "level", "msg", "version", "port", "auth", "llm_provider", "llm_model", "swagger_enabled", "metrics_enabled",
		"rate_limit_max", "rate_limit_window", "request_timeout", "llm_timeout", "llm_queue_timeout",
		"shutdown_timeout", "shutdown_drain_delay", "llm_max_concurrency", "llm_max_output_tokens", "llm_reasoning_effort", "max_failed_topics",
		"cors_origins_count", "trusted_proxies_count", "graph_source", "graph_tuples", "approved_links", "approved_explanations", "baml_version", "aws_region_source",
	}
	if got := recordKeys(t, strings.TrimSpace(output.String())); !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
}

func TestStartupRecordCountsWhatIsApproved(t *testing.T) {
	approved, err := graph.Decode(strings.NewReader(strings.Replace(linkedCurriculum("https://example.com/a", "https://example.com/b"), `"resources"`, `"explanation":"E","resources"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	for want, g := range map[[2]float64]*graph.InMemoryGraph{{0, 0}: graph.NewInMemoryGraph(), {2, 1}: approved} {
		for name, command := range map[string]startupCommand{"http": startupHTTP, "mcp": startupStdio, "mcp-http": startupRemote} {
			var output bytes.Buffer
			logStartup(slog.New(slog.NewJSONHandler(&output, nil)), config.Config{}, g, os.Getenv, os.ReadFile, command)
			var record map[string]any
			if err := json.Unmarshal(output.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			if record["approved_links"] != want[0] || record["approved_explanations"] != want[1] || record["graph_tuples"] != float64(len(g.All())) {
				t.Errorf("%s: approved_links = %v, approved_explanations = %v, graph_tuples = %v, want %v and %d", name, record["approved_links"], record["approved_explanations"], record["graph_tuples"], want, len(g.All()))
			}
		}
	}
}

// Every command that writes the startup record names the version that runs.
func TestStartupRecordsNameTheVersion(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	for _, tc := range []struct {
		name, release, want string
	}{{"release", "v9.9.9", "v9.9.9"}, {"build without a release version", "", buildVersion()}} {
		version = tc.release
		for name, command := range map[string]startupCommand{"http": startupHTTP, "mcp": startupStdio, "mcp-http": startupRemote} {
			var output bytes.Buffer
			cfg := config.Config{LLM: config.LLM{Provider: "ollama", Model: "local"}, RateLimitWindow: time.Second}
			logStartup(slog.New(slog.NewJSONHandler(&output, nil)), cfg, graph.NewInMemoryGraph(), os.Getenv, os.ReadFile, command)
			var record map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &record); err != nil {
				t.Fatal(err)
			}
			if record["version"] != tc.want || tc.want == "" {
				t.Errorf("%s, %s: version = %v, want %q", tc.name, name, record["version"], tc.want)
			}
		}
	}
}

// remoteStartupRecords runs mcp-http against an address that is already in use,
// so that it stops at the bind, after the startup records and before serving.
func remoteStartupRecords(t *testing.T, extra map[string]string) (records []map[string]any, raw string) {
	t.Helper()
	held, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Close() }()
	clearRemoteSettings(t)
	settings := mcpHTTPSettings(miniredis.RunT(t).Addr(), held.Addr().String(), writeMCPHTTPFiles(t))
	settings["LLM_PROVIDER"], settings["LLM_MODEL"] = "aws-bedrock", "amazon.nova-micro-v1:0"
	settings["AWS_REGION"], settings["AWS_DEFAULT_REGION"] = "", ""
	settings["AWS_CONFIG_FILE"] = filepath.Join(t.TempDir(), "absent")
	maps.Copy(settings, extra)
	for key, value := range settings {
		t.Setenv(key, value)
	}
	var out bytes.Buffer
	if err := runMCPHTTP(nil, &out); err == nil || !strings.Contains(err.Error(), "listen") {
		t.Fatalf("error = %v, want a bind failure", err)
	}
	for line := range strings.Lines(out.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("%q: %v", line, err)
		}
		records = append(records, record)
	}
	return records, out.String()
}

func findRecord(records []map[string]any, message string) map[string]any {
	for _, record := range records {
		if record["msg"] == message {
			return record
		}
	}
	return nil
}

func TestMCPHTTPStartupRecordHasOnlyItsSettings(t *testing.T) {
	records, raw := remoteStartupRecords(t, nil)
	started := findRecord(records, "server.started")
	if started == nil {
		t.Fatalf("no server.started in %s", raw)
	}
	got := slices.Sorted(maps.Keys(started))
	want := []string{
		"approved_explanations", "approved_links", "auth", "aws_region_source", "baml_version", "graph_source", "graph_tuples", "level", "llm_max_concurrency", "llm_max_output_tokens", "llm_model",
		"llm_provider", "llm_queue_timeout", "llm_reasoning_effort", "llm_timeout", "max_failed_topics", "metrics_enabled", "msg", "rate_limit_max",
		"rate_limit_window", "request_timeout", "shutdown_timeout", "time", "trusted_proxies_count", "version",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
	if started["auth"] != "verified" || started["metrics_enabled"] != false || started["aws_region_source"] != "" {
		t.Fatalf("record = %v", started)
	}
	unresolved := findRecord(records, "llm.region.unresolved")
	if unresolved == nil || unresolved["level"] != "WARN" {
		t.Fatalf("no llm.region.unresolved warning in %s", raw)
	}
	for _, record := range []map[string]any{started, unresolved} {
		for _, private := range []string{"127.0.0.1", "mcp.example.test", "issuer.example.test", "tls.key"} {
			if text := fmt.Sprint(record); strings.Contains(text, private) {
				t.Fatalf("a record repeats %q: %s", private, text)
			}
		}
	}
}

func TestMCPHTTPStartupRecordReportsServedMetrics(t *testing.T) {
	records, raw := remoteStartupRecords(t, map[string]string{"METRICS_ENABLED": "true", "MCP_METRICS_ADDR": "127.0.0.1:" + freePort(t), "AWS_REGION": "us-east-1"})
	started := findRecord(records, "server.started")
	if started == nil || started["metrics_enabled"] != true || started["aws_region_source"] != "AWS_REGION" {
		t.Fatalf("record = %v in %s", started, raw)
	}
	if findRecord(records, "llm.region.unresolved") != nil {
		t.Fatalf("a region is set, but the records hold a warning: %s", raw)
	}
}

func TestMCPHTTPStartupRecordSaysMetricsAreOffWithoutTheirAddress(t *testing.T) {
	records, raw := remoteStartupRecords(t, map[string]string{"METRICS_ENABLED": "true"})
	if started := findRecord(records, "server.started"); started == nil || started["metrics_enabled"] != false {
		t.Fatalf("record = %v in %s", started, raw)
	}
}
