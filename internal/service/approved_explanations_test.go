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
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

// Whatever the curriculum, the request, the settings and the reply are: a topic of
// the plan with an approved explanation has one item with this text and nothing of
// the model, and every other item has the text of the model.
func TestApprovedExplanationsProperty(t *testing.T) {
	const approvedMark, modelMark = "APPROVED", "MODEL"
	rapid.Check(t, func(t *rapid.T) {
		names, g := drawCurriculum(t, 7)
		objects := make([]any, 0)
		for _, tuple := range g.All() {
			objects = append(objects, tuple)
		}
		texts, links := make(map[string]string), make(map[string][]domain.Resource)
		for i, name := range names {
			entry := map[string]any{"topic": name}
			if rapid.Bool().Draw(t, "text") {
				texts[name] = fmt.Sprintf("%s  %d <b> & \"می\u200cخواهم\"", approvedMark, i)
				entry["explanation"] = texts[name]
			}
			if rapid.Bool().Draw(t, "links") {
				links[name] = []domain.Resource{{Title: approvedMark, URL: fmt.Sprintf("http://10.0.0.7/%d", i), ResourceType: "video"}}
				entry["resources"] = links[name]
			}
			if len(entry) > 1 {
				objects = append(objects, entry)
			}
		}
		g = decodeObjects(t, objects)

		failed := rapid.SliceOfNDistinct(rapid.SampledFrom(names), 1, 3, rapid.ID).Draw(t, "failed")
		mastered := slices.DeleteFunc(rapid.SliceOfDistinct(rapid.SampledFrom(names), rapid.ID).Draw(t, "mastered"), func(name string) bool { return slices.Contains(failed, name) })
		inPlan := make(map[string]bool)
		for _, name := range failed {
			for _, topic := range append(g.GetPrerequisiteChain(name), name) {
				inPlan[topic] = !slices.Contains(mastered, topic)
			}
		}

		// The model leaves topics out, writes them twice or in capitals, and invents some.
		replies := make(map[string][]domain.PlanItem)
		for _, name := range failed {
			reply := make([]domain.PlanItem, 0, 2*len(names)+2)
			for _, topic := range append(slices.Clone(names), "Invented") {
				least := 0
				if topic == name {
					least = 1
				}
				for range rapid.IntRange(least, 2).Draw(t, "times") {
					if rapid.Bool().Draw(t, "capitals") {
						topic = strings.ToUpper(topic)
					}
					reply = append(reply, domain.PlanItem{
						Topic: topic, Explanation: modelMark, ExplanationSource: modelMark, PrerequisiteChain: []string{modelMark}, Priority: 99,
						Resources: []domain.Resource{{Title: modelMark, URL: "https://model.example/" + modelMark, ResourceType: "video"}},
					})
				}
			}
			replies[name] = reply
		}
		planner := plannerFunc(func(_ context.Context, req TopicRequest) ([]domain.PlanItem, error) {
			if text := fmt.Sprintf("%+v", req); strings.Contains(text, approvedMark) {
				return nil, fmt.Errorf("the request holds an approved text: %s", text)
			}
			return slices.Clone(replies[req.Topic]), nil
		})
		opts := Options{Logger: slog.New(slog.DiscardHandler), LLMTimeout: time.Second, MaxFailedTopics: 10, ApprovedLinksOnly: rapid.Bool().Draw(t, "approved links only")}
		if rapid.Bool().Draw(t, "check") {
			opts.ResourceLinks = NewResourceLinkChecker(time.Second, &recordingPolicy{}, nil) // It refuses every address.
		}
		requested := slices.Clone(failed)
		if rapid.Bool().Draw(t, "requested in capitals") {
			requested[0] = strings.ToUpper(requested[0])
		}
		plan, err := NewReasoningService(g, planner, opts).GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: requested, MasteredTopics: mastered})
		if err != nil {
			t.Fatal(err)
		}

		seen := make(map[string]bool)
		for i, item := range plan.Items {
			if seen[item.Topic] || !inPlan[item.Topic] || item.Priority != i+1 || !slices.Equal(item.PrerequisiteChain, g.GetPrerequisiteChain(item.Topic)) {
				t.Fatalf("item %d is wrong: %+v", i, item)
			}
			seen[item.Topic] = true
			text, ok := texts[item.Topic]
			if !ok {
				if item.Explanation != modelMark || item.ExplanationSource != "model" {
					t.Fatalf("%s has no approved explanation, but %+v", item.Topic, item)
				}
				continue
			}
			source := ""
			if len(links[item.Topic]) > 0 {
				source = "approved"
			}
			if item.Explanation != text || item.ExplanationSource != "approved" || item.Resources == nil || !slices.Equal(item.Resources, links[item.Topic]) || item.ResourcesSource != source {
				t.Fatalf("%s = %+v, want the text %q and the links %+v", item.Topic, item, text, links[item.Topic])
			}
			if strings.Contains(fmt.Sprintf("%+v", item), modelMark) {
				t.Fatalf("something of the model is in %+v", item)
			}
		}
		for topic := range inPlan {
			if inPlan[topic] && !seen[topic] && (texts[topic] != "" || slices.Contains(failed, topic)) {
				t.Fatalf("%s has no item in %+v", topic, plan.Items)
			}
		}
	})
}

func explainedGraph(t *testing.T, entries string) *graph.Snapshot {
	t.Helper()
	path := filepath.Join(t.TempDir(), "curriculum.json")
	if err := os.WriteFile(path, []byte(`[{"subject":"Merge Sort","relation":"depends_on","object":"Recursion"},{"subject":"Recursion","relation":"depends_on","object":"Functions"}`+entries+`]`), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshot, err := graph.LoadSnapshot(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// The model still has to answer for a failed topic, also if its text is approved.
func TestApprovedExplanationDoesNotReplaceAReply(t *testing.T) {
	g := explainedGraph(t, `,{"topic":"Recursion","explanation":"Approved"},{"topic":"Functions","explanation":"Approved"}`).Graph()
	planner := plannerFunc(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{{Topic: "Functions", Explanation: "Model"}}, nil
	})
	svc := NewReasoningService(g, planner, Options{LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: slog.New(slog.DiscardHandler)})
	if _, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}}); !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("error = %v, want %v", err, ErrInvalidOutput)
	}
}

// The links of the model that go with its text are neither checked nor counted, and
// an item that the model left out is not missing.
func TestApprovedExplanationsAndTheCounters(t *testing.T) {
	g := explainedGraph(t, `,{"topic":"Merge Sort","explanation":"Approved"},{"topic":"Recursion","explanation":"Approved"}`).Graph()
	bad := []domain.Resource{{Title: "x", URL: "ftp://model.example", ResourceType: "video"}, {Title: "x", URL: "https://model.example/a", ResourceType: "video"}}
	planner := plannerFunc(func(context.Context, TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{{Topic: "Functions", Explanation: "Model", Resources: bad}, {Topic: "MERGE SORT", Explanation: "Model", Resources: bad}}, nil
	})
	policy, recorder := &recordingPolicy{}, metrics.New()
	svc := NewReasoningService(g, planner, Options{
		LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: slog.New(slog.DiscardHandler),
		Metrics: recorder, ResourceLinks: NewResourceLinkChecker(time.Second, policy, recorder),
	})
	plan, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Merge Sort"}, VARKProfile: "visual"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(policy.urls, []string{"https://model.example/a"}) {
		t.Errorf("checked %v, want only the link of Functions", policy.urls)
	}
	meta := plan.Meta
	meta.LLMLatencyMs, meta.TotalLatencyMs = 0, 0
	if want := (domain.PipelineMeta{SubgraphTuples: 2, TopicsProcessed: 1, ItemsGenerated: 2, ItemsValidated: 3, ResourcesUnreachable: 1}); !reflect.DeepEqual(meta, want) {
		t.Errorf("meta = %+v, want %+v", meta, want)
	}
	scrape := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(scrape, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if body, _ := io.ReadAll(scrape.Body); !strings.Contains(string(body), "axiom_plan_resources_dropped_total 1\n") {
		t.Errorf("want one dropped link, that of Functions, in\n%s", body)
	}
}

// A mastered topic with a text has no item, and does not count as one that was
// dropped.
func TestApprovedExplanationOfAMasteredTopic(t *testing.T) {
	g := explainedGraph(t, `,{"topic":"Functions","explanation":"Approved"}`).Graph()
	planner := plannerFunc(func(_ context.Context, req TopicRequest) ([]domain.PlanItem, error) {
		return []domain.PlanItem{{Topic: req.Topic, Explanation: "Model"}}, nil
	})
	svc := NewReasoningService(g, planner, Options{LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: slog.New(slog.DiscardHandler)})
	plan, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, MasteredTopics: []string{"functions"}})
	if err != nil || len(plan.Items) != 1 || plan.Items[0].Topic != "Recursion" || plan.Meta.ItemsDropped != 0 || plan.Meta.ItemsSkippedMastered != 1 {
		t.Fatalf("plan = %+v, error = %v, want only Recursion and one mastered topic", plan, err)
	}
}

// A plan keeps the texts of the curriculum that it started with, also when a reload
// changes, removes or adds them while the model answers.
func TestGraphReloadKeepsTheExplanationsOfARunningPlan(t *testing.T) {
	first, second, none := explainedGraph(t, `,{"topic":"Functions","explanation":"First"}`), explainedGraph(t, `,{"topic":"Functions","explanation":"Second"}`), explainedGraph(t, "")
	for name, tc := range map[string]struct {
		start, reload *graph.Snapshot
		want          [2]string
	}{
		"text changed": {first, second, [2]string{"First", "approved"}},
		"text removed": {first, none, [2]string{"First", "approved"}},
		"text added":   {none, second, [2]string{"Model", "model"}},
	} {
		t.Run(name, func(t *testing.T) {
			curriculum := graph.NewCurriculum(tc.start)
			planner := plannerFunc(func(_ context.Context, req TopicRequest) ([]domain.PlanItem, error) {
				curriculum.Publish(tc.reload)
				return []domain.PlanItem{{Topic: req.Topic, Explanation: "Model"}}, nil
			})
			svc := NewReasoningServiceWithCurriculum(curriculum, planner, Options{LLMTimeout: time.Second, MaxFailedTopics: 1, Logger: slog.New(slog.DiscardHandler)})
			plan, err := svc.GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Functions"}})
			if err != nil || len(plan.Items) != 1 || [2]string{plan.Items[0].Explanation, plan.Items[0].ExplanationSource} != tc.want {
				t.Fatalf("plan = %+v, error = %v, want %v", plan.Items, err, tc.want)
			}
		})
	}
}

// The lists have the texts too, in the place that the API description gives, and no
// field for a topic without one.
func TestStudyTopicsCarryTheExplanations(t *testing.T) {
	g := explainedGraph(t, `,{"topic":"Functions","explanation":"A <b> & c","resources":[{"title":"T","url":"https://approved.example","resource_type":"video"}]}`).Graph()
	const functions = `{"name":"Functions","prerequisites":[],"dependents":["Recursion"],"explanation":"A \u003cb\u003e \u0026 c","resources":[{"title":"T","url":"https://approved.example","resource_type":"video"}]}`
	order, err := StudyOrderContext(t.Context(), domain.StudyOrderRequest{TargetTopics: []string{"Recursion"}}, 10, 10, g)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NextTopicsContext(t.Context(), domain.NextTopicsRequest{}, 10, 10, g)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		topics []domain.StudyTopic
		want   string
	}{
		"study order": {order.Topics, `[` + functions + `,{"name":"Recursion","prerequisites":["Functions"],"dependents":["Merge Sort"]}]`},
		"next topics": {next.Topics, `[` + functions + `]`},
	} {
		if got, err := json.Marshal(tc.topics); err != nil || string(got) != tc.want {
			t.Errorf("%s: %s, error %v, want %s", name, got, err, tc.want)
		}
	}
}
