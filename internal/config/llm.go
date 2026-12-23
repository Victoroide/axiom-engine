package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode"
)

// LLM selects the provider and generation model used by the planner.
type LLM struct {
	Provider      string
	Model         string
	BaseURL       string
	APIKey        string `json:"-"`
	BedrockRegion string `json:",omitempty"`
}

// DefaultLLM returns the planner settings used when no selection is provided.
func DefaultLLM() LLM { return LLM{Provider: "aws-bedrock", Model: "amazon.nova-micro-v1:0"} }

func loadLLM(getenv func(string) string, c *Config) error {
	defaults := DefaultLLM()
	p := getenv("LLM_PROVIDER")
	if p == "" {
		p = defaults.Provider
	}
	l := LLM{Provider: p, Model: getenv("LLM_MODEL"), BaseURL: getenv("LLM_BASE_URL")}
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
		if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || !endsWithPath(l.BaseURL) {
			return fmt.Errorf("LLM_BASE_URL must be an absolute HTTP or HTTPS URL without credentials, query, fragment or a space at the end")
		}
		l.BaseURL = strings.TrimRight(l.BaseURL, "/")
	}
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
