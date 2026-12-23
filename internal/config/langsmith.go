package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"strings"
)

func loadLangSmith(getenv func(string) string, c *Config) error {
	switch getenv("LANGSMITH_TRACING") {
	case "", "false":
	case "true":
		c.LangSmith.Enabled = true
	default:
		return fmt.Errorf("LANGSMITH_TRACING must be true or false")
	}
	c.LangSmith.APIKey = getenv("LANGSMITH_API_KEY")
	c.LangSmith.Project = getenv("LANGSMITH_PROJECT")
	c.LangSmith.Endpoint = getenv("LANGSMITH_ENDPOINT")
	if c.LangSmith.Endpoint == "" {
		c.LangSmith.Endpoint = "https://api.smith.langchain.com"
	}
	c.LangSmith.Endpoint = strings.TrimRight(c.LangSmith.Endpoint, "/")
	u, err := url.Parse(c.LangSmith.Endpoint)
	if err != nil || u.Hostname() == "" || u.User != nil || !endsWithPath(c.LangSmith.Endpoint) {
		return fmt.Errorf("LANGSMITH_ENDPOINT must be an absolute HTTPS URL without credentials, query, fragment or a space at the end")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !isLoopbackHost(u.Hostname())) {
		return fmt.Errorf("LANGSMITH_ENDPOINT requires HTTPS except on loopback")
	}
	if !c.LangSmith.Enabled {
		return nil
	}
	if strings.TrimSpace(c.LangSmith.APIKey) == "" {
		return fmt.Errorf("LANGSMITH_API_KEY is required when LANGSMITH_TRACING=true")
	}
	if strings.ContainsFunc(c.LangSmith.Project, func(r rune) bool { return r != '\t' && (r < ' ' || r == 0x7f) }) {
		return fmt.Errorf("LANGSMITH_PROJECT must not contain line breaks or other control characters")
	}
	return checkAPIKey("LANGSMITH_API_KEY", c.LangSmith.APIKey)
}

func isLoopbackHost(host string) bool {
	addr, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || (err == nil && addr.IsLoopback())
}
