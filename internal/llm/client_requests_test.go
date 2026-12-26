package llm

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// sentRequest is what a provider gets, without the fields that name the client.
type sentRequest struct {
	Target string            `json:"target"`
	Header map[string]string `json:"header"`
	Body   any               `json:"body"`
}

// requestCase is one request to one provider. Its prompt is one of storedPrompts.
type requestCase struct {
	cfg    config.LLM
	prompt string
}

// requestCases returns the requests whose content is in testdata/requests.json.
// server is the address of the provider.
func requestCases(provider, server string) map[string]requestCase {
	cases := map[string]requestCase{}
	add := func(name, prompt string, change func(*config.LLM)) {
		cfg := ownSettings(provider, server)
		if change != nil {
			change(&cfg)
		}
		cases[name] = requestCase{cfg: cfg, prompt: prompt}
	}
	add("defaults", "visual", nil)
	add("names with quotes and braces", "odd_names", nil)
	add("names in other scripts", "scripts", nil)
	add("lowest limit", "no_prerequisites", func(c *config.LLM) { c.MaxOutputTokens = 256 })
	add("highest limit", "no_prerequisites", func(c *config.LLM) { c.MaxOutputTokens = 65_536 })
	add("names with unusual characters", "unusual_characters", nil)
	models := []string{"gemini-3-flash", "gpt-5-mini", "claude-opus-5-6", "Llama_3.1@x+y:8b"}
	if provider == "aws-bedrock" {
		const arn = "arn:aws:bedrock:us-east-1:" + awsAccount
		models = []string{
			"amazon.nova-micro-v1:0", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "openai.gpt-5", "openai.gpt-oss-120b-1:0",
			arn + ":inference-profile/us.anthropic.claude-opus-4-1", arn + ":application-inference-profile/a1b2 c",
		}
	} else {
		add("address with a slash at the end", "no_prerequisites", func(c *config.LLM) { c.BaseURL += "/" })
	}
	for _, model := range models {
		add("model "+model, "no_prerequisites", func(c *config.LLM) { c.Model = model })
	}
	if provider != "google-ai" && provider != "aws-bedrock" {
		add("model with a slash and a space", "no_prerequisites", func(c *config.LLM) { c.Model = "meta-llama/Llama-3.1-8B Instruct" })
	}
	if provider == "openai-generic" {
		add("no key", "no_prerequisites", func(c *config.LLM) { c.APIKey = "" })
	}
	for _, effort := range reasoningEfforts[provider] {
		add("effort "+effort, "no_prerequisites", func(c *config.LLM) { c.ReasoningEffort = effort })
	}
	return cases
}

// reasoningEfforts are the values of LLM_REASONING_EFFORT that each provider takes.
var reasoningEfforts = map[string][]string{
	"openai": {"default", "none", "minimal", "low", "medium", "high"}, "openai-generic": {"default", "none", "minimal", "low", "medium", "high"}, "ollama": {"default", "none", "minimal", "low", "medium", "high"},
	"anthropic": {"default", "none", "low", "medium", "high"}, "google-ai": {"default", "minimal", "low", "medium", "high"},
}

// recordingServer passes on every request and answers with "ok", which is no plan.
func recordingServer(t *testing.T, provider string) (address string, sent <-chan sentRequest) {
	t.Helper()
	requests := make(chan sentRequest, 1)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := sentRequest{Target: r.Method + " " + r.URL.RequestURI(), Header: map[string]string{}}
		fields := []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key", "Anthropic-Version", "Content-Type"}
		if provider == "aws-bedrock" {
			fields = fields[4:] // The signature is another one each time.
		}
		for _, field := range fields {
			if values, ok := r.Header[field]; ok {
				request.Header[field] = strings.Join(values, ", ")
			}
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || json.Unmarshal(data, &request.Body) != nil {
			t.Errorf("body = %q, error = %v", data, err)
		}
		requests <- request
		w.Header().Set("Content-Type", "application/json")
		if provider == "aws-bedrock" {
			_, _ = io.WriteString(w, converseReply("ok"))
			return
		}
		_, _ = io.WriteString(w, completionResponse(provider, "ok", normalEnd(provider), false))
	}))
	t.Cleanup(s.Close)
	if provider == "aws-bedrock" {
		setBedrockEndpoint(t, s.URL, "1")
	}
	return s.URL, requests
}

// withoutPrompt replaces a text that is the whole prompt with a mark.
func withoutPrompt(value any, prompt string) any {
	switch value := value.(type) {
	case string:
		if value == prompt {
			return "<prompt>"
		}
	case []any:
		for i := range value {
			value[i] = withoutPrompt(value[i], prompt)
		}
	case map[string]any:
		for key := range value {
			value[key] = withoutPrompt(value[key], prompt)
		}
	}
	return value
}

func TestRequestsOfTheProviders(t *testing.T) {
	var expected map[string]map[string]sentRequest
	readTable(t, "testdata/requests.json", &expected)
	prompts := storedPrompts()
	for _, provider := range providers {
		t.Run(provider, func(t *testing.T) {
			server, sent := recordingServer(t, provider)
			cases := requestCases(provider, server)
			if got, want := slices.Sorted(maps.Keys(cases)), slices.Sorted(maps.Keys(expected[provider])); !slices.Equal(got, want) {
				t.Fatalf("requests = %q\nwith a content: %q", got, want)
			}
			for name, tc := range cases {
				request := prompts[tc.prompt]
				if _, err := New(tc.cfg).GenerateTopic(t.Context(), request); !errors.Is(err, service.ErrInvalidOutput) {
					t.Fatal(err)
				}
				got := <-sent
				got.Body = withoutPrompt(got.Body, writePrompt(request))
				if want := expected[provider][name]; !reflect.DeepEqual(got, want) {
					t.Errorf("%s:\n got %v\nwant %v", name, got, want)
				}
			}
		})
	}
}
