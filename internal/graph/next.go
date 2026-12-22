package graph

import (
	"cmp"
	"context"
	"slices"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// NextTopicsContext returns the topics a learner can study now and the number of
// all such topics. A topic qualifies when it is not mastered and every direct
// prerequisite is. Mastering a topic does not master its prerequisites.
//
// Without targets the whole curriculum is searched. With targets only the
// targets that are not mastered and everything they transitively require are.
// Topics with the most unmastered direct dependents in that scope come first,
// then topics by name. At most limit topics are returned with their direct
// prerequisites and dependents. The names are stored names, already resolved.
//
// The cost is one pass over the nodes and edges that the search reaches, plus
// the sort of the matches. It stops when ctx ends.
func (g *InMemoryGraph) NextTopicsContext(ctx context.Context, mastered, targets []string, limit int) ([]domain.Topic, int, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	known := make(map[string]bool, len(mastered))
	for _, name := range mastered {
		known[name] = true
	}
	// scope holds the nodes to consider; nil means every node.
	var scope map[string]bool
	var order []string
	if len(targets) == 0 {
		order = make([]string, 0, len(g.nodes))
		for name := range g.nodes {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			order = append(order, name)
		}
	} else {
		var err error
		if scope, order, err = g.requiredBy(ctx, targets, known); err != nil {
			return nil, 0, err
		}
	}
	type match struct {
		name       string
		dependents int
	}
	matches := make([]match, 0)
	counted := make(map[string]string)
	for _, name := range order {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if known[name] {
			continue
		}
		ready := true
		for _, edge := range g.forward[name] {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			if !known[edge.Object] {
				ready = false
				break
			}
		}
		if !ready {
			continue
		}
		dependents := 0
		for _, edge := range g.reverse[name] {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			// A second edge between the same two topics counts once.
			if counted[edge.Subject] == name || known[edge.Subject] || (scope != nil && !scope[edge.Subject]) {
				continue
			}
			counted[edge.Subject] = name
			dependents++
		}
		matches = append(matches, match{name, dependents})
	}
	slices.SortFunc(matches, func(a, b match) int {
		return cmp.Or(cmp.Compare(b.dependents, a.dependents), cmp.Compare(a.name, b.name))
	})
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	topics := make([]domain.Topic, 0, min(limit, len(matches)))
	for _, m := range matches[:min(limit, len(matches))] {
		prerequisites, err := relatedTopics(ctx, g.forward[m.name], true)
		if err != nil {
			return nil, 0, err
		}
		dependents, err := relatedTopics(ctx, g.reverse[m.name], false)
		if err != nil {
			return nil, 0, err
		}
		topics = append(topics, domain.Topic{Name: m.name, Prerequisites: prerequisites, Dependents: dependents})
	}
	return topics, len(matches), nil
}

// requiredBy returns the unmastered targets and every topic they transitively
// require, as a set and in discovery order. It visits each node and edge once.
func (g *InMemoryGraph) requiredBy(ctx context.Context, targets []string, known map[string]bool) (map[string]bool, []string, error) {
	scope := make(map[string]bool, len(targets))
	var order []string
	for _, name := range targets {
		if !g.nodes[name] || known[name] || scope[name] {
			continue
		}
		scope[name] = true
		order = append(order, name)
	}
	for head := 0; head < len(order); head++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		for _, edge := range g.forward[order[head]] {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			if !scope[edge.Object] {
				scope[edge.Object] = true
				order = append(order, edge.Object)
			}
		}
	}
	return scope, order, nil
}
