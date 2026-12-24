package service

import (
	"slices"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// useApprovedItems gives each of the approved topics an empty item instead of that
// of the model, which can write one without being asked. addApprovedLinks fills it,
// so nothing in it comes from the model.
func useApprovedItems(items []domain.PlanItem, approved map[string]bool, g *graph.InMemoryGraph) []domain.PlanItem {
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
