package mcpserver

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

type panicLog struct{ slog.Handler }

func (h panicLog) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "stage.output" {
		panic("private-panic-value")
	}
	return h.Handler.Handle(ctx, r)
}

func TestToolPanicFailsOnlyTheCall(t *testing.T) {
	var logs bytes.Buffer
	planner := plannerFunc(func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		if r.Topic == "Recursion" {
			return []domain.PlanItem{{Topic: r.Topic, Resources: []domain.Resource{{Title: "Guide", URL: "https://example.com/a", ResourceType: "unknown"}}}}, nil
		}
		return []domain.PlanItem{{Topic: r.Topic}}, nil
	})
	cfg := config.Config{RequestTimeout: time.Second, LLMTimeout: time.Second, MaxFailedTopics: 1, LLMMaxConcurrency: 1}
	cs := connectTestClient(t, New(cfg, graph.NewInMemoryGraph(), planner, slog.New(panicLog{slog.NewJSONHandler(&logs, nil)}), "test-version"))
	plan := func(topic string) *mcp.CallToolResult {
		result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: PlanInput{FailedTopics: []string{topic}, VARKProfile: "visual"}})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if failure := failureOf(t, plan("Recursion")); failure.Error != "internal_error" || strings.Contains(failure.Details, "private") {
		t.Fatalf("failure=%+v", failure)
	}
	if got := logs.String(); strings.Count(got, `"msg":"panic.recovered"`) != 1 || strings.Contains(got, "private-panic-value") || strings.Contains(got, `"request_id":""`) {
		t.Fatalf("panic record: %s", got)
	}
	if next := plan("Polymorphism"); next.IsError {
		t.Fatalf("next plan failed: %v", next.Content)
	}
}
