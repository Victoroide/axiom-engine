package service

import (
	"cmp"
	"slices"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// useStoredNames gives the items of a reply the names of the curriculum, so that a
// topic has one name in all replies of a plan. A name that fits several topics means
// the one that the call asked for. Unknown names stay for validateAgainstGraph.
func useStoredNames(items []domain.PlanItem, request TopicRequest, g *graph.InMemoryGraph) []domain.PlanItem {
	items = slices.Clone(items)
	asked := append(slices.Clone(request.PrerequisiteOrder), request.Topic)
	for i := range items {
		if name, ok := g.ResolveAmong(items[i].Topic, asked); ok {
			items[i].Topic = name
		}
	}
	return items
}

func mergeAndDeduplicate(plans [][]domain.PlanItem) []domain.PlanItem {
	seen := make(map[string]bool)
	merged := make([]domain.PlanItem, 0)
	for _, plan := range plans {
		for _, item := range plan {
			key := graph.Canonical(item.Topic)
			if !seen[key] {
				seen[key] = true
				merged = append(merged, item)
			}
		}
	}
	return merged
}

func validateAgainstGraph(items []domain.PlanItem, g *graph.InMemoryGraph, requested []string, masteredTopics ...[]string) ([]domain.PlanItem, int) {
	allowed := make(map[string]bool)
	// The curriculum orders the plan, whatever the order of the items.
	ranks := make(map[string]int)
	for _, name := range requested {
		topic, ok := g.Resolve(name)
		if !ok {
			continue
		}
		for _, concept := range append(g.GetPrerequisiteChain(topic), topic) {
			allowed[concept] = true
			if _, exists := ranks[concept]; !exists {
				ranks[concept] = len(ranks)
			}
		}
	}
	for _, topics := range masteredTopics {
		for _, topic := range topics {
			if resolved, ok := g.Resolve(topic); ok {
				delete(allowed, resolved)
			}
		}
	}
	valid := make([]domain.PlanItem, 0, len(items))
	dropped := 0
	for _, item := range items {
		if topic, ok := g.Resolve(item.Topic); ok && allowed[topic] {
			item.Topic = topic
			item.PrerequisiteChain = g.GetPrerequisiteChain(item.Topic)
			valid = append(valid, item)
		} else {
			dropped++
		}
	}
	slices.SortStableFunc(valid, func(a, b domain.PlanItem) int { return cmp.Compare(ranks[a.Topic], ranks[b.Topic]) })
	for i := range valid {
		valid[i].Priority = i + 1
	}
	return valid, dropped
}

func missingTopic(items []domain.PlanItem, requested []string) string {
	present := make(map[string]bool, len(items))
	for _, item := range items {
		present[graph.Canonical(item.Topic)] = true
	}
	for _, topic := range requested {
		if !present[graph.Canonical(topic)] {
			return topic
		}
	}
	return ""
}

// countMissingPrerequisites counts the distinct prerequisites in the prompts of a
// plan that have no item.
func countMissingPrerequisites(items []domain.PlanItem, topics []preparedTopic) int {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		seen[graph.Canonical(item.Topic)] = true
	}
	missing := 0
	for _, topic := range topics {
		for _, prerequisite := range topic.request.PrerequisiteOrder {
			if key := graph.Canonical(prerequisite); !seen[key] {
				seen[key] = true
				missing++
			}
		}
	}
	return missing
}
