package config

import (
	"maps"
	"strings"
	"testing"
)

func TestPromptBudgetConfiguration(t *testing.T) {
	for name, load := range map[string]func(func(string) string) (Config, error){"HTTP": Load, "MCP": LoadMCP} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				key, value, errorKey string
			}{
				{"LLM_MAX_TOPIC_INPUT_BYTES", "3072", "LLM_MAX_TOPIC_INPUT_BYTES"},
				{"LLM_MAX_TOPIC_INPUT_BYTES", "3093", "LLM_MAX_TOPIC_INPUT_BYTES must be at least 3094 bytes"},
				{"LLM_MAX_TOPIC_INPUT_BYTES", "9223372036854775808", "LLM_MAX_TOPIC_INPUT_BYTES"},
				{"LLM_MAX_REQUEST_INPUT_BYTES", "16383", "LLM_MAX_REQUEST_INPUT_BYTES"},
				{"LLM_MAX_CONTEXT_EDGES", "0", "LLM_MAX_CONTEXT_EDGES"},
				{"LLM_MAX_PREREQUISITES", "-1", "LLM_MAX_PREREQUISITES"},
				{"LLM_MAX_PREREQUISITES", "unbounded", "LLM_MAX_PREREQUISITES"},
			} {
				env := map[string]string{"AXIOM_AUTH_DISABLED": "true", tc.key: tc.value}
				if _, err := load(func(key string) string { return env[key] }); err == nil || !strings.Contains(err.Error(), tc.errorKey) {
					t.Errorf("%s=%q: got %v", tc.key, tc.value, err)
				}
			}
			env := map[string]string{"AXIOM_AUTH_DISABLED": "true"}
			cfg, err := load(func(key string) string { return env[key] })
			if err != nil || cfg.PromptBudget != DefaultPromptBudget() {
				t.Fatalf("default budget = %+v, error = %v", cfg.PromptBudget, err)
			}
			env["LLM_MAX_TOPIC_INPUT_BYTES"] = "3094"
			env["LLM_MAX_REQUEST_INPUT_BYTES"] = "3094"
			cfg, err = load(func(key string) string { return env[key] })
			if err != nil || cfg.PromptBudget.MaxTopicBytes != 3094 || cfg.PromptBudget.MaxRequestBytes != 3094 {
				t.Fatalf("smallest budget = %+v, error = %v", cfg.PromptBudget, err)
			}
			env["LLM_MAX_TOPIC_INPUT_BYTES"] = "4096"
			env["LLM_MAX_REQUEST_INPUT_BYTES"] = "4096"
			env["LLM_MAX_CONTEXT_EDGES"] = "20"
			env["LLM_MAX_PREREQUISITES"] = "3"
			cfg, err = load(func(key string) string { return env[key] })
			if want := (PromptBudget{MaxTopicBytes: 4096, MaxRequestBytes: 4096, MaxEdges: 20, MaxPrerequisites: 3}); err != nil || cfg.PromptBudget != want {
				t.Fatalf("configured budget = %+v, error = %v", cfg.PromptBudget, err)
			}
		})
	}
}

func TestPromptBudgetOllamaContextConfiguration(t *testing.T) {
	for name, load := range map[string]func(func(string) string) (Config, error){"HTTP": Load, "MCP": LoadMCP} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				name, context, cap, output, wantError string
				wantBytes                             int
			}{
				{name: "default", wantBytes: 4480},
				{name: "exact ceiling", cap: "4480", wantBytes: 4480},
				{name: "over ceiling", cap: "4481", wantError: "LLM_MAX_TOPIC_INPUT_BYTES must be at most 4480"},
				{name: "context too small", context: "2709", wantError: "LLM_OLLAMA_CONTEXT_TOKENS must be at least 2710 tokens for LLM_MAX_OUTPUT_TOKENS=2048"},
				{name: "minimum context", context: "2710", wantBytes: 3094},
				{name: "malformed context", context: "4K", wantError: "LLM_OLLAMA_CONTEXT_TOKENS must be an integer"},
				{name: "larger context", context: "8192", wantBytes: 8576},
				{name: "larger context and override", context: "8192", cap: "8576", wantBytes: 8576},
				{name: "longer replies", output: "3000", wantBytes: 3528},
				{name: "longer replies over ceiling", output: "3000", cap: "3529", wantError: "LLM_MAX_TOPIC_INPUT_BYTES must be at most 3528"},
				{name: "shorter replies", output: "256", wantBytes: 6272},
				{name: "context too small for replies", context: "3000", output: "3000", wantError: "LLM_OLLAMA_CONTEXT_TOKENS must be at least 3662 tokens for LLM_MAX_OUTPUT_TOKENS=3000"},
				{name: "minimum context for replies", context: "3662", output: "3000", wantBytes: 3094},
				{name: "largest replies", context: "131072", output: "65536", wantBytes: 16384},
				{name: "maximum integer context", context: "9223372036854775807", wantBytes: 16384},
			} {
				t.Run(tc.name, func(t *testing.T) {
					env := map[string]string{
						"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": "ollama", "LLM_MODEL": "mistral:v0.3",
						"LLM_OLLAMA_CONTEXT_TOKENS": tc.context, "LLM_MAX_TOPIC_INPUT_BYTES": tc.cap, "LLM_MAX_OUTPUT_TOKENS": tc.output,
					}
					cfg, err := load(func(key string) string { return env[key] })
					if tc.wantError != "" {
						if err == nil || !strings.Contains(err.Error(), tc.wantError) {
							t.Fatalf("error = %v, want %q", err, tc.wantError)
						}
						return
					}
					if err != nil || cfg.PromptBudget.MaxTopicBytes != tc.wantBytes {
						t.Fatalf("budget = %+v, error = %v, want %d bytes", cfg.PromptBudget, err, tc.wantBytes)
					}
				})
			}
		})
	}
}

func TestPrerequisiteLimitByProvider(t *testing.T) {
	providers := map[string]map[string]string{
		"aws-bedrock":    {},
		"openai":         {"OPENAI_API_KEY": "key"},
		"openai-generic": {"LLM_BASE_URL": "http://localhost:8000/v1"},
		"anthropic":      {"ANTHROPIC_API_KEY": "key"},
		"google-ai":      {"GOOGLE_API_KEY": "key"},
		"ollama":         {},
	}
	for name, load := range map[string]func(func(string) string) (Config, error){"HTTP": Load, "MCP": LoadMCP} {
		for provider, settings := range providers {
			for _, set := range []string{"", "5", "12", "24"} {
				t.Run(name+" "+provider+" "+set, func(t *testing.T) {
					want := map[string]int{"": 12, "5": 5, "12": 12, "24": 24}[set]
					if provider == "ollama" && set == "" {
						want = 7
					}
					env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": provider, "LLM_MODEL": "model", "LLM_MAX_PREREQUISITES": set}
					maps.Copy(env, settings)
					cfg, err := load(func(key string) string { return env[key] })
					if err != nil || cfg.PromptBudget.MaxPrerequisites != want {
						t.Errorf("limit = %d, error = %v, want %d", cfg.PromptBudget.MaxPrerequisites, err, want)
					}
				})
			}
		}
	}
}

// Only a model that Anthropic made, as far as the settings say so, gets the relations
// of distant prerequisites.
func TestDistantRelationsByModel(t *testing.T) {
	const profileARN = "arn:aws:bedrock:us-east-1:123456789012:"
	for _, tc := range []struct {
		provider, model, baseURL string
		want                     bool
	}{
		{"anthropic", "claude-haiku-5-5", "", true},
		{"aws-bedrock", "anthropic.claude-haiku-5-5", "", true},
		{"aws-bedrock", profileARN + "inference-profile/eu.anthropic.claude-opus-4-7", "", true},
		{"", "", "", false},
		{"aws-bedrock", "us.amazon.nova-lite-v1:0", "", false},
		{"aws-bedrock", "global.openai.gpt-6-sol", "", false},
		{"aws-bedrock", "us.meta.llama3-3-70b-instruct-v1:0", "", false},
		// This ARN does not name its model.
		{"aws-bedrock", profileARN + "application-inference-profile/a1b2c3d4e5f6", "", false},
		{"openai", "gpt-6-luna", "", false},
		{"openai", "local-model", "https://example.com/v1", false},
		{"openai-generic", "anthropic.claude-haiku-5-5", "https://example.com/v1", false},
		{"google-ai", "gemini-3.5-flash-lite", "", false},
		{"ollama", "mistral:v0.3", "", false},
	} {
		for name, load := range map[string]func(func(string) string) (Config, error){"HTTP": Load, "MCP": LoadMCP} {
			t.Run(name+"/"+tc.provider+"/"+tc.model, func(t *testing.T) {
				env := map[string]string{
					"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": tc.provider, "LLM_MODEL": tc.model, "LLM_BASE_URL": tc.baseURL,
					"OPENAI_API_KEY": "test-key", "ANTHROPIC_API_KEY": "test-key", "GOOGLE_API_KEY": "test-key",
				}
				cfg, err := load(func(key string) string { return env[key] })
				if err != nil || cfg.PromptBudget.DistantRelations != tc.want {
					t.Errorf("distant relations = %v, error = %v, want %v", cfg.PromptBudget.DistantRelations, err, tc.want)
				}
			})
		}
	}
}
