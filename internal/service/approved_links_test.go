package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

func approved(kinds ...string) []domain.Resource {
	links := make([]domain.Resource, len(kinds))
	for i, kind := range kinds {
		links[i] = domain.Resource{Title: kind, URL: fmt.Sprintf("https://approved.example/%d", i), ResourceType: kind}
	}
	return links
}

// linkedGraph is the curriculum Merge Sort -> Recursion -> Functions with approved links.
func linkedGraph(t *testing.T, links map[string][]domain.Resource) *graph.InMemoryGraph {
	t.Helper()
	objects := append(make([]any, 0, 2+len(links)),
		domain.GraphTuple{Subject: "Merge Sort", Relation: "depends_on", Object: "Recursion"},
		domain.GraphTuple{Subject: "Recursion", Relation: "depends_on", Object: "Functions"},
	)
	for topic, resources := range links {
		objects = append(objects, map[string]any{"topic": topic, "resources": resources})
	}
	data, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// inventive answers with the given links for the topic and each prerequisite.
type inventive []domain.Resource

func (links inventive) GenerateTopic(_ context.Context, req TopicRequest) ([]domain.PlanItem, error) {
	topics := append(slices.Clone(req.PrerequisiteOrder), req.Topic)
	items := make([]domain.PlanItem, len(topics))
	for i, topic := range topics {
		items[i] = domain.PlanItem{Topic: topic, Explanation: "Practice", Resources: links}
	}
	return items, nil
}

func linkedPlan(t *testing.T, g *graph.InMemoryGraph, planner Planner, profile string, opts Options) (map[string][]domain.Resource, domain.PipelineMeta) {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	opts.LLMTimeout, opts.MaxFailedTopics = time.Second, 10
	plan, err := NewReasoningService(g, planner, opts).GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Merge Sort"}, VARKProfile: profile})
	if err != nil {
		t.Fatal(err)
	}
	links := make(map[string][]domain.Resource)
	for _, item := range plan.Items {
		if item.Resources == nil {
			t.Errorf("the resources of %s are null in JSON", item.Topic)
		}
		links[item.Topic] = item.Resources
	}
	return links, plan.Meta
}

func TestPlanLinksByLearningStyle(t *testing.T) {
	mixed := approved("article", "video", "lab", "podcast", "diagram", "infographic", "exercise")
	for name, tc := range map[string]struct {
		links   []domain.Resource
		profile string
		want    []domain.Resource
	}{
		"only those that fit":        {mixed, "visual", []domain.Resource{mixed[1], mixed[4], mixed[5]}},
		"one that fits":              {mixed, "auditory", []domain.Resource{mixed[3]}},
		"in the order of the file":   {mixed, "kinesthetic", []domain.Resource{mixed[2], mixed[6]}},
		"none fits, one link":        {approved("article"), "visual", approved("article")},
		"none fits, the first three": {approved("article", "lab", "podcast", "exercise"), "visual", approved("article", "lab", "podcast")},
	} {
		t.Run(name, func(t *testing.T) {
			g := linkedGraph(t, map[string][]domain.Resource{"Recursion": tc.links})
			fromModel := []domain.Resource{{Title: "Made up", URL: "https://model.example/a", ResourceType: "video"}, {Title: "Made up", URL: "https://model.example/a", ResourceType: "article"}}
			got, _ := linkedPlan(t, g, inventive(fromModel), tc.profile, Options{})
			if !slices.Equal(got["Recursion"], tc.want) {
				t.Errorf("links = %+v, want %+v", got["Recursion"], tc.want)
			}
			// A topic without approved links keeps those of the model that fit.
			for _, topic := range []string{"Functions", "Merge Sort"} {
				if want := tc.profile == "visual"; (len(got[topic]) == 1 && got[topic][0] == fromModel[0]) != want {
					t.Errorf("links of %s = %+v", topic, got[topic])
				}
			}
			got["Recursion"][0].URL = "changed"
			if g.ApprovedLinks("Recursion")[0] != tc.links[0] || fromModel[0].URL != "https://model.example/a" {
				t.Error("the plan shares its links with the curriculum or the model")
			}
		})
	}
}

func TestApprovedLinksOnly(t *testing.T) {
	fromModel := inventive{{Title: "Made up", URL: "https://model.example/a", ResourceType: "video"}}
	for name, links := range map[string]map[string][]domain.Resource{
		"one topic with links": {"Recursion": approved("video")},
		"no links at all":      nil,
	} {
		t.Run(name, func(t *testing.T) {
			got, _ := linkedPlan(t, linkedGraph(t, links), fromModel, "visual", Options{ApprovedLinksOnly: true})
			want := map[string][]domain.Resource{"Functions": {}, "Recursion": append([]domain.Resource{}, links["Recursion"]...), "Merge Sort": {}}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("links = %+v, want %+v", got, want)
			}
		})
	}
}

// With the switch, no link of the model is checked or counted, not even one of a
// topic that the curriculum does not have.
func TestApprovedLinksOnlyChecksNoLink(t *testing.T) {
	policy, recorder := &recordingPolicy{}, metrics.New()
	planner := plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
		links := inventive{{Title: "x", URL: "https://model.example/a", ResourceType: "video"}}
		items, err := links.GenerateTopic(ctx, req)
		return append(items, domain.PlanItem{Topic: "Unknown", Explanation: "Practice", Resources: links}), err
	})
	_, meta := linkedPlan(t, linkedGraph(t, nil), planner, "visual", Options{ApprovedLinksOnly: true, Metrics: recorder, ResourceLinks: NewResourceLinkChecker(time.Second, policy, recorder)})
	if len(policy.urls) > 0 || meta.ResourcesUnreachable != 0 {
		t.Errorf("checked %v, unreachable = %d, want none", policy.urls, meta.ResourcesUnreachable)
	}
}

// recordingPolicy refuses every address and keeps what it was asked.
type recordingPolicy struct {
	mu   sync.Mutex
	urls []string
}

func (p *recordingPolicy) ValidateURL(u *url.URL) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.urls = append(p.urls, u.String())
	return errResourceLinkInvalid
}

func (*recordingPolicy) ValidateAddress(netip.Addr) error { return errResourceLinkRefused }

// Approved links are not checked, and the model's links that they replace are
// neither checked nor counted as dropped, however the model spells the topic.
func TestApprovedLinksSkipPolicyAndCheck(t *testing.T) {
	private := []domain.Resource{{Title: "School", URL: "http://10.0.0.7:8443/r", ResourceType: "video"}}
	g := linkedGraph(t, map[string][]domain.Resource{"Recursion": private, "Merge Sort": approved("video")})
	bad := []domain.Resource{{Title: "x", URL: "ftp://model.example", ResourceType: "video"}, {Title: "x", URL: "https://model.example/a", ResourceType: "video"}}
	policy, recorder := &recordingPolicy{}, metrics.New()
	planner := plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
		items, err := inventive(bad).GenerateTopic(ctx, req)
		items[len(items)-1].Topic = strings.ToUpper(req.Topic) // Recursion keeps the spelling of the curriculum.
		return items, err
	})
	got, meta := linkedPlan(t, g, planner, "visual", Options{Metrics: recorder, ResourceLinks: NewResourceLinkChecker(time.Second, policy, recorder)})
	want := map[string][]domain.Resource{"Functions": {}, "Recursion": private, "Merge Sort": approved("video")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("links = %+v, want %+v", got, want)
	}
	if !slices.Equal(policy.urls, []string{"https://model.example/a"}) || meta.ResourcesUnreachable != 1 {
		t.Errorf("checked %v, unreachable = %d, want only the model's link of Functions", policy.urls, meta.ResourcesUnreachable)
	}
	scrape := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(scrape, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if body, _ := io.ReadAll(scrape.Body); !strings.Contains(string(body), "axiom_plan_resources_dropped_total 1\n") {
		t.Errorf("want one dropped resource, that of Functions, in\n%s", body)
	}
}

// Approved links do not reach the planner, so they cannot reach its provider.
func TestPlannerGetsNoApprovedLinks(t *testing.T) {
	g := linkedGraph(t, map[string][]domain.Resource{"Recursion": approved("video")})
	planner := plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
		if text := fmt.Sprintf("%+v", req); strings.Contains(text, "approved.example") {
			t.Errorf("the request holds an approved link: %s", text)
		}
		return inventive(nil).GenerateTopic(ctx, req)
	})
	if got, _ := linkedPlan(t, g, planner, "visual", Options{}); !slices.Equal(got["Recursion"], approved("video")) {
		t.Errorf("links = %+v", got)
	}
}

// Lists give the links of a plan for the same learning style, and the first
// three without one. The style changes nothing else.
func TestStudyTopicsCarryTheLinksOfAPlan(t *testing.T) {
	links := map[string][]domain.Resource{
		"Functions": approved("article", "video", "lab", "podcast", "diagram", "infographic", "exercise"),
		"Recursion": approved("article", "lab", "documentation", "textbook"),
	}
	g := linkedGraph(t, links)
	order := func(profile *string) []domain.StudyTopic {
		t.Helper()
		got, err := StudyOrderContext(t.Context(), domain.StudyOrderRequest{TargetTopics: []string{"Merge Sort"}, VARKProfile: profile}, 10, 10, g)
		if err != nil {
			t.Fatal(err)
		}
		return got.Topics
	}
	next := func(profile *string, mastered ...string) []domain.StudyTopic {
		t.Helper()
		got, err := NextTopicsContext(t.Context(), domain.NextTopicsRequest{MasteredTopics: mastered, VARKProfile: profile}, 10, 10, g)
		if err != nil || got.Total != 1 {
			t.Fatalf("next topics = %+v, error = %v", got, err)
		}
		return got.Topics
	}
	without := order(nil)
	if names := []string{without[0].Name, without[1].Name, without[2].Name}; !slices.Equal(names, []string{"Functions", "Recursion", "Merge Sort"}) {
		t.Fatalf("study order = %v", names)
	}
	for _, topic := range without[:2] {
		if !slices.Equal(topic.Resources, links[topic.Name][:3]) {
			t.Errorf("%s has the links %+v, want the first three", topic.Name, topic.Resources)
		}
	}
	for _, style := range []string{"visual", "auditory", "read_write", "kinesthetic"} {
		plan, _ := linkedPlan(t, g, inventive(nil), style, Options{})
		got := order(&style)
		for i, topic := range got {
			if !slices.Equal(topic.Resources, plan[topic.Name]) {
				t.Errorf("%s, %s: links = %+v, a plan has %+v", style, topic.Name, topic.Resources, plan[topic.Name])
			}
			topic.Resources = without[i].Resources
			if !reflect.DeepEqual(topic, without[i]) {
				t.Errorf("%s changes the topic %+v to %+v", style, without[i], topic)
			}
		}
		if topics := next(&style, "Functions"); topics[0].Name != "Recursion" || !slices.Equal(topics[0].Resources, plan["Recursion"]) {
			t.Errorf("%s: next topics = %+v, want the links %+v", style, topics, plan["Recursion"])
		}
	}
	if topics := next(nil); topics[0].Name != "Functions" || !slices.Equal(topics[0].Resources, links["Functions"][:3]) {
		t.Errorf("next topics = %+v", topics)
	}
	data, err := json.Marshal(without[2])
	if want := `{"name":"Merge Sort","prerequisites":["Recursion"],"dependents":[]}`; err != nil || string(data) != want {
		t.Errorf("a topic without links is %s, want %s", data, want)
	}
	// The topic list, the path and the graph stay as they are.
	path, _ := g.Path("Recursion")
	list, err := json.Marshal([]any{g.Topics(""), path, g.All()})
	if err != nil || strings.Contains(string(list), "approved.example") || strings.Contains(string(list), "resources") {
		t.Errorf("links in %s", list)
	}
}

func TestListsRefuseAWrongLearningStyle(t *testing.T) {
	g := linkedGraph(t, nil)
	_, want := linkedStyleError(t, g, "any")
	for _, style := range []string{"", "Visual", "video", " visual"} {
		_, orderErr := StudyOrderContext(t.Context(), domain.StudyOrderRequest{TargetTopics: []string{"Recursion"}, VARKProfile: &style}, 10, 10, g)
		_, nextErr := NextTopicsContext(t.Context(), domain.NextTopicsRequest{VARKProfile: &style}, 10, 10, g)
		_, planErr := linkedStyleError(t, g, style)
		failures := map[string]error{"study order": orderErr, "next topics": nextErr, "plan": planErr}
		if style == "" {
			// In a plan request an empty style means none; its servers refuse the text.
			delete(failures, "plan")
		}
		for name, err := range failures {
			var invalid *ValidationError
			if !errors.As(err, &invalid) || err.Error() != want.Error() {
				t.Errorf("%s with the learning style %q: error = %v, want %v", name, style, err, want)
			}
		}
	}
}

func linkedStyleError(t *testing.T, g *graph.InMemoryGraph, style string) (domain.PlanResponse, error) {
	t.Helper()
	return NewReasoningService(g, inventive(nil), Options{LLMTimeout: time.Second, MaxFailedTopics: 10, Logger: slog.New(slog.DiscardHandler)}).
		GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, VARKProfile: style})
}
