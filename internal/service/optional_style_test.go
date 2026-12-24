package service

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

func TestPlanWithoutLearningStyleTakesEveryKnownType(t *testing.T) {
	g := linkedGraph(t, nil)
	for _, style := range []string{"visual", "auditory", "read_write", "kinesthetic"} {
		for _, kind := range domain.ResourceTypes(style) {
			t.Run(kind, func(t *testing.T) {
				want := approved(kind)
				links, _ := linkedPlan(t, g, inventive(want), "", Options{})
				if !reflect.DeepEqual(links["Merge Sort"], want) {
					t.Fatalf("links = %+v, want %+v", links["Merge Sort"], want)
				}
			})
		}
	}
}

func TestPlanWithoutLearningStyleKeepsTheOtherLinkRules(t *testing.T) {
	for name, tc := range map[string]struct {
		links   []domain.Resource
		want    []domain.Resource
		dropped int
	}{
		"unknown types": {approved("video", "game", "visual", "", "lab"), []domain.Resource{approved("video")[0], approved("", "", "", "", "lab")[4]}, 3},
		"four links":    {approved("video", "podcast", "article", "lab"), approved("video", "podcast", "article"), 1},
		"refused URL":   {[]domain.Resource{{Title: "a", URL: "ftp://files.example/a", ResourceType: "video"}}, []domain.Resource{}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			items, dropped := sanitizeOutput([]domain.PlanItem{{Resources: tc.links}}, "", false)
			if !reflect.DeepEqual(items[0].Resources, tc.want) || dropped != tc.dropped {
				t.Fatalf("links = %+v, dropped = %d, want %+v and %d", items[0].Resources, dropped, tc.want, tc.dropped)
			}
		})
	}
}

func TestPlanWithoutLearningStyleHasTheFirstApprovedLinks(t *testing.T) {
	links := approved("lab", "video", "podcast", "article", "diagram")
	g := linkedGraph(t, map[string][]domain.Resource{"Recursion": links, "Functions": links[:2]})
	order, err := StudyOrderContext(t.Context(), domain.StudyOrderRequest{TargetTopics: []string{"Merge Sort"}}, 10, 10, g)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := linkedPlan(t, g, inventive(nil), "", Options{})
	if !reflect.DeepEqual(plan["Recursion"], links[:3]) {
		t.Errorf("links = %+v, want the first three of %+v", plan["Recursion"], links)
	}
	for _, topic := range order.Topics {
		if fmt.Sprint(plan[topic.Name]) != fmt.Sprint(topic.Resources) {
			t.Errorf("%s: plan has %+v, study order %+v", topic.Name, plan[topic.Name], topic.Resources)
		}
	}
}
