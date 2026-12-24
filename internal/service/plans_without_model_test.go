package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// withExplanations returns the relations of g with an approved explanation for
// each of the topics.
func withExplanations(t rapid.TB, g *graph.InMemoryGraph, topics ...string) *graph.InMemoryGraph {
	t.Helper()
	tuples := g.All()
	objects := make([]any, 0, len(tuples)+len(topics))
	for _, tuple := range tuples {
		objects = append(objects, tuple)
	}
	for _, topic := range topics {
		objects = append(objects, map[string]string{"topic": topic, "explanation": "Approved " + topic})
	}
	return decodeObjects(t, objects)
}

// planLog records the calls and the topic events of a plan.
type planLog struct {
	mu     sync.Mutex
	calls  []TopicRequest
	events []domain.TopicProgress
	early  int // events before the first call
}

func (l *planLog) call(r TopicRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, r)
}

func (l *planLog) report(p domain.TopicProgress) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, p)
	if len(l.calls) == 0 {
		l.early++
	}
}

// With a text for every topic, a plan needs no provider, no closed circuit, no free
// permit and no prompt budget. It is the study order with its texts.
func TestPlansWithoutAnyCall(t *testing.T) {
	g := exampleCurriculum(t)
	topics := g.Topics("")
	names := make([]string, len(topics))
	for i, topic := range topics {
		names[i] = topic.Name
	}
	if len(names) != 130 {
		t.Fatalf("the example has %d topics, want 130", len(names))
	}
	g = withExplanations(t, g, names...)
	planner := plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
		t.Errorf("a call for %q", r.Topic)
		return nil, ErrUpstreamUnavailable
	})
	svc := longTopicService(g, planner, Options{
		Logger: slog.New(slog.DiscardHandler), MaxConcurrency: 1, QueueTimeout: time.Millisecond,
		PromptBudget: config.PromptBudget{MaxPrerequisites: 1, MaxEdges: 1, MaxTopicBytes: 1, MaxRequestBytes: 1},
	})
	fail := func() ([]domain.PlanItem, error) { return nil, ErrUpstreamUnavailable }
	for range 3 {
		_, _ = svc.breaker.Execute(fail)
	}
	if _, err := svc.breaker.Execute(fail); errors.Is(err, ErrUpstreamUnavailable) {
		t.Fatal("the circuit is still closed")
	}
	if !svc.slots.TryAcquire(1) {
		t.Fatal("found no permit to take")
	}
	for _, name := range names {
		log := &planLog{}
		plan, err := svc.GeneratePlan(t.Context(), request(name), WithProgress(log.report))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		order, err := StudyOrderContext(t.Context(), domain.StudyOrderRequest{TargetTopics: []string{name}}, 10, 10, g)
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Items) != len(order.Topics) {
			t.Fatalf("%s: %d items, want %d", name, len(plan.Items), len(order.Topics))
		}
		for i, topic := range order.Topics {
			if item := plan.Items[i]; item.Topic != topic.Name || item.Explanation != topic.Explanation || item.ExplanationSource != domain.SourceApproved || item.Priority != i+1 {
				t.Fatalf("%s: item %d = %+v, want %+v", name, i, item, topic)
			}
		}
		if meta := plan.Meta; meta.TopicsProcessed != 1 || meta.SubgraphTuples == 0 || meta.ItemsGenerated != 0 || meta.ItemsValidated != len(order.Topics) || meta.PrerequisitesMissing != 0 {
			t.Fatalf("%s: meta = %+v", name, meta)
		}
		if want := []domain.TopicProgress{{Topic: name, ItemsGenerated: len(order.Topics)}}; !slices.Equal(log.events, want) {
			t.Fatalf("%s: events = %+v, want %+v", name, log.events, want)
		}
	}
}

// Whatever has a text, is mastered or has to be divided: the calls ask for topics
// without a text only, none is without need, none for a topic with a text asks for
// another failed topic, and every failed topic has one event.
func TestCallsAskOnlyForMissingTextsProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names, g := drawCurriculum(t, 9)
		covered := rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID).Draw(t, "covered")
		g = withExplanations(t, g, covered...)
		failed := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, min(4, len(names)), rapid.ID).Draw(t, "failed")
		mastered := slices.DeleteFunc(rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID).Draw(t, "mastered"), func(name string) bool { return slices.Contains(failed, name) })

		log := &planLog{}
		planner := plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			log.call(r)
			if slices.Contains(covered, r.Topic) {
				return planItems(r.PrerequisiteOrder...), nil
			}
			return completeReply(r), nil
		})
		budget := config.DefaultPromptBudget()
		budget.MaxPrerequisites = rapid.IntRange(1, 9).Draw(t, "longest list")
		svc := NewReasoningService(g, planner, Options{Logger: slog.New(slog.DiscardHandler), LLMTimeout: time.Second, MaxFailedTopics: 50, PromptBudget: budget})
		plan, err := svc.GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: failed, MasteredTopics: mastered}, WithProgress(log.report))
		if err != nil {
			t.Fatal(err)
		}

		missing := make(map[string]bool) // The topics of the plan, true without a text.
		for _, name := range failed {
			for _, topic := range append(g.GetPrerequisiteChain(name), name) {
				if !slices.Contains(mastered, topic) {
					missing[topic] = !slices.Contains(covered, topic)
				}
			}
		}
		if len(plan.Items) != len(missing) || plan.Meta.PrerequisitesMissing != 0 {
			t.Fatalf("items = %v, want %v", itemTopics(plan.Items), missing)
		}
		called := make(map[string]bool)
		for _, r := range log.calls {
			called[r.Topic] = true
			if len(r.PrerequisiteOrder) == 0 && !missing[r.Topic] {
				t.Fatalf("a call without need: %+v", r)
			}
			for _, prerequisite := range r.PrerequisiteOrder {
				if !missing[prerequisite] || !missing[r.Topic] && slices.Contains(failed, prerequisite) {
					t.Fatalf("asked for %q in %+v", prerequisite, r)
				}
			}
		}
		var finished []domain.TopicProgress
		for i, name := range failed {
			if called[name] {
				continue
			}
			own := 1
			for _, topic := range g.GetPrerequisiteChain(name) {
				if needed, inPlan := missing[topic]; inPlan && !needed {
					own++
				}
			}
			finished = append(finished, domain.TopicProgress{Topic: name, Index: i, ItemsGenerated: own})
		}
		if !slices.Equal(log.events[:log.early], finished) {
			t.Fatalf("events before the first call = %+v, want %+v", log.events[:log.early], finished)
		}
		seen := make(map[string]bool)
		for _, event := range log.events {
			if seen[event.Topic] || event.ItemsGenerated == 0 || failed[event.Index] != event.Topic {
				t.Fatalf("events = %+v for %v", log.events, failed)
			}
			seen[event.Topic] = true
		}
		if len(seen) != len(failed) {
			t.Fatalf("events = %+v, want one for each of %v", log.events, failed)
		}
	})
}

// The call for Functions must explain Functions, so the call for Recursion, which has
// a text, does not ask for it again. Without another prerequisite there is no such call.
func TestTopicWithTextLeavesOutFailedTopics(t *testing.T) {
	plain := [][2]string{{"Recursion", "Functions"}}
	branched := [][2]string{{"Recursion", "Functions"}, {"Recursion", "Stacks"}}
	long := [][2]string{
		{"Recursion", "Functions"}, {"Functions", "Step 5"}, {"Step 5", "Step 4"}, {"Step 4", "Step 3"},
		{"Step 3", "Step 2"}, {"Step 2", "Step 1"}, {"Step 1", "Step 0"},
	}
	full := [][2]string{{"Recursion", "Functions"}, {"Functions", "Step 2"}, {"Step 2", "Step 1"}, {"Step 1", "Step 0"}}
	for name, tc := range map[string]struct {
		relations [][2]string
		failed    []string
		calls     []string // the topic and the prerequisites of each call
		items     int
	}{
		"prerequisite first":         {plain, []string{"Functions", "Recursion"}, []string{"Functions []"}, 2},
		"topic with text first":      {plain, []string{"Recursion", "Functions"}, []string{"Functions []"}, 2},
		"another prerequisite":       {branched, []string{"Functions", "Recursion"}, []string{"Functions []", "Recursion [Stacks]"}, 3},
		"another prerequisite, last": {branched, []string{"Recursion", "Functions"}, []string{"Functions []", "Recursion [Stacks]"}, 3},
		"divided prerequisite":       {long, []string{"Functions", "Recursion"}, []string{"Functions [Step 0 Step 1 Step 2]", "Functions [Step 3 Step 4 Step 5]"}, 8},
		"divided prerequisite, last": {long, []string{"Recursion", "Functions"}, []string{"Functions []", "Recursion [Step 0 Step 1 Step 2]", "Recursion [Step 3 Step 4 Step 5]"}, 8},
		"full prerequisite":          {full, []string{"Functions", "Recursion"}, []string{"Functions [Step 0 Step 1 Step 2]"}, 5},
	} {
		t.Run(name, func(t *testing.T) {
			tuples := make([]any, len(tc.relations))
			for i, r := range tc.relations {
				tuples[i] = domain.GraphTuple{Subject: r[0], Relation: "depends_on", Object: r[1]}
			}
			g := withExplanations(t, decodeObjects(t, tuples), "Recursion")
			budget := config.DefaultPromptBudget()
			budget.MaxPrerequisites = 3
			planner, log := &partPlanner{}, &planLog{}
			svc := longTopicService(g, planner, Options{Logger: slog.New(slog.DiscardHandler), PromptBudget: budget})
			plan, err := svc.GeneratePlan(t.Context(), request(tc.failed...), WithProgress(log.report))
			if err != nil {
				t.Fatal(err)
			}
			calls := make([]string, 0, len(planner.requests))
			for _, r := range planner.requests {
				calls = append(calls, fmt.Sprint(r.Topic, " ", r.PrerequisiteOrder))
			}
			slices.Sort(calls)
			if !slices.Equal(calls, tc.calls) || len(plan.Items) != tc.items || plan.Meta.PrerequisitesMissing != 0 {
				t.Errorf("calls = %q for %v, want %q for %d topics", calls, itemTopics(plan.Items), tc.calls, tc.items)
			}
			if len(log.events) != 2 {
				t.Errorf("events = %+v, want one for each failed topic", log.events)
			}
			called := slices.ContainsFunc(planner.requests, func(r TopicRequest) bool { return r.Topic == "Recursion" })
			if own := (domain.TopicProgress{Topic: "Recursion", Index: slices.Index(tc.failed, "Recursion"), ItemsGenerated: 1}); !called && log.events[0] != own {
				t.Errorf("events = %+v, want first %+v", log.events, own)
			}
		})
	}
}

// The reply for a failed topic with a text needs one of the wanted prerequisites,
// not the topic. Without one, the second try asks for all of them again.
func TestReplyForTopicWithText(t *testing.T) {
	g := explainedGraph(t, `,{"subject":"Functions","relation":"depends_on","object":"Variables"},{"topic":"Merge Sort","explanation":"Approved"},{"topic":"Recursion","explanation":"Approved"}`).Graph()
	wanted := []string{"Variables", "Functions"}
	for name, tc := range map[string]struct {
		replies [][]string
		retries int
		missing int
		want    error
	}{
		"one wanted prerequisite":      {replies: [][]string{{"Functions"}}, retries: 1, missing: 1},
		"only the topic":               {replies: [][]string{{"Merge Sort"}}, want: ErrInvalidOutput},
		"only prerequisites with text": {replies: [][]string{{"Recursion"}}, want: ErrInvalidOutput},
		"second try helps":             {replies: [][]string{{"Recursion", "Merge Sort"}, wanted}, retries: 1},
		"second try is no better":      {replies: [][]string{{"Recursion"}, {"Recursion"}}, retries: 1, want: ErrInvalidOutput},
	} {
		t.Run(name, func(t *testing.T) {
			planner := &partPlanner{reply: func(call int, _ TopicRequest) ([]domain.PlanItem, error) {
				return planItems(tc.replies[call-1]...), nil
			}}
			svc := longTopicService(g, planner, Options{Logger: slog.New(slog.DiscardHandler), MaxRetriesPerPlan: tc.retries})
			plan, err := svc.GeneratePlan(t.Context(), request("Merge Sort"))
			if !errors.Is(err, tc.want) || len(planner.requests) != len(tc.replies) {
				t.Fatalf("error = %v after %d calls, want %v after %d", err, len(planner.requests), tc.want, len(tc.replies))
			}
			for _, r := range planner.requests {
				if !slices.Equal(r.PrerequisiteOrder, wanted) {
					t.Errorf("asked for %v, want %v", r.PrerequisiteOrder, wanted)
				}
			}
			if err == nil && (len(plan.Items) != 4-tc.missing || plan.Meta.PrerequisitesMissing != tc.missing) {
				t.Errorf("items = %v, missing = %d, want %d", itemTopics(plan.Items), plan.Meta.PrerequisitesMissing, tc.missing)
			}
		})
	}
}

// A failed call fails the whole plan, also if every failed topic has a text and only
// a prerequisite needs one.
func TestFailedCallBesideTopicWithoutCall(t *testing.T) {
	g := explainedGraph(t, `,{"topic":"Merge Sort","explanation":"Approved"},{"topic":"Functions","explanation":"Approved"}`).Graph()
	log := &planLog{}
	planner := plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
		log.call(r)
		return nil, ErrUpstreamUnavailable
	})
	svc := longTopicService(g, planner, Options{Logger: slog.New(slog.DiscardHandler)})
	_, err := svc.GeneratePlan(t.Context(), request("Merge Sort", "Functions"), WithProgress(log.report))
	var topic *TopicError
	if !errors.Is(err, ErrUpstreamUnavailable) || !errors.As(err, &topic) || topic.Topic != "Merge Sort" {
		t.Fatalf("error = %v, want that of the call for Merge Sort", err)
	}
	if want := []domain.TopicProgress{{Topic: "Functions", Index: 1, ItemsGenerated: 1}, {Topic: "Merge Sort"}}; log.early != 1 || !slices.Equal(log.events, want) {
		t.Errorf("events = %+v, %d before the call, want %+v", log.events, log.early, want)
	}
}

// Only calls count against the limit for one plan. A divided topic with a text
// makes none if an earlier topic already asks for all that it needs.
func TestTopicsWithoutCallAndCallLimit(t *testing.T) {
	tuples := make([]any, 0, 17)
	tuples = append(tuples,
		domain.GraphTuple{Subject: "Last", Relation: "depends_on", Object: "Step 14"},
		domain.GraphTuple{Subject: "Alone", Relation: "depends_on", Object: "Base"},
	)
	for i := range 15 { // "Step 15" and "Last" need the same 15 topics.
		tuples = append(tuples, domain.GraphTuple{Subject: fmt.Sprintf("Step %d", i+1), Relation: "depends_on", Object: fmt.Sprintf("Step %d", i)})
	}
	g := decodeObjects(t, tuples)
	budget := config.DefaultPromptBudget()
	budget.MaxPrerequisites = 8
	planner, log := &partPlanner{}, &planLog{}
	svc := NewReasoningService(withExplanations(t, g, "Last", "Alone", "Base"), planner, Options{Logger: slog.New(slog.DiscardHandler), LLMTimeout: time.Second, MaxFailedTopics: 3, PromptBudget: budget})
	plan, err := svc.GeneratePlan(t.Context(), request("Alone", "Step 15", "Last"), WithProgress(log.report))
	if err != nil {
		t.Fatal(err)
	}
	requireParts(t, planner.requests, "Step 15", g.GetPrerequisiteChain("Step 15"), 7)
	if len(planner.requests) != 3 || len(plan.Items) != 19 {
		t.Errorf("%d calls and %d items, want 3 and 19", len(planner.requests), len(plan.Items))
	}
	if want := []domain.TopicProgress{{Topic: "Alone", ItemsGenerated: 2}, {Topic: "Last", Index: 2, ItemsGenerated: 1}}; len(log.events) != 3 || !slices.Equal(log.events[:2], want) {
		t.Errorf("events = %+v, want first %+v", log.events, want)
	}
}

// A canceled request gets no plan, although no call notices its end.
func TestCanceledPlanWithoutCall(t *testing.T) {
	g := explainedGraph(t, `,{"topic":"Functions","explanation":"Approved"}`).Graph()
	svc := longTopicService(g, &partPlanner{}, Options{Logger: slog.New(slog.DiscardHandler)})
	ctx, cancel := context.WithCancel(t.Context())
	prepared, err := svc.PreparePlan(ctx, request("Functions"))
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	log := &planLog{}
	if plan, err := prepared.Generate(ctx, WithProgress(log.report)); !errors.Is(err, context.Canceled) || len(plan.Items) != 0 || len(log.events) != 0 {
		t.Errorf("Generate = %+v, %v with the events %+v, want only the cancellation", plan, err, log.events)
	}
	if _, err := svc.GeneratePlan(ctx, request("Functions")); !errors.Is(err, context.Canceled) {
		t.Errorf("GeneratePlan: %v, want the cancellation", err)
	}
}
