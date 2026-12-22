package graph

import (
	"context"
	"slices"
	"sort"
	"testing"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// referenceNextTopics applies the definition directly to the tuples: a topic
// is next when it is in scope, not mastered and every direct prerequisite is
// mastered. With targets the scope is each unmastered target and everything it
// transitively requires. The order is the number of unmastered dependents in
// scope, largest first, then the name.
func referenceNextTopics(tuples []domain.GraphTuple, mastered, targets []string) []string {
	var names []string
	for _, edge := range tuples {
		for _, name := range []string{edge.Subject, edge.Object} {
			if !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	know := make(map[string]bool)
	for _, name := range mastered {
		know[name] = true
	}
	scope := make(map[string]bool)
	if len(targets) == 0 {
		for _, name := range names {
			scope[name] = true
		}
	} else {
		for _, name := range targets {
			if !know[name] {
				scope[name] = true
			}
		}
		for changed := true; changed; {
			changed = false
			for _, edge := range tuples {
				if scope[edge.Subject] && !scope[edge.Object] {
					scope[edge.Object] = true
					changed = true
				}
			}
		}
	}
	rank := make(map[string]int)
	var next []string
	for _, name := range names {
		if !scope[name] || know[name] {
			continue
		}
		ready := true
		for _, edge := range tuples {
			if edge.Subject == name && !know[edge.Object] {
				ready = false
			}
		}
		if !ready {
			continue
		}
		next = append(next, name)
		counted := make(map[string]bool)
		for _, edge := range tuples {
			if edge.Object == name && scope[edge.Subject] && !know[edge.Subject] && !counted[edge.Subject] {
				counted[edge.Subject] = true
				rank[name]++
			}
		}
	}
	sort.Slice(next, func(i, j int) bool {
		if rank[next[i]] != rank[next[j]] {
			return rank[next[i]] > rank[next[j]]
		}
		return next[i] < next[j]
	})
	return next
}

func TestNextTopicsMatchesDefinition(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		names, tuples, g := drawDAG(t)
		subset := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 0, len(names), rapid.ID[string])
		mastered := subset.Draw(t, "mastered")
		var targets []string
		if rapid.Bool().Draw(t, "with targets") {
			targets = rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, len(names), rapid.ID[string]).Draw(t, "targets")
		}
		limit := rapid.IntRange(1, 15).Draw(t, "limit")
		want := referenceNextTopics(tuples, mastered, targets)
		got, total, err := g.NextTopicsContext(context.Background(), mastered, targets, limit)
		if err != nil {
			t.Fatal(err)
		}
		if total != len(want) {
			t.Fatalf("total = %d, want %d (mastered %v targets %v)", total, len(want), mastered, targets)
		}
		if shown := want[:min(limit, len(want))]; !slices.Equal(topicNames(got), shown) {
			t.Fatalf("topics = %v, want %v (mastered %v targets %v limit %d)", topicNames(got), shown, mastered, targets, limit)
		}
		for _, topic := range got {
			if !slices.Equal(topic.Prerequisites, g.Prerequisites(topic.Name)) || !slices.Equal(topic.Dependents, g.Dependents(topic.Name)) {
				t.Fatalf("%s relations differ from the graph: %+v", topic.Name, topic)
			}
		}
	})
}
