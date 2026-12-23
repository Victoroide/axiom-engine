package contract_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// TestApprovedLinksArriveUnchanged asks for plans of all topics of the example
// curriculum in every learning style, with a model that adds good and bad links
// of its own. Each item has to hold exactly the approved links, and the study
// order of the topic the same ones, or the first three without a learning style.
func TestApprovedLinksArriveUnchanged(t *testing.T) {
	data, err := os.ReadFile("../../examples/graphs/computer-science.json")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := graph.Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	styles, kinds := acceptedByCode(t)
	var every []string
	for _, style := range styles {
		every = append(every, kinds[style]...)
	}
	_, router := loadContract(t)
	for _, tc := range []struct {
		name          string
		kinds         []string
		fitting, rest int
	}{
		{"one article for each topic", []string{"article"}, 1070, 3210},
		{"three for every learning style", every, 4280, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			approved := make(map[string][]domain.Resource)
			topics := plain.Topics("")
			entries := make([]string, len(topics))
			for i, topic := range topics {
				for _, kind := range tc.kinds {
					approved[topic.Name] = append(approved[topic.Name], domain.Resource{Title: topic.Name + ": " + kind, URL: fmt.Sprintf("https://approved.example/%d/%s?a=1&b=%%20", i, kind), ResourceType: kind})
				}
				entry, err := json.Marshal(map[string]any{"topic": topic.Name, "resources": approved[topic.Name]})
				if err != nil {
					t.Fatal(err)
				}
				entries[i] = string(entry)
			}
			g, err := graph.Decode(strings.NewReader("[" + strings.Join(entries, ",") + "," + strings.TrimSpace(string(data))[1:]))
			if err != nil {
				t.Fatal(err)
			}
			app := linkedApp(t, g)
			fitting, rest := 0, 0
			for i, topic := range topics {
				for _, style := range styles {
					body, err := json.Marshal(domain.AdaptivePlanRequest{FailedTopics: []string{topic.Name}, VARKProfile: style})
					if err != nil {
						t.Fatal(err)
					}
					req := request(http.MethodPost, planPath, string(body))
					resp := call(t, app, req, http.StatusOK, "")
					if i == 0 {
						validateResponse(t, router, req, resp)
					}
					var plan domain.PlanResponse
					if err := json.Unmarshal(resp.Body, &plan); err != nil {
						t.Fatal(err)
					}
					order := studyOrder(t, app, topic.Name, style)
					if len(order) != len(plan.Items) {
						t.Fatalf("the study order of %s has %d topics, the plan %d", topic.Name, len(order), len(plan.Items))
					}
					for i, item := range plan.Items {
						if order[i].Name != item.Topic || !slices.Equal(order[i].Resources, item.Resources) {
							t.Fatalf("the study order for %s has %+v, the plan %+v", style, order[i], item)
						}
						want := slices.DeleteFunc(slices.Clone(approved[item.Topic]), func(link domain.Resource) bool { return !slices.Contains(kinds[style], link.ResourceType) })
						if len(want) > 0 {
							fitting++
						} else {
							rest++
							want = approved[item.Topic][:min(3, len(approved[item.Topic]))]
						}
						if !slices.Equal(item.Resources, want) {
							t.Fatalf("%s for %s has %v, want %v", item.Topic, style, item.Resources, want)
						}
					}
				}
				for _, entry := range studyOrder(t, app, topic.Name, "") {
					if want := approved[entry.Name][:min(3, len(approved[entry.Name]))]; !slices.Equal(entry.Resources, want) {
						t.Fatalf("the study order has %v for %s, want %v", entry.Resources, entry.Name, want)
					}
				}
			}
			req := request(http.MethodPost, orderPath, `{"target_topics":["Recursion"],"vark_profile":"visual"}`)
			validateResponse(t, router, req, call(t, app, req, http.StatusOK, ""))
			if fitting != tc.fitting || rest != tc.rest {
				t.Errorf("%d items with fitting links and %d with others, want %d and %d", fitting, rest, tc.fitting, tc.rest)
			}
		})
	}
}

// studyOrder returns the topics for one target. An empty style is left out.
func studyOrder(t *testing.T, app *fiber.App, target, style string) []domain.StudyTopic {
	t.Helper()
	body := domain.StudyOrderRequest{TargetTopics: []string{target}}
	if style != "" {
		body.VARKProfile = &style
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var order domain.StudyOrderResponse
	if err := json.Unmarshal(call(t, app, request(http.MethodPost, orderPath, string(data)), http.StatusOK, "").Body, &order); err != nil {
		t.Fatal(err)
	}
	return order.Topics
}

// linkedApp serves g without the prompt budget and rate limit that would refuse
// some plans. Its model returns every item with links of its own.
func linkedApp(t *testing.T, g *graph.InMemoryGraph) *fiber.App {
	t.Helper()
	cfg, err := config.Load(func(key string) string {
		return map[string]string{
			"AXIOM_INTERNAL_TOKEN": "contract-internal-token-0123456789", "RATE_LIMIT_MAX": "1000000", "LLM_MAX_PREREQUISITES": "40",
			"LLM_MAX_CONTEXT_EDGES": "2000", "LLM_MAX_TOPIC_INPUT_BYTES": "200000", "LLM_MAX_REQUEST_INPUT_BYTES": "200000",
		}[key]
	})
	if err != nil {
		t.Fatal(err)
	}
	return server.New(cfg, server.Dependencies{Graph: g, Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Planner: plannerFunc(func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
		topics := append(slices.Clone(req.PrerequisiteOrder), req.Topic)
		items := make([]domain.PlanItem, len(topics))
		for i, topic := range topics {
			item := domain.PlanItem{Topic: topic, Explanation: "Practice"}
			for _, kind := range []string{"video", "article", "podcast", "lab", "Diagram", "blog"} {
				item.Resources = append(item.Resources, domain.Resource{Title: "Made up", URL: "https://model.example/" + kind, ResourceType: kind}, domain.Resource{Title: "Made up", URL: "ftp://model.example", ResourceType: kind})
			}
			items[i] = item
		}
		return items, nil
	})})
}
