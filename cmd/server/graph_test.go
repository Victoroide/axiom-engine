package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestValidateGraphCommand(t *testing.T) {
	t.Setenv("AXIOM_INTERNAL_TOKEN", "")
	t.Setenv("AXIOM_AUTH_DISABLED", "invalid")
	t.Setenv("AWS_RETRY_MODE", "invalid")
	t.Setenv("BAML_LOG", "invalid")
	var out bytes.Buffer
	if err := run([]string{"validate-graph", "../../internal/graph/seed.json"}, &out); err != nil {
		t.Fatal(err)
	}
	var summary struct {
		Concepts     int
		Relations    map[string]int
		Roots        []string
		LongestChain []string `json:"longest_chain"`
	}
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Concepts != 23 || summary.Relations["depends_on"] != 17 || summary.Relations["is_a"] != 3 || len(summary.Roots) != 4 || len(summary.LongestChain) != 6 {
		t.Fatalf("summary=%s", out.Bytes())
	}
	for _, args := range [][]string{{"validate-graph"}, {"validate-graph", ""}, {"validate-graph", "a", "b"}} {
		if err := run(args, &out); err == nil || !strings.Contains(err.Error(), "usage: axiom-server validate-graph <file>") {
			t.Fatalf("args=%v error=%v", args, err)
		}
	}
}

func TestValidateGraphWarnings(t *testing.T) {
	write := func(names ...string) string {
		path := filepath.Join(t.TempDir(), "graph.json")
		var tuples []string
		for i := 1; i < len(names); i++ {
			tuples = append(tuples, fmt.Sprintf(`{"subject":%q,"relation":"depends_on","object":%q}`, names[i], names[i-1]))
		}
		if err := os.WriteFile(path, []byte("["+strings.Join(tuples, ",")+"]"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	for name, tc := range map[string]struct {
		file string
		want string
	}{
		"built-in curriculum": {"../../internal/graph/seed.json", `"longest_chain":["Variables","Objects","Classes","Abstract Classes","Interfaces","Design Patterns"],"warnings":[]}` + "\n"},
		"example curriculum":  {"../../examples/graphs/computer-science.json", `"warnings":[{"kind":"similar_names","names":["HTTP","HTTPS"]}]}` + "\n"},
		"other form":          {write("m²", "m2", "Zebra"), `"warnings":[{"kind":"similar_names","names":["m2","m²"]}]}` + "\n"},
		"one letter apart":    {write("Loop", "Loops", "Zebra"), `"roots":["Loop"],"longest_chain":["Loop","Loops","Zebra"],"warnings":[{"kind":"similar_names","names":["Loop","Loops"]}]}` + "\n"},
		"a series":            {write("Algebra 1", "Algebra 2"), `"warnings":[]}` + "\n"},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			if err := run([]string{"validate-graph", tc.file}, &out); err != nil {
				t.Fatalf("exit with error %v", err)
			}
			if !strings.HasSuffix(out.String(), tc.want) || !strings.HasPrefix(out.String(), `{"concepts":`) {
				t.Fatalf("output %s, want suffix %s", out.Bytes(), tc.want)
			}
			fields := recordKeys(t, out.String())
			if want := []string{"concepts", "relations", "roots", "longest_chain", "warnings"}; !reflect.DeepEqual(fields, want) {
				t.Fatalf("fields %v, want %v", fields, want)
			}
		})
	}
}

// linkedCurriculum is a curriculum of three topics with approved links for one.
func linkedCurriculum(urls ...string) string {
	links := make([]string, len(urls))
	for i, url := range urls {
		links[i] = fmt.Sprintf(`{"title":"T","url":%q,"resource_type":"video"}`, url)
	}
	return `[{"subject":"Merge Sort","relation":"depends_on","object":"Recursion"},{"subject":"Recursion","relation":"depends_on","object":"Functions"},` +
		`{"topic":"Recursion","resources":[` + strings.Join(links, ",") + `]}]`
}

func TestValidateGraphShowsApprovedLinks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.json")
	validate := func(contents string) (string, error) {
		if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := run([]string{"validate-graph", path}, &out)
		return out.String(), err
	}
	const want = `{"concepts":3,"relations":{"depends_on":2,"is_a":0},"roots":["Functions"],"longest_chain":["Functions","Recursion","Merge Sort"],"approved_links":{"topics":1,"links":2,"topics_without":["Functions","Merge Sort"]},"warnings":[]}` + "\n"
	if got, err := validate(linkedCurriculum("https://example.com/a", "https://example.com/b")); err != nil || got != want {
		t.Fatalf("error %v, output\n%s want\n%s", err, got, want)
	}
	const all = `[{"subject":"A","relation":"is_a","object":"B"},{"topic":"A","resources":[{"title":"T","url":"https://example.com","resource_type":"lab"}]},{"topic":"B","resources":[{"title":"T","url":"https://example.com","resource_type":"lab"}]}]`
	if got, err := validate(all); err != nil || !strings.Contains(got, `"approved_links":{"topics":2,"links":2,"topics_without":[]}`) {
		t.Fatalf("every topic has links: error %v, output %s", err, got)
	}
	got, err := validate(linkedCurriculum("https://user:hunter2@example.com/"))
	if err == nil || got != "" || !strings.HasPrefix(err.Error(), "entry 2 at line 1 resource 0 url must be an absolute http or https URL") || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("a password in the url: error %v, output %s", err, got)
	}
}

func TestValidateGraphShowsApprovedExplanations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.json")
	validate := func(entries string) (string, error) {
		if err := os.WriteFile(path, []byte("[\n"+`{"subject":"Recursion","relation":"depends_on","object":"Functions"}`+entries+"\n]"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := run([]string{"validate-graph", path}, &out)
		return out.String(), err
	}
	const start = `{"concepts":2,"relations":{"depends_on":1,"is_a":0},"roots":["Functions"],"longest_chain":["Functions","Recursion"],`
	for entries, want := range map[string]string{
		"": start + `"warnings":[]}`,
		`,{"topic":"Recursion","explanation":"E"}`: start + `"approved_explanations":{"topics":1,"topics_without":["Functions"]},"warnings":[]}`,
		`,{"topic":"Recursion","explanation":"E","resources":[{"title":"T","url":"https://example.com","resource_type":"lab"}]},{"topic":"Functions","explanation":"E"}`: start +
			`"approved_links":{"topics":1,"links":1,"topics_without":["Functions"]},"approved_explanations":{"topics":2,"topics_without":[]},"warnings":[]}`,
	} {
		if got, err := validate(entries); err != nil || got != want+"\n" {
			t.Errorf("error %v, output\n%s want\n%s", err, got, want)
		}
	}
	const wrong = "entry 1 at line 3 explanation contains a control character"
	if got, err := validate(",\n" + `{"topic":"Recursion","explanation":"hunter2\nhunter2"}`); err == nil || err.Error() != wrong || got != "" {
		t.Errorf("error %v, output %s, want %s", err, got, wrong)
	}
}

func TestValidateGraphNamesLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.json")
	if err := os.WriteFile(path, []byte("[\n  {\"subject\":\"A\",\"relation\":\"depends_on\",\"object\":\"B\"},\n\n  {\"subject\":\"B\",\"relation\":\" \",\"object\":\"C\"}\n]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"validate-graph", path}, io.Discard); err == nil || err.Error() != "tuple 1 at line 4 has an empty relation" {
		t.Fatalf("got %v", err)
	}
}

func TestValidateGraphProcess(t *testing.T) {
	dir := t.TempDir()
	invalid := filepath.Join(dir, "invalid.json")
	if err := os.WriteFile(invalid, []byte(`[{"subject":"A","relation":"unknown","object":"B"}]`), 0600); err != nil {
		t.Fatal(err)
	} //nolint:gosec // The destination is inside a fresh test directory.
	for _, tc := range []struct {
		file, message string
		status        int
	}{
		{"../../internal/graph/seed.json", "", 0},
		{"../../examples/graphs/computer-science.json", "", 0},
		{"", "usage: axiom-server validate-graph <file>", 1},
		{invalid, `tuple 0 at line 1 has unsupported relation "unknown"`, 1},
		{filepath.Join(dir, "absent.json"), "open graph:", 1},
	} {
		t.Run(tc.file, func(t *testing.T) {
			env := append(os.Environ(), "AXIOM_INTERNAL_TOKEN=", "AXIOM_AUTH_DISABLED=invalid", "AWS_RETRY_MODE=invalid", "BAML_LOG=off", "PORT=invalid")
			cmd := serverCommand(t.Context(), env, "validate-graph", tc.file)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err := cmd.Run()
			status := 0
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				status = exitErr.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			if status != tc.status {
				t.Fatalf("exit=%d stderr=%s", status, &stderr)
			}
			if tc.status == 0 {
				var summary map[string]any
				if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil {
					t.Fatal(err)
				}
				if _, ok := summary["warnings"].([]any); !ok || len(summary) != 5 {
					t.Fatal(summary)
				}
				if stderr.Len() != 0 {
					t.Fatalf("stderr=%s", &stderr)
				}
			} else if stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.message) {
				t.Fatalf("stdout=%s stderr=%s", &stdout, &stderr)
			}
		})
	}
	t.Run("startup parity", func(t *testing.T) {
		t.Setenv("LLM_PROVIDER", "ollama")
		t.Setenv("LLM_MODEL", "local-planner")
		t.Setenv("LLM_BASE_URL", "http://127.0.0.1:11434/v1")
		testGraphLoadParity(t)
	})
}

func testGraphLoadParity(t *testing.T) {
	t.Helper()
	const tuple = `[{"subject":"Topic","relation":"depends_on","object":"Base"}]`
	const limit = 8 * 1024 * 1024
	for _, tc := range []struct {
		name, suffix string
	}{
		{"at limit", ""},
		{"over limit", " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "curriculum.json")
			data := tuple + strings.Repeat(" ", limit-len(tuple)) + tc.suffix
			if err := os.WriteFile(path, []byte(data), 0600); err != nil { //nolint:gosec // Write a fixture in a fresh test directory.
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cli := serverCommand(ctx, graphProcessEnv(), "validate-graph", path)
			var stdout, stderr bytes.Buffer
			cli.Stdout, cli.Stderr = &stdout, &stderr
			cliErr := cli.Run()
			startupEnv := append(graphProcessEnv(),
				"GRAPH_FILE="+path, "LOG_LEVEL=info",
				"LLM_PROVIDER=aws-bedrock", "AWS_REGION=us-east-1", "AWS_MAX_ATTEMPTS=3", "AWS_RETRY_MODE=standard",
			)
			startup := serverCommand(ctx, startupEnv, "mcp")
			logs, startupErr := startup.CombinedOutput()
			if tc.suffix == "" {
				if cliErr != nil || startupErr != nil || stderr.Len() != 0 {
					t.Fatalf("CLI error=%v stderr=%q, startup error=%v logs=%s", cliErr, &stderr, startupErr, logs)
				}
				var summary struct{ Relations map[string]int }
				if err := json.Unmarshal(stdout.Bytes(), &summary); err != nil || !reflect.DeepEqual(summary.Relations, map[string]int{"depends_on": 1, "is_a": 0}) {
					t.Fatalf("CLI summary=%s, startup logs=%s", &stdout, logs)
				}
				if err := checkStartupGraph(logs, summary.Relations["depends_on"]); err != nil {
					t.Fatalf("%v, CLI summary=%s, startup logs=%s", err, &stdout, logs)
				}
				return
			}
			var cliExit, startupExit *exec.ExitError
			if !errors.As(cliErr, &cliExit) || cliExit.ExitCode() != 1 || !errors.As(startupErr, &startupExit) || startupExit.ExitCode() != 1 || stdout.Len() != 0 {
				t.Fatalf("CLI exit=%v output=%q error=%q, startup exit=%v logs=%s", cliErr, &stdout, &stderr, startupErr, logs)
			}
			var record struct {
				Message string `json:"msg"`
				Error   string `json:"error"`
			}
			if err := json.Unmarshal(logs, &record); err != nil || record.Message != "server.failed" || record.Error != "GRAPH_FILE: "+strings.TrimSpace(stderr.String()) || !strings.Contains(record.Error, "8388608 bytes") {
				t.Fatalf("CLI error=%q, startup logs=%s", &stderr, logs)
			}
		})
	}
}

func graphProcessEnv() []string {
	env := []string{"BAML_LOG=off"}
	for _, name := range []string{"BAML_LIBRARY_PATH", "BAML_LIBRARY_DISABLE_DOWNLOAD", "HOME", "XDG_CACHE_HOME", "TMPDIR"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func checkStartupGraph(logs []byte, tuples int) error {
	dec := json.NewDecoder(bytes.NewReader(logs))
	for {
		var record struct {
			Message string `json:"msg"`
			Source  string `json:"graph_source"`
			Tuples  int    `json:"graph_tuples"`
		}
		if err := dec.Decode(&record); err != nil {
			if err == io.EOF {
				return fmt.Errorf("missing server.started record")
			}
			return fmt.Errorf("decode startup log: %w", err)
		}
		if record.Message != "server.started" {
			continue
		}
		if record.Source != "file" || record.Tuples != tuples {
			return fmt.Errorf("startup graph source=%q tuples=%d, want file with %d tuples", record.Source, record.Tuples, tuples)
		}
		return nil
	}
}

func TestCheckStartupGraph(t *testing.T) {
	for _, tc := range []struct {
		name, log string
		wantOK    bool
	}{
		{"file with matching count", `{"msg":"server.started","graph_source":"file","graph_tuples":1}`, true},
		{"file with ten tuples", `{"msg":"server.started","graph_source":"file","graph_tuples":10}`, false},
		{"file with one hundred tuples", `{"msg":"server.started","graph_source":"file","graph_tuples":100}`, false},
		{"embedded graph", `{"msg":"server.started","graph_source":"embedded","graph_tuples":1}`, false},
		{"count in unrelated record", `{"msg":"server.connecting","graph_source":"file","graph_tuples":1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkStartupGraph([]byte(tc.log), 1); (err == nil) != tc.wantOK {
				t.Fatalf("checkStartupGraph error=%v, want success=%v", err, tc.wantOK)
			}
		})
	}
}
