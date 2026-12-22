package mcpserver

import (
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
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
	for _, name := range []string{"get_next_topics", chosen} {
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
	if want := []string{"tools/call get_next_topics", "tools/call unmatched"}; !slices.Equal(names, want) {
		t.Fatalf("tool spans = %v, want %v", names, want)
	}
}
