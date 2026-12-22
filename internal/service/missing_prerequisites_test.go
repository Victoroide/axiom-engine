package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
)

func TestPlanCountsMissingPrerequisites(t *testing.T) {
	for _, tc := range []struct {
		name             string
		failed, mastered []string
		// reply lists the generated topics after the requested one.
		reply func(TopicRequest) []string
		want  int
	}{
		{name: "only the target", failed: []string{"Design Patterns"}, want: 7},
		{name: "mastered topics are not requested", failed: []string{"Design Patterns"}, mastered: []string{"Variables", "Objects"}, want: 5},
		{name: "every requested item", failed: []string{"Design Patterns"}, reply: func(r TopicRequest) []string { return r.PrerequisiteOrder }},
		{name: "names in another case", failed: []string{"Recursion"}, reply: func(TopicRequest) []string { return []string{" fUNCTIONS "} }},
		{name: "dropped item", failed: []string{"Recursion"}, reply: func(TopicRequest) []string { return []string{"Function"} }, want: 1},
		// Polymorphism is a prerequisite of Design Patterns and has its own item.
		{name: "shared by two failed topics", failed: []string{"Polymorphism", "Design Patterns"}, want: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			recorder := metrics.New()
			svc := NewReasoningService(graph.NewInMemoryGraph(), plannerFunc(func(_ context.Context, r TopicRequest) ([]domain.PlanItem, error) {
				items := []domain.PlanItem{{Topic: r.Topic}}
				if tc.reply != nil {
					for _, topic := range tc.reply(r) {
						items = append(items, domain.PlanItem{Topic: topic})
					}
				}
				return items, nil
			}), Options{LLMTimeout: time.Second, MaxFailedTopics: 10, Metrics: recorder, Logger: slog.New(slog.NewJSONHandler(&logs, nil))})
			req := request(tc.failed...)
			req.MasteredTopics = tc.mastered
			got, err := svc.GeneratePlan(WithRequestID(t.Context(), "req-missing"), req)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(got.Meta)
			if err != nil {
				t.Fatal(err)
			}
			var meta map[string]any
			if err := json.Unmarshal(data, &meta); err != nil {
				t.Fatal(err)
			}
			if count, present := meta["prerequisites_missing"]; present != (tc.want > 0) || present && count != float64(tc.want) {
				t.Errorf("meta=%s, want prerequisites_missing %d", data, tc.want)
			}

			var warnings []map[string]any
			for line := range strings.Lines(logs.String()) {
				var record map[string]any
				if err := json.Unmarshal([]byte(line), &record); err != nil {
					t.Fatal(err)
				}
				if _, found := record["prerequisites_missing"]; found {
					delete(record, "time")
					warnings = append(warnings, record)
				}
			}
			want := "[]"
			if tc.want > 0 {
				want = fmt.Sprintf(`[{"level":"WARN","msg":"stage.validation","prerequisites_missing":%d,"request_id":"req-missing"}]`, tc.want)
			}
			if encoded, _ := json.Marshal(append([]map[string]any{}, warnings...)); string(encoded) != want {
				t.Errorf("warnings=%s, want %s", encoded, want)
			}

			scrape := httptest.NewRecorder()
			recorder.Handler().ServeHTTP(scrape, httptest.NewRequestWithContext(t.Context(), "GET", "/metrics", nil))
			if sample := fmt.Sprintf("\naxiom_plan_prerequisites_missing_total %d\n", tc.want); !strings.Contains(scrape.Body.String(), sample) {
				t.Errorf("missing sample %q", sample)
			}
		})
	}
}
