package llm

import (
	"context"
	"strconv"

	"go.opentelemetry.io/otel/trace"

	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

type promptMessage struct{ role, content string }

// captureContent writes the texts of a call into its span if the settings allow it.
func captureContent(ctx context.Context, span trace.Span, messages []promptMessage, completion string) {
	if !telemetry.CaptureContent(ctx) {
		return
	}
	for i, message := range messages {
		prefix := "gen_ai.prompt." + strconv.Itoa(i)
		telemetry.SetContent(span, prefix+".role", message.role)
		telemetry.SetContent(span, prefix+".content", message.content)
	}
	if completion != "" {
		telemetry.SetContent(span, "gen_ai.completion.0.role", "assistant")
		telemetry.SetContent(span, "gen_ai.completion.0.content", completion)
	}
}
