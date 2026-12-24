package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// origins returns the two origin fields of each item for a plan of Merge Sort.
func origins(t *testing.T, g *graph.InMemoryGraph, planner Planner, opts Options) map[string][2]string {
	t.Helper()
	opts.Logger, opts.LLMTimeout, opts.MaxFailedTopics = slog.New(slog.DiscardHandler), time.Second, 10
	plan, err := NewReasoningService(g, planner, opts).GeneratePlan(t.Context(), domain.AdaptivePlanRequest{FailedTopics: []string{"Merge Sort"}, VARKProfile: "visual"})
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string][2]string)
	for _, item := range plan.Items {
		got[item.Topic] = [2]string{item.ExplanationSource, item.ResourcesSource}
	}
	return got
}

func TestPlanItemsNameTheirOrigin(t *testing.T) {
	private := []domain.Resource{{Title: "School", URL: "http://10.0.0.7:8443/r", ResourceType: "video"}}
	g := linkedGraph(t, map[string][]domain.Resource{"Recursion": private, "Functions": approved("podcast")})
	video := []domain.Resource{{Title: "x", URL: "https://model.example/a", ResourceType: "video"}}
	missing := NewResourceLinkChecker(time.Second, nil, nil)
	missing.client.Transport = resourceLinkRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		return linkResponse(req, http.StatusNotFound), nil
	})
	model, linked, none := [2]string{"model", "model"}, [2]string{"model", "approved"}, [2]string{"model", ""}
	for _, tc := range []struct {
		name    string
		planner Planner
		opts    Options
		sort    [2]string // The origin for Merge Sort, which has no approved links.
	}{
		{"link of the model", inventive(video), Options{}, model},
		{"no link of the model", inventive(nil), Options{}, none},
		{"approved links only", inventive(video), Options{ApprovedLinksOnly: true}, none},
		{"wrong type", inventive(approved("lab")), Options{}, none},
		{"refused URL", inventive([]domain.Resource{{Title: "x", URL: "ftp://model.example", ResourceType: "video"}}), Options{}, none},
		{"one of two links left", inventive(append(approved("lab"), video...)), Options{}, model},
		{"link check refuses", inventive(video), Options{ResourceLinks: NewResourceLinkChecker(time.Second, &recordingPolicy{}, nil)}, none},
		{"link check finds nothing", inventive(video), Options{ResourceLinks: missing}, none},
		{"origin from the planner", plannerFunc(func(ctx context.Context, req TopicRequest) ([]domain.PlanItem, error) {
			items, err := inventive(nil).GenerateTopic(ctx, req)
			for i := range items {
				items[i].ExplanationSource, items[i].ResourcesSource = "approved", "approved"
			}
			return items, err
		}), Options{}, none},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Approved links keep their origin whatever happens to those of the model,
			// also a private address and a type that does not fit the request.
			want := map[string][2]string{"Functions": linked, "Recursion": linked, "Merge Sort": tc.sort}
			if got := origins(t, g, tc.planner, tc.opts); !reflect.DeepEqual(got, want) {
				t.Errorf("origins = %v, want %v", got, want)
			}
		})
	}
}

type randomPolicy struct{ refused map[string]bool }

func (p randomPolicy) ValidateURL(u *url.URL) error {
	if p.refused[u.Path] {
		return errors.New("refused")
	}
	return nil
}
func (randomPolicy) ValidateAddress(netip.Addr) error { return nil }

// Whatever the curriculum, the model and the settings are, the links of an item
// are all approved or all of the model, and the item says which.
func TestPlanOriginProperty(t *testing.T) {
	kinds := []string{"video", "diagram", "podcast", "article", "lab", "game"}
	rapid.Check(t, func(t *rapid.T) {
		names, g := drawCurriculum(t, 6)
		tuples := make([]any, 0)
		for _, tuple := range g.All() {
			tuples = append(tuples, tuple)
		}
		for _, name := range names {
			if rapid.Bool().Draw(t, "approved") {
				kind := rapid.SampledFrom(kinds[:5]).Draw(t, "approved kind")
				tuples = append(tuples, map[string]any{"topic": name, "resources": []domain.Resource{{Title: "a", URL: "https://approved.example/" + kind, ResourceType: kind}}})
			}
		}
		g = decodeObjects(t, tuples)
		opts := Options{Logger: slog.New(slog.DiscardHandler), LLMTimeout: time.Second, MaxFailedTopics: 10, ApprovedLinksOnly: rapid.Bool().Draw(t, "approved only")}
		if rapid.Bool().Draw(t, "check") {
			opts.ResourceLinks = NewResourceLinkChecker(time.Second, randomPolicy{map[string]bool{"/0": rapid.Bool().Draw(t, "refused 0"), "/1": rapid.Bool().Draw(t, "refused 1")}}, nil)
			opts.ResourceLinks.client.Transport = resourceLinkRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				return linkResponse(req, http.StatusOK), nil
			})
		}
		links := rapid.SliceOfN(rapid.Custom(func(t *rapid.T) domain.Resource {
			host := rapid.SampledFrom([]string{"https://model.example/0", "https://model.example/1", "ftp://model.example/2"}).Draw(t, "url")
			return domain.Resource{Title: "m", URL: host, ResourceType: rapid.SampledFrom(kinds).Draw(t, "kind")}
		}), 0, 5).Draw(t, "links")
		style := rapid.SampledFrom([]string{"", "visual", "auditory", "read_write", "kinesthetic"}).Draw(t, "style")
		plan, err := NewReasoningService(g, inventive(links), opts).GeneratePlan(context.Background(), domain.AdaptivePlanRequest{FailedTopics: []string{names[len(names)-1]}, VARKProfile: style})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range plan.Items {
			want := ""
			for _, link := range item.Resources {
				source := "model"
				if u, _ := url.Parse(link.URL); u.Hostname() == "approved.example" {
					source = "approved"
				}
				if want != "" && want != source {
					t.Fatalf("%s mixes links: %+v", item.Topic, item.Resources)
				}
				want = source
			}
			if item.ResourcesSource != want || item.ExplanationSource != "model" {
				t.Fatalf("%s: sources = %q and %q for the links %+v", item.Topic, item.ExplanationSource, item.ResourcesSource, item.Resources)
			}
		}
	})
}

func decodeObjects(t rapid.TB, objects []any) *graph.InMemoryGraph {
	t.Helper()
	data, err := json.Marshal(objects)
	if err != nil {
		t.Fatal(err)
	}
	g, err := graph.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return g
}
