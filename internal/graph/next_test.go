package graph

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

func topicNames(topics []domain.Topic) []string {
	names := make([]string, len(topics))
	for i, topic := range topics {
		names[i] = topic.Name
	}
	return names
}

func TestNextTopicsEmbeddedCurriculum(t *testing.T) {
	g := NewInMemoryGraph()
	all := topicNames(g.Topics(""))
	for _, tc := range []struct {
		name              string
		mastered, targets []string
		limit             int
		want              []string
		total             int
	}{
		{"nothing mastered", nil, nil, 100, []string{"Arrays", "Functions", "Pointers", "Variables"}, 4},
		{"variables", []string{"Variables"}, nil, 100, []string{"Arrays", "Functions", "Objects", "Pointers"}, 4},
		{"functions without its prerequisite", []string{"Functions"}, nil, 100, []string{"Arrays", "Recursion", "Pointers", "Variables"}, 4},
		{"target with mastered chain", []string{"Variables", "Objects", "Classes"}, []string{"Design Patterns"}, 100, []string{"Abstract Classes", "Inheritance"}, 2},
		{"mastered interfaces does not master its prerequisites", []string{"Interfaces"}, []string{"Design Patterns"}, 100, []string{"Variables"}, 1},
		{"everything mastered", all, nil, 100, []string{}, 0},
		{"limit one keeps the total", nil, nil, 1, []string{"Arrays"}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			topics, total, err := g.NextTopicsContext(context.Background(), tc.mastered, tc.targets, tc.limit)
			if err != nil {
				t.Fatal(err)
			}
			if got := topicNames(topics); !slices.Equal(got, tc.want) || total != tc.total {
				t.Fatalf("got %v total %d, want %v total %d", got, total, tc.want, tc.total)
			}
			if topics == nil {
				t.Fatal("topics is nil, want an empty list")
			}
		})
	}
}

func TestNextTopicsCarryDirectRelations(t *testing.T) {
	g := NewInMemoryGraph()
	topics, _, err := g.NextTopicsContext(context.Background(), []string{"Variables", "Objects", "Classes"}, []string{"Design Patterns"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range topics {
		if want := g.Prerequisites(topic.Name); !slices.Equal(topic.Prerequisites, want) {
			t.Errorf("%s prerequisites = %v, want %v", topic.Name, topic.Prerequisites, want)
		}
		if want := g.Dependents(topic.Name); !slices.Equal(topic.Dependents, want) {
			t.Errorf("%s dependents = %v, want %v", topic.Name, topic.Dependents, want)
		}
	}
	free, _, err := g.NextTopicsContext(context.Background(), nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, topic := range free {
		if topic.Prerequisites == nil || topic.Dependents == nil {
			t.Fatalf("%s has a nil list: %+v", topic.Name, topic)
		}
	}
}

func TestNextTopicsMasteredTargetAddsNothing(t *testing.T) {
	g := NewInMemoryGraph()
	topics, total, err := g.NextTopicsContext(context.Background(), []string{"Design Patterns"}, []string{"Design Patterns"}, 10)
	if err != nil || len(topics) != 0 || total != 0 {
		t.Fatalf("got %v total %d err %v, want no topics", topicNames(topics), total, err)
	}
}

func TestNextTopicsTargetAlsoMastered(t *testing.T) {
	g := NewInMemoryGraph()
	// Recursion is a goal and mastered, Functions is the other goal: only the second one counts,
	// and mastering Recursion does not master Functions.
	topics, total, err := g.NextTopicsContext(context.Background(), []string{"Recursion"}, []string{"Recursion", "Functions"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := topicNames(topics); !slices.Equal(got, []string{"Functions"}) || total != 1 {
		t.Fatalf("got %v total %d, want [Functions] total 1", got, total)
	}
}

func TestNextTopicsStopsOnCancellation(t *testing.T) {
	g := NewInMemoryGraph()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := g.NextTopicsContext(ctx, nil, nil, 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// endingContext reports cancellation from its n-th Err call on and counts the calls.
type endingContext struct {
	context.Context
	left, calls int
}

func (c *endingContext) Err() error {
	c.calls++
	if c.left == 0 {
		return context.Canceled
	}
	c.left--
	return nil
}

func TestNextTopicsChecksCancellationWhileWorking(t *testing.T) {
	g := NewInMemoryGraph()
	for _, targets := range [][]string{nil, {"Design Patterns"}} {
		full := &endingContext{Context: context.Background(), left: 1 << 30}
		if _, _, err := g.NextTopicsContext(full, []string{"Variables"}, targets, 5); err != nil {
			t.Fatal(err)
		}
		if targets == nil && full.calls < len(g.nodes) {
			t.Fatalf("%d cancellation checks for %d nodes, want at least one per node", full.calls, len(g.nodes))
		}
		for left := range full.calls {
			ctx := &endingContext{Context: context.Background(), left: left}
			if _, _, err := g.NextTopicsContext(ctx, []string{"Variables"}, targets, 5); !errors.Is(err, context.Canceled) {
				t.Fatalf("targets %v: canceled after %d checks, err = %v", targets, left, err)
			}
		}
	}
}

func decodeTuples(t *testing.T, json string) *InMemoryGraph {
	t.Helper()
	g, err := Decode(strings.NewReader(json))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// The search for a target covers all its prerequisites, also those behind a
// mastered topic: mastering P does not master Q.
func TestNextTopicsSearchesPastAMasteredPrerequisite(t *testing.T) {
	g := decodeTuples(t, `[{"subject":"T","relation":"depends_on","object":"P"},{"subject":"P","relation":"depends_on","object":"Q"}]`)
	topics, total, err := g.NextTopicsContext(context.Background(), []string{"P"}, []string{"T"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if got := topicNames(topics); !slices.Equal(got, []string{"Q", "T"}) || total != 2 {
		t.Fatalf("got %v total %d, want [Q T] total 2", got, total)
	}
}

// Two relations between the same two topics make one dependent, not two.
func TestNextTopicsCountsADependentOnce(t *testing.T) {
	g := decodeTuples(t, `[
		{"subject":"D","relation":"depends_on","object":"Alpha"},
		{"subject":"D","relation":"is_a","object":"Alpha"},
		{"subject":"E","relation":"depends_on","object":"Beta"},
		{"subject":"F","relation":"depends_on","object":"Beta"}]`)
	topics, total, err := g.NextTopicsContext(context.Background(), nil, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	// Beta has two dependents and Alpha one. A doubled edge would tie them and put Alpha first.
	if got := topicNames(topics); !slices.Equal(got, []string{"Beta", "Alpha"}) || total != 2 {
		t.Fatalf("got %v total %d, want [Beta Alpha] total 2", got, total)
	}
}
