package llm

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
)

// An approved explanation is in the plan, but neither in the request to the
// provider nor in the spans of the call, also if the trace holds the content. Only
// the span of the request has it, with the whole answer.
func TestApprovedExplanationsStayOutOfTheProviderCall(t *testing.T) {
	const mark = "approved-only-here"
	g, err := graph.Decode(strings.NewReader(`[{"subject":"Recursion","relation":"depends_on","object":"Functions"},{"topic":"Recursion","explanation":"` + mark + `"},{"topic":"Functions","explanation":"` + mark + `"}]`))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(func(key string) string { return map[string]string{"AXIOM_AUTH_DISABLED": "true"}[key] })
	if err != nil {
		t.Fatal(err)
	}
	cfg.Tracing.Enabled, cfg.Tracing.Content.OTLP = true, true
	f := newProviderFixture(t, nativeProviders[0], "ok")
	recorder := recordProviderSpans(t)
	app := server.New(cfg, server.Dependencies{Graph: g, Planner: New(f.settings), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	var plan domain.PlanResponse
	if err := json.Unmarshal(callProviderHTTP(t, app, providerFailure{mode: "ok", status: http.StatusOK}), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Items) != 2 || plan.Items[0].Explanation != mark || plan.Items[1].Explanation != mark {
		t.Fatalf("items = %+v, want both topics with the approved explanation", plan.Items)
	}
	requests := f.capturedRequests()
	if len(requests) != 1 || !strings.Contains(requests[0].body, "Recursion") || strings.Contains(fmt.Sprint(requests), mark) {
		t.Errorf("requests = %+v, want one without the approved explanation", requests)
	}
	prompt := false
	for _, span := range recorder.Ended() {
		if span.Name() == "POST /api/v1/adaptive-plan" {
			continue
		}
		content := fmt.Sprint(span.Attributes(), span.Events(), span.Status())
		if strings.Contains(content, mark) {
			t.Errorf("the span %s holds an approved explanation", span.Name())
		}
		prompt = prompt || strings.HasPrefix(span.Name(), "chat ") && strings.Contains(content, "Functions")
	}
	if !prompt {
		t.Error("the span of the call has no prompt, so this test shows nothing")
	}
}
