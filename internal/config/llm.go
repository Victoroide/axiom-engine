package config

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Bounds of LLM_MAX_OUTPUT_TOKENS.
const (
	minOutputTokens = 256
	maxOutputTokens = 65_536
)

// Defaults of LLM_MAX_OUTPUT_TOKENS.
const (
	// Every current model of the large providers accepts this limit, which leaves
	// room for the reasoning before an answer.
	largeOutputTokens = 16_000
	// Amazon Nova Micro and common model servers accept this limit.
	mediumOutputTokens = 4096
	// Ollama loads 4,096 tokens of context by default, and some models on Bedrock
	// write no longer replies.
	smallOutputTokens = 2048
)

// ReasoningEffortDefault sends no effort, so the model decides.
const ReasoningEffortDefault = "default"

// LLM selects the provider and generation model used by the planner.
type LLM struct {
	Provider      string
	Model         string
	BaseURL       string
	APIKey        string `json:"-"`
	BedrockRegion string `json:",omitempty"`
	// MaxOutputTokens limits one reply. Zero means the default of the model.
	MaxOutputTokens int
	// ReasoningEffort is LLM_REASONING_EFFORT. Empty means the default of the provider.
	ReasoningEffort string
	// Timeout is LLM_TIMEOUT. Zero leaves the limit to the native client.
	Timeout time.Duration
}

// DefaultLLM returns the planner settings used when no selection is provided.
func DefaultLLM() LLM {
	return LLM{Provider: "aws-bedrock", Model: "amazon.nova-micro-v1:0", MaxOutputTokens: mediumOutputTokens, ReasoningEffort: ReasoningEffortDefault, Timeout: 45 * time.Second}
}

// OutputTokens returns the reply limit in use.
func (l LLM) OutputTokens() int {
	if l.MaxOutputTokens == 0 {
		return l.defaultOutputTokens()
	}
	return l.MaxOutputTokens
}

// fromAnthropic reports whether Anthropic made the model. On Bedrock, the ID says so.
func (l LLM) fromAnthropic() bool {
	return l.Provider == "anthropic" || l.Provider == "aws-bedrock" && strings.Contains(l.Model, "anthropic.claude")
}

// Effort returns the reasoning effort in use.
func (l LLM) Effort() string {
	switch {
	case l.ReasoningEffort != "":
		return l.ReasoningEffort
	case l.Provider == "ollama":
		// The task needs no reasoning, and a local model spends most of its time on it.
		return "none"
	default:
		return ReasoningEffortDefault
	}
}

// checkReasoningEffort refuses an effort that has no field in requests to the provider.
func checkReasoningEffort(provider, effort string) error {
	if effort == "" || effort == ReasoningEffortDefault {
		return nil
	}
	if !slices.Contains([]string{"none", "minimal", "low", "medium", "high"}, effort) {
		return errors.New("LLM_REASONING_EFFORT must be default, none, minimal, low, medium or high")
	}
	switch {
	case provider == "aws-bedrock":
		return errors.New("LLM_REASONING_EFFORT is not supported for aws-bedrock")
	case provider == "anthropic" && effort == "minimal", provider == "google-ai" && effort == "none":
		return fmt.Errorf("LLM_REASONING_EFFORT=%s is not supported for %s", effort, provider)
	}
	return nil
}

func (l LLM) defaultOutputTokens() int {
	switch l.Provider {
	case "anthropic", "google-ai":
		return largeOutputTokens
	case "openai":
		if l.BaseURL == "" {
			return largeOutputTokens
		}
		return mediumOutputTokens
	case "openai-generic":
		return mediumOutputTokens
	case "aws-bedrock":
		switch {
		case strings.Contains(l.Model, "anthropic.claude"), strings.Contains(l.Model, "openai.gpt-"):
			return largeOutputTokens
		case strings.Contains(l.Model, "amazon.nova-"):
			return mediumOutputTokens
		}
	}
	return smallOutputTokens
}

func loadLLM(getenv func(string) string, c *Config) error {
	defaults := DefaultLLM()
	p := getenv("LLM_PROVIDER")
	if p == "" {
		p = defaults.Provider
	}
	l := LLM{Provider: p, Model: getenv("LLM_MODEL"), BaseURL: getenv("LLM_BASE_URL"), ReasoningEffort: getenv("LLM_REASONING_EFFORT"), Timeout: c.LLMTimeout}
	if value := getenv("LLM_MAX_OUTPUT_TOKENS"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < minOutputTokens || n > maxOutputTokens {
			return fmt.Errorf("LLM_MAX_OUTPUT_TOKENS must be an integer from %d to %d", minOutputTokens, maxOutputTokens)
		}
		l.MaxOutputTokens = n
	}
	key := ""
	switch p {
	case "aws-bedrock":
		region, err := explicitBedrockRegion(getenv)
		if err != nil {
			return err
		}
		l.BedrockRegion = region
		if l.Model == "" {
			l.Model = defaults.Model
		}
	case "openai":
		key = "OPENAI_API_KEY"
	case "anthropic":
		key = "ANTHROPIC_API_KEY"
	case "google-ai":
		key = "GOOGLE_API_KEY"
	case "ollama":
		if l.BaseURL == "" {
			l.BaseURL = "http://localhost:11434/v1"
		}
	case "openai-generic":
		if l.BaseURL == "" {
			return fmt.Errorf("LLM_BASE_URL is required for openai-generic")
		}
		l.APIKey = getenv("LLM_API_KEY")
		// The server behind LLM_BASE_URL chooses its keys, so only what cannot be
		// sent, or is cut off on the way, is refused.
		if strings.ContainsFunc(l.APIKey, unicode.IsControl) || strings.TrimSpace(l.APIKey) != l.APIKey {
			return errors.New("LLM_API_KEY must not contain line breaks or other control characters, or start or end with a space")
		}
	default:
		return fmt.Errorf("LLM_PROVIDER must be aws-bedrock, openai, anthropic, google-ai, ollama or openai-generic")
	}
	if strings.TrimSpace(l.Model) == "" || strings.TrimSpace(l.Model) != l.Model {
		return fmt.Errorf("LLM_MODEL is required and must have no surrounding whitespace")
	}
	if key != "" {
		l.APIKey = getenv(key)
		if strings.TrimSpace(l.APIKey) == "" {
			return fmt.Errorf("%s is required for %s", key, p)
		}
		if err := checkAPIKey(key, l.APIKey); err != nil {
			return err
		}
	}
	if l.BaseURL != "" {
		if p != "openai" && p != "ollama" && p != "openai-generic" {
			return fmt.Errorf("LLM_BASE_URL is supported only for openai, ollama or openai-generic")
		}
		u, err := url.Parse(l.BaseURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
			return fmt.Errorf("LLM_BASE_URL must be an absolute HTTP or HTTPS URL without credentials, line breaks or a space at the start or end")
		}
		if !endsWithPath(l.BaseURL) {
			// The value stays out of the message: it may carry a credential in its query.
			return fmt.Errorf("LLM_BASE_URL must end at the path of the API, such as /v1: leave out /chat/completions and everything from a ? or # on, and remove a space at the end")
		}
		l.BaseURL = strings.TrimRight(l.BaseURL, "/")
	}
	if err := checkReasoningEffort(p, l.ReasoningEffort); err != nil {
		return err
	}
	l.MaxOutputTokens, l.ReasoningEffort = l.OutputTokens(), l.Effort()
	c.LLM = l
	return nil
}

// endsWithPath reports whether another path can be appended to the URL.
func endsWithPath(raw string) bool {
	return !strings.ContainsAny(raw, "?#") && !strings.HasSuffix(raw, " ")
}

// checkAPIKey refuses a key that cannot be sent as a header value, such as one
// that kept the line break of the file it came from.
func checkAPIKey(setting, value string) error {
	if !visibleASCII(value) {
		return fmt.Errorf("%s must contain only visible ASCII characters, without spaces or line breaks", setting)
	}
	return nil
}

// PlaintextAPIKey reports whether an API key is sent over plain HTTP to a non-loopback host.
func (l LLM) PlaintextAPIKey() bool {
	u, err := url.Parse(l.BaseURL)
	return l.APIKey != "" && err == nil && u.Scheme == "http" && u.Hostname() != "" && !isLoopbackHost(u.Hostname())
}
