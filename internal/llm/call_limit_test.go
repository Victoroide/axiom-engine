package llm

import (
	"context"
	"testing"
	"time"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// Without an explicit value, the native client ends every call after five minutes.
func TestAdapterNativeCallLimitIsLaterThanTimeout(t *testing.T) {
	for _, provider := range nativeProviders {
		for _, timeout := range []time.Duration{15 * time.Second, 10 * time.Minute, 24 * time.Hour} {
			t.Run(provider+"/"+timeout.String(), func(t *testing.T) {
				http, _ := clientOptions(config.LLM{Provider: provider, Model: fixtureModel, Timeout: timeout})["http"].(map[string]any)
				limit, _ := http["request_timeout_ms"].(int64)
				if limit <= timeout.Milliseconds() {
					t.Fatalf("http options = %v, want request_timeout_ms above %d", http, timeout.Milliseconds())
				}
			})
		}
	}
}

// A short limit in the same option shows that the native client reads it there.
func TestNativeCallLimitOption(t *testing.T) {
	for _, provider := range nativeProviders {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "hang")
			f.settings.Timeout = time.Minute
			opts := clientOptions(f.settings)
			opts["http"].(map[string]any)["request_timeout_ms"] = int64(100)
			registry := &runtime.ClientRegistry{}
			registry.AddLlmClient("Planner", provider, opts)
			registry.SetPrimaryClient("Planner")
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			request := topicRequest()
			_, err := baml.GenerateTopicReply(ctx, []types.GraphTuple{}, request.Topic, request.PrerequisiteOrder, request.VARKProfile, baml.WithClientRegistry(registry))
			if err == nil {
				t.Fatal("call to a server that never answers succeeded")
			}
			// The Bedrock client has no limit for a call and ignores the option.
			if ended := ctx.Err() == nil; ended != (provider != "aws-bedrock") {
				t.Fatalf("native limit ended the call = %t, error = %v", ended, err)
			}
			if provider != "aws-bedrock" && service.LLMOutcome(classify(err)) != "unavailable" {
				t.Fatalf("outcome = %q, error = %v", service.LLMOutcome(classify(err)), err)
			}
		})
	}
}
