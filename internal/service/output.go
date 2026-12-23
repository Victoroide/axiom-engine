package service

import (
	"strings"
	"unicode"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

const (
	maxExplanationRunes   = 1000
	maxResourceTitleRunes = domain.MaxResourceTitleRunes
)

func sanitizeOutput(items []domain.PlanItem, profile string, preserveDisplayJoins bool) ([]domain.PlanItem, int) {
	clean := cleanText
	if preserveDisplayJoins {
		clean = cleanDisplayText
	}
	out := make([]domain.PlanItem, len(items))
	dropped := 0
	for i, item := range items {
		item.Explanation = clean(item.Explanation, maxExplanationRunes)
		resources := make([]domain.Resource, 0, domain.MaxItemResources)
		for _, resource := range item.Resources {
			kind := strings.ToLower(strings.TrimSpace(resource.ResourceType))
			cleanURL, validURL := domain.CleanResourceURL(resource.URL)
			if !validURL || !domain.ResourceTypeFits(profile, kind) || len(resources) == domain.MaxItemResources {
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

func outputControl(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }

func cleanText(text string, limit int) string {
	var out strings.Builder
	count := 0
	space := false
	for _, r := range text {
		if unicode.IsSpace(r) {
			space = count > 0
			continue
		}
		if outputControl(r) {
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
