package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// partPlanner records every request and answers it with reply, or completely.
type partPlanner struct {
	mu       sync.Mutex
	requests []TopicRequest
	reply    func(call int, r TopicRequest) ([]domain.PlanItem, error)
}

func (p *partPlanner) GenerateTopic(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, r)
	if p.reply != nil {
		return p.reply(len(p.requests), r)
	}
	return completeReply(r), nil
}

func (p *partPlanner) requireNoCall(t *testing.T, err error) {
	t.Helper()
	requirePromptRejection(t, err, 0)
	if len(p.requests) != 0 {
		t.Fatalf("%d calls for a refused plan", len(p.requests))
	}
}

func completeReply(r TopicRequest) []domain.PlanItem {
	return planItems(append(slices.Clone(r.PrerequisiteOrder), r.Topic)...)
}

func planItems(topics ...string) []domain.PlanItem {
	items := make([]domain.PlanItem, len(topics))
	for i, topic := range topics {
		items[i] = domain.PlanItem{Topic: topic, Explanation: "Why " + topic}
	}
	return items
}

func exampleCurriculum(t *testing.T) *graph.InMemoryGraph {
	t.Helper()
	g, err := graph.Load("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func longTopicService(g *graph.InMemoryGraph, planner Planner, opts Options) *ReasoningService {
	opts.MaxFailedTopics, opts.LLMTimeout = 10, 5*time.Second
	return NewReasoningService(g, planner, opts)
}

func itemTopics(items []domain.PlanItem) []string {
	topics := make([]string, len(items))
	for i, item := range items {
		topics[i] = item.Topic
	}
	return topics
}

// requireParts checks that the calls ask for every prerequisite once, in short
// lists, and that the relations of each call name all of its topics.
func requireParts(t *testing.T, requests []TopicRequest, topic string, want []string, longest int) {
	t.Helper()
	var asked []string
	for _, r := range requests {
		if r.Topic != topic || len(r.PrerequisiteOrder) > longest {
			t.Fatalf("call for %q with %d prerequisites, want %q with at most %d", r.Topic, len(r.PrerequisiteOrder), topic, longest)
		}
		named := make(map[string]bool)
		for _, tuple := range r.GraphContext {
			named[tuple.Subject], named[tuple.Object] = true, true
			own := append(slices.Clone(r.PrerequisiteOrder), topic)
			if !slices.Contains(own, tuple.Subject) && !slices.Contains(own, tuple.Object) {
				t.Errorf("%s: relation %v belongs to another call", topic, tuple)
			}
		}
		for _, name := range append(slices.Clone(r.PrerequisiteOrder), topic) {
			if !named[name] {
				t.Errorf("%s: no relation of the call names %q", topic, name)
			}
		}
		asked = append(asked, r.PrerequisiteOrder...)
	}
	slices.Sort(asked)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(asked, want) {
		t.Fatalf("%s: asked for %v, want %v", topic, asked, want)
	}
}

func TestEveryExampleTopicGetsPlan(t *testing.T) {
	g := exampleCurriculum(t)
	calls := make(map[int]int)
	for _, topic := range g.Topics("") {
		planner := &partPlanner{}
		out, err := longTopicService(g, planner, Options{}).GeneratePlan(t.Context(), request(topic.Name))
		if err != nil {
			t.Fatalf("%s: %v", topic.Name, err)
		}
		chain := g.GetPrerequisiteChain(topic.Name)
		if got := itemTopics(out.Items); !slices.Equal(got, append(slices.Clone(chain), topic.Name)) || out.Meta.PrerequisitesMissing != 0 {
			t.Fatalf("%s: items = %v, missing = %d", topic.Name, got, out.Meta.PrerequisitesMissing)
		}
		calls[len(planner.requests)]++
		if len(chain) > config.DefaultPromptBudget().MaxPrerequisites {
			requireParts(t, planner.requests, topic.Name, chain, 7)
			continue
		}
		// A topic within the limits is asked exactly as before.
		want := []TopicRequest{{GraphContext: g.GetLocalSubgraph([]string{topic.Name}, 2), Topic: topic.Name, PrerequisiteOrder: chain, VARKProfile: "visual"}}
		if !reflect.DeepEqual(planner.requests, want) {
			t.Fatalf("%s: requests = %+v, want %+v", topic.Name, planner.requests, want)
		}
	}
	if want := map[int]int{1: 113, 2: 5, 3: 10, 4: 2}; !reflect.DeepEqual(calls, want) {
		t.Errorf("topics by number of calls = %v, want %v", calls, want)
	}
}

// With Ollama, no call asks for a long list. A limit that the operator sets wins.
func TestExampleTopicsWithOllama(t *testing.T) {
	g := exampleCurriculum(t)
	// The example topics with exactly 12 prerequisites exceed the byte limit of Ollama.
	for set, want := range map[string]struct{ longest, calls int }{"": {7, 197}, "12": {11, 171}} {
		env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": "ollama", "LLM_MODEL": "mistral:v0.3", "LLM_MAX_PREREQUISITES": set}
		cfg, err := config.Load(func(key string) string { return env[key] })
		if err != nil {
			t.Fatal(err)
		}
		longest, calls := 0, 0
		for _, topic := range g.Topics("") {
			planner := &partPlanner{}
			out, err := longTopicService(g, planner, Options{PromptBudget: cfg.PromptBudget}).GeneratePlan(t.Context(), request(topic.Name))
			if err != nil || len(out.Items) != len(g.GetPrerequisiteChain(topic.Name))+1 {
				t.Fatalf("%s: %d items, error = %v", topic.Name, len(out.Items), err)
			}
			calls += len(planner.requests)
			for _, r := range planner.requests {
				longest = max(longest, len(r.PrerequisiteOrder))
			}
		}
		if longest != want.longest || calls != want.calls {
			t.Errorf("LLM_MAX_PREREQUISITES=%q: %d calls with up to %d prerequisites, want %+v", set, calls, longest, want)
		}
	}
}

func TestLongTopicWithMasteredTopics(t *testing.T) {
	g := exampleCurriculum(t)
	chain := g.GetPrerequisiteChain("HTTPS")
	for _, mastered := range []int{5, 6} {
		planner := &partPlanner{}
		req := request("HTTPS")
		req.MasteredTopics = chain[:mastered]
		out, err := longTopicService(g, planner, Options{}).GeneratePlan(t.Context(), req)
		if err != nil || len(out.Items) != 19-mastered || out.Meta.ItemsSkippedMastered != mastered {
			t.Fatalf("%d mastered: items = %d, meta = %+v, error = %v", mastered, len(out.Items), out.Meta, err)
		}
		longest, calls := 7, 2
		if mastered == 6 {
			longest, calls = 12, 1
		}
		if len(planner.requests) != calls {
			t.Fatalf("%d mastered: %d calls, want %d", mastered, len(planner.requests), calls)
		}
		if calls > 1 {
			requireParts(t, planner.requests, "HTTPS", chain[mastered:], longest)
		}
	}
}

func TestLongTopicKeepsLowerPrerequisiteLimit(t *testing.T) {
	g := exampleCurriculum(t)
	budget := config.DefaultPromptBudget()
	budget.MaxPrerequisites = 3
	planner := &partPlanner{}
	if _, err := longTopicService(g, planner, Options{PromptBudget: budget}).GeneratePlan(t.Context(), request("HTTPS")); err != nil {
		t.Fatal(err)
	}
	requireParts(t, planner.requests, "HTTPS", g.GetPrerequisiteChain("HTTPS"), 3)
}

// A prerequisite that an earlier topic of the plan asks for is not paid twice.
func TestLongTopicsShareCalls(t *testing.T) {
	g := exampleCurriculum(t)
	planner := &partPlanner{}
	out, err := longTopicService(g, planner, Options{}).GeneratePlan(t.Context(), request("HTTPS", "TLS"))
	if err != nil {
		t.Fatal(err)
	}
	asked := make(map[string]bool)
	for _, r := range planner.requests {
		for _, name := range r.PrerequisiteOrder {
			if asked[name] {
				t.Errorf("%q was asked for twice", name)
			}
			asked[name] = true
		}
	}
	if len(planner.requests) != 4 || out.Meta.PrerequisitesMissing != 0 || out.Meta.TopicsProcessed != 2 {
		t.Fatalf("calls = %d, meta = %+v", len(planner.requests), out.Meta)
	}
}

func chainCurriculum(t *testing.T, length int) *graph.InMemoryGraph {
	t.Helper()
	var b strings.Builder
	for i := range length {
		fmt.Fprintf(&b, `,{"subject":"T%03d","relation":"depends_on","object":"T%03d"}`, i, i+1)
	}
	g, err := graph.Decode(strings.NewReader("[" + b.String()[1:] + "]"))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// A plan makes no more first calls than it could with MAX_FAILED_TOPICS topics.
func TestLongTopicCallLimit(t *testing.T) {
	for length, calls := range map[int]int{12: 1, 13: 2, 70: 10, 71: 0} {
		planner := &partPlanner{}
		_, err := longTopicService(chainCurriculum(t, length), planner, Options{}).GeneratePlan(t.Context(), request("T000"))
		if calls == 0 {
			planner.requireNoCall(t, err)
		} else if err != nil || len(planner.requests) != calls {
			t.Fatalf("%d prerequisites: %d calls, error = %v", length, len(planner.requests), err)
		}
	}
}

// All calls of divided topics count against the limit, also before short topics.
func TestLongTopicBesideShortTopics(t *testing.T) {
	g := chainCurriculum(t, 13)
	topics := []string{"T000", "T005", "T006", "T007", "T008", "T009", "T010", "T011", "T012", "T013"}
	for count, calls := range map[int]int{9: 10, 10: 0} {
		planner := &partPlanner{}
		_, err := longTopicService(g, planner, Options{}).GeneratePlan(t.Context(), request(topics[:count]...))
		if calls == 0 {
			planner.requireNoCall(t, err)
		} else if err != nil || len(planner.requests) != calls {
			t.Fatalf("%d topics: %d calls, error = %v", count, len(planner.requests), err)
		}
	}
}

// The item of the topic itself comes from the call with its nearest prerequisites.
func TestLongTopicExplainedWithNearestPrerequisites(t *testing.T) {
	planner := &partPlanner{reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
		items := completeReply(r)
		items[len(items)-1].Explanation = "after " + r.PrerequisiteOrder[len(r.PrerequisiteOrder)-1]
		return items, nil
	}}
	out, err := longTopicService(chainCurriculum(t, 13), planner, Options{}).GeneratePlan(t.Context(), request("T000"))
	if err != nil || out.Items[len(out.Items)-1].Explanation != "after T001" {
		t.Fatalf("items = %+v, error = %v", out.Items, err)
	}
}

// A model with a small context gets only the relations that a call needs.
func TestTopicWithLargeNeighborhood(t *testing.T) {
	g := exampleCurriculum(t)
	budget := config.DefaultPromptBudget()
	budget.MaxTopicBytes = 4480
	divided := 0
	for _, topic := range g.Topics("") {
		planner := &partPlanner{}
		out, err := longTopicService(g, planner, Options{PromptBudget: budget}).GeneratePlan(t.Context(), request(topic.Name))
		if err != nil {
			t.Fatalf("%s: %v", topic.Name, err)
		}
		chain := g.GetPrerequisiteChain(topic.Name)
		if len(out.Items) != len(chain)+1 {
			t.Errorf("%s: %d items", topic.Name, len(out.Items))
		}
		if reflect.DeepEqual(planner.requests[0].GraphContext, g.GetLocalSubgraph([]string{topic.Name}, 2)) {
			continue
		}
		divided++
		requireParts(t, planner.requests, topic.Name, chain, 7)
	}
	if divided != 48 {
		t.Errorf("%d topics with smaller calls, want 48", divided)
	}
}

// A topic without prerequisites keeps the relations to its direct neighbors, also
// beside a topic that makes the shared neighborhood too large.
func TestRootTopicWithLargeNeighborhood(t *testing.T) {
	g := exampleCurriculum(t)
	budget := config.DefaultPromptBudget()
	budget.MaxTopicBytes = 4480
	planner := &partPlanner{}
	if _, err := longTopicService(g, planner, Options{PromptBudget: budget}).GeneratePlan(t.Context(), request("Number Systems", "Variables")); err != nil {
		t.Fatal(err)
	}
	for _, r := range planner.requests {
		if want := g.GetLocalSubgraph([]string{r.Topic}, 0); len(r.PrerequisiteOrder) != 0 || !reflect.DeepEqual(r.GraphContext, want) {
			t.Errorf("%s: prerequisites = %v, relations = %v, want %v", r.Topic, r.PrerequisiteOrder, r.GraphContext, want)
		}
	}
	if len(planner.requests) != 2 {
		t.Errorf("%d calls, want 2", len(planner.requests))
	}
}

func TestLongTopicReplies(t *testing.T) {
	g := exampleCurriculum(t)
	chain := g.GetPrerequisiteChain("HTTPS")
	hasTarget := func(r TopicRequest) bool { return slices.Contains(r.PrerequisiteOrder, chain[len(chain)-1]) }
	for _, tc := range []struct {
		name    string
		retries int
		reply   func(call int, r TopicRequest) ([]domain.PlanItem, error)
		calls   int
		missing int
		wantErr error
	}{
		{name: "earlier prerequisites without the topic", calls: 3, reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
			if hasTarget(r) {
				return completeReply(r), nil
			}
			return planItems(r.PrerequisiteOrder...), nil
		}},
		{name: "earlier prerequisites with gaps", calls: 3, missing: 10, reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
			if hasTarget(r) {
				return completeReply(r), nil
			}
			return planItems(r.PrerequisiteOrder[0]), nil
		}},
		{name: "earlier prerequisites without any item", calls: 3, wantErr: ErrInvalidOutput, reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
			if hasTarget(r) {
				return completeReply(r), nil
			}
			return planItems(r.Topic), nil
		}},
		{name: "nearest prerequisites without the topic", calls: 3, wantErr: ErrInvalidOutput, reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
			return planItems(r.PrerequisiteOrder...), nil
		}},
		{name: "nearest prerequisites, and the topic at the second try", calls: 4, retries: 1, reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
			return planItems(r.PrerequisiteOrder...), nil // only a topic in the list gets an item
		}},
		// The second try of such a call need not explain the topic either.
		{name: "earlier prerequisites at the second try", calls: 4, retries: 1, reply: func() func(int, TopicRequest) ([]domain.PlanItem, error) {
			failed := false
			return func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
				if hasTarget(r) {
					return completeReply(r), nil
				}
				if !failed {
					failed = true
					return nil, errUnreadable
				}
				return planItems(r.PrerequisiteOrder...), nil
			}
		}()},
		{name: "one unreadable reply", calls: 4, retries: 1, reply: func(call int, r TopicRequest) ([]domain.PlanItem, error) {
			if call == 1 {
				return nil, errUnreadable
			}
			return completeReply(r), nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planner := &partPlanner{reply: tc.reply}
			var events []domain.TopicProgress
			var mu sync.Mutex
			out, err := longTopicService(g, planner, Options{MaxRetriesPerPlan: tc.retries}).GeneratePlan(t.Context(), request("HTTPS"), WithProgress(func(p domain.TopicProgress) {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, p)
			}))
			if !errors.Is(err, tc.wantErr) || len(events) != 1 || events[0].Topic != "HTTPS" || events[0].Index != 0 {
				t.Fatalf("error = %v, events = %+v", err, events)
			}
			if tc.wantErr != nil {
				if events[0].ItemsGenerated != 0 {
					t.Fatalf("event of a failed topic = %+v", events[0])
				}
				return
			}
			if events[0].ItemsGenerated != out.Meta.ItemsGenerated || len(planner.requests) != tc.calls || out.Meta.PrerequisitesMissing != tc.missing {
				t.Fatalf("event = %+v, calls = %d, meta = %+v", events[0], len(planner.requests), out.Meta)
			}
		})
	}
}

// The parts of a divided topic become one plan before its links are chosen, so
// approved links and the origin fields do not depend on the part or on the try
// that wrote an item. Every call keeps the learning style, or that there is none.
func TestLongTopicKeepsOriginAndLearningStyle(t *testing.T) {
	objects := make([]any, 0, 15)
	for i := range 13 {
		objects = append(objects, domain.GraphTuple{Subject: fmt.Sprintf("T%03d", i), Relation: "depends_on", Object: fmt.Sprintf("T%03d", i+1)})
	}
	links := approved("video")
	// One topic of each part has approved links. The others keep those of the model.
	for _, topic := range []string{"T002", "T012"} {
		objects = append(objects, map[string]any{"topic": topic, "resources": links})
	}
	data, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	for style, kind := range map[string]string{"": "podcast", "visual": "diagram"} {
		t.Run("style "+style, func(t *testing.T) {
			earlier := 0
			planner := &partPlanner{reply: func(_ int, r TopicRequest) ([]domain.PlanItem, error) {
				items := completeReply(r)
				if !slices.Contains(r.PrerequisiteOrder, "T001") {
					if earlier++; earlier == 1 {
						return nil, errUnreadable
					}
				}
				for i := range items {
					items[i].Resources = []domain.Resource{{Title: "x", URL: "https://model.example/a", ResourceType: kind}}
				}
				return items, nil
			}}
			req := request("T000")
			req.VARKProfile = style
			out, err := longTopicService(g, planner, Options{MaxRetriesPerPlan: 1}).GeneratePlan(t.Context(), req)
			if err != nil || len(planner.requests) != 3 || len(out.Items) != 14 {
				t.Fatalf("%d calls, %d items, error = %v", len(planner.requests), len(out.Items), err)
			}
			for _, r := range planner.requests {
				if r.VARKProfile != style {
					t.Errorf("learning style of a call = %q, want %q", r.VARKProfile, style)
				}
			}
			for _, item := range out.Items {
				source, url := "model", "https://model.example/a"
				if item.Topic == "T002" || item.Topic == "T012" {
					source, url = "approved", links[0].URL
				}
				if item.ExplanationSource != "model" || item.ResourcesSource != source || len(item.Resources) != 1 || item.Resources[0].URL != url {
					t.Errorf("item = %+v, want links of %s", item, source)
				}
			}
		})
	}
}
