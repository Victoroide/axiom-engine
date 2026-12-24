package service

import (
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// clearModelLinks removes the links of the model from the items of topics with
// approved links, or from all items with approvedOnly. It runs before the output
// policy and the link check, so neither spends time on them or counts them.
func clearModelLinks(items []domain.PlanItem, g *graph.InMemoryGraph, approvedOnly bool) {
	for i := range items {
		topic, ok := g.Resolve(items[i].Topic)
		if approvedOnly || ok && len(g.ApprovedLinks(topic)) > 0 {
			items[i].Resources = nil
		}
	}
}

// addApprovedLinks gives the items their approved links and explanations,
// unchanged, and names the origin of every explanation and of the links that are
// left. It runs after the output policy, which could change a text, and after the
// link check, which refuses the private addresses that an operator may approve.
func addApprovedLinks(items []domain.PlanItem, g *graph.InMemoryGraph, profile string) {
	for i := range items {
		item := &items[i]
		item.ExplanationSource, item.ResourcesSource = domain.SourceModel, ""
		if text := g.ApprovedExplanation(item.Topic); text != "" {
			item.Explanation, item.ExplanationSource = text, domain.SourceApproved
		}
		if links := selectApprovedLinks(g.ApprovedLinks(item.Topic), profile); len(links) > 0 {
			item.Resources, item.ResourcesSource = links, domain.SourceApproved
		} else if len(item.Resources) > 0 {
			item.ResourcesSource = domain.SourceModel
		}
	}
}

// studyTopics adds the approved explanations and links to the topics of a list, the
// links chosen as in a plan.
func studyTopics(topics []domain.Topic, g *graph.InMemoryGraph, profile string) []domain.StudyTopic {
	out := make([]domain.StudyTopic, len(topics))
	for i, topic := range topics {
		out[i] = domain.StudyTopic{
			Name: topic.Name, Prerequisites: topic.Prerequisites, Dependents: topic.Dependents,
			Explanation: g.ApprovedExplanation(topic.Name),
			Resources:   selectApprovedLinks(g.ApprovedLinks(topic.Name), profile),
		}
	}
	return out
}

// selectApprovedLinks returns the links that fit the learning style. If none
// does, or without a learning style, it returns the first ones of the topic,
// because an approved link of another type helps more than none. The loader
// allows no more links for a learning style than an item holds.
func selectApprovedLinks(links []domain.Resource, profile string) []domain.Resource {
	fitting := make([]domain.Resource, 0, domain.MaxItemResources)
	for _, link := range links {
		if domain.ResourceTypeFits(profile, link.ResourceType) {
			fitting = append(fitting, link)
		}
	}
	if len(fitting) > 0 {
		return fitting
	}
	return links[:min(len(links), domain.MaxItemResources)]
}
