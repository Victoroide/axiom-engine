// Package config loads validated process configuration.
package config

import (
	"fmt"
	"log/slog"
	"net/netip"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Victoroide/axiom-engine/internal/auth"
)

// HTTPListener selects the HTTP server that accepts connections.
type HTTPListener string

const (
	// HTTPListenerFiber uses the native Fiber listener.
	HTTPListenerFiber HTTPListener = "fiber"
	// HTTPListenerNetHTTP uses net/http with request-scoped cancellation.
	HTTPListenerNetHTTP HTTPListener = "net-http"
)

// Config contains startup configuration for the service.
type Config struct {
	LangSmith             LangSmith
	Tracing               Tracing
	LLM                   LLM
	PromptBudget          PromptBudget
	ResourceLinks         ResourceLinks
	TenantQuota           *TenantQuota
	PreserveDisplayJoins  bool
	Mastery               Mastery
	Redis                 Redis
	Idempotency           Idempotency
	HTTPListener          HTTPListener
	Port                  string
	BindAddr              netip.Addr
	AuthDisabled          bool
	VerifiedAuth          *auth.Verifier
	verifiedSettings      auth.Config
	InternalToken         string
	InternalTokenPrevious string
	CORSAllowedOrigins    []string
	RateLimitMax          int
	RateLimitWindow       time.Duration
	TrustedProxies        []string
	RequestTimeout        time.Duration
	ReadTimeout           time.Duration
	WriteTimeout          time.Duration
	IdleTimeout           time.Duration
	LLMTimeout            time.Duration
	LLMMaxConcurrency     int
	LLMQueueTimeout       time.Duration
	MaxFailedTopics       int
	LLMRetriesPerPlan     int
	MetricsEnabled        bool
	SwaggerEnabled        bool
	GraphFile             string
	GraphReloadEnabled    bool
	LogLevel              slog.Level
	ShutdownDrainDelay    time.Duration
	ShutdownTimeout       time.Duration
}

func defaults() Config {
	return Config{
		HTTPListener:       HTTPListenerFiber,
		Port:               "8080",
		SwaggerEnabled:     true,
		RateLimitMax:       50,
		RateLimitWindow:    time.Minute,
		RequestTimeout:     55 * time.Second,
		LLMTimeout:         DefaultLLM().Timeout,
		LLMMaxConcurrency:  16,
		LLMQueueTimeout:    2 * time.Second,
		MaxFailedTopics:    10,
		LLMRetriesPerPlan:  1,
		LogLevel:           slog.LevelInfo,
		ShutdownDrainDelay: 0,
	}
}

// defaultLLMTimeout leaves part of the request deadline for the other work. The lower
// bound keeps a request deadline valid that is shorter than the default one.
func defaultLLMTimeout(request time.Duration) time.Duration {
	return max(15*time.Second, min(DefaultLLM().Timeout, request-5*time.Second))
}

// Load parses environment values without modifying process state.
func Load(getenv func(string) string) (Config, error) {
	c := defaults()
	c.GraphFile = getenv("GRAPH_FILE")
	switch listener := HTTPListener(getenv("HTTP_LISTENER")); listener {
	case "":
	case HTTPListenerFiber, HTTPListenerNetHTTP:
		c.HTTPListener = listener
	default:
		return Config{}, fmt.Errorf("HTTP_LISTENER must be fiber or net-http")
	}
	for _, item := range []struct {
		key string
		dst *bool
	}{
		{"METRICS_ENABLED", &c.MetricsEnabled},
		{"SWAGGER_ENABLED", &c.SwaggerEnabled},
		{"PRESERVE_DISPLAY_JOINS", &c.PreserveDisplayJoins},
		{"GRAPH_RELOAD_ENABLED", &c.GraphReloadEnabled},
	} {
		if err := setBool(getenv, item.key, item.dst); err != nil {
			return Config{}, err
		}
	}
	if c.GraphReloadEnabled {
		if c.GraphFile == "" {
			return Config{}, fmt.Errorf("GRAPH_FILE is required when GRAPH_RELOAD_ENABLED=true")
		}
		if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
			return Config{}, fmt.Errorf("GRAPH_RELOAD_ENABLED is supported only on Linux and macOS")
		}
	}
	if err := loadHTTPAuth(getenv, &c); err != nil {
		return Config{}, err
	}
	if v := getenv("HTTP_BIND_ADDR"); v != "" {
		address, err := parseHTTPBindAddr(v)
		if err != nil {
			return Config{}, err
		}
		c.BindAddr = address
	}
	if v := getenv("PORT"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 65535 {
			return Config{}, fmt.Errorf("PORT must be an integer between 1 and 65535")
		}
		c.Port = strconv.Itoa(n)
	}
	for _, item := range []struct {
		key string
		dst *int
	}{
		{"LLM_MAX_CONCURRENCY", &c.LLMMaxConcurrency},
		{"RATE_LIMIT_MAX", &c.RateLimitMax},
		{"MAX_FAILED_TOPICS", &c.MaxFailedTopics},
	} {
		if err := setPositiveInt(getenv, item.key, item.dst); err != nil {
			return Config{}, err
		}
	}
	for _, item := range []struct {
		key       string
		dst       *time.Duration
		allowZero bool
	}{
		{"RATE_LIMIT_WINDOW", &c.RateLimitWindow, false},
		{"REQUEST_TIMEOUT", &c.RequestTimeout, false},
		{"LLM_TIMEOUT", &c.LLMTimeout, false},
		{"LLM_QUEUE_TIMEOUT", &c.LLMQueueTimeout, false},
		{"SHUTDOWN_DRAIN_DELAY", &c.ShutdownDrainDelay, true},
		{"SHUTDOWN_TIMEOUT", &c.ShutdownTimeout, false},
	} {
		if err := setDuration(getenv, item.key, item.dst, item.allowZero); err != nil {
			return Config{}, err
		}
	}
	if getenv("LLM_TIMEOUT") == "" {
		c.LLMTimeout = defaultLLMTimeout(c.RequestTimeout)
	}
	if c.RateLimitWindow%time.Second != 0 {
		return Config{}, fmt.Errorf("RATE_LIMIT_WINDOW must be a whole number of seconds")
	}
	if c.LLMMaxConcurrency > 1024 {
		return Config{}, fmt.Errorf("LLM_MAX_CONCURRENCY must be between 1 and 1024")
	}
	if v := getenv("LLM_MAX_RETRIES_PER_PLAN"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > 100 {
			return Config{}, fmt.Errorf("LLM_MAX_RETRIES_PER_PLAN must be an integer between 0 and 100")
		}
		c.LLMRetriesPerPlan = n
	}
	if getenv("LLM_QUEUE_TIMEOUT") == "" {
		c.LLMQueueTimeout = min(2*time.Second, c.LLMTimeout/2)
	}
	if c.LLMQueueTimeout <= 0 {
		return Config{}, fmt.Errorf("LLM_TIMEOUT must allow a positive queue timeout")
	}
	if c.LLMQueueTimeout >= c.LLMTimeout {
		return Config{}, fmt.Errorf("LLM_QUEUE_TIMEOUT must be less than LLM_TIMEOUT")
	}
	c.ReadTimeout = 10 * time.Second
	c.IdleTimeout = time.Minute
	if c.RequestTimeout > time.Duration(1<<63-1)-c.ReadTimeout {
		return Config{}, fmt.Errorf("REQUEST_TIMEOUT is too large for the HTTP write deadline")
	}
	c.WriteTimeout = c.RequestTimeout + c.ReadTimeout
	if getenv("SHUTDOWN_TIMEOUT") == "" {
		c.ShutdownTimeout = max(c.RequestTimeout+5*time.Second, c.ReadTimeout+time.Second)
	}
	if c.ShutdownTimeout < c.ReadTimeout+time.Second {
		return Config{}, fmt.Errorf("SHUTDOWN_TIMEOUT must be at least 11s")
	}
	if c.LLMTimeout > c.RequestTimeout {
		return Config{}, fmt.Errorf("LLM_TIMEOUT must not exceed REQUEST_TIMEOUT; without LLM_TIMEOUT, REQUEST_TIMEOUT must be at least 15s")
	}
	if v := getenv("LOG_LEVEL"); v != "" {
		switch strings.ToLower(v) {
		case "debug":
			c.LogLevel = slog.LevelDebug
		case "info":
			c.LogLevel = slog.LevelInfo
		case "warn":
			c.LogLevel = slog.LevelWarn
		case "error":
			c.LogLevel = slog.LevelError
		default:
			return Config{}, fmt.Errorf("LOG_LEVEL must be debug, info, warn or error")
		}
	}
	if v := getenv("TRUSTED_PROXIES"); v != "" {
		for i, raw := range strings.Split(v, ",") {
			proxy := strings.TrimSpace(raw)
			if address, err := netip.ParseAddr(proxy); err != nil {
				// A mapped network shorter than /96 covers no IPv4 address.
				network, err := netip.ParsePrefix(proxy)
				if err != nil {
					return Config{}, fmt.Errorf("TRUSTED_PROXIES contains an invalid IP or CIDR: entry %d", i+1)
				}
				if network.Addr().Is4In6() && network.Bits() < 96 {
					return Config{}, fmt.Errorf("TRUSTED_PROXIES contains an invalid IP or CIDR: entry %d; to trust an IPv4 network, write it without ::ffff:, as in 10.0.0.0/8", i+1)
				}
			} else if address.Zone() != "" {
				return Config{}, fmt.Errorf("TRUSTED_PROXIES must list addresses without an IPv6 zone: entry %d", i+1)
			}
			c.TrustedProxies = append(c.TrustedProxies, proxy)
		}
	}
	if v := getenv("CORS_ALLOWED_ORIGINS"); v != "" {
		origins, err := parseCORSOrigins(v)
		if err != nil {
			return Config{}, err
		}
		c.CORSAllowedOrigins = origins
	}
	if err := loadMastery(getenv, &c); err != nil {
		return Config{}, err
	}
	if err := loadResourceLinks(getenv, &c); err != nil {
		return Config{}, err
	}
	if err := loadIdempotency(getenv, &c); err != nil {
		return Config{}, err
	}
	if err := loadRedis(getenv, &c); err != nil {
		return Config{}, err
	}
	if err := loadTenantQuota(getenv, &c); err != nil {
		return Config{}, err
	}
	if err := loadLLM(getenv, &c); err != nil {
		return Config{}, err
	}
	budget, err := loadPromptBudget(getenv, c.LLM)
	if err != nil {
		return Config{}, err
	}
	c.PromptBudget = budget
	if err := setBool(getenv, "TRACING_ENABLED", &c.Tracing.Enabled); err != nil {
		return Config{}, err
	}
	if err := loadLangSmith(getenv, &c); err != nil {
		return Config{}, err
	}
	if err := loadTraceContent(getenv, &c); err != nil {
		return Config{}, err
	}
	return c, nil
}
