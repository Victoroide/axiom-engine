package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var promptEntry = regexp.MustCompile(`(?m)^\s*\d+\. (.+?)\s*$`)

// checkedModel answers with an entry for each listed prerequisite and the topic,
// unless reply changes the status, the content or the finish reason.
func checkedModel(t *testing.T, reply func(names []string) (status int, content, finish string)) (settings map[string]string, calls *atomic.Int64) {
	t.Helper()
	calls = &atomic.Int64{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if want := "axiom-engine/" + buildVersion(); r.UserAgent() != want {
			t.Errorf("User-Agent = %q, want %q", r.UserAgent(), want)
		}
		var body struct {
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 1 {
			t.Errorf("messages = %d, error = %v", len(body.Messages), err)
			return
		}
		var prompt string
		var parts []struct{ Text string }
		if json.Unmarshal(body.Messages[0].Content, &parts) == nil {
			prompt = parts[0].Text
		} else if err := json.Unmarshal(body.Messages[0].Content, &prompt); err != nil {
			t.Error(err)
		}
		_, list, _ := strings.Cut(prompt, "PREREQUISITE ORDER")
		list, rest, _ := strings.Cut(list, "TARGET FAILED TOPIC: ")
		names := []string{}
		for _, entry := range promptEntry.FindAllStringSubmatch(list, -1) {
			names = append(names, entry[1])
		}
		topic, _, _ := strings.Cut(rest, "\n")
		status, content, finish := reply(append(names, strings.TrimSpace(topic)))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status != http.StatusOK {
			_, _ = io.WriteString(w, `{"error":{"message":"private text of the provider"}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "x", "object": "chat.completion", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "finish_reason": finish, "message": map[string]string{"role": "assistant", "content": content}}}, "usage": map[string]int{"prompt_tokens": 17, "completion_tokens": 23, "total_tokens": 40}})
	}))
	t.Cleanup(backend.Close)
	return map[string]string{"LLM_PROVIDER": "openai-generic", "LLM_MODEL": "m", "LLM_BASE_URL": backend.URL + "/v1", "LLM_API_KEY": "secret-key-of-the-operator", "GRAPH_FILE": "", "GRAPH_RELOAD_ENABLED": ""}, calls
}

func planItems(t *testing.T, names ...string) string {
	t.Helper()
	items := make([]map[string]any, len(names))
	for i, name := range names {
		items[i] = map[string]any{"topic": name, "priority": i + 1, "prerequisite_chain": []string{}, "explanation": "Private text of the model.", "resources": []any{}}
	}
	encoded, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func checkModel(t *testing.T, settings map[string]string, args ...string) (line, logs string, code int) {
	t.Helper()
	for key, value := range settings {
		t.Setenv(key, value)
	}
	return runEntryPoint(t, append([]string{"check-model"}, args...)...)
}

func TestCheckModelDescribesOneCall(t *testing.T) {
	const cut = `{"items":[{"topic":"Functions","priority":1,"prerequisite_chain":[],"explanation":"A","resources":[]},{"topic":"Rec`
	fixed := func(status int, content, finish string) func([]string) (int, string, string) {
		return func([]string) (int, string, string) { return status, content, finish }
	}
	for _, tc := range []struct {
		name, want string // The start of the line, up to the provider.
		reply      func(names []string) (int, string, string)
		timeout    string
		graph      string
	}{
		{name: "model was shut down", want: `{"outcome":"rejected","status":404,`, reply: fixed(404, "", "")},
		{name: "wrong key", want: `{"outcome":"rejected","status":401,`, reply: fixed(401, "", "")},
		{name: "template refuses the message", want: `{"outcome":"unavailable","status":500,`, reply: fixed(500, "", "")},
		{name: "reply cut by the limit", want: `{"outcome":"invalid_output","reason":"token_limit",`, reply: fixed(200, cut, "length")},
		// A plan would use this reply, because only the entry that it does not need is cut.
		{name: "cut after every needed entry", want: `{"outcome":"invalid_output","reason":"token_limit",`, reply: func(names []string) (int, string, string) {
			return 200, planItems(t, append(names, "Another Topic")...), "length"
		}},
		{name: "reasoning used up the limit", want: `{"outcome":"invalid_output","reason":"token_limit",`, reply: fixed(200, "", "length")},
		{name: "answer too late", want: `{"outcome":"deadline",`, timeout: "300ms", reply: func([]string) (int, string, string) {
			time.Sleep(time.Second)
			return 200, "", "stop"
		}},
		{name: "reply without the topic", want: `{"outcome":"invalid_output","reason":"missing_topic",`, reply: func(names []string) (int, string, string) {
			return 200, planItems(t, names[:len(names)-1]...), "stop"
		}},
		{name: "two prerequisites left out", want: `{"outcome":"ok",`, reply: func(names []string) (int, string, string) {
			return 200, planItems(t, names[2:]...), "stop"
		}},
		{name: "topic with an approved text", want: `{"outcome":"ok",`, graph: `[{"subject":"A","relation":"depends_on","object":"B"},{"topic":"A","explanation":"E"}]`, reply: func([]string) (int, string, string) {
			return 200, planItems(t, "B"), "stop"
		}},
		{name: "good reply", want: `{"outcome":"ok",`, reply: func(names []string) (int, string, string) {
			return 200, planItems(t, names...), "stop"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings, calls := checkedModel(t, tc.reply)
			settings["LLM_TIMEOUT"] = tc.timeout
			if tc.graph != "" {
				settings["GRAPH_FILE"] = filepath.Join(t.TempDir(), "graph.json")
				if err := os.WriteFile(settings["GRAPH_FILE"], []byte(tc.graph), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			line, logs, code := checkModel(t, settings)
			ok := strings.Contains(tc.want, `"ok"`)
			if (code == 0) != ok || code > 1 || calls.Load() != 1 {
				t.Errorf("exit code = %d, calls = %d; %s", code, calls.Load(), logs)
			}
			if !strings.HasPrefix(line, tc.want+`"provider":"openai-generic","model":"m","topic":"`) || strings.Count(line, "\n") != 1 {
				t.Fatalf("line = %q, want %s", line, tc.want)
			}
			var got, failed map[string]any
			if err := json.Unmarshal([]byte(line), &got); err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"secret-key", "127.0.0.1", "rivate text"} {
				if strings.Contains(line, private) {
					t.Errorf("line has %q: %s", private, line)
				}
			}
			wantTimeout, wantTokens, wantMissing := 45.0, any(23.0), any(nil)
			switch tc.name {
			case "answer too late":
				wantTimeout, wantTokens = 0.3, nil
			case "good reply", "topic with an approved text":
				wantMissing = 0.0
			case "two prerequisites left out":
				wantMissing = 2.0
			}
			if got["status"] != nil {
				wantTokens = nil
			}
			if got["llm_timeout_seconds"] != wantTimeout || got["output_tokens"] != wantTokens || got["prerequisites_missing"] != wantMissing || got["llm_max_output_tokens"] != 4096.0 {
				t.Errorf("line = %s", line)
			}
			for record := range strings.Lines(logs) {
				if strings.Contains(record, `"planner.failed"`) {
					if err := json.Unmarshal([]byte(record), &failed); err != nil {
						t.Fatal(err)
					}
				}
			}
			if (failed == nil) != (ok || got["reason"] == "missing_topic") || strings.Contains(logs, "server.failed") {
				t.Errorf("logs = %s", logs)
			}
			for _, field := range []string{"outcome", "reason", "exception", "status", "topic"} {
				if failed != nil && failed[field] != got[field] {
					t.Errorf("%s = %v, planner.failed has %v", field, got[field], failed[field])
				}
			}
		})
	}
}

// Without its line, the command must still say why it ends with exit code 1.
func TestCheckModelReportsALineThatIsLost(t *testing.T) {
	settings, calls := checkedModel(t, func([]string) (int, string, string) { return 400, "", "" })
	env := append(os.Environ(), "BAML_LOG=off")
	for key, value := range settings {
		env = append(env, key+"="+value)
	}
	readOnly, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = readOnly.Close() }()
	var logs bytes.Buffer
	cmd := serverCommand(t.Context(), env, "check-model")
	cmd.Stdout, cmd.Stderr = readOnly, &logs
	if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 1 || calls.Load() != 1 {
		t.Errorf("error = %v, calls = %d", err, calls.Load())
	}
	if !strings.Contains(logs.String(), `"msg":"server.failed"`) || strings.Contains(logs.String(), "rivate text") {
		t.Errorf("logs = %s", logs.String())
	}
}

func TestCheckModelWithoutACall(t *testing.T) {
	const edge = `[{"subject":"Recursion","relation":"depends_on","object":"Functions"}`
	// The broken file has an unknown relation.
	broken := strings.Replace(edge, "depends_on", "needs", 1) + "]"
	path := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	_, validation, code := runEntryPoint(t, "validate-graph", path)
	if code != 1 || validation == "" {
		t.Fatalf("validate-graph: exit code = %d, error = %q", code, validation)
	}
	for _, tc := range []struct {
		name, graph, args, line, log string
		settings                     map[string]string
	}{
		{name: "every text is approved", graph: edge + `,{"topic":"Recursion","explanation":"E"},{"topic":"Functions","explanation":"E"}]`, line: `{"outcome":"not_needed"}` + "\n"},
		{name: "broken curriculum", graph: broken, log: strings.TrimSpace(validation)},
		{name: "wrong setting", settings: map[string]string{"LLM_PROVIDER": "nobody"}, log: "LLM_PROVIDER must be"},
		{name: "no topic fits", settings: map[string]string{"LLM_MAX_TOPIC_INPUT_BYTES": "3094"}, log: "exceeds the prompt budget"},
		{name: "argument", args: "Recursion", log: "usage: axiom-server check-model"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings, calls := checkedModel(t, func([]string) (int, string, string) { return 200, "", "stop" })
			if tc.graph != "" {
				settings["GRAPH_FILE"] = filepath.Join(t.TempDir(), "graph.json")
				if err := os.WriteFile(settings["GRAPH_FILE"], []byte(tc.graph), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			maps.Copy(settings, tc.settings)
			line, logs, code := checkModel(t, settings, strings.Fields(tc.args)...)
			if line != tc.line || (code == 0) != (tc.line != "") || calls.Load() != 0 {
				t.Errorf("line = %q, exit code = %d, calls = %d", line, code, calls.Load())
			}
			var record struct{ Msg, Error string }
			if tc.log == "" {
				if logs != "" {
					t.Errorf("logs = %s", logs)
				}
			} else if err := json.Unmarshal([]byte(logs), &record); err != nil || record.Msg != "server.failed" || !strings.Contains(record.Error, tc.log) {
				t.Errorf("logs = %s, error = %v, want %q", logs, err, tc.log)
			}
		})
	}
}
