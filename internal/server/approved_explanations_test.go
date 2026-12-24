//go:build linux || darwin

package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
)

// explained is what the tests compare for each topic of an answer. A field that is
// absent has no source, and links are only counted.
type explained struct {
	text, source string
	links        int
}

func explanations(t *testing.T, data []byte) map[string]explained {
	t.Helper()
	var answer struct {
		Items  []domain.PlanItem
		Topics []domain.StudyTopic
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatalf("%v in %s", err, data)
	}
	out := make(map[string]explained)
	for _, item := range answer.Items {
		out[item.Topic] = explained{item.Explanation, item.ExplanationSource, len(item.Resources)}
	}
	for _, topic := range answer.Topics {
		out[topic.Name] = explained{topic.Explanation, "", len(topic.Resources)}
	}
	return out
}

// Every topic of the example curriculum has a text here. Plans over JSON, the
// stream, a replay, the local tools and mcp-http have exactly these texts, and so
// have the study order and the next topics. None of them calls the model.
func TestApprovedExplanationsAreTheSameOnEveryServer(t *testing.T) {
	data, err := os.ReadFile("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	topics := plain.Topics("")
	entries := make([]map[string]any, len(topics))
	texts := make(map[string]string)
	var first, last []string // The topics that need no other, and those that no other needs.
	for i, topic := range topics {
		texts[topic.Name] = topic.Name + `: List<String> & "f(x)"  'y' \ می` + "\u200c" + `خواهم 👩` + "\u200d" + `💻`
		entries[i] = map[string]any{"topic": topic.Name, "explanation": texts[topic.Name]}
		if len(topic.Prerequisites) == 0 {
			first = append(first, topic.Name)
		}
		if len(topic.Dependents) == 0 {
			last = append(last, topic.Name)
		}
	}
	file, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(strings.NewReader(strings.TrimSuffix(string(file), "]") + "," + strings.TrimSpace(string(data))[1:]))
	if err != nil {
		t.Fatal(err)
	}

	limits := func(cfg *config.Config) { cfg.RateLimitMax = 100000 }
	planner := &mcpPlanner{next: madeUpLinks}
	quiet := slog.New(slog.DiscardHandler)
	cfg := defaultConfig(t)
	limits(&cfg)
	app := New(cfg, Dependencies{Graph: g, Planner: planner, Logger: quiet})
	fx := newMCPFixture(t)
	remote := fx.start(t, mcpOptions{graph: g, planner: planner, cfg: limits})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, "graph:read plan:generate")
	clientSide, serverSide := mcp.NewInMemoryTransports()
	running, err := mcpserver.New(cfg, g, planner, quiet, "test-version").Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = running.Close() })
	local, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })

	// ask returns the answers of all servers to one request.
	plans := 0
	ask := func(tool, path, body string) map[string][]byte {
		t.Helper()
		answers := make(map[string][]byte)
		key := map[string]string{}
		if tool == "generate_study_plan" {
			plans++
			key["Idempotency-Key"] = fmt.Sprintf("plan-%d", plans)
			_, first := call(t, app, http.MethodPost, path, body, key)
			answers["route"] = []byte(first)
			_, stream := call(t, app, http.MethodPost, path+"/stream", body, nil)
			_, frame, _ := strings.Cut(stream, "event: plan\ndata: ")
			line, _, _ := strings.Cut(frame, "\n")
			answers["stream"] = []byte(line)
		}
		response, again := call(t, app, http.MethodPost, path, body, key)
		if response.StatusCode != http.StatusOK || tool == "generate_study_plan" && response.Header.Get("Idempotent-Replayed") != "true" {
			t.Fatalf("%s %s: status %d, headers %v, body %s", path, body, response.StatusCode, response.Header, again)
		}
		answers["second answer of the route"] = []byte(again)
		result, err := local.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(body)})
		if err != nil || result.IsError {
			t.Fatalf("%s %s: %+v, error %v", tool, body, result, err)
		}
		answers["text of the local tool"] = []byte(result.Content[0].(*mcp.TextContent).Text)
		if answers["local tool"], err = json.Marshal(result.StructuredContent); err != nil {
			t.Fatal(err)
		}
		reply := toolCall(t, remote, token, tool, body)
		var envelope struct {
			Result struct {
				StructuredContent json.RawMessage `json:"structuredContent"`
			} `json:"result"`
		}
		if err := json.Unmarshal([]byte(reply.Body), &envelope); err != nil || reply.Status != http.StatusOK {
			t.Fatalf("remote status=%d body=%s err=%v", reply.Status, reply.Body, err)
		}
		answers["remote tool"] = envelope.Result.StructuredContent
		return answers
	}
	check := func(tool, path, body, source string, names []string) {
		t.Helper()
		want := make(map[string]explained)
		for _, name := range names {
			want[name] = explained{text: texts[name], source: source}
		}
		for server, answer := range ask(tool, path, body) {
			if got := explanations(t, answer); !maps.Equal(got, want) {
				t.Fatalf("%s for %s, %s:\n got %v\nwant %v", tool, body, server, got, want)
			}
		}
	}
	covered := make(map[string]bool)
	for _, topic := range last {
		names := append(g.GetPrerequisiteChain(topic), topic)
		for _, name := range names {
			covered[name] = true
		}
		quoted, err := json.Marshal(topic)
		if err != nil {
			t.Fatal(err)
		}
		check("generate_study_plan", "/api/v1/adaptive-plan", fmt.Sprintf(`{"failed_topics":[%s]}`, quoted), "approved", names)
		check("get_study_order", studyOrderPath, fmt.Sprintf(`{"target_topics":[%s]}`, quoted), "", names)
	}
	if len(covered) != 130 {
		t.Fatalf("the plans have %d topics, want all 130", len(covered))
	}
	check("get_next_topics", "/api/v1/topics/next", `{}`, "", first)
	if calls := planner.calls.Load(); calls != 0 {
		t.Errorf("%d calls to the model, want none", calls)
	}
}

// A request that has ended gets no plan and stores none, although no call to the
// model notices the end.
func TestEndedRequestWithoutCallStoresNoPlan(t *testing.T) {
	g, err := graph.Decode(strings.NewReader(`[{"subject":"Recursion","relation":"depends_on","object":"Functions"},{"topic":"Functions","explanation":"Approved"}]`))
	if err != nil {
		t.Fatal(err)
	}
	cfg := defaultConfig(t)
	cfg.RequestTimeout = -time.Nanosecond // A positive one ends only when its timer runs.
	planner := &mcpPlanner{}
	app := New(cfg, Dependencies{Graph: g, Planner: planner, Logger: slog.New(slog.DiscardHandler)})
	for range 2 {
		response, body := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", `{"failed_topics":["Functions"]}`, map[string]string{"Idempotency-Key": "ended"})
		if response.StatusCode != http.StatusGatewayTimeout || response.Header.Get("Idempotent-Replayed") != "" {
			t.Errorf("status %d, headers %v, body %s, want 504 without a stored plan", response.StatusCode, response.Header, body)
		}
	}
	if calls := planner.calls.Load(); calls != 0 {
		t.Errorf("%d calls to the model, want none", calls)
	}
}

// A stored plan keeps the text of the curriculum that it was made with.
func TestReplayAfterReloadKeepsTheOldExplanation(t *testing.T) {
	load := func(text string) *graph.Snapshot {
		path := filepath.Join(t.TempDir(), "graph.json")
		if err := os.WriteFile(path, []byte(`[{"subject":"Recursion","relation":"depends_on","object":"Functions"},{"topic":"Recursion","explanation":"`+text+`"}]`), 0o600); err != nil {
			t.Fatal(err)
		}
		snapshot, err := graph.LoadSnapshot(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	curriculum := graph.NewCurriculum(load("Old"))
	app := New(defaultConfig(t), Dependencies{Curriculum: curriculum, Planner: &mcpPlanner{next: madeUpLinks}, Logger: slog.New(slog.DiscardHandler)})
	check := func(key, want, replayed string) {
		t.Helper()
		response, body := call(t, app, http.MethodPost, "/api/v1/adaptive-plan", `{"failed_topics":["Recursion"]}`, map[string]string{"Idempotency-Key": key})
		if got := explanations(t, []byte(body))["Recursion"]; got != (explained{want, "approved", 0}) || response.Header.Get("Idempotent-Replayed") != replayed {
			t.Errorf("key %s: %+v, replayed %q, want %s and %q", key, got, response.Header.Get("Idempotent-Replayed"), want, replayed)
		}
	}
	check("first", "Old", "")
	if !curriculum.Publish(load("New")) {
		t.Fatal("the new curriculum is not published")
	}
	check("first", "Old", "true")
	check("second", "New", "")
}
