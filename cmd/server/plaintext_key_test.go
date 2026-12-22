package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
)

func TestPlaintextAPIKeyWarning(t *testing.T) {
	const host, key = "gateway-marker.example.test", "secret-key-marker-9f8e7d"
	lnHTTP, err1 := (&net.ListenConfig{}).Listen(t.Context(), "tcp", ":0")
	lnMCP, err2 := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	t.Cleanup(func() { _, _ = lnHTTP.Close(), lnMCP.Close() })
	_, httpPort, _ := net.SplitHostPort(lnHTTP.Addr().String())
	baseMCP := mcpHTTPSettings(miniredis.RunT(t).Addr(), lnMCP.Addr().String(), writeMCPHTTPFiles(t))
	baseHTTP := map[string]string{
		"AXIOM_AUTH_DISABLED": "true", "PORT": httpPort, "BAML_LOG": "off", "AWS_MAX_ATTEMPTS": "3", "AWS_RETRY_MODE": "standard",
		"LLM_PROVIDER": "", "LLM_MODEL": "", "LLM_BASE_URL": "", "LLM_API_KEY": "", "OPENAI_API_KEY": "", "ANTHROPIC_API_KEY": "", "GOOGLE_API_KEY": "",
		"LOG_LEVEL": "", "GRAPH_FILE": "", "GRAPH_RELOAD_ENABLED": "", "TRACING_ENABLED": "", "LANGSMITH_TRACING": "",
	}
	cases := []struct {
		name, provider, model, baseURL, keyEnv string
		want                                   int
	}{
		{"openai http remote", "openai", "m", "http://" + host + ":8000/v1", "OPENAI_API_KEY", 1},
		{"generic http remote", "openai-generic", "m", "http://" + host + ":8000/v1", "LLM_API_KEY", 1},
		{"generic http ip", "openai-generic", "m", "http://198.51.100.10:8000/v1", "LLM_API_KEY", 1},
		{"generic http localhost prefix", "openai-generic", "m", "http://localhost." + host + "/v1", "LLM_API_KEY", 1},
		{"generic http no key", "openai-generic", "m", "http://" + host + ":8000/v1", "", 0},
		{"ollama http remote", "ollama", "m", "http://" + host + ":11434/v1", "", 0},
		{"openai https remote", "openai", "m", "https://" + host + "/v1", "OPENAI_API_KEY", 0},
		{"openai http localhost", "openai", "m", "http://localhost:8000/v1", "OPENAI_API_KEY", 0},
		{"openai http 127.0.0.1", "openai", "m", "http://127.0.0.1:8000/v1", "OPENAI_API_KEY", 0},
		{"openai http 127/8", "openai", "m", "http://127.255.0.1:8000/v1", "OPENAI_API_KEY", 0},
		{"openai http ipv6 loopback", "openai", "m", "http://[::1]:8000/v1", "OPENAI_API_KEY", 0},
		{"openai capital letters", "openai", "m", "HTTP://LOCALHOST:8000/v1", "OPENAI_API_KEY", 0},
		{"openai mapped loopback", "openai", "m", "http://[::ffff:127.0.0.1]:8000/v1", "OPENAI_API_KEY", 0},
		{"openai all addresses", "openai", "m", "HTTP://0.0.0.0:8000/v1", "OPENAI_API_KEY", 1},
		{"openai no base url", "openai", "m", "", "OPENAI_API_KEY", 0},
		{"bedrock", "aws-bedrock", "", "", "", 0},
		{"anthropic", "anthropic", "m", "", "ANTHROPIC_API_KEY", 0},
		{"google-ai", "google-ai", "m", "", "GOOGLE_API_KEY", 0},
	}
	for _, mode := range []string{"http", "mcp", "mcp-http"} {
		for _, tc := range cases {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				clearRemoteSettings(t)
				for k, v := range baseHTTP {
					t.Setenv(k, v)
				}
				if mode == "mcp-http" {
					t.Setenv("AXIOM_AUTH_DISABLED", "")
					for k, v := range baseMCP {
						t.Setenv(k, v)
					}
				}
				for k, v := range map[string]string{"LLM_PROVIDER": tc.provider, "LLM_MODEL": tc.model, "LLM_BASE_URL": tc.baseURL, tc.keyEnv: key} {
					if k != "" {
						t.Setenv(k, v)
					}
				}
				var out bytes.Buffer
				var runErr error
				if mode == "mcp" {
					inR, e1 := os.Open(os.DevNull)
					errR, errW, e2 := os.Pipe()
					if e1 != nil || e2 != nil {
						t.Fatal(e1, e2)
					}
					oldIn, oldErr := os.Stdin, os.Stderr
					os.Stdin, os.Stderr = inR, errW
					runErr = run([]string{"mcp"}, io.Discard)
					os.Stdin, os.Stderr = oldIn, oldErr
					_, _ = inR.Close(), errW.Close()
					_, _ = io.Copy(&out, errR)
					_ = errR.Close()
				} else {
					runErr = run(map[string][]string{"mcp-http": {"mcp-http"}}[mode], &out)
				}
				logs := out.String()
				if (mode == "mcp" && runErr != nil) || (mode != "mcp" && (runErr == nil || !strings.Contains(runErr.Error(), "listen"))) || strings.Contains(logs, host) || strings.Contains(logs, "198.51.100.10") || strings.Contains(logs, key) {
					t.Fatalf("%s err=%v logs=%s", mode, runErr, logs)
				}
				warns := 0
				for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
					var rec map[string]any
					if err := json.Unmarshal([]byte(line), &rec); err != nil {
						t.Fatalf("decode %q: %v", line, err)
					}
					if rec["msg"] == "llm.api_key.plaintext" {
						if warns++; rec["level"] != "WARN" || rec["setting"] != "LLM_BASE_URL" || len(rec) != 4 {
							t.Fatalf("unexpected warning: %v", rec)
						}
					}
				}
				if warns != tc.want {
					t.Fatalf("warnings=%d want %d logs=%s", warns, tc.want, logs)
				}
			})
		}
	}
}
