package service

import (
	"slices"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// useApprovedItems gives each topic of the plan with an approved explanation an
// empty item instead of that of the model, also if the model left it out.
// addApprovedLinks fills it, so nothing in it comes from the model.
func useApprovedItems(items []domain.PlanItem, topics []preparedTopic, g *graph.InMemoryGraph) []domain.PlanItem {
	approved := make(map[string]bool)
	for _, topic := range topics {
		for _, name := range append(slices.Clone(topic.request.PrerequisiteOrder), topic.request.Topic) {
			if g.ApprovedExplanation(name) != "" {
				approved[name] = true
			}
		}
	}
	items = slices.DeleteFunc(items, func(item domain.PlanItem) bool {
		name, _ := g.Resolve(item.Topic)
		return approved[name]
	})
	// validateAgainstGraph sorts the items, so the order here does not matter.
	for name := range approved {
		items = append(items, domain.PlanItem{Topic: name})
	}
	return items
}
