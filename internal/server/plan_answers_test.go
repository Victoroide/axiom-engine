package server

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

var (
	planLatency = regexp.MustCompile(`"(llm|total)_latency_ms":\d+`)
	planSources = regexp.MustCompile(`"explanation_source":"model",|,"resources_source":"(?:approved|model)"`)
)

// refusingLinks refuses every address, so a link check removes all links of the
// model and opens no connection.
type refusingLinks struct{}

func (refusingLinks) ValidateURL(*url.URL) error       { return errors.New("refused") }
func (refusingLinks) ValidateAddress(netip.Addr) error { return errors.New("refused") }

// planAnswers returns the answers to a fixed set of plan requests, without the
// measured times. Recursion has approved links, Functions has none.
func planAnswers(t *testing.T) map[string]string {
	t.Helper()
	const plan, stream = "/api/v1/adaptive-plan", "/api/v1/adaptive-plan/stream"
	answers := make(map[string]string)
	for _, tc := range []struct {
		name, path, body string
		set              func(*config.Config)
	}{
		{"visual", plan, `{"student_id":"student-42","course_id":"cs101","failed_topics":["Recursion"],"vark_profile":"visual"}`, nil},
		{"auditory", plan, `{"failed_topics":["Recursion"],"vark_profile":"auditory"}`, nil},
		{"read_write", plan, `{"failed_topics":["Recursion"],"vark_profile":"read_write"}`, nil},
		{"kinesthetic", plan, `{"failed_topics":["Recursion"],"vark_profile":"kinesthetic"}`, nil},
		{"two topics", plan, `{"failed_topics":["Recursion","Functions"],"vark_profile":"visual"}`, nil},
		{"mastered prerequisite", plan, `{"failed_topics":["Recursion"],"mastered_topics":["Functions"],"vark_profile":"visual"}`, nil},
		{"stream", stream, `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, nil},
		{"approved links only", plan, `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, func(c *config.Config) { c.ResourceLinks.ApprovedOnly = true }},
		{"link check", plan, `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, func(c *config.Config) { c.ResourceLinks.Enabled = true }},
		{"unknown topic", plan, `{"failed_topics":["Unknown"],"vark_profile":"visual"}`, nil},
		{"unknown style", plan, `{"failed_topics":["Recursion"],"vark_profile":"any"}`, nil},
	} {
		cfg := defaultConfig(t)
		if tc.set != nil {
			tc.set(&cfg)
		}
		app := New(cfg, Dependencies{
			Curriculum: graph.NewCurriculum(linkedSnapshot(t, "https://approved.example/r")), Planner: fakePlanner(madeUpLinks),
			Logger: slog.New(slog.DiscardHandler), ResourceLinkPolicy: refusingLinks{},
		})
		_, body := call(t, app, http.MethodPost, tc.path, tc.body, nil)
		answers[tc.name] = planLatency.ReplaceAllString(body, `"${1}_latency_ms":0`)
	}
	return answers
}

// The file holds the answers of version 0.9.2. The two origin fields are all that
// a plan has gained since then.
func TestPlanAnswersWithoutTheirSources(t *testing.T) {
	data, err := os.ReadFile("testdata/plan_answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]string
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	got := planAnswers(t)
	if len(got) != len(want) {
		t.Errorf("%d answers, the file has %d", len(got), len(want))
	}
	for name, answer := range got {
		if stripped := planSources.ReplaceAllString(answer, ""); stripped != want[name] {
			t.Errorf("%s: %s\nwant without the sources %s", name, stripped, want[name])
		}
	}
}
