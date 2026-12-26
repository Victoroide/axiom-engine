package config

import (
	"strings"
	"testing"
)

func loadBindAddr(value string) (Config, error) {
	return loadWithoutAuth(func(key string) string {
		switch key {
		case "HTTP_BIND_ADDR":
			return value
		case "PORT":
			return "18080"
		}
		return ""
	})
}

func TestHTTPBindAddrAccepted(t *testing.T) {
	for _, tc := range []struct{ value, listen, healthcheck string }{
		{"", ":18080", "127.0.0.1:18080"},
		{"127.0.0.1", "127.0.0.1:18080", "127.0.0.1:18080"},
		{"::1", "[::1]:18080", "[::1]:18080"},
		{"10.0.0.5", "10.0.0.5:18080", "10.0.0.5:18080"},
		{"0.0.0.0", "0.0.0.0:18080", "127.0.0.1:18080"},
		{"::", "[::]:18080", "127.0.0.1:18080"},
		{"2001:db8::7", "[2001:db8::7]:18080", "[2001:db8::7]:18080"},
		{"::ffff:10.0.0.5", "10.0.0.5:18080", "10.0.0.5:18080"},
		{"::ffff:0.0.0.0", "0.0.0.0:18080", "127.0.0.1:18080"},
		{"2001:DB8:0:0:0:0:0:7", "[2001:db8::7]:18080", "[2001:db8::7]:18080"},
	} {
		t.Run(tc.value, func(t *testing.T) {
			c, err := loadBindAddr(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.ListenAddress(); got != tc.listen {
				t.Errorf("listen address = %q, want %q", got, tc.listen)
			}
			if got := c.HealthcheckAddress(); got != tc.healthcheck {
				t.Errorf("healthcheck address = %q, want %q", got, tc.healthcheck)
			}
		})
	}
}

func TestHTTPBindAddrRefused(t *testing.T) {
	for name, value := range map[string]string{
		"name":             "localhost",
		"domain":           "api.example.test",
		"zone":             "fe80::1%en0",
		"zone of a number": "fe80::1%2",
		"empty zone":       "fe80::1%",
		"brackets":         "[::1]",
		"brackets of ipv4": "[127.0.0.1]",
		"ipv4 port":        "127.0.0.1:8080",
		"ipv6 port":        "[::1]:8080",
		"bare colon":       ":8080",
		"wildcard port":    "0.0.0.0:8080",
		"ipv4 multicast":   "224.0.0.1",
		"ipv6 multicast":   "ff02::1",
		"mapped multicast": "::ffff:224.0.0.1",
		"leading space":    " 127.0.0.1",
		"trailing space":   "127.0.0.1 ",
		"only a space":     " ",
		"inner space":      "127.0.0. 1",
		"newline":          "127.0.0.1\n",
		"tab":              "\t::1",
		"octet over 255":   "256.0.0.1",
		"missing octet":    "127.0.1",
		"leading zero":     "010.0.0.1",
		"number":           "2130706433",
		"cidr":             "10.0.0.0/8",
		"two addresses":    "127.0.0.1,::1",
		"url":              "http://127.0.0.1",
		"zone on wildcard": "0.0.0.0%lo",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadBindAddr(value)
			if err == nil || !strings.Contains(err.Error(), "HTTP_BIND_ADDR must be one IPv4 or IPv6 address") || !strings.Contains(err.Error(), "127.0.0.1, ::1") {
				t.Fatalf("HTTP_BIND_ADDR=%q returned %v", value, err)
			}
		})
	}
}

func TestHTTPBindAddrIsNotAnMCPSetting(t *testing.T) {
	env := mcpHTTPEnv(t)
	env["HTTP_BIND_ADDR"] = "not an address"
	if _, remote, err := loadMCPHTTP(env); err != nil || remote.BindAddr != defaultMCPBindAddr {
		t.Fatalf("mcp-http with HTTP_BIND_ADDR: remote=%+v err=%v", remote, err)
	}
	if _, err := LoadMCP(func(key string) string {
		if key == "HTTP_BIND_ADDR" {
			return "not an address"
		}
		return ""
	}); err != nil {
		t.Fatalf("mcp with HTTP_BIND_ADDR: %v", err)
	}
}

func TestMulticastRuleIsShared(t *testing.T) {
	if _, err := loadMCPHTTPWith(t, "MCP_BIND_ADDR", "224.0.0.1:8443"); err == nil {
		t.Fatal("MCP_BIND_ADDR accepted multicast")
	}
	if _, err := loadBindAddr("224.0.0.1"); err == nil {
		t.Fatal("HTTP_BIND_ADDR accepted multicast")
	}
}

func loadMCPHTTPWith(t *testing.T, key, value string) (MCPHTTP, error) {
	t.Helper()
	env := mcpHTTPEnv(t)
	env[key] = value
	_, remote, err := loadMCPHTTP(env)
	return remote, err
}
