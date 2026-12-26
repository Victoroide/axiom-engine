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
		"graph_source", "graph_tuples", "approved_links", "approved_explanations", "aws_region_source",
	}
	if got := recordKeys(t, line); !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
}

func TestHTTPStartupRecordKeepsItsFields(t *testing.T) {
	cfg := config.Config{LLM: config.LLM{Provider: "ollama", Model: "local"}, Port: "8081", RateLimitWindow: time.Second}
	var output bytes.Buffer
	logStartup(slog.New(slog.NewJSONHandler(&output, nil)), cfg, graph.NewInMemoryGraph(), os.Getenv, os.ReadFile, nil, startupHTTP)
	want := []string{
		"time", "level", "msg", "version", "port", "auth", "llm_provider", "llm_model", "swagger_enabled", "metrics_enabled",
		"rate_limit_max", "rate_limit_window", "request_timeout", "llm_timeout", "llm_queue_timeout",
		"shutdown_timeout", "shutdown_drain_delay", "llm_max_concurrency", "llm_max_output_tokens", "llm_reasoning_effort", "max_failed_topics",
		"cors_origins_count", "trusted_proxies_count", "graph_source", "graph_tuples", "approved_links", "approved_explanations", "aws_region_source",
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
			logStartup(slog.New(slog.NewJSONHandler(&output, nil)), config.Config{}, g, os.Getenv, os.ReadFile, nil, command)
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
			logStartup(slog.New(slog.NewJSONHandler(&output, nil)), cfg, graph.NewInMemoryGraph(), os.Getenv, os.ReadFile, nil, command)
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
		"approved_explanations", "approved_links", "auth", "aws_region_source", "graph_source", "graph_tuples", "level", "llm_max_concurrency", "llm_max_output_tokens", "llm_model",
		"llm_provider", "llm_queue_timeout", "llm_reasoning_effort", "llm_timeout", "max_failed_topics", "metrics_enabled", "msg", "rate_limit_max",
		"rate_limit_window", "request_timeout", "shutdown_timeout", "time", "trusted_proxies_count", "version",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("startup record fields\n got %v\nwant %v", got, want)
	}
	if started["auth"] != "verified" || started["metrics_enabled"] != false || started["aws_region_source"] != "" {
		t.Fatalf("record = %v", started)
	}
	untyped, raw := remoteStartupRecords(t, map[string]string{"AXIOM_AUTH_ALLOW_UNTYPED_TOKENS": "true"})
	if started := findRecord(untyped, "server.started"); started == nil || started["auth"] != "verified+untyped" {
		t.Fatalf("no server.started with verified+untyped in %s", raw)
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

// The variables of the library that earlier versions had are named, never their values.
func TestStartupNamesUnusedSettings(t *testing.T) {
	old := []string{"BAML_LOG=private value", "HOME=/private", "BAML_LIBRARY_PATH=/private/library", "BOUNDARY_API_KEY=private key", "MY_BAML_LOG=off", "BAML_EMPTY="}
	for name, command := range map[string]startupCommand{"http": startupHTTP, "mcp": startupStdio, "mcp-http": startupRemote} {
		for _, tc := range []struct{ environ, want []string }{
			{old, []string{"BAML_EMPTY", "BAML_LIBRARY_PATH", "BAML_LOG"}},
			{[]string{"HOME=/private", "BOUNDARY_API_KEY=private key"}, nil},
		} {
			var output bytes.Buffer
			cfg := config.Config{LLM: config.LLM{Provider: "ollama", Model: "local"}}
			logStartup(slog.New(slog.NewJSONHandler(&output, nil)), cfg, graph.NewInMemoryGraph(), os.Getenv, os.ReadFile, tc.environ, command)
			if strings.Contains(output.String(), "rivate") {
				t.Errorf("%s: the records have a value: %s", name, output.String())
			}
			_, line, _ := strings.Cut(strings.TrimSpace(output.String()), "\n")
			var record struct {
				Level, Msg string
				Names      []string
			}
			if tc.want != nil {
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatalf("%s: %q: %v", name, line, err)
				}
				if record.Level != "WARN" || record.Msg != "settings.unused" || !slices.Equal(record.Names, tc.want) {
					t.Errorf("%s: record = %s, want the names %q", name, line, tc.want)
				}
			} else if line != "" {
				t.Errorf("%s: unexpected record %s", name, line)
			}
		}
	}
}

// The servers for a network pass on their environment too. Both end at a port in use.
func TestNetworkServersNameUnusedSettings(t *testing.T) {
	check := func(t *testing.T, logs string) {
		t.Helper()
		if strings.Count(logs, `"msg":"settings.unused","names":["BAML_LOG"]`) != 1 || strings.Contains(logs, "bogus") {
			t.Errorf("logs = %s", logs)
		}
	}
	t.Run("mcp-http", func(t *testing.T) {
		_, logs := remoteStartupRecords(t, map[string]string{"BAML_LOG": "bogus"})
		check(t, logs)
	})
	t.Run("http", func(t *testing.T) {
		held, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = held.Close() })
		_, port, err := net.SplitHostPort(held.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		setHTTPFixtureAuth(t)
		for name, value := range map[string]string{"PORT": port, "BAML_LOG": "bogus", "LLM_PROVIDER": "ollama", "LLM_MODEL": "m", "LLM_BASE_URL": "", "LOG_LEVEL": "", "GRAPH_FILE": ""} {
			t.Setenv(name, value)
		}
		var logs bytes.Buffer
		if err := run(nil, &logs); err == nil || !strings.Contains(err.Error(), "listen") {
			t.Fatalf("error = %v, want a bind failure", err)
		}
		check(t, logs.String())
	})
}

// Earlier versions refused this value of BAML_LOG. Only a server names the setting.
func TestOldLogSettingStopsNoCommand(t *testing.T) {
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("BEDROCK_REQUIRE_EXPLICIT_REGION", "false")
	t.Setenv("BAML_LOG", "bogus")
	for command, want := range map[string]int{"mcp": 1, "version": 0} {
		stdout, stderr, code := runEntryPoint(t, command)
		if code != 0 || strings.Count(stdout+stderr, `"msg":"settings.unused","names":["BAML_LOG"]`) != want || strings.Contains(stdout+stderr, "bogus") {
			t.Errorf("%s: exit code %d, output %s%s", command, code, stdout, stderr)
		}
	}
}
