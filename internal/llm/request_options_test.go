package llm

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAdapterSendsOptionsThatModelsAccept(t *testing.T) {
	const profileARN = "arn:aws:bedrock:us-east-1:123456789012:"
	const (
		openAI         = `{"max_completion_tokens":4096}` // The fixture has a base URL.
		anthropic      = `{"max_tokens":16000}`
		ollama         = `{"max_tokens":2048,"temperature":0.1}`
		compatible     = `{"max_tokens":4096,"temperature":0.1}`
		google         = `{"generationConfig":{"maxOutputTokens":16000}}`
		currentBedrock = `{"additionalModelRequestFields":{},"inferenceConfig":{"maxTokens":16000}}`
		openBedrock    = `{"additionalModelRequestFields":{},"inferenceConfig":{"maxTokens":16000,"temperature":0.1}}`
		novaBedrock    = `{"additionalModelRequestFields":{},"inferenceConfig":{"maxTokens":4096,"temperature":0.1}}`
		bedrock        = `{"additionalModelRequestFields":{},"inferenceConfig":{"maxTokens":2048,"temperature":0.1}}`
	)
	for _, tc := range []struct{ provider, model, options string }{
		{"openai", "gpt-5-mini", openAI},
		{"openai", "gpt-4.1-mini", openAI},
		{"anthropic", "claude-opus-5-6", anthropic},
		{"anthropic", "claude-haiku-4-5", anthropic},
		{"aws-bedrock", "anthropic.claude-opus-4-7", currentBedrock},
		{"aws-bedrock", "us.anthropic.claude-opus-4-7", currentBedrock},
		{"aws-bedrock", "global.anthropic.claude-haiku-5-5", currentBedrock},
		{"aws-bedrock", profileARN + "inference-profile/eu.anthropic.claude-opus-4-7", currentBedrock},
		{"aws-bedrock", "us.openai.gpt-5.6-sol", currentBedrock},
		{"aws-bedrock", "global.openai.gpt-6-sol", currentBedrock},
		{"aws-bedrock", "openai.gpt-oss-120b-1:0", openBedrock},
		// This ARN does not name its model.
		{"aws-bedrock", profileARN + "application-inference-profile/a1b2c3d4e5f6", bedrock},
		{"aws-bedrock", "amazon.nova-micro-v1:0", novaBedrock},
		{"google-ai", "gemini-2.5-flash", google},
		{"ollama", "mistral:v0.3", ollama},
		{"openai-generic", "meta-llama/Llama-3.1-8B-Instruct", compatible},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			sendsTemperature := strings.Contains(tc.options, "temperature")
			f := newProviderFixture(t, tc.provider, "ok")
			f.settings.Model, f.refuseOptions = tc.model, !sendsTemperature
			recorder := recordProviderSpans(t)
			items, err := New(f.settings).GenerateTopic(t.Context(), topicRequest())
			if err != nil || len(items) != 1 {
				t.Errorf("items = %+v, error = %v", items, err)
			}
			requests := f.capturedRequests()
			if len(requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(requests))
			}
			var options map[string]any
			if err := json.Unmarshal([]byte(requests[0].body), &options); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"model", "messages", "contents"} {
				delete(options, field)
			}
			sent, err := json.Marshal(options)
			if err != nil {
				t.Fatal(err)
			}
			// The Bedrock client holds the temperature in single precision.
			if got := strings.ReplaceAll(string(sent), "0.10000000149011612", "0.1"); got != tc.options {
				t.Errorf("options = %s, want %s", got, tc.options)
			}
			recorded := false
			for _, attr := range recorder.Ended()[0].Attributes() {
				recorded = recorded || attr.Key == "gen_ai.request.temperature"
			}
			if recorded != sendsTemperature {
				t.Errorf("span has a temperature = %t, want %t", recorded, sendsTemperature)
			}
		})
	}
}
