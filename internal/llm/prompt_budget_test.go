package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

func TestPromptBudgetProviderRequests(t *testing.T) {
	for _, tc := range []struct {
		provider, selection           string
		capBytes, edges, outputTokens int
	}{
		{"aws-bedrock", "amazon.nova-micro-v1:0", 16_384, 60, 4096},
		{"openai", "gpt-6-luna", 16_384, 60, 16_000},
		{"anthropic", "claude-haiku-5-5", 16_384, 60, 16_000},
		{"google-ai", "gemini-3.5-flash-lite", 16_384, 60, 16_000},
		{"ollama", "mistral:v0.3", 4480, 6, 2048},
		{"openai-generic", "meta-llama/Llama-3.1-8B-Instruct", 16_384, 60, 4096},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			env := map[string]string{
				"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": tc.provider, "LLM_MODEL": tc.selection,
				"OPENAI_API_KEY": "fixture-key", "ANTHROPIC_API_KEY": "fixture-key", "GOOGLE_API_KEY": "fixture-key",
			}
			var baseURL string
			var bodies func() []string
			if tc.provider == "aws-bedrock" {
				bodies = bedrockEndpoint(t, "ok").Bodies
			} else {
				baseURL, bodies = promptFixtureEndpoint(t, tc.provider, "Recursion")
				if tc.provider == "openai-generic" {
					env["LLM_BASE_URL"] = baseURL
				}
			}
			cfg, err := config.Load(func(key string) string { return env[key] })
			if err != nil {
				t.Fatal(err)
			}
			if cfg.PromptBudget.MaxTopicBytes != tc.capBytes {
				t.Fatalf("topic budget = %d bytes, want %d", cfg.PromptBudget.MaxTopicBytes, tc.capBytes)
			}
			// Direct the adapter to the local endpoint for each fixture.
			cfg.LLM.BaseURL = baseURL
			planner := New(cfg.LLM)
			edges := providerPromptEdges(t, tc.capBytes, tc.edges)
			req := domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, VARKProfile: "visual"}
			plan, err := generatePromptFixture(t, planner, cfg.PromptBudget, edges, req)
			if err != nil || len(plan.Items) != 1 || plan.Items[0].Topic != "Recursion" || plan.Items[0].Priority != 1 {
				t.Fatalf("at-cap plan = %+v, error = %v", plan, err)
			}
			got := bodies()
			if len(got) != 1 {
				t.Fatalf("at-cap requests = %d, want 1", len(got))
			}
			text := fixturePromptText(t, tc.provider, got[0], tc.outputTokens)
			if tc.provider == "ollama" {
				checkMistralContext(t, text, "fe86ec97fc0d97aa11572646410b38517840c715647cbb1a0d2145fc5e773d1c", 1099, 2048)
			}
			for _, edge := range edges {
				if !strings.Contains(text, edge.Subject+" -[depends_on]-> Recursion\n") {
					t.Fatal("render omitted a curriculum tuple")
				}
			}
			if len(got[0]) > tc.capBytes {
				t.Fatalf("at-cap JSON payload = %d bytes, budget = %d", len(got[0]), tc.capBytes)
			}
			t.Logf("%s: %d accounted input bytes, %d rendered UTF-8 bytes, %d JSON payload bytes", tc.selection, tc.capBytes, len(text), len(got[0]))
			edges[len(edges)-1].Subject += "x"
			var budgetErr *service.PromptBudgetError
			if _, err := generatePromptFixture(t, planner, cfg.PromptBudget, edges, req); !errors.As(err, &budgetErr) || len(bodies()) != 1 {
				t.Fatalf("one-over error = %v, requests = %d, want a prompt budget error and no new request", err, len(bodies()))
			}
		})
	}
}

// The bytes that a topic is charged for cover the body that is sent, whether the
// request has a learning style or not.
func TestAccountedBytesCoverTheRequestBody(t *testing.T) {
	for _, provider := range nativeProviders {
		for _, profile := range []string{"", "visual", "auditory", "read_write", "kinesthetic"} {
			t.Run(provider+"/"+profile, func(t *testing.T) {
				f := newProviderFixture(t, provider, "ok")
				planner := New(f.settings)
				edges := providerPromptEdges(t, 4480, 6)
				accounted := 4480 - len("visual") + len(profile)
				budget := config.DefaultPromptBudget()
				req := domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, VARKProfile: profile}
				budget.MaxTopicBytes = accounted - 1
				var budgetErr *service.PromptBudgetError
				if _, err := generatePromptFixture(t, planner, budget, edges, req); !errors.As(err, &budgetErr) || f.count() != 0 {
					t.Fatalf("one byte less: error = %v, requests = %d", err, f.count())
				}
				budget.MaxTopicBytes = accounted
				if _, err := generatePromptFixture(t, planner, budget, edges, req); err != nil {
					t.Fatal(err)
				}
				if got := f.capturedRequests(); len(got) != 1 || len(got[0].body) > accounted {
					t.Fatalf("requests = %d, the first has %d bytes, accounted are %d", len(got), len(got[0].body), accounted)
				}
			})
		}
	}
}

func providerPromptEdges(t *testing.T, capBytes, count int) []domain.GraphTuple {
	t.Helper()
	// Each prefix repeat uses 7 JSON bytes: 3 for 界 and 2 each for the backslash and quote.
	const fixed = config.PromptScaffoldingBytes + len("Recursionvisual")
	const edgeBytes = 24*7 + 3 + len(` -[depends_on]-> Recursion\n`)
	padding := capBytes - fixed - count*edgeBytes
	edges := make([]domain.GraphTuple, count)
	for i := range edges {
		n := min(padding, 50)
		name := strings.Repeat("界\\\"", 24) + fmt.Sprintf("%03d", i) + strings.Repeat("x", n)
		edges[i] = domain.GraphTuple{Subject: name, Relation: "depends_on", Object: "Recursion"}
		padding -= n
	}
	if padding != 0 {
		t.Fatalf("fixture missed the byte cap by %d bytes", padding)
	}
	return edges
}

func fixturePromptText(t *testing.T, provider, body string, outputTokens int) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	if limit := requestedReplyLimit(t, provider, body); limit != strconv.Itoa(outputTokens) {
		t.Fatalf("output limit = %s, want %d", limit, outputTokens)
	}
	if provider == "ollama" {
		var messages []struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(fields["messages"], &messages); err != nil || len(messages) != 1 || messages[0].Role != "user" {
			t.Fatalf("Ollama calibration needs one user message, got %v (%v)", messages, err)
		}
	}
	var text strings.Builder
	for _, message := range promptMessages(provider, body) {
		text.WriteString(message.content)
	}
	return text.String()
}

func promptFixtureEndpoint(t *testing.T, provider, topic string) (string, func() []string) {
	t.Helper()
	content := strconv.Quote(`{"items":[{"topic":` + strconv.Quote(topic) + `,"priority":1,"prerequisite_chain":[],"explanation":"Practice the topic.","resources":[]}]}`)
	var reply string
	switch provider {
	case "anthropic":
		reply = `{"id":"msg-fixture","type":"message","role":"assistant","model":"fixture","content":[{"type":"text","text":` + content + `}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1}}`
	case "google-ai":
		reply = `{"candidates":[{"content":{"role":"model","parts":[{"text":` + content + `}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`
	default:
		reply = `{"id":"chat-fixture","object":"chat.completion","created":1,"model":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":` + content + `},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
	}
	var mu sync.Mutex
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		mu.Lock()
		requests = append(requests, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	baseURL := srv.URL
	if provider != "anthropic" {
		baseURL += "/v1"
	}
	return baseURL, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), requests...)
	}
}
