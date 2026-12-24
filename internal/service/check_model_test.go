package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

func TestHardestCall(t *testing.T) {
	const example = "../../examples/graphs/computer-science.json"
	general := config.DefaultPromptBudget()
	ollama, err := config.Load(func(key string) string {
		return map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": "ollama", "LLM_MODEL": "m"}[key]
	})
	if err != nil {
		t.Fatal(err)
	}
	small := general
	small.MaxTopicBytes = 100
	builtin := graph.NewInMemoryGraph()
	approve := func(except string) *graph.InMemoryGraph {
		t.Helper()
		var entries []string
		for _, tuple := range builtin.All() {
			entries = append(entries, fmt.Sprintf(`{"subject":%q,"relation":%q,"object":%q}`, tuple.Subject, tuple.Relation, tuple.Object))
		}
		for _, topic := range builtin.Topics("") {
			if topic.Name != except {
				entries = append(entries, fmt.Sprintf(`{"topic":%q,"explanation":"E"}`, topic.Name))
			}
		}
		g, err := graph.Decode(strings.NewReader("[" + strings.Join(entries, ",") + "]"))
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	computing, err := graph.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	tie, err := graph.Decode(strings.NewReader(`[{"subject":"C","relation":"depends_on","object":"D"},{"subject":"A","relation":"depends_on","object":"B"}]`))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		graph  *graph.InMemoryGraph
		budget config.PromptBudget
		topic  string
		asked  int
		fails  bool
	}{
		{name: "built-in curriculum", graph: builtin, budget: general, topic: "Design Patterns", asked: 7},
		{name: "example curriculum", graph: computing, budget: general, topic: "Topological Sorting", asked: 11},
		{name: "example curriculum with Ollama", graph: computing, budget: ollama.PromptBudget, topic: "SQL", asked: 7},
		{name: "one topic without an approved text", graph: approve("Design Patterns"), budget: general, topic: "Design Patterns"},
		{name: "the same prompt size", graph: tie, budget: general, topic: "A", asked: 1},
		{name: "every text is approved", graph: approve(""), budget: general},
		{name: "no topic fits", graph: builtin, budget: small, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent []TopicRequest
			svc := NewReasoningService(tc.graph, plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
				sent = append(sent, r)
				return []domain.PlanItem{{Topic: r.Topic, Explanation: "E"}}, nil
			}), Options{PromptBudget: tc.budget, LLMTimeout: ollama.LLMTimeout, MaxFailedTopics: 10, MaxRetriesPerPlan: 1})
			call, err := svc.HardestCall(t.Context())
			var budget *PromptBudgetError
			if errors.As(err, &budget) != tc.fails || !tc.fails && err != nil || (call == nil) != (tc.topic == "") {
				t.Fatalf("call = %v, error = %v", call, err)
			}
			if call == nil {
				return
			}
			check, err := call.CheckCall(t.Context())
			if err != nil || check.Topic != tc.topic || check.Asked != tc.asked || check.Missing == nil || *check.Missing != tc.asked || check.Outcome != "ok" {
				t.Errorf("check = %+v, error = %v, want %s with %d prerequisites", check, err, tc.topic, tc.asked)
			}
			// A plan for this topic sends the same call.
			if _, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{tc.topic}}); err != nil {
				t.Fatal(err)
			}
			if len(sent) != 2 || fmt.Sprint(sent[0]) != fmt.Sprint(sent[1]) || sent[0].VARKProfile != "" {
				t.Errorf("calls = %+v", sent)
			}
		})
	}
}
