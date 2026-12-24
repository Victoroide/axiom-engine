package llm

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
)

// Only the models of Anthropic get the relations of distant prerequisites. Every other
// request is the same as without them.
func TestDistantRelationsInTheRequest(t *testing.T) {
	edges := []domain.GraphTuple{
		{Subject: "Recursion", Relation: "depends_on", Object: "Functions"},
		{Subject: "Functions", Relation: "depends_on", Object: "Variables"},
		{Subject: "Variables", Relation: "depends_on", Object: "Values"},
		{Subject: "Values", Relation: "depends_on", Object: "Numbers"},
	}
	const distant = "Values -[depends_on]-> Numbers"
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"anthropic", "claude-haiku-5-5", true},
		{"aws-bedrock", "anthropic.claude-haiku-5-5", true},
		{"aws-bedrock", "amazon.nova-micro-v1:0", false},
		{"aws-bedrock", "openai.gpt-6-sol", false},
		{"google-ai", "gemini-3.5-flash-lite", false},
		{"openai", "gpt-6-luna", false},
		{"openai-generic", "anthropic.claude-haiku-5-5", false},
		{"ollama", "mistral:v0.3", false},
	} {
		t.Run(tc.provider+"/"+tc.model, func(t *testing.T) {
			env := map[string]string{
				"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": tc.provider, "LLM_MODEL": tc.model,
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
			cfg.LLM.BaseURL = baseURL
			planner := New(cfg.LLM)
			without := cfg.PromptBudget
			without.DistantRelations = false
			for _, budget := range []config.PromptBudget{cfg.PromptBudget, without} {
				if _, err := generatePromptFixture(t, planner, budget, edges, domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, VARKProfile: "visual"}); err != nil {
					t.Fatal(err)
				}
			}
			got := bodies()
			if len(got) != 2 {
				t.Fatalf("%d requests, want 2", len(got))
			}
			if !tc.want {
				// The fields of a request have no fixed order, so their values count.
				var requests [2]any
				for i, body := range got {
					if err := json.Unmarshal([]byte(body), &requests[i]); err != nil {
						t.Fatal(err)
					}
				}
				if !reflect.DeepEqual(requests[0], requests[1]) {
					t.Errorf("the request is not the same:\n%s\n%s", got[0], got[1])
				}
				return
			}
			// Apart from this one relation, the prompt is the same.
			lines := func(body string) []string {
				var text strings.Builder
				for _, message := range promptMessages(tc.provider, body) {
					text.WriteString(message.content)
				}
				return slices.DeleteFunc(strings.Split(text.String(), "\n"), func(line string) bool { return strings.TrimSpace(line) == "" })
			}
			with, plain := lines(got[0]), lines(got[1])
			added := slices.DeleteFunc(slices.Clone(with), func(line string) bool { return strings.TrimSpace(line) != distant })
			rest := slices.DeleteFunc(slices.Clone(with), func(line string) bool { return strings.TrimSpace(line) == distant })
			if len(added) != 1 || !slices.Equal(rest, plain) {
				t.Errorf("%d times %q in the prompt, want one line more and nothing else:\n%s", len(added), distant, strings.Join(with, "\n"))
			}
		})
	}
}
