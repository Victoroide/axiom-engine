package service

import (
	"strings"
	"unicode"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

const (
	maxExplanationRunes   = domain.MaxExplanationRunes
	maxResourceTitleRunes = domain.MaxResourceTitleRunes
)

// sanitizeOutput cleans the texts and links of the model and counts the links it
// drops. Without a learning style it accepts every known resource type.
func sanitizeOutput(items []domain.PlanItem, profile string, preserveDisplayJoins bool) ([]domain.PlanItem, int) {
	clean := cleanText
	if preserveDisplayJoins {
		clean = cleanDisplayText
	}
	accepted := func(kind string) bool { return domain.ResourceTypeFits(profile, kind) }
	if profile == "" {
		accepted = domain.KnownResourceType
	}
	out := make([]domain.PlanItem, len(items))
	dropped := 0
	for i, item := range items {
		item.Explanation = clean(item.Explanation, maxExplanationRunes)
		resources := make([]domain.Resource, 0, domain.MaxItemResources)
		for _, resource := range item.Resources {
			kind := strings.ToLower(strings.TrimSpace(resource.ResourceType))
			cleanURL, validURL := domain.CleanResourceURL(resource.URL)
			if !validURL || !accepted(kind) || len(resources) == domain.MaxItemResources {
				dropped++
				continue
			}
			resource.URL = cleanURL
			resource.ResourceType = kind
			resource.Title = clean(resource.Title, maxResourceTitleRunes)
			resources = append(resources, resource)
		}
		item.Resources = resources
		out[i] = item
	}
	return out, dropped
}

// outputControl reports whether a text loses the character r, which follows before: a
// control or format character, or one that the curriculum may not contain either because
// nobody can see it.
func outputControl(before, r rune) bool {
	return unicode.In(r, unicode.Cc, unicode.Cf) || graph.Invisible(before, r)
}

func cleanText(text string, limit int) string {
	var out strings.Builder
	count := 0
	space := false
	r := rune(-1)
	for _, next := range text {
		before := r
		r = next
		if unicode.IsSpace(r) {
			space = count > 0
			continue
		}
		if outputControl(before, r) {
			continue
		}
		if space {
			if count+1 >= limit {
				break
			}
			out.WriteByte(' ')
			count++
		}
		space = false
		if count == limit {
			break
		}
		out.WriteRune(r)
		count++
	}
	return out.String()
}
