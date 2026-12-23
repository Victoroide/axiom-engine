package mcpserver

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// A tool span carries the name of a registered tool. A name chosen by the
// caller never becomes a span name, so the set of span names stays bounded.
func TestToolSpanNamesAreBounded(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()), sdktrace.WithSyncer(exporter))
	previous := otel.GetTracerProvider()
	otel.SetTracerProvider(provider)
	defer otel.SetTracerProvider(previous)
	defer func() { _ = provider.Shutdown(t.Context()) }()
	cfg := config.Config{RequestTimeout: time.Second, LLMTimeout: time.Second, MaxFailedTopics: 1}
	cfg.Tracing.Enabled = true
	cs := connectTestClient(t, New(cfg, graph.NewInMemoryGraph(), plannerFunc(successfulPlanner), slog.New(slog.NewJSONHandler(io.Discard, nil)), "test-version"))
	const chosen = "tool-chosen-by-the-caller"
	for _, name := range []string{"get_next_topics", "get_study_order", chosen} {
		// The call to the unknown tool fails; only its span matters.
		_, _ = cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	}
	var names []string
	for _, span := range exporter.GetSpans() {
		if strings.HasPrefix(span.Name, "tools/call ") {
			names = append(names, span.Name)
		}
	}
	slices.Sort(names)
	if want := []string{"tools/call get_next_topics", "tools/call get_study_order", "tools/call unmatched"}; !slices.Equal(names, want) {
		t.Fatalf("tool spans = %v, want %v", names, want)
	}
}

// Without an ID from the listener, each call gets one of its own.
func TestCallsWithoutAnIDGetOne(t *testing.T) {
	planner := plannerFunc(func(context.Context, service.TopicRequest) ([]domain.PlanItem, error) {
		return nil, service.ErrUpstreamRejected
	})
	cfg := streamableConfig(t)
	for name, connect := range map[string]func(*slog.Logger) *mcp.ClientSession{
		"stdio": func(logger *slog.Logger) *mcp.ClientSession {
			return connectTestClient(t, New(cfg, graph.NewInMemoryGraph(), planner, logger, "test-version"))
		},
		"in process": func(logger *slog.Logger) *mcp.ClientSession {
			srv := httptest.NewServer(NewStreamableHTTPHandler(cfg, graph.NewInMemoryGraph(), planner, logger, "test-version", true))
			t.Cleanup(srv.Close)
			return connectStreamableClient(t, srv.URL, srv.Client())
		},
	} {
		t.Run(name, func(t *testing.T) {
			log := &recordedLog{}
			cs := connect(slog.New(log))
			for range 2 {
				result, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "generate_study_plan", Arguments: map[string]any{"failed_topics": []string{"Recursion"}, "vark_profile": "visual"}})
				if err != nil || !result.IsError {
					t.Fatalf("result = %+v, error = %v", result, err)
				}
			}
			failures := slices.DeleteFunc(log.seen(), func(record map[string]string) bool { return record["msg"] != "planner.failed" })
			if len(failures) != 2 || failures[0]["request_id"] == "" || failures[1]["request_id"] == "" || failures[0]["request_id"] == failures[1]["request_id"] {
				t.Fatalf("records = %v, want two with different request IDs", failures)
			}
		})
	}
}
