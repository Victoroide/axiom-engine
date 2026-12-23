package llm

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
)

// The curriculum graph provides the order and the prerequisites of a plan, so
// the response must not depend on what a reply says about either of them.
func TestPlanResponseIgnoresOrderFieldsInReply(t *testing.T) {
	const resource = `"resources":[{"title":"Guide","url":"https://example.com/guide","resource_type":"video"}]}`
	const bare = `{"items":[` +
		`{"topic":"Polymorphism","explanation":"Dispatch by type.",` + resource + `,` +
		`{"topic":"Inheritance","explanation":"Share behavior.",` + resource + `,` +
		`{"topic":"Classes","explanation":"Describe objects.",` + resource + `]}`
	withFields := strings.NewReplacer(
		`"Polymorphism",`, `"Polymorphism","priority":1,"prerequisite_chain":[],`,
		`"Inheritance",`, `"Inheritance","priority":99,"prerequisite_chain":["Polymorphism"],`,
		`"Classes",`, `"Classes","priority":99,"prerequisite_chain":["Unknown"],`,
	).Replace(bare)
	const want = `{"student_id":"student-42","course_id":"cs101","items":[` +
		`{"topic":"Classes","priority":1,"prerequisite_chain":["Variables","Objects"],"explanation":"Describe objects.",` + resource + `,` +
		`{"topic":"Inheritance","priority":2,"prerequisite_chain":["Variables","Objects","Classes"],"explanation":"Share behavior.",` + resource + `,` +
		`{"topic":"Polymorphism","priority":3,"prerequisite_chain":["Variables","Objects","Classes","Inheritance"],"explanation":"Dispatch by type.",` + resource +
		`],"_meta":{"subgraph_tuples":8,"topics_processed":1,"items_generated":3,"items_after_validation":3,"items_dropped":0,"prerequisites_missing":2,"llm_latency_ms":0,"total_latency_ms":0}}`
	latency := regexp.MustCompile(`("(llm|total)_latency_ms":)[0-9]+`)
	for _, reply := range []struct{ name, text string }{{"with fields", withFields}, {"without fields", bare}} {
		t.Run(reply.name, func(t *testing.T) {
			f := newProviderFixture(t, "openai", "ok")
			f.setEditReply(func(completion map[string]any) {
				choice := completion["choices"].([]any)[0].(map[string]any)
				choice["message"].(map[string]any)["content"] = reply.text
			})
			cfg, err := config.Load(func(key string) string { return map[string]string{"AXIOM_AUTH_DISABLED": "true"}[key] })
			if err != nil {
				t.Fatal(err)
			}
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: New(f.settings), Logger: slog.New(slog.DiscardHandler)})
			post := func(path string) string {
				body := `{"student_id":"student-42","course_id":"cs101","failed_topics":["Polymorphism"],"vark_profile":"visual"}`
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req, fiber.TestConfig{Timeout: 30 * time.Second, FailOnTimeout: true})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				data, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: HTTP %d, error %v, body %s", path, resp.StatusCode, err, data)
				}
				// The number of keepalive comments depends on the time.
				return latency.ReplaceAllString(strings.ReplaceAll(string(data), ": keepalive\n\n", ""), "${1}0")
			}
			if got := post("/api/v1/adaptive-plan"); got != want {
				t.Errorf("JSON response = %s\nwant %s", got, want)
			}
			wantStream := "event: topic\ndata: {\"topic\":\"Polymorphism\",\"index\":0,\"items_generated\":3}\n\nevent: plan\ndata: " + want + "\n\n"
			if got := post("/api/v1/adaptive-plan/stream"); got != wantStream {
				t.Errorf("SSE response = %q\nwant %q", got, wantStream)
			}
			for _, request := range f.capturedRequests() {
				if strings.Contains(request.body, "priority") || strings.Contains(request.body, "prerequisite_chain") {
					t.Error("the prompt asks for a field that the graph provides")
				}
			}
		})
	}
}

// The service numbers the items itself, so nothing that a reply says or leaves
// out about priority may cost an item. The same holds for small JSON flaws,
// which the native client repairs.
func TestReplyKeepsEveryItem(t *testing.T) {
	const bare = `{"items":[{"topic":"Functions","explanation":"Basics.","resources":[]},` +
		`{"topic":"Recursion","explanation":"Next.","resources":[]}]}`
	withPriority := func(first string) string {
		return strings.NewReplacer(
			`"Functions",`, `"Functions",`+first+`"prerequisite_chain":[],`,
			`"Recursion",`, `"Recursion","priority":2,"prerequisite_chain":["Functions"],`,
		).Replace(bare)
	}
	for _, tc := range []struct{ name, text, explanation string }{
		{"number as priority", withPriority(`"priority":1,`), "Basics."},
		{"no priority", withPriority(""), "Basics."},
		{"null as priority", withPriority(`"priority":null,`), "Basics."},
		{"word as priority", withPriority(`"priority":"high",`), "Basics."},
		{"neither field", bare, "Basics."},
		{"raw line break", strings.Replace(bare, "Basics.", "Ba\nsics.", 1), "Ba\nsics."},
		{"trailing comma", strings.Replace(bare, "}]}", "},]}", 1), "Basics."},
		{"unescaped quotes", strings.Replace(bare, "Basics.", `The "call".`, 1), `The "call".`},
		{"last brace missing", strings.TrimSuffix(bare, "}"), "Basics."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderFixture(t, "openai", "ok")
			f.setEditReply(func(completion map[string]any) {
				choice := completion["choices"].([]any)[0].(map[string]any)
				choice["message"].(map[string]any)["content"] = tc.text
			})
			items, err := New(f.settings).GenerateTopic(t.Context(), topicRequest())
			if err != nil || len(items) != 2 {
				t.Fatalf("items = %+v, error = %v, want 2 items", items, err)
			}
			if items[0].Topic != "Functions" || items[0].Explanation != tc.explanation || items[1].Topic != "Recursion" || items[1].Explanation != "Next." {
				t.Fatalf("items = %+v", items)
			}
		})
	}
}

// The graph lines end a few steps from the failed topic, but the order holds
// every prerequisite. No sentence may forbid the entries that only the order has.
func TestPromptAllowsEveryPrerequisiteOfTheOrder(t *testing.T) {
	chain := []string{"Closures", "Functions", "Expressions", "Operators", "Values", "Symbols"}
	edges := make([]domain.GraphTuple, len(chain)-1)
	for i := range edges {
		edges[i] = domain.GraphTuple{Subject: chain[i], Relation: "depends_on", Object: chain[i+1]}
	}
	baseURL, bodies := promptFixtureEndpoint(t, "openai", chain[0])
	planner := New(config.LLM{Provider: "openai", Model: "gpt-4.1-mini", BaseURL: baseURL, APIKey: "fixture-key"})
	req := domain.AdaptivePlanRequest{FailedTopics: chain[:1], VARKProfile: "visual"}
	if _, err := generatePromptFixture(t, planner, config.DefaultPromptBudget(), edges, req); err != nil {
		t.Fatal(err)
	}
	got := bodies()
	if len(got) != 1 {
		t.Fatalf("requests = %d, want 1", len(got))
	}
	text := fixturePromptText(t, "openai", got[0], config.PlannerOutputTokens)
	graphLines, rest, _ := strings.Cut(text, "PREREQUISITE ORDER (")
	order, rules, found := strings.Cut(rest, "TARGET FAILED TOPIC: "+chain[0])
	if !found {
		t.Fatalf("prompt has no order followed by the target topic:\n%s", text)
	}
	onlyInOrder := 0
	for _, prerequisite := range chain[1:] {
		if !strings.Contains(order, ". "+prerequisite+"\n") {
			t.Errorf("order does not name %q", prerequisite)
		}
		if !strings.Contains(graphLines, prerequisite) {
			onlyInOrder++
		}
	}
	if onlyInOrder == 0 {
		t.Fatal("the graph lines name the whole order, so the fixture shows nothing")
	}
	for _, allowed := range []string{
		"Every topic MUST be the target topic or from the prerequisite order.",
		"Must be the target topic or from the prerequisite order",
	} {
		if !strings.Contains(rules, allowed) {
			t.Errorf("prompt lacks %q", allowed)
		}
	}
	for line := range strings.Lines(text) {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "must") && strings.Contains(lower, "knowledge graph") && !strings.Contains(lower, "prerequisite order") {
			t.Errorf("sentence allows only the graph lines: %s", line)
		}
	}
}
