package service

import (
	"context"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// linkedServers stands in for all servers that links lead to. It answers 404 for paths
// that start with /gone and 200 for others, and counts the requests for each path.
type linkedServers struct {
	mu   sync.Mutex
	hits map[string]int
}

func (s *linkedServers) checker() *ResourceLinkChecker {
	s.hits = make(map[string]int)
	checker := NewResourceLinkChecker(time.Second, nil, nil)
	checker.client.Transport = resourceLinkRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.hits[req.URL.Path]++
		if strings.HasPrefix(req.URL.Path, "/gone") {
			return linkResponse(req, http.StatusNotFound), nil
		}
		return linkResponse(req, http.StatusOK), nil
	})
	return checker
}

func (s *linkedServers) requireOnce(t *testing.T, paths ...string) {
	t.Helper()
	want := make(map[string]int, len(paths))
	for _, path := range paths {
		want[path] = 1
	}
	if !maps.Equal(s.hits, want) {
		t.Errorf("requests = %v, want one for each of %v", s.hits, paths)
	}
}

func linkedItem(topic string, paths ...string) domain.PlanItem {
	item := domain.PlanItem{Topic: topic, Explanation: "Practice"}
	for _, path := range paths {
		item.Resources = append(item.Resources, domain.Resource{Title: path, URL: "https://links.example" + path, ResourceType: "video"})
	}
	return item
}

func linkCount(items []domain.PlanItem) int {
	count := 0
	for _, item := range items {
		count += len(item.Resources)
	}
	return count
}

func TestOnlyLinksOfThePlanAreRequested(t *testing.T) {
	var servers linkedServers
	svc := newService(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{
			linkedItem("Quantum Basket Weaving", "/unknown"),
			linkedItem("Generics", "/not-asked"),
			linkedItem("Functions", "/mastered"),
			linkedItem(r.Topic, "/first", "/second", "/third", "/fourth"),
			linkedItem(r.Topic, "/repeated-topic"),
		}, nil
	})
	svc.resourceLinks = servers.checker()
	req := request("Recursion")
	req.MasteredTopics = []string{"Functions"}
	got, err := svc.GeneratePlan(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	servers.requireOnce(t, "/first", "/second", "/third")
	if len(got.Items) != 1 || len(got.Items[0].Resources) != 3 || got.Meta.ItemsDropped != 3 || got.Meta.ResourcesUnreachable != 0 {
		t.Errorf("plan = %+v", got)
	}
}

func TestPlanWithoutItsTopicRequestsNoLinks(t *testing.T) {
	var servers linkedServers
	svc := newService(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{linkedItem("Functions", "/prerequisite")}, nil
	})
	svc.resourceLinks = servers.checker()
	if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); err == nil {
		t.Fatal("a plan without its topic passed")
	}
	servers.requireOnce(t)
}

// A fragment never reaches the server, so links that differ only there are one address
// with one result.
func TestLinksToOneAddressAreRequestedOnce(t *testing.T) {
	var servers linkedServers
	svc := newService(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{linkedItem("Functions", "/guide", "/guide#calls", "/gone#calls"), linkedItem(r.Topic, "/guide#recursion", "/gone", "/guide")}, nil
	})
	svc.resourceLinks = servers.checker()
	got, err := svc.GeneratePlan(t.Context(), request("Recursion"))
	if err != nil {
		t.Fatal(err)
	}
	servers.requireOnce(t, "/guide", "/gone")
	if got.Meta.ResourcesUnreachable != 2 {
		t.Errorf("%d links unreachable, want 2", got.Meta.ResourcesUnreachable)
	}
	var urls []string
	for _, item := range got.Items {
		for _, resource := range item.Resources {
			urls = append(urls, strings.TrimPrefix(resource.URL, "https://links.example/"))
		}
	}
	if want := []string{"guide", "guide#calls", "guide#recursion", "guide"}; !slices.Equal(urls, want) {
		t.Errorf("links = %v, want %v", urls, want)
	}
}

// The calls of a divided topic and both tries of a call can name the same topic. The
// plan has the first item, and only its links are requested.
func TestLinksOfDividedTopicAndSecondTry(t *testing.T) {
	t.Run("divided topic", func(t *testing.T) {
		var servers linkedServers
		calls := 0
		var mu sync.Mutex
		planner := plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			topics := append(slices.Clone(r.PrerequisiteOrder), r.Topic)
			items := make([]domain.PlanItem, 0, len(topics)+1)
			items = append(items, linkedItem("Unknown", fmt.Sprintf("/unknown/%d", calls)))
			for _, topic := range topics {
				items = append(items, linkedItem(topic, "/"+strings.ReplaceAll(topic, " ", "-")+"/"+fmt.Sprint(calls)))
			}
			return items, nil
		})
		budget := config.DefaultPromptBudget()
		budget.MaxPrerequisites = 2
		svc := longTopicService(graph.NewInMemoryGraph(), planner, Options{PromptBudget: budget, ResourceLinks: servers.checker()})
		got, err := svc.GeneratePlan(t.Context(), request("Design Patterns"))
		if err != nil {
			t.Fatal(err)
		}
		if calls < 2 {
			t.Fatalf("%d calls, want a divided topic", calls)
		}
		if len(servers.hits) != len(got.Items) || linkCount(got.Items) != len(got.Items) {
			t.Errorf("%d addresses requested for %d items: %v", len(servers.hits), len(got.Items), servers.hits)
		}
	})
	t.Run("second try", func(t *testing.T) {
		var servers linkedServers
		calls := 0
		svc := newRetryService(plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
			if calls++; calls == 1 {
				return []domain.PlanItem{linkedItem("Functions", "/first-try"), linkedItem("Unknown", "/unknown")}, nil
			}
			return []domain.PlanItem{linkedItem("Functions", "/second-try"), linkedItem(r.Topic, "/topic")}, nil
		}), Options{MaxRetriesPerPlan: 1, ResourceLinks: servers.checker()})
		if _, err := svc.GeneratePlan(t.Context(), request("Recursion")); err != nil {
			t.Fatal(err)
		}
		servers.requireOnce(t, "/first-try", "/topic")
	})
}

func TestApprovedLinksAreNotRequested(t *testing.T) {
	g, err := graph.Decode(strings.NewReader(`[{"subject":"Loops","relation":"depends_on","object":"Variables"},
{"topic":"Variables","resources":[{"title":"Approved","url":"https://links.example/approved","resource_type":"video"}]}]`))
	if err != nil {
		t.Fatal(err)
	}
	var servers linkedServers
	svc := NewReasoningService(g, plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{linkedItem("Variables", "/of-the-model"), linkedItem(r.Topic, "/topic")}, nil
	}), Options{LLMTimeout: time.Second, MaxFailedTopics: 10, ResourceLinks: servers.checker()})
	got, err := svc.GeneratePlan(t.Context(), request("Loops"))
	if err != nil {
		t.Fatal(err)
	}
	servers.requireOnce(t, "/topic")
	if linkCount(got.Items) != 2 || got.Items[0].Resources[0].Title != "Approved" {
		t.Errorf("plan = %+v", got.Items)
	}
}

// A curriculum can have a topic with far more prerequisites than the calls of a plan
// ask for, and a reply can have an item for each of them.
func TestLinksOfOnePlanAreLimited(t *testing.T) {
	const prerequisites = 60
	tuples := make([]string, prerequisites)
	for i := range tuples {
		tuples[i] = fmt.Sprintf(`{"subject":"Goal","relation":"depends_on","object":"Part %d"}`, i)
	}
	g, err := graph.Decode(strings.NewReader("[" + strings.Join(tuples, ",") + "]"))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ topics, prerequisites, want int }{
		{1, 12, 39}, {1, 3, 39}, {1, 14, 45}, {2, 12, 78}, {10, 12, 183}, {math.MaxInt, math.MaxInt, 183},
	} {
		t.Run(fmt.Sprint(tc.topics, tc.prerequisites), func(t *testing.T) {
			var servers linkedServers
			svc := NewReasoningService(g, plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
				items := make([]domain.PlanItem, 0, prerequisites+1)
				items = append(items, linkedItem(r.Topic, "/goal/1", "/goal/2", "/goal/3"))
				for i := range prerequisites {
					items = append(items, linkedItem(fmt.Sprintf("Part %d", i), fmt.Sprintf("/%d/1", i), fmt.Sprintf("/%d/2", i), fmt.Sprintf("/%d/3", i)))
				}
				return items, nil
			}), Options{LLMTimeout: time.Second, MaxFailedTopics: 10, ResourceLinks: servers.checker()})
			prepared, err := svc.PreparePlan(t.Context(), request("Goal"))
			if err != nil {
				t.Fatal(err)
			}
			svc.maxFailedTopics, svc.promptBudget.MaxPrerequisites = tc.topics, tc.prerequisites
			got, err := prepared.Generate(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			all := 3 * (prerequisites + 1)
			if len(servers.hits) != tc.want || linkCount(got.Items) != tc.want || got.Meta.ResourcesUnreachable != all-tc.want || len(got.Items) != prerequisites+1 {
				t.Errorf("%d requests, %d links, %d unreachable, %d items; want %d links", len(servers.hits), linkCount(got.Items), got.Meta.ResourcesUnreachable, len(got.Items), tc.want)
			}
		})
	}
}
