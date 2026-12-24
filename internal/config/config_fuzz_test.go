package config

import (
	"strings"
	"testing"
	"time"
)

func FuzzLoad(f *testing.F) {
	for _, pair := range [][2]string{
		{"", ""}, {"PORT", "65535"}, {"PORT", "0"},
		{"AXIOM_AUTH_DISABLED", "true"}, {"AXIOM_INTERNAL_TOKEN", ""},
		{"AXIOM_INTERNAL_TOKEN_PREVIOUS", strings.Repeat("p", 32)},
		{"LLM_QUEUE_TIMEOUT", "44s"}, {"LLM_QUEUE_TIMEOUT", "45s"},
		{"LLM_TIMEOUT", "1ns"}, {"LLM_TIMEOUT", "55s"},
		{"REQUEST_TIMEOUT", "15s"}, {"REQUEST_TIMEOUT", "30s"},
		{"REQUEST_TIMEOUT", "2562047h47m16.854775807s"},
		{"REQUEST_TIMEOUT", "2562047h47m2s"},
		{"SHUTDOWN_TIMEOUT", "10s"}, {"SHUTDOWN_TIMEOUT", "11s"},
		{"SHUTDOWN_DRAIN_DELAY", "0"}, {"RATE_LIMIT_WINDOW", "-1s"},
		{"LLM_MAX_CONCURRENCY", "1025"}, {"MAX_FAILED_TOPICS", "1"},
		{"TRUSTED_PROXIES", "127.0.0.1,::1"}, {"CORS_ALLOWED_ORIGINS", "https://example.com"},
		{"METRICS_ENABLED", "false"}, {"SWAGGER_ENABLED", "true"},
		{"LOG_LEVEL", "debug"}, {"GRAPH_FILE", "curriculum.json"},
		{"PRESERVE_DISPLAY_JOINS", "true"}, {"PRESERVE_DISPLAY_JOINS", "TRUE"},
		{"TRACING_CONTENT_DESTINATIONS", "langsmith,otlp"}, {"TRACING_CONTENT_DESTINATIONS", "otlp,,langsmith"},
		{"TRACING_CAPTURE_CONTENT", "false"}, {"LANGSMITH_TRACING", "true"}, {"TRACING_ENABLED", "true"},
	} {
		f.Add(pair[0], pair[1])
	}
	f.Fuzz(func(t *testing.T, key, value string) {
		env := map[string]string{"AXIOM_INTERNAL_TOKEN": strings.Repeat("t", 32), key: value}
		c, err := Load(func(name string) string { return env[name] })
		if err != nil {
			return
		}
		if setting := env["PRESERVE_DISPLAY_JOINS"]; (setting != "" && setting != "true" && setting != "false") || c.PreserveDisplayJoins != (setting == "true") {
			t.Fatalf("invalid display policy %q loaded as %t", setting, c.PreserveDisplayJoins)
		}
		if grant := c.Tracing.Content; (grant.LangSmith && !c.LangSmith.Enabled) || (grant.OTLP && !c.Tracing.Enabled) || (c.Tracing.CaptureContent() && env["TRACING_CAPTURE_CONTENT"] == "false") {
			t.Fatalf("trace content granted without an enabled receiver or despite the veto: %+v", c.Tracing)
		}
		if c.LLMQueueTimeout <= 0 || c.LLMQueueTimeout >= c.LLMTimeout || c.LLMTimeout > c.RequestTimeout {
			t.Fatalf("invalid timeout ordering: queue=%s llm=%s request=%s", c.LLMQueueTimeout, c.LLMTimeout, c.RequestTimeout)
		}
		if c.ShutdownTimeout < 11*time.Second {
			t.Fatalf("shutdown timeout is too short: %s", c.ShutdownTimeout)
		}
		if c.WriteTimeout != c.RequestTimeout+10*time.Second {
			t.Fatalf("write timeout=%s request timeout=%s", c.WriteTimeout, c.RequestTimeout)
		}
	})
}
