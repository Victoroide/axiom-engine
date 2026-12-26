package config

import (
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	c, err := loadWithoutAuth(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if c.LLMMaxConcurrency != 16 || c.LLMQueueTimeout != 2*time.Second || c.Port != "8080" || c.RateLimitMax != 50 || c.RateLimitWindow != time.Minute || c.RequestTimeout != 55*time.Second || c.LLMTimeout != 45*time.Second || c.MaxFailedTopics != 10 || c.ShutdownTimeout != 60*time.Second || c.LogLevel != slog.LevelInfo || len(c.CORSAllowedOrigins) != 0 || len(c.TrustedProxies) != 0 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestLoadOverrides(t *testing.T) {
	env := map[string]string{"PORT": "9090", "AXIOM_INTERNAL_TOKEN": "0123456789abcdef0123456789abcdef", "CORS_ALLOWED_ORIGINS": "https://example.com, http://localhost:3000", "RATE_LIMIT_MAX": "2", "RATE_LIMIT_WINDOW": "2m", "TRUSTED_PROXIES": "127.0.0.1,10.0.0.0/8,::1", "REQUEST_TIMEOUT": "5s", "LLM_TIMEOUT": "3s", "MAX_FAILED_TOPICS": "4", "GRAPH_FILE": "graph.json", "LOG_LEVEL": "debug", "SHUTDOWN_TIMEOUT": "11s"}
	c, err := loadWithoutAuth(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != "9090" || c.InternalToken != "0123456789abcdef0123456789abcdef" || len(c.CORSAllowedOrigins) != 2 || len(c.TrustedProxies) != 3 || c.LogLevel != slog.LevelDebug || c.MaxFailedTopics != 4 || c.GraphFile != "graph.json" || c.LLMTimeout != 3*time.Second || c.RateLimitMax != 2 || c.RateLimitWindow != 2*time.Minute || c.ShutdownTimeout != 11*time.Second {
		t.Fatalf("overrides: %+v", c)
	}
	for _, level := range []string{"info", "warn", "error"} {
		if _, err := loadWithoutAuth(func(k string) string {
			if k == "LOG_LEVEL" {
				return level
			}
			return ""
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := loadWithoutAuth(func(k string) string {
		if k == "CORS_ALLOWED_ORIGINS" {
			return "*"
		}
		return ""
	}); err != nil {
		t.Fatal(err)
	}
}

func TestLoadRejectsInvalidValues(t *testing.T) {
	cases := map[string][]string{
		"PORT": {"0", "65536", "abc", "-1"}, "RATE_LIMIT_MAX": {"0", "-1", "x"}, "MAX_FAILED_TOPICS": {"0", "-1", "x"},
		"RATE_LIMIT_WINDOW": {"0s", "-1s", "bad"}, "REQUEST_TIMEOUT": {"0s", "bad", "1s"}, "LLM_TIMEOUT": {"-1s", "bad", "56s"}, "SHUTDOWN_TIMEOUT": {"0s", "bad"},
		"TRUSTED_PROXIES": {"localhost", "127.0.0.1,", "10.0.0.0/99"}, "CORS_ALLOWED_ORIGINS": {"example.com", "https://example.com/path", "https://example.com,", "*,https://example.com", "https://user:pass@example.com"}, "LOG_LEVEL": {"trace"},
	}
	for key, values := range cases {
		for _, value := range values {
			t.Run(key+"="+value, func(t *testing.T) {
				_, err := loadWithoutAuth(func(k string) string {
					if k == key {
						return value
					}
					return ""
				})
				if err == nil {
					t.Fatal("expected invalid configuration")
				}
			})
		}
	}
}

func TestHTTPTimeouts(t *testing.T) {
	for _, requestTimeout := range []string{"", "35s"} {
		cfg, err := loadWithoutAuth(func(k string) string {
			if k == "REQUEST_TIMEOUT" {
				return requestTimeout
			}
			return ""
		})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ReadTimeout != 10*time.Second || cfg.IdleTimeout != time.Minute || cfg.WriteTimeout != cfg.RequestTimeout+10*time.Second || cfg.WriteTimeout <= cfg.RequestTimeout {
			t.Fatalf("invalid HTTP timeout derivation: %+v", cfg)
		}
	}
	if _, err := loadWithoutAuth(func(k string) string {
		if k == "REQUEST_TIMEOUT" {
			return "2562047h47m16.854775807s"
		}
		return ""
	}); err == nil {
		t.Fatal("write timeout overflow accepted")
	}
}

func TestHTTPListenerRejectsInvalidValues(t *testing.T) {
	for _, value := range []string{"NET-HTTP", "net/http", " fiber", "both"} {
		t.Run(value, func(t *testing.T) {
			_, err := loadWithoutAuth(func(k string) string {
				if k == "HTTP_LISTENER" {
					return value
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), "HTTP_LISTENER") {
				t.Fatalf("HTTP_LISTENER=%q returned %v", value, err)
			}
		})
	}
}

func TestHTTPListenerSelection(t *testing.T) {
	for input, want := range map[string]HTTPListener{
		"":         HTTPListenerFiber,
		"fiber":    HTTPListenerFiber,
		"net-http": HTTPListenerNetHTTP,
	} {
		c, err := loadWithoutAuth(func(key string) string {
			if key == "HTTP_LISTENER" {
				return input
			}
			return ""
		})
		if err != nil || c.HTTPListener != want {
			t.Fatalf("HTTP_LISTENER=%q loaded %q, err=%v", input, c.HTTPListener, err)
		}
	}
}

func TestShutdownTimeoutDefaultsAboveRequestTimeout(t *testing.T) {
	for _, tc := range []struct {
		request, shutdown string
		want              time.Duration
	}{
		{"", "", 60 * time.Second},
		{"35s", "", 40 * time.Second},
		{"35s", "11s", 11 * time.Second},
	} {
		cfg, err := loadWithoutAuth(func(k string) string {
			switch k {
			case "REQUEST_TIMEOUT":
				return tc.request
			case "SHUTDOWN_TIMEOUT":
				return tc.shutdown
			default:
				return ""
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if cfg.ShutdownTimeout != tc.want {
			t.Errorf("REQUEST_TIMEOUT=%q SHUTDOWN_TIMEOUT=%q: got %s, want %s", tc.request, tc.shutdown, cfg.ShutdownTimeout, tc.want)
		}
	}
}

func TestShutdownTimeoutRejectsInsufficientBudget(t *testing.T) {
	for _, value := range []string{"1s", "2s", "10s", "10999ms"} {
		_, err := loadWithoutAuth(func(k string) string {
			if k == "SHUTDOWN_TIMEOUT" {
				return value
			}
			return ""
		})
		if err == nil {
			t.Errorf("SHUTDOWN_TIMEOUT=%q accepted", value)
		}
	}
}

func TestShutdownDrainDelay(t *testing.T) {
	for _, tc := range []struct {
		value     string
		wantError bool
	}{
		{"", false},
		{"0s", false},
		{"250ms", false},
		{"1s", false},
		{"-1s", true},
		{"invalid", true},
		{"2562047h47m16.854775808s", true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			_, err := loadWithoutAuth(func(k string) string {
				if k == "SHUTDOWN_DRAIN_DELAY" {
					return tc.value
				}
				return ""
			})
			if (err != nil) != tc.wantError {
				t.Fatalf("SHUTDOWN_DRAIN_DELAY=%q: error=%v, want error=%v", tc.value, err, tc.wantError)
			}
		})
	}
}

func TestLoadRequiresTokenUnlessAuthDisabled(t *testing.T) {
	for _, tc := range []struct {
		name      string
		env       map[string]string
		wantError bool
	}{
		{"missing token", nil, true},
		{"explicit opt out", map[string]string{"AXIOM_AUTH_DISABLED": "true"}, false},
		{"invalid opt out", map[string]string{"AXIOM_AUTH_DISABLED": "yes"}, true},
		{"explicit enabled", map[string]string{"AXIOM_AUTH_DISABLED": "false"}, true},
		{"configured token", map[string]string{"AXIOM_INTERNAL_TOKEN": "0123456789abcdef0123456789abcdef"}, false},
		{"token with opt out", map[string]string{"AXIOM_INTERNAL_TOKEN": "0123456789abcdef0123456789abcdef", "AXIOM_AUTH_DISABLED": "true"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(func(k string) string { return tc.env[k] })
			if (err != nil) != tc.wantError {
				t.Fatalf("Load error = %v, want error %v", err, tc.wantError)
			}
		})
	}
}

func loadWithoutAuth(getenv func(string) string) (Config, error) {
	return Load(func(k string) string {
		if k == "AXIOM_AUTH_DISABLED" {
			if getenv("AXIOM_INTERNAL_TOKEN") != "" {
				return "false"
			}
			return "true"
		}
		return getenv(k)
	})
}

func TestLoadRejectsWeakOrPaddedTokens(t *testing.T) {
	for _, tc := range []struct {
		name      string
		token     string
		wantError bool
	}{
		{"one byte", "x", true},
		{"31 bytes", strings.Repeat("x", 31), true},
		{"leading space", " " + strings.Repeat("x", 32), true},
		{"trailing space", strings.Repeat("x", 32) + " ", true},
		{"embedded space", strings.Repeat("x", 16) + " " + strings.Repeat("x", 16), true},
		{"newline", strings.Repeat("x", 32) + "\n", true},
		{"tab", strings.Repeat("x", 32) + "\t", true},
		{"non ASCII", strings.Repeat("x", 32) + "é", true},
		{"delete", strings.Repeat("x", 32) + "\x7f", true},
		{"32 bytes", "0123456789abcdef0123456789abcdef", false},
		{"visible boundaries", strings.Repeat("!~", 16), false},
		{"longer token", strings.Repeat("x", 64), false},
	} {
		for _, disabled := range []string{"true", "false"} {
			t.Run(tc.name+"/disabled="+disabled, func(t *testing.T) {
				_, err := Load(func(k string) string {
					switch k {
					case "AXIOM_INTERNAL_TOKEN":
						return tc.token
					case "AXIOM_AUTH_DISABLED":
						return disabled
					default:
						return ""
					}
				})
				switch {
				case tc.wantError:
					if err == nil || err.Error() != "AXIOM_INTERNAL_TOKEN must be at least 32 visible ASCII characters without whitespace" {
						t.Fatalf("expected token validation error, got %v", err)
					}
				case disabled == "true":
					if err == nil || err.Error() != "AXIOM_AUTH_DISABLED must be false when AXIOM_INTERNAL_TOKEN is configured" {
						t.Fatalf("expected conflicting authentication settings to fail, got %v", err)
					}
				case err != nil:
					t.Fatal(err)
				}
			})
		}
	}
}

func TestConcurrencyConfigBounds(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		invalid    bool
	}{
		{"LLM_MAX_CONCURRENCY", "0", true}, {"LLM_MAX_CONCURRENCY", "-1", true}, {"LLM_MAX_CONCURRENCY", "1025", true}, {"LLM_MAX_CONCURRENCY", "bad", true},
		{"LLM_MAX_CONCURRENCY", "1", false}, {"LLM_MAX_CONCURRENCY", "1024", false},
		{"LLM_QUEUE_TIMEOUT", "0s", true}, {"LLM_QUEUE_TIMEOUT", "-1s", true}, {"LLM_QUEUE_TIMEOUT", "bad", true}, {"LLM_QUEUE_TIMEOUT", "45s", true}, {"LLM_QUEUE_TIMEOUT", "46s", true}, {"LLM_QUEUE_TIMEOUT", "1s", false},
	} {
		t.Run(tc.key+"="+tc.value, func(t *testing.T) {
			_, err := loadWithoutAuth(func(key string) string {
				if key == tc.key {
					return tc.value
				}
				return ""
			})
			if (err != nil) != tc.invalid {
				t.Fatalf("error=%v, want invalid=%v", err, tc.invalid)
			}
		})
	}
}

func TestCallDeadlineFollowsRequestTimeout(t *testing.T) {
	for _, tc := range []struct{ request, llm, want string }{
		{"", "", "45s"}, {"2m", "", "45s"}, {"50s", "", "45s"}, {"49s", "", "44s"}, {"30s", "", "25s"},
		{"20s", "", "15s"}, {"19s", "", "15s"}, {"15s", "", "15s"}, {"", "15s", "15s"}, {"", "55s", "55s"}, {"20s", "20s", "20s"},
	} {
		env := map[string]string{"REQUEST_TIMEOUT": tc.request, "LLM_TIMEOUT": tc.llm}
		cfg, err := loadWithoutAuth(func(key string) string { return env[key] })
		if err != nil || cfg.LLMTimeout.String() != tc.want || cfg.LLM.Timeout != cfg.LLMTimeout {
			t.Errorf("%v: LLM_TIMEOUT = %s, planner timeout = %s, error = %v, want %s", env, cfg.LLMTimeout, cfg.LLM.Timeout, err, tc.want)
		}
	}
	if _, err := loadWithoutAuth(func(key string) string { return map[string]string{"REQUEST_TIMEOUT": "14s"}[key] }); err == nil || !strings.Contains(err.Error(), "REQUEST_TIMEOUT must be at least 15s") {
		t.Errorf("error = %v, want the shortest request deadline without LLM_TIMEOUT", err)
	}
}

// Settings that were valid with the earlier defaults of 20s and 15s stay valid, keep
// each value that is set, and get no less time.
func TestEarlierTimeSettingsStayValid(t *testing.T) {
	seconds := func(values ...float64) []*time.Duration {
		settings := make([]*time.Duration, 1+len(values)) // The first is not set.
		for i, value := range values {
			d := time.Duration(value * float64(time.Second))
			settings[i+1] = &d
		}
		return settings
	}
	// earlier holds the rules of the release with those defaults.
	earlier := func(request, llm, queue, stop *time.Duration) (r, l time.Duration, valid bool) {
		r, l = 20*time.Second, 15*time.Second
		if request != nil {
			r = *request
		}
		if llm != nil {
			l = *llm
		}
		q, s := min(2*time.Second, l/2), max(r+5*time.Second, 11*time.Second)
		if queue != nil {
			q = *queue
		}
		if stop != nil {
			s = *stop
		}
		return r, l, q > 0 && q < l && l <= r && s >= 11*time.Second
	}
	combinations, valid := 0, 0
	for _, request := range seconds(1, 5, 10, 14, 15, 16, 18, 19, 20, 21, 25, 30, 45, 50, 55, 60, 70, 120, 600) {
		for _, llm := range seconds(0.5, 1, 5, 10, 14, 15, 16, 20, 30, 45, 55, 60, 300) {
			for _, queue := range seconds(0.1, 1, 2, 5, 10, 14, 15, 20, 44) {
				for _, stop := range seconds(5, 11, 25, 30, 60, 75, 600) {
					combinations++
					oldRequest, oldLLM, ok := earlier(request, llm, queue, stop)
					if !ok {
						continue
					}
					valid++
					env := map[string]string{}
					for key, value := range map[string]*time.Duration{"REQUEST_TIMEOUT": request, "LLM_TIMEOUT": llm, "LLM_QUEUE_TIMEOUT": queue, "SHUTDOWN_TIMEOUT": stop} {
						if value != nil {
							env[key] = value.String()
						}
					}
					cfg, err := loadWithoutAuth(func(key string) string { return env[key] })
					if err != nil {
						t.Fatalf("%v: %v", env, err)
					}
					if cfg.RequestTimeout < oldRequest || cfg.LLMTimeout < oldLLM {
						t.Fatalf("%v: request = %s, call = %s, want at least %s and %s", env, cfg.RequestTimeout, cfg.LLMTimeout, oldRequest, oldLLM)
					}
					for key, got := range map[string]time.Duration{"REQUEST_TIMEOUT": cfg.RequestTimeout, "LLM_TIMEOUT": cfg.LLMTimeout, "LLM_QUEUE_TIMEOUT": cfg.LLMQueueTimeout, "SHUTDOWN_TIMEOUT": cfg.ShutdownTimeout} {
						if set, ok := env[key]; ok && set != got.String() {
							t.Fatalf("%v: %s = %s", env, key, got)
						}
					}
				}
			}
		}
	}
	if combinations != 22_400 || valid != 7210 {
		t.Fatalf("combinations = %d, valid with the earlier defaults = %d, want 22400 and 7210", combinations, valid)
	}
}

func TestQueueTimeoutAdaptsToCallDeadline(t *testing.T) {
	for _, tc := range []struct {
		llm, queue string
		want       time.Duration
		wantError  bool
	}{
		{"1s", "", 500 * time.Millisecond, false},
		{"2s", "", time.Second, false},
		{"15s", "", 2 * time.Second, false},
		{"1s", "250ms", 250 * time.Millisecond, false},
		{"1s", "1s", 0, true},
		{"1s", "2s", 0, true},
	} {
		t.Run(tc.llm+"/"+tc.queue, func(t *testing.T) {
			cfg, err := loadWithoutAuth(func(key string) string {
				switch key {
				case "LLM_TIMEOUT":
					return tc.llm
				case "LLM_QUEUE_TIMEOUT":
					return tc.queue
				default:
					return ""
				}
			})
			if (err != nil) != tc.wantError || (err == nil && cfg.LLMQueueTimeout != tc.want) {
				t.Fatalf("queue=%s error=%v, want %s error=%v", cfg.LLMQueueTimeout, err, tc.want, tc.wantError)
			}
		})
	}
}

func TestConcurrencyConfigOverrides(t *testing.T) {
	c, err := loadWithoutAuth(func(key string) string {
		switch key {
		case "LLM_MAX_CONCURRENCY":
			return "7"
		case "LLM_QUEUE_TIMEOUT":
			return "125ms"
		default:
			return ""
		}
	})
	if err != nil || c.LLMMaxConcurrency != 7 || c.LLMQueueTimeout != 125*time.Millisecond {
		t.Fatalf("config=%+v error=%v", c, err)
	}
}

func TestMetricsEnabledValidation(t *testing.T) {
	for _, value := range []string{"yes", "1", "TRUE", " false", "invalid"} {
		t.Run(value, func(t *testing.T) {
			_, err := loadWithoutAuth(func(key string) string {
				if key == "METRICS_ENABLED" {
					return value
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), "METRICS_ENABLED") {
				t.Fatalf("METRICS_ENABLED=%q error=%v", value, err)
			}
		})
	}
}

func TestPreviousTokenMustDiffer(t *testing.T) {
	token := strings.Repeat("a", 32)
	_, err := Load(func(key string) string {
		if key == "AXIOM_INTERNAL_TOKEN" || key == "AXIOM_INTERNAL_TOKEN_PREVIOUS" {
			return token
		}
		return ""
	})
	if err == nil || !strings.Contains(err.Error(), "must differ") {
		t.Fatalf("expected distinct token validation, got %v", err)
	}
}

func TestPreviousTokenValidation(t *testing.T) {
	for _, previous := range []string{"short", strings.Repeat("b", 31), " " + strings.Repeat("b", 32), strings.Repeat("b", 32) + " ", strings.Repeat("b", 32) + "é", strings.Repeat("b", 32) + "\x7f"} {
		t.Run(previous, func(t *testing.T) {
			_, err := Load(func(key string) string {
				switch key {
				case "AXIOM_INTERNAL_TOKEN":
					return strings.Repeat("a", 32)
				case "AXIOM_INTERNAL_TOKEN_PREVIOUS":
					return previous
				default:
					return ""
				}
			})
			if err == nil || !strings.Contains(err.Error(), "AXIOM_INTERNAL_TOKEN_PREVIOUS") {
				t.Fatalf("expected previous token validation, got %v", err)
			}
		})
	}
}

func TestPreviousTokenRequiresAuthentication(t *testing.T) {
	_, err := Load(func(key string) string {
		switch key {
		case "AXIOM_AUTH_DISABLED":
			return "true"
		case "AXIOM_INTERNAL_TOKEN_PREVIOUS":
			return strings.Repeat("b", 32)
		default:
			return ""
		}
	})
	if err == nil {
		t.Fatal("previous token accepted with authentication disabled")
	}
}

func TestSwaggerEnabledValidation(t *testing.T) {
	for _, value := range []string{"yes", "1", "TRUE", " false", "invalid"} {
		t.Run(value, func(t *testing.T) {
			_, err := loadWithoutAuth(func(key string) string {
				if key == "SWAGGER_ENABLED" {
					return value
				}
				return ""
			})
			if err == nil || !strings.Contains(err.Error(), "SWAGGER_ENABLED") {
				t.Fatalf("SWAGGER_ENABLED=%q error=%v", value, err)
			}
		})
	}
}

func TestCORSOriginsAreKeptAsBrowsersSendThem(t *testing.T) {
	for value, want := range map[string]string{
		"*":                               "*",
		" * ":                             "*",
		"https://a.example":               "https://a.example",
		"https://a.example:443":           "https://a.example",
		"http://a.example:80":             "http://a.example",
		"http://a.example:443":            "http://a.example:443",
		"https://a.example:8443":          "https://a.example:8443",
		"https://a.example:":              "https://a.example",
		"http://[::1]:80":                 "http://[::1]",
		"https://[2001:db8::443]":         "https://[2001:db8::443]",
		"https://*.a.example":             "https://*.a.example",
		"https://*.a.example:443":         "https://*.a.example",
		"https://b.example, http://c:81 ": "https://b.example,http://c:81",
	} {
		c, err := loadSetting("CORS_ALLOWED_ORIGINS", value)
		if got := strings.Join(c.CORSAllowedOrigins, ","); err != nil || got != want {
			t.Errorf("%q: origins = %q, error = %v, want %q", value, got, err, want)
		}
	}
}

func TestSettingsThatCannotWorkAreRefused(t *testing.T) {
	const (
		star   = "; a * is allowed only alone or as the whole first label, as in https://*.example.com"
		origin = "CORS_ALLOWED_ORIGINS contains an invalid origin: "
		proxy  = "TRUSTED_PROXIES contains an invalid IP or CIDR: "
		mapped = "; to trust an IPv4 network, write it without ::ffff:, as in 10.0.0.0/8"
		window = "RATE_LIMIT_WINDOW must be a whole number of seconds"
	)
	for _, tc := range []struct{ key, value, want string }{
		{"CORS_ALLOWED_ORIGINS", "https://*", origin + "entry 1" + star},
		{"CORS_ALLOWED_ORIGINS", "http://*:8443", origin + "entry 1" + star},
		{"CORS_ALLOWED_ORIGINS", "https://*.", origin + "entry 1" + star},
		{"CORS_ALLOWED_ORIGINS", "https://app-*.example.com", origin + "entry 1" + star},
		{"CORS_ALLOWED_ORIGINS", "https://a.*.example.com", origin + "entry 1" + star},
		{"CORS_ALLOWED_ORIGINS", "https://*.*.example.com", origin + "entry 1" + star},
		{"CORS_ALLOWED_ORIGINS", "https://a.example,*", origin + "entry 2" + star},
		{"CORS_ALLOWED_ORIGINS", "https://:8443", origin + "entry 1"},
		{"CORS_ALLOWED_ORIGINS", "https://a.example?x=1", origin + "entry 1"},
		{"CORS_ALLOWED_ORIGINS", "https://a.example#x", origin + "entry 1"},
		{"CORS_ALLOWED_ORIGINS", "ftp://a.example", origin + "entry 1"},
		{"CORS_ALLOWED_ORIGINS", "https://a%25b.example", origin + "entry 1"},
		{"CORS_ALLOWED_ORIGINS", "https://a.example, https://user:hunter2@b.example", origin + "entry 2"},
		{"TRUSTED_PROXIES", "10.0.0.1,http://user:hunter2@10.0.0.2", proxy + "entry 2"},
		{"RATE_LIMIT_WINDOW", "1900ms", window},
		{"RATE_LIMIT_WINDOW", "500ms", window},
		{"RATE_LIMIT_WINDOW", "1m0.5s", window},
		{"TRUSTED_PROXIES", "10.0.0.1, fe80::1%eth0", "TRUSTED_PROXIES must list addresses without an IPv6 zone: entry 2"},
		{"TRUSTED_PROXIES", "::ffff:10.0.0.0/8", proxy + "entry 1" + mapped},
		{"TRUSTED_PROXIES", "10.0.0.0/33", proxy + "entry 1"},
		{"TRUSTED_PROXIES", "::ffff:10.0.0.0/95", proxy + "entry 1" + mapped},
	} {
		if _, err := loadSetting(tc.key, tc.value); err == nil || err.Error() != tc.want {
			t.Errorf("%s=%q: error = %v, want %q", tc.key, tc.value, err, tc.want)
		}
	}
	for _, setting := range [][2]string{{"RATE_LIMIT_WINDOW", "1000ms"}, {"RATE_LIMIT_WINDOW", "1.5m"}, {"TRUSTED_PROXIES", "fe80::1,::ffff:10.0.0.0/96,::ffff:10.0.0.0/104,::ffff:10.0.0.1"}} {
		if _, err := loadSetting(setting[0], setting[1]); err != nil {
			t.Errorf("%s=%q: %v", setting[0], setting[1], err)
		}
	}
}

// The health probe puts the port into a URL, which takes digits only.
func TestPortIsKeptInPlainDigits(t *testing.T) {
	for _, value := range []string{"+9090", "09090", "9090"} {
		if c, err := loadSetting("PORT", value); err != nil || c.Port != "9090" {
			t.Errorf("PORT=%q: port = %q, error = %v", value, c.Port, err)
		}
	}
}

func loadSetting(key, value string) (Config, error) {
	return loadWithoutAuth(func(k string) string {
		if k == key {
			return value
		}
		return ""
	})
}

func TestLoadTopicRetries(t *testing.T) {
	for value, want := range map[string]int{"": 1, "0": 0, "1": 1, "100": 100, "-1": -1, "101": -1, "one": -1, "1.5": -1} {
		c, err := loadWithoutAuth(func(k string) string {
			if k == "LLM_MAX_RETRIES_PER_PLAN" {
				return value
			}
			return ""
		})
		if want < 0 {
			if err == nil || !strings.Contains(err.Error(), "LLM_MAX_RETRIES_PER_PLAN must be an integer between 0 and 100") {
				t.Errorf("%q: error %v", value, err)
			}
			continue
		}
		if err != nil || c.LLMRetriesPerPlan != want {
			t.Errorf("%q: %d, %v; want %d", value, c.LLMRetriesPerPlan, err, want)
		}
	}
}
