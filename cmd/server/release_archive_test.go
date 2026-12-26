package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
)

const (
	archivePromptMarker     = "ArchivePromptCanary"
	archiveCompletionMarker = "ArchiveCompletionCanary"
)

// The program and the launcher of an extracted archive answer a plan, print neither
// the prompt nor the reply, and stop after a signal. They get no HOME.
func TestReleaseArchiveServer(t *testing.T) {
	directory := os.Getenv("RELEASE_ARCHIVE_TEST_INSTALL")
	if directory == "" {
		t.Skip("run make release-archive-test to exercise an extracted archive")
	}
	dir := t.TempDir()
	graph := filepath.Join(dir, "archive curriculum.json")
	// A dependent appears in the rendered graph context without becoming a plan prerequisite.
	const curriculum = `[{"subject":"` + archivePromptMarker + `","relation":"depends_on","object":"Recursion"},` +
		`{"subject":"Recursion","relation":"depends_on","object":"Functions"}]`
	if err := os.WriteFile(graph, []byte(curriculum), 0600); err != nil { //nolint:gosec // The graph is a fixture in a fresh test directory.
		t.Fatal(err)
	}
	var calls, proxyCalls atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			proxyCalls.Add(1)
			http.Error(w, "fixture proxy rejected connection", http.StatusBadGateway)
			return
		}
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		badReply := r.URL.Path == "/malformed/v1/chat/completions"
		if err != nil || r.Method != http.MethodPost || (!badReply && r.URL.Path != "/v1/chat/completions") || !bytes.Contains(body, []byte(archivePromptMarker)) {
			t.Errorf("provider request missing prompt marker: %s %s: %s (%v)", r.Method, r.URL.Path, body, err)
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		// The raw completion contains a field that the plan schema does not return.
		completion := `{"items":[{"topic":"Recursion","priority":1,"prerequisite_chain":[],` +
			`"explanation":"Practice recursion.","resources":[]}],"fixture_marker":"` + archiveCompletionMarker + `"}`
		if badReply {
			completion = "Invalid plan " + archiveCompletionMarker
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"completion","object":"chat.completion","created":1,"model":"local-planner",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":%s},"finish_reason":"stop"}]}`, strconv.Quote(completion))
	}))
	t.Cleanup(backend.Close)
	env := []string{
		"PATH=/usr/bin:/bin", "GRAPH_FILE=" + graph, "LOG_LEVEL=info",
		"LLM_PROVIDER=openai-generic", "LLM_MODEL=local-planner", "LLM_BASE_URL=" + backend.URL + "/v1",
		"TRACING_ENABLED=false", "LANGSMITH_TRACING=false", "TRACING_CAPTURE_CONTENT=false",
	}
	malformed := []string{"LLM_BASE_URL=" + backend.URL + "/malformed/v1"}
	refused := []string{"LLM_PROVIDER=anthropic", "LLM_BASE_URL=", "ANTHROPIC_API_KEY=fixture", "HTTPS_PROXY=" + backend.URL}
	for _, tc := range []struct {
		name, executable string
		settings         []string
		calls, proxied   int64
		signal           syscall.Signal
	}{
		{name: "server", executable: "axiom-server", calls: 1, signal: syscall.SIGTERM},
		{name: "server interrupted", executable: "axiom-server", calls: 1, signal: syscall.SIGINT},
		{name: "server with settings of earlier versions", executable: "axiom-server", settings: []string{"BAML_LOG=trace", "BAML_INTERNAL_LOG=trace", "RUST_LOG=trace"}, calls: 1, signal: syscall.SIGTERM},
		{name: "server with a malformed reply", executable: "axiom-server", settings: malformed, calls: 2, signal: syscall.SIGTERM}, // An unusable reply gets a second call.
		{name: "server without a connection", executable: "axiom-server", settings: refused, proxied: 1, signal: syscall.SIGTERM},
		{name: "launcher", executable: "axiom-server-launch", calls: 1, signal: syscall.SIGTERM},
		{name: "launcher interrupted", executable: "axiom-server-launch", calls: 1, signal: syscall.SIGINT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, beforeProxy := calls.Load(), proxyCalls.Load()
			cmd := exec.CommandContext(t.Context(), filepath.Join(directory, tc.executable), "mcp") //nolint:gosec // Exercise the executable from the extracted archive.
			cmd.Dir = dir
			cmd.Env = append(slices.Clone(env), tc.settings...)
			p := startMCPProcess(t, cmd)
			p.initialize(t)
			result := p.exchange(t, mcpPlanCall, 2)
			if got, proxied := calls.Load()-before, proxyCalls.Load()-beforeProxy; got != tc.calls || proxied != tc.proxied {
				t.Fatalf("result = %v, provider calls = %d, proxy calls = %d", result, got, proxied)
			}
			if wantError := tc.calls != 1; (result["isError"] == true) != wantError {
				t.Fatalf("expected tool error=%v, result=%v", wantError, result)
			} else if !wantError {
				plan, _ := result["structuredContent"].(map[string]any)
				items, _ := plan["items"].([]any)
				if len(items) != 1 {
					t.Fatalf("expected one plan item: %v", result)
				}
				item, _ := items[0].(map[string]any)
				if item["topic"] != "Recursion" || item["explanation"] != "Practice recursion." {
					t.Fatalf("unexpected plan item: %v", item)
				}
			}
			checkArchiveProcess(t, cmd.Process.Pid)
			p.stop(t, tc.signal)
			stdout, stderr := p.output.text(), p.logs.text()
			for _, marker := range []string{archivePromptMarker, archiveCompletionMarker} {
				if strings.Contains(stdout, marker) || strings.Contains(stderr, marker) {
					t.Errorf("the process printed %q\nstdout: %s\nstderr: %s", marker, stdout, stderr)
				}
			}
			if p.output.invalid != nil || p.output.pending != "" {
				t.Errorf("invalid stdio framing: %v; trailing bytes %q", p.output.invalid, p.output.pending)
			}
			if !strings.Contains(stderr, `"signal":`+strconv.Quote(tc.signal.String())) || !strings.Contains(stderr, `"msg":"server.shutdown_completed"`) {
				t.Fatalf("signal did not trigger clean shutdown: %s", stderr)
			}
		})
	}
}

// checkArchiveProcess fails if a launcher still runs in place of the server, because
// the launcher would get the signals.
func checkArchiveProcess(t *testing.T, id int) {
	t.Helper()
	pid := strconv.Itoa(id)
	var comm []byte
	var err error
	if runtime.GOOS == "linux" {
		comm, err = os.ReadFile("/proc/" + pid + "/comm") //nolint:gosec // PID was assigned to the child process.
	} else {
		comm, err = exec.CommandContext(t.Context(), "ps", "-p", pid, "-o", "comm=").Output() //nolint:gosec // PID was assigned to the child process.
	}
	if err != nil || filepath.Base(strings.TrimSpace(string(comm))) != "axiom-server" {
		t.Fatalf("PID %s did not become axiom-server: %q (%v)", pid, comm, err)
	}
}

func TestReleaseArchiveLauncherPassesArguments(t *testing.T) {
	directory := os.Getenv("RELEASE_ARCHIVE_TEST_INSTALL")
	if directory == "" {
		t.Skip("run make release-archive-test to exercise an extracted archive")
	}
	dir := t.TempDir()
	graph := filepath.Join(dir, "archive curriculum.json")
	if err := os.WriteFile(graph, []byte(`[{"subject":"Recursion","relation":"depends_on","object":"Functions"}]`), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), filepath.Join(directory, "axiom-server-launch"), "validate-graph", graph) //nolint:gosec // Pass the two arguments to the extracted launcher.
	cmd.Dir, cmd.Env = dir, []string{"PATH=/usr/bin:/bin"}
	output, err := cmd.Output()
	var summary struct {
		Concepts  int            `json:"concepts"`
		Relations map[string]int `json:"relations"`
	}
	if err != nil || json.Unmarshal(output, &summary) != nil || summary.Concepts != 2 || summary.Relations["depends_on"] != 1 {
		t.Fatalf("validate-graph with a path containing spaces: %v, output=%s", err, output)
	}
}
