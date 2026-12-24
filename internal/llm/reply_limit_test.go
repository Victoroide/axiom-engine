package llm

import (
	"encoding/json"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
)

func TestAdapterRequestsConfiguredReplyLimit(t *testing.T) {
	// The fixture model names no Bedrock family.
	defaults := map[string]string{"anthropic": "16000", "aws-bedrock": "2048", "google-ai": "16000", "ollama": "2048", "openai": "16000", "openai-generic": "4096"}
	for _, provider := range nativeProviders {
		for _, tc := range []struct {
			name, setting, want string
		}{
			{"default", "", defaults[provider]},
			{"configured", "4096", "4096"},
			{"smallest", "256", "256"},
			{"largest", "65536", "65536"},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				f := newProviderFixture(t, provider, "ok")
				env := map[string]string{
					"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": provider, "LLM_MODEL": fixtureModel, "LLM_MAX_OUTPUT_TOKENS": tc.setting,
					"LLM_OLLAMA_CONTEXT_TOKENS": "131072", "OPENAI_API_KEY": fixtureKey, "ANTHROPIC_API_KEY": fixtureKey, "GOOGLE_API_KEY": fixtureKey, "LLM_API_KEY": fixtureKey,
				}
				if provider == "openai-generic" {
					env["LLM_BASE_URL"] = f.settings.BaseURL
				}
				cfg, err := config.Load(func(key string) string { return env[key] })
				if err != nil {
					t.Fatal(err)
				}
				// Direct the adapter to the local endpoint for each fixture.
				cfg.LLM.BaseURL = f.settings.BaseURL
				checkRequestedReplyLimit(t, f, cfg.LLM, tc.want)
			})
		}
		// Callers that build the settings by hand leave the limit at zero.
		t.Run(provider+"/zero value", func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			want := defaults[provider]
			if provider == "openai" {
				want = "4096" // The fixture has a base URL.
			}
			checkRequestedReplyLimit(t, f, f.settings, want)
		})
	}
}

func checkRequestedReplyLimit(t *testing.T, f *providerFixture, settings config.LLM, want string) {
	t.Helper()
	recorder := recordProviderSpans(t)
	if _, err := New(settings).GenerateTopic(t.Context(), topicRequest()); err != nil {
		t.Fatal(err)
	}
	requests := f.capturedRequests()
	if len(requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(requests))
	}
	if got := requestedReplyLimit(t, settings.Provider, requests[0].body); got != want {
		t.Errorf("requested reply limit = %s, want %s", got, want)
	}
	spans := recorder.Ended()
	if len(spans) != 1 {
		t.Fatalf("spans = %d, want 1", len(spans))
	}
	for _, attr := range spans[0].Attributes() {
		if attr.Key == "gen_ai.request.max_tokens" {
			if got := attr.Value.String(); got != want {
				t.Errorf("span reply limit = %s, want %s", got, want)
			}
			return
		}
	}
	t.Error("span has no reply limit")
}

func requestedReplyLimit(t *testing.T, provider, body string) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	section, key := "", "max_tokens"
	switch provider {
	case "aws-bedrock":
		section, key = "inferenceConfig", "maxTokens"
	case "google-ai":
		section, key = "generationConfig", "maxOutputTokens"
	case "openai":
		key = "max_completion_tokens"
	}
	if section != "" {
		var generation map[string]json.RawMessage
		if err := json.Unmarshal(fields[section], &generation); err != nil {
			t.Fatal(err)
		}
		fields = generation
	}
	return string(fields[key])
}
