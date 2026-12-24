package llm

import (
	"encoding/json"
	"testing"
)

// Chat templates of some models refuse a prompt without a user message, and
// others drop a system message.
func TestAdapterSendsThePromptAsOneUserMessage(t *testing.T) {
	for _, provider := range nativeProviders {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			if items, err := New(f.settings).GenerateTopic(t.Context(), topicRequest()); err != nil || len(items) != 1 {
				t.Errorf("items = %+v, error = %v", items, err)
			}
			requests := f.capturedRequests()
			if len(requests) != 1 {
				t.Fatalf("requests = %d, want 1", len(requests))
			}
			var body map[string]json.RawMessage
			if err := json.Unmarshal([]byte(requests[0].body), &body); err != nil {
				t.Fatal(err)
			}
			for _, field := range []string{"system", "systemInstruction", "system_instruction", "default_role"} {
				if value, ok := body[field]; ok {
					t.Errorf("request has %s = %s", field, value)
				}
			}
			field := "messages"
			if provider == "google-ai" {
				field = "contents"
			}
			var messages []struct {
				Role string `json:"role"`
			}
			if err := json.Unmarshal(body[field], &messages); err != nil {
				t.Fatal(err)
			}
			if len(messages) != 1 || messages[0].Role != "user" {
				t.Errorf("messages = %+v, want one with the role user", messages)
			}
		})
	}
}
