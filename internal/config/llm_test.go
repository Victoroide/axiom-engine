package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestLLMRejectsInvalidConfiguration(t *testing.T) {
	for _, env := range []map[string]string{
		{"LLM_PROVIDER": "unknown"},
		{"LLM_PROVIDER": "openai"},
		{"LLM_PROVIDER": "openai", "LLM_MODEL": "small"},
		{"LLM_PROVIDER": "anthropic", "LLM_MODEL": "small"},
		{"LLM_PROVIDER": "google-ai", "LLM_MODEL": "small"},
		{"LLM_PROVIDER": "ollama"},
		{"LLM_PROVIDER": "openai-generic", "LLM_MODEL": "small"},
		{"LLM_PROVIDER": "openai-generic", "LLM_MODEL": "small", "LLM_BASE_URL": "file:///tmp/api"},
		{"LLM_PROVIDER": "openai-generic", "LLM_MODEL": "small", "LLM_BASE_URL": "https://user@example.com/v1"},
		{"LLM_MODEL": " "},
		{"LLM_BASE_URL": "http://example.com/v1"},
	} {
		t.Run(strings.Join(mapKeys(env), "/"), func(t *testing.T) {
			env["AXIOM_AUTH_DISABLED"] = "true"
			if _, err := Load(func(k string) string { return env[k] }); err == nil {
				t.Fatalf("accepted invalid configuration: %v", env)
			}
		})
	}
}

func mapKeys(env map[string]string) []string {
	keys := make([]string, 0, len(env))
	for k, v := range env {
		keys = append(keys, k+"="+v)
	}
	return keys
}

func TestLLMDefaultsAndProviders(t *testing.T) {
	for _, provider := range []string{"", "aws-bedrock", "openai", "anthropic", "google-ai", "ollama", "openai-generic"} {
		t.Run(provider, func(t *testing.T) {
			env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": provider}
			if provider != "" && provider != "aws-bedrock" {
				env["LLM_MODEL"] = "chosen"
			}
			for _, k := range []string{"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "LLM_API_KEY"} {
				env[k] = "test-key"
			}
			if provider == "openai-generic" {
				env["LLM_BASE_URL"] = "https://example.com/v1/"
			}
			c, err := Load(func(k string) string { return env[k] })
			if err != nil {
				t.Fatal(err)
			}
			if provider == "" || provider == "aws-bedrock" {
				if c.LLM.Provider != "aws-bedrock" || c.LLM.Model != "amazon.nova-micro-v1:0" {
					t.Fatalf("defaults=%+v", c.LLM)
				}
			} else if c.LLM.Provider != provider || c.LLM.Model != "chosen" {
				t.Fatalf("selection=%+v", c.LLM)
			}
			if provider == "ollama" && c.LLM.BaseURL != "http://localhost:11434/v1" {
				t.Fatal(c.LLM.BaseURL)
			}
			if provider == "openai-generic" && (c.LLM.BaseURL != "https://example.com/v1" || c.LLM.APIKey != "test-key") {
				t.Fatal("generic settings")
			}
		})
	}
}

func TestDefaultLLMMatchesLoadedConfiguration(t *testing.T) {
	c, err := Load(func(k string) string {
		if k == "AXIOM_AUTH_DISABLED" {
			return "true"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM != DefaultLLM() {
		t.Fatalf("loaded=%+v default=%+v", c.LLM, DefaultLLM())
	}
}

func TestPlannerSettingsCarryTimeout(t *testing.T) {
	env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_TIMEOUT": "10m", "REQUEST_TIMEOUT": "10m20s"}
	c, err := Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.LLM.Timeout != 10*time.Minute || c.LLMTimeout != c.LLM.Timeout {
		t.Fatalf("planner timeout = %s, LLM_TIMEOUT = %s, want 10m", c.LLM.Timeout, c.LLMTimeout)
	}
}

// apiKeySettings maps each API key to the settings that make the service send it.
func apiKeySettings() map[string]map[string]string {
	return map[string]map[string]string{
		"OPENAI_API_KEY":    {"LLM_PROVIDER": "openai", "LLM_MODEL": "chosen"},
		"ANTHROPIC_API_KEY": {"LLM_PROVIDER": "anthropic", "LLM_MODEL": "chosen"},
		"GOOGLE_API_KEY":    {"LLM_PROVIDER": "google-ai", "LLM_MODEL": "chosen"},
		"LLM_API_KEY":       {"LLM_PROVIDER": "openai-generic", "LLM_MODEL": "chosen", "LLM_BASE_URL": "https://example.com/v1"},
		"LANGSMITH_API_KEY": {"LANGSMITH_TRACING": "true"},
	}
}

func TestAPIKeysMustFitInAHeader(t *testing.T) {
	for key, env := range apiKeySettings() {
		env["AXIOM_AUTH_DISABLED"] = "true"
		load := func(value string) error {
			env[key] = value
			_, err := Load(func(k string) string { return env[k] })
			return err
		}
		for _, value := range []string{"secret\n", "secret\r\n", "\nsecret", " secret", "secret ", "sec ret", "secret\t", "sécret", "secret\x7f", "secret\x00", "# required for secret"} {
			want := key + " must contain only visible ASCII characters, without spaces or line breaks"
			if key == "LLM_API_KEY" {
				if slices.Contains([]string{"sec ret", "sécret", "# required for secret"}, value) {
					continue
				}
				want = "LLM_API_KEY must not contain line breaks or other control characters, or start or end with a space"
			}
			if err := load(value); err == nil || err.Error() != want {
				t.Errorf("%s=%q: error = %v, want %q", key, value, err, want)
			}
		}
		for _, value := range []string{"secret", "!~", "mF_9.B5f-4.1JqM+/=="} {
			if err := load(value); err != nil {
				t.Errorf("%s=%q: %v", key, value, err)
			}
		}
	}
}

func TestKeysOfOtherServersCanHaveAnyText(t *testing.T) {
	for _, value := range []string{"sec ret", "sécret", "#1 key"} {
		env := apiKeySettings()["LLM_API_KEY"]
		env["AXIOM_AUTH_DISABLED"], env["LLM_API_KEY"] = "true", value
		if _, err := Load(func(k string) string { return env[k] }); err != nil {
			t.Errorf("%q: %v", value, err)
		}
	}
}

func TestUnusedAPIKeysAreIgnored(t *testing.T) {
	for _, provider := range []string{"aws-bedrock", "ollama"} {
		env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": provider, "LLM_MODEL": "chosen", "LANGSMITH_PROJECT": "project\n"}
		for key := range apiKeySettings() {
			env[key] = "secret\n"
		}
		if _, err := Load(func(k string) string { return env[k] }); err != nil {
			t.Errorf("%s: %v", provider, err)
		}
	}
}

// The service appends its own path to these addresses, so nothing may follow theirs.
func TestBaseURLsEndWithTheirPath(t *testing.T) {
	for key, env := range map[string]map[string]string{
		"LLM_BASE_URL":       {"LLM_PROVIDER": "openai-generic", "LLM_MODEL": "chosen"},
		"LANGSMITH_ENDPOINT": {"LANGSMITH_TRACING": "true", "LANGSMITH_API_KEY": "key"},
	} {
		env["AXIOM_AUTH_DISABLED"] = "true"
		for value, valid := range map[string]bool{
			"https://example.com/v1": true, "https://example.com/v1/": true,
			"https://example.com/v1?": false, "https://example.com/v1#": false, "https://example.com/v1 ": false, "https://example.com/v1/ ": false,
		} {
			env[key] = value
			if _, err := Load(func(k string) string { return env[k] }); (err == nil) != valid || (err != nil && !strings.HasPrefix(err.Error(), key+" ")) {
				t.Errorf("%s=%q: error = %v, want valid = %v", key, value, err, valid)
			}
		}
	}
}

// The repair for an address that does not end at its path is named, and the address itself is not repeated.
func TestBaseURLErrorNamesWhereTheAddressEnds(t *testing.T) {
	const want = "LLM_BASE_URL must end at the path of the API, such as /v1: leave out /chat/completions and everything from a ? or # on, and remove a space at the end"
	for _, value := range []string{
		"https://example.com/v1/chat/completions#", "https://example.com/v1?key=secret-value", "https://example.com/v1#secret-value", "https://example.com/v1 ",
	} {
		env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": "openai-generic", "LLM_MODEL": "chosen", "LLM_BASE_URL": value}
		_, err := Load(func(k string) string { return env[k] })
		if err == nil || err.Error() != want {
			t.Errorf("%q: error = %v, want %q", value, err, want)
		}
	}
	const absolute = "LLM_BASE_URL must be an absolute HTTP or HTTPS URL without credentials, line breaks or a space at the start or end"
	for _, value := range []string{
		"https://user:secret-value@example.com/v1", "https://user:secret-value@example.com/v1?key=x", "ftp://example.com/v1?key=secret-value",
		"example.com/v1?key=secret-value", "https://example.com:secret-value/v1", "https://example.com/v1\n", " https://example.com/v1", "http://localhost:11434 ",
	} {
		env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_PROVIDER": "openai-generic", "LLM_MODEL": "chosen", "LLM_BASE_URL": value}
		if _, err := Load(func(k string) string { return env[k] }); err == nil || err.Error() != absolute {
			t.Errorf("%q: error = %v, want %q", value, err, absolute)
		}
	}
}

func TestLLMReplyLimit(t *testing.T) {
	for name, load := range map[string]func(func(string) string) (Config, error){"HTTP": Load, "MCP": LoadMCP} {
		t.Run(name, func(t *testing.T) {
			for value, want := range map[string]int{"": 2048, "256": 256, "4096": 4096, "65536": 65536} {
				env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_MAX_OUTPUT_TOKENS": value}
				if c, err := load(func(k string) string { return env[k] }); err != nil || c.LLM.MaxOutputTokens != want {
					t.Errorf("%q: limit = %d, error = %v, want %d", value, c.LLM.MaxOutputTokens, err, want)
				}
			}
			for _, value := range []string{"0", "-1", "255", "65537", "x", "4096.5", "9223372036854775808"} {
				env := map[string]string{"AXIOM_AUTH_DISABLED": "true", "LLM_MAX_OUTPUT_TOKENS": value}
				if _, err := load(func(k string) string { return env[k] }); err == nil || err.Error() != "LLM_MAX_OUTPUT_TOKENS must be an integer from 256 to 65536" {
					t.Errorf("%q: error = %v", value, err)
				}
			}
		})
	}
}
