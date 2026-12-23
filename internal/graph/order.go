package graph

import (
	"context"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// StudyOrderContext returns every topic a learner still has to study to reach
// the targets, each after all its prerequisites. The targets keep the order of
// the request, and a topic that several of them require appears once, at its
// first place. This is the order of the items in a study plan.
//
// Mastered topics are left out, but their unmastered prerequisites stay. A
// mastered target adds nothing, not even its prerequisites. The names are stored
// names, already resolved. Each topic carries its direct prerequisites and
// dependents.
//
// One walk serves all targets, so the search visits each node and edge once. It
// stops when ctx ends.
func (g *InMemoryGraph) StudyOrderContext(ctx context.Context, mastered, targets []string) ([]domain.Topic, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(mastered))
	for _, name := range mastered {
		known[name] = true
	}
	var names []string
	walk := prerequisiteWalk{state: make(map[string]visitState)}
	for _, target := range targets {
		if !g.nodes[target] || known[target] {
			continue
		}
		if _, err := walk.visitWithCancel(g, target, func(name string) {
			if !known[name] {
				names = append(names, name)
			}
		}, ctx.Err); err != nil {
			return nil, err
		}
	}
	topics := make([]domain.Topic, 0, len(names))
	for _, name := range names {
		topic, err := g.topic(ctx, name)
		if err != nil {
			return nil, err
		}
		topics = append(topics, topic)
	}
	return topics, nil
}
