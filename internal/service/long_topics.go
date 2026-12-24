package service

import (
	"context"
	"slices"
	"sync"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// divideTopic returns several smaller calls for a topic that does not fit into
// one. Each asks for a part of the prerequisites in study order and carries only
// the relations that connect this part with the topic. The first call has the
// nearest prerequisites and must explain the topic itself, unless it has an approved
// explanation. A topic that asks for no prerequisites keeps one call. More than
// maxCalls calls do not fit into the plan.
func divideTopic(ctx context.Context, g *graph.InMemoryGraph, request TopicRequest, chain []string, longest, maxCalls int) ([]preparedTopic, error) {
	order := request.PrerequisiteOrder
	last := max(1, (len(order)+longest-1)/longest) - 1
	if last >= maxCalls {
		return nil, &PromptBudgetError{}
	}
	parts := make([]preparedTopic, last+1)
	for i := range parts {
		part := order[i*len(order)/len(parts) : (i+1)*len(order)/len(parts)]
		relations, err := relationsOfPart(ctx, g, request.Topic, part, chain)
		if err != nil {
			return nil, err
		}
		request.GraphContext, request.PrerequisiteOrder = relations, part
		parts[last-i] = preparedTopic{request: request, contextBytes: contextBytes(relations, request.VARKProfile), topicOptional: i != last}
	}
	return parts, nil
}

// relationsOfPart returns the relations that connect a part of the prerequisites
// with the topic and with its other prerequisites.
func relationsOfPart(ctx context.Context, g *graph.InMemoryGraph, topic string, part, chain []string) ([]domain.GraphTuple, error) {
	relations, err := g.LocalSubgraphContext(ctx, append(slices.Clone(part), topic), 0)
	// Without prerequisites, the relations to the direct neighbors are all that name the topic.
	if err != nil || len(chain) == 0 {
		return relations, err
	}
	needed := map[string]bool{topic: true}
	for _, prerequisite := range chain {
		needed[prerequisite] = true
	}
	return slices.DeleteFunc(relations, func(t domain.GraphTuple) bool { return !needed[t.Subject] || !needed[t.Object] }), nil
}

// missingItem returns the topic if the reply cannot be used for this call, and ""
// otherwise. A call that need not explain the topic must explain a prerequisite.
func (p preparedTopic) missingItem(items []domain.PlanItem) string {
	if p.answered {
		return ""
	}
	if !p.topicOptional {
		return missingTopic(items, []string{p.request.Topic})
	}
	if order := p.request.PrerequisiteOrder; len(withoutItem(order, items)) < len(order) {
		return ""
	}
	return p.request.Topic
}

// joinProgress reports a divided topic once, after its last call or its first
// failed one.
func joinProgress(topics []preparedTopic, report func(domain.TopicProgress)) func(domain.TopicProgress) {
	var mu sync.Mutex
	left, items := make(map[int]int, len(topics)), make(map[int]int, len(topics))
	for _, topic := range topics {
		left[topic.index]++
	}
	return func(progress domain.TopicProgress) {
		i, failed := progress.Index, progress.ItemsGenerated == 0
		mu.Lock()
		open := left[i] > 0
		left[i]--
		if failed {
			left[i] = 0
		} else {
			items[i] += progress.ItemsGenerated
			progress.ItemsGenerated = items[i]
		}
		done := open && left[i] == 0
		mu.Unlock()
		if done {
			report(progress)
		}
	}
}
