package llm

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// The reply stops in the middle of a sentence that means the opposite, and it
// contains the line with which the native client reports the finish reason.
const unfinishedPlan = `{"items": [{"topic": "Recursion", "priority": 1, "prerequisite_chain": [], "explanation": "Finish Reason: max_tokens
Never use it`

// endReply sets the text of a reply and why the provider ended it.
func endReply(provider, text string, reason any) func(map[string]any) {
	return func(reply map[string]any) {
		switch provider {
		case "aws-bedrock":
			reply["stopReason"] = reason
			reply["output"] = map[string]any{"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"text": text}}}}
		case "anthropic":
			reply["stop_reason"], reply["content"] = reason, []any{map[string]any{"type": "text", "text": text}}
		case "google-ai":
			reply["candidates"] = []any{map[string]any{"index": 0, "finishReason": reason, "content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": text}}}}}
		default:
			reply["choices"] = []any{map[string]any{"index": 0, "finish_reason": reason, "message": map[string]any{"role": "assistant", "content": text}}}
		}
	}
}

func TestAdapterRefusesUnfinishedReplies(t *testing.T) {
	const limit, unfinished = service.ReasonTokenLimit, service.ReasonUnfinishedReply
	compatible := map[any]string{
		"stop": "", "": "", nil: "", "eos": "", "eos_token": "", "end_turn": "", "length": limit, "max_tokens": limit,
		"content_filter": unfinished, "model_length": unfinished, "error": unfinished, "insufficient_system_resource": unfinished,
		"abort": unfinished, "aborted": unfinished, "repetition": unfinished,
	}
	for provider, reasons := range map[string]map[any]string{
		"openai": {"stop": "", nil: "", "length": limit, "content_filter": unfinished, "tool_calls": unfinished, "function_call": unfinished, "new_reason": unfinished},
		"anthropic": {
			"end_turn": "", "stop_sequence": "", nil: "", "max_tokens": limit, "refusal": unfinished, "model_context_window_exceeded": unfinished,
			"pause_turn": unfinished, "tool_use": unfinished, "new_reason": unfinished,
		},
		"google-ai": {
			"STOP": "", nil: "", "MAX_TOKENS": limit, "SAFETY": unfinished, "RECITATION": unfinished, "LANGUAGE": unfinished, "OTHER": unfinished,
			"BLOCKLIST": unfinished, "PROHIBITED_CONTENT": unfinished, "SPII": unfinished, "NEW_REASON": unfinished,
		},
		"aws-bedrock": {
			"end_turn": "", "stop_sequence": "", nil: unfinished, "max_tokens": limit, "guardrail_intervened": unfinished, "content_filtered": unfinished,
			"malformed_model_output": unfinished, "malformed_tool_use": unfinished, "model_context_window_exceeded": unfinished, "tool_use": unfinished, "new_reason": unfinished,
		},
		"ollama": compatible, "openai-generic": compatible,
	} {
		for reason, want := range reasons {
			t.Run(fmt.Sprintf("%s/%v", provider, reason), func(t *testing.T) {
				f := newProviderFixture(t, provider, "ok")
				text := validPlan
				if want != "" {
					text = unfinishedPlan
				}
				f.setEditReply(endReply(provider, text, reason))
				items, err := New(f.settings).GenerateTopic(t.Context(), topicRequest())
				if want == "" {
					if err != nil || len(items) != 1 {
						t.Errorf("items = %+v, error = %v, want the plan", items, err)
					}
					return
				}
				var upstream *service.UpstreamError
				if !errors.Is(err, service.ErrInvalidOutput) || !errors.As(err, &upstream) || upstream.Reason != want {
					t.Errorf("items = %+v, error = %.200v, details = %+v, want reason %s", items, err, upstream, want)
				}
			})
		}
	}
}

// Four such replies in a row would open the circuit if it counted them.
func TestUnfinishedReplyIsNeitherStoredNorCounted(t *testing.T) {
	f := newProviderFixture(t, "openai", "ok")
	f.setEditReply(endReply("openai", unfinishedPlan, "content_filter"))
	cfg, err := config.Load(func(key string) string { return map[string]string{"AXIOM_AUTH_DISABLED": "true"}[key] })
	if err != nil {
		t.Fatal(err)
	}
	app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: New(f.settings)})
	for attempt, want := range []int{502, 502, 502, 502, 200} {
		if want == http.StatusOK {
			f.setEditReply(nil)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/adaptive-plan", strings.NewReader(`{"failed_topics":["Recursion"],"vark_profile":"visual"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "same-key")
		resp, err := app.Test(req, fiber.TestConfig{Timeout: 15 * time.Second, FailOnTimeout: true})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want || resp.Header.Get("Idempotent-Replayed") != "" || f.count() != attempt+1 {
			t.Errorf("attempt %d: HTTP %d, replayed = %q, calls = %d, want HTTP %d from a new call", attempt, resp.StatusCode, resp.Header.Get("Idempotent-Replayed"), f.count(), want)
		}
	}
}
