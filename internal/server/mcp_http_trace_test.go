package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The ID in the answer finds every record and every span of a failed call.
func TestMCPHTTPUsesOneRequestID(t *testing.T) {
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	for record, planner := range map[string]fakePlanner{
		"planner.failed": func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
			return nil, service.ErrUpstreamRejected
		},
		"stage.validation": func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) { return nil, nil },
		"planner.panic":    func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) { panic("test") },
	} {
		t.Run(record, func(t *testing.T) {
			recorder := recordSpans(t)
			i := fx.start(t, mcpOptions{settings: map[string]string{"TRACING_ENABLED": "true", "LLM_MAX_RETRIES_PER_PLAN": "0"}, planner: &mcpPlanner{next: planner}})
			const chosen = "chosen-by-the-client"
			reply := toolCall(t, i, token, "generate_study_plan", planArgs, setHeader("X-Request-ID", chosen))
			id := reply.Header.Get("X-Request-ID")
			if id == "" || id == chosen || !strings.Contains(reply.Body, `"isError":true`) {
				t.Fatalf("request ID = %q, body = %s", id, reply.Body)
			}
			i.waitRecords(t, "mcp.access", 1)
			var messages []string
			for line := range strings.Lines(i.logs.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatal(err)
				}
				if got, found := entry["request_id"]; found {
					messages = append(messages, fmt.Sprint(entry["msg"]))
					if got != id {
						t.Errorf("%s has the ID %v, the answer %s", entry["msg"], got, id)
					}
				}
			}
			if want := []string{record, "mcp.tool", "mcp.access"}; !slices.Equal(messages, want) {
				t.Errorf("records with a request ID = %v, want %v", messages, want)
			}
			spans := recorder.Ended()
			if len(spans) == 0 {
				t.Fatal("the call has no spans")
			}
			for _, span := range spans {
				var got string
				for _, attr := range span.Attributes() {
					if attr.Key == "request_id" {
						got = attr.Value.AsString()
					}
				}
				if got != id {
					t.Errorf("span %s has the ID %q, the answer %s", span.Name(), got, id)
				}
			}
		})
	}
}

// Calls of one client do not share an ID, also when they share a connection.
func TestMCPHTTPRequestIDsDiffer(t *testing.T) {
	recordSpans(t)
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{settings: map[string]string{"TRACING_ENABLED": "true"}})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	want := make([]string, 2)
	for n := range want {
		want[n] = toolCall(t, i, token, "generate_study_plan", planArgs).Header.Get("X-Request-ID")
	}
	if want[0] == "" || want[0] == want[1] {
		t.Fatalf("request IDs = %q, want two different ones", want)
	}
	for _, record := range []string{"mcp.tool", "mcp.access"} {
		var got []string
		for _, entry := range i.waitRecords(t, record, len(want)) {
			got = append(got, fmt.Sprint(entry["request_id"]))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s has the IDs %q, the answers %q", record, got, want)
		}
	}
}

func TestMCPHTTPTracesContainNoIdentityOrTokens(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	t.Cleanup(func() {
		otel.SetTracerProvider(previous)
		_ = provider.Shutdown(context.Background())
	})
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{settings: map[string]string{
		"TRACING_ENABLED": "true", "TRACING_CONTENT_DESTINATIONS": "otlp",
	}})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	for _, reply := range []mcpReply{
		toolCall(t, i, token, "generate_study_plan", planArgs),
		toolCall(t, i, token, "list_topics", `{}`),
		toolCall(t, i, token, "get_topic_path", topicArgs),
		toolCall(t, i, token, "get_next_topics", `{"mastered_topics":["Variables"]}`),
	} {
		if reply.Status != http.StatusOK {
			t.Fatalf("status = %d: %s", reply.Status, reply.Body)
		}
	}
	spans := exporter.GetSpans()
	names := make([]string, 0, len(spans))
	for _, span := range spans {
		names = append(names, span.Name)
	}
	joined := strings.Join(names, "\n")
	if !strings.Contains(joined, "tools/call generate_study_plan") || !strings.Contains(joined, "tools/call list_topics") || !strings.Contains(joined, "tools/call get_next_topics") {
		t.Fatalf("tool spans are missing: %v", names)
	}
	exported := fmt.Sprintf("%+v", spans)
	signature := token[strings.LastIndex(token, ".")+1:]
	for _, secret := range []string{privateID, callerID, token, signature, fx.issuer.issuer, "Bearer"} {
		if strings.Contains(exported, secret) {
			t.Errorf("an exported span contains %q", secret)
		}
	}
}

// The setting reaches the tools too. A second call that helps leaves no error.
func TestMCPHTTPSecondTryOfTopic(t *testing.T) {
	fx := newMCPFixture(t)
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	for retries, want := range map[string]int32{"": 2, "0": 1} {
		t.Run("retries="+retries, func(t *testing.T) {
			planner := &mcpPlanner{}
			planner.next = func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
				if planner.calls.Load() == 1 {
					return nil, nil
				}
				return []domain.PlanItem{{Topic: r.Topic}}, nil
			}
			i := fx.start(t, mcpOptions{settings: map[string]string{"LLM_MAX_RETRIES_PER_PLAN": retries}, planner: planner})
			reply := toolCall(t, i, token, "generate_study_plan", planArgs)
			if failed := strings.Contains(reply.Body, `"isError":true`); planner.calls.Load() != want || failed != (want == 1) {
				t.Errorf("%d calls, want %d: %s", planner.calls.Load(), want, reply.Body)
			}
		})
	}
}
