package service

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// distantRelations returns the default limits for a model that gets the relations of
// prerequisites outside the neighborhood.
func distantRelations() config.PromptBudget {
	budget := config.DefaultPromptBudget()
	budget.DistantRelations = true
	return budget
}

// unnamed returns the listed prerequisites that none of the relations names.
func unnamed(relations []domain.GraphTuple, order []string) []string {
	return slices.DeleteFunc(slices.Clone(order), func(name string) bool {
		return slices.ContainsFunc(relations, func(t domain.GraphTuple) bool { return t.Subject == name || t.Object == name })
	})
}

// requirePrerequisitesNamed checks that the relations of a call begin with the shared
// neighborhood and name every listed prerequisite, and that there are more only if the
// neighborhood does not name them all. It reports whether there are more.
func requirePrerequisitesNamed(t *testing.T, g *graph.InMemoryGraph, shared []domain.GraphTuple, r TopicRequest) bool {
	t.Helper()
	if missing := unnamed(r.GraphContext, r.PrerequisiteOrder); len(missing) > 0 || len(r.GraphContext) < len(shared) || !slices.Equal(r.GraphContext[:len(shared)], shared) {
		t.Fatalf("%s: relations = %v, not named are %v", r.Topic, r.GraphContext, missing)
	}
	more := r.GraphContext[len(shared):]
	if (len(more) > 0) != (len(unnamed(shared, r.PrerequisiteOrder)) > 0) {
		t.Errorf("%s: relations without need, or none where one is needed: %v", r.Topic, more)
	}
	path := append(g.GetPrerequisiteChain(r.Topic), r.Topic)
	for i, tuple := range more {
		if !slices.Contains(path, tuple.Subject) || !slices.Contains(path, tuple.Object) || slices.Contains(r.GraphContext[:len(shared)+i], tuple) {
			t.Errorf("%s: relation %v does not belong to the topic or appears twice", r.Topic, tuple)
		}
	}
	return len(more) > 0
}

func TestExampleTopicsWithDistantPrerequisites(t *testing.T) {
	g := exampleCurriculum(t)
	distant := 0
	for _, topic := range g.Topics("") {
		planner := &partPlanner{}
		if _, err := longTopicService(g, planner, Options{PromptBudget: distantRelations()}).GeneratePlan(t.Context(), request(topic.Name)); err != nil {
			t.Fatalf("%s: %v", topic.Name, err)
		}
		chain := g.GetPrerequisiteChain(topic.Name)
		if len(planner.requests) > 1 {
			requireParts(t, planner.requests, topic.Name, chain, 7)
			continue
		}
		r := planner.requests[0]
		if r.Topic != topic.Name || !slices.Equal(r.PrerequisiteOrder, chain) {
			t.Fatalf("%s: request = %+v", topic.Name, r)
		}
		if requirePrerequisitesNamed(t, g, g.GetLocalSubgraph([]string{topic.Name}, 2), r) {
			distant++
		}
	}
	if distant != 66 {
		t.Errorf("%d topics have relations beyond their neighborhood, want 66", distant)
	}
}

// The relations of distant prerequisites are left out where they do not fit. They
// never make a plan fail that fits without them.
func TestDistantPrerequisitesWithinTheLimits(t *testing.T) {
	g := chainCurriculum(t, 6)
	shared := g.GetLocalSubgraph([]string{"T000", "T001"}, 2)
	total := 0
	for _, r := range distantRequests(t, g, distantRelations()) {
		requirePrerequisitesNamed(t, g, shared, r)
		if len(r.GraphContext) != 6 {
			t.Errorf("%s: %d relations, want all 6", r.Topic, len(r.GraphContext))
		}
		total += contextBytes(r.GraphContext, r.VARKProfile) + topicBytes(r)
	}
	extra := contextBytes(g.All(), "visual") - contextBytes(shared, "visual")
	for name, tc := range map[string]struct {
		limit func(*config.PromptBudget)
		full  int
	}{
		"request bytes for all":  {func(b *config.PromptBudget) { b.MaxRequestBytes = total }, 2},
		"request bytes for one":  {func(b *config.PromptBudget) { b.MaxRequestBytes = total - 1 }, 1},
		"request bytes for none": {func(b *config.PromptBudget) { b.MaxRequestBytes = total - 2*extra }, 0},
		"relations":              {func(b *config.PromptBudget) { b.MaxEdges = len(shared) }, 0},
		"other models":           {func(b *config.PromptBudget) { b.DistantRelations = false }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			budget := distantRelations()
			tc.limit(&budget)
			full := 0
			for _, r := range distantRequests(t, g, budget) {
				if len(r.GraphContext) == 6 {
					full++
				} else if !slices.Equal(r.GraphContext, shared) {
					t.Errorf("%s: relations = %v, want %v", r.Topic, r.GraphContext, shared)
				}
			}
			if full != tc.full {
				t.Errorf("%d calls with all relations, want %d", full, tc.full)
			}
		})
	}
}

func distantRequests(t *testing.T, g *graph.InMemoryGraph, budget config.PromptBudget) []TopicRequest {
	t.Helper()
	planner := &partPlanner{}
	if _, err := longTopicService(g, planner, Options{PromptBudget: budget}).GeneratePlan(t.Context(), request("T000", "T001")); err != nil {
		t.Fatal(err)
	}
	if len(planner.requests) != 2 {
		t.Fatalf("%d calls, want 2", len(planner.requests))
	}
	return planner.requests
}

// With the longest names and the longest list, the relations do not fit, and the call
// keeps its neighborhood.
func TestDistantPrerequisitesWithTheLongestNames(t *testing.T) {
	budget := distantRelations()
	name := func(i int) string { return fmt.Sprintf("%02d", i) + strings.Repeat("𐌰", 126) }
	tuples := make([]any, budget.MaxPrerequisites)
	for i := range tuples {
		tuples[i] = domain.GraphTuple{Subject: name(i), Relation: "depends_on", Object: name(i + 1)}
	}
	g := decodeObjects(t, tuples)
	planner := &partPlanner{}
	if _, err := longTopicService(g, planner, Options{PromptBudget: budget}).GeneratePlan(t.Context(), request(name(0))); err != nil {
		t.Fatal(err)
	}
	r := planner.requests[0]
	size := contextBytes(r.GraphContext, r.VARKProfile) + topicBytes(r)
	if len(planner.requests) != 1 || len(r.PrerequisiteOrder) != budget.MaxPrerequisites || !slices.Equal(r.GraphContext, g.GetLocalSubgraph([]string{name(0)}, 2)) || size > budget.MaxTopicBytes {
		t.Fatalf("%d calls, the first with %d prerequisites, %d relations and %d bytes", len(planner.requests), len(r.PrerequisiteOrder), len(r.GraphContext), size)
	}
	if all := contextBytes(g.All(), r.VARKProfile) + topicBytes(r); all <= budget.MaxTopicBytes {
		t.Fatalf("all relations need %d bytes and would fit", all)
	}
}
