package server

import (
	"net"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

func TestProxyPolicyClientIP(t *testing.T) {
	trusted := newProxyPolicy([]string{"10.0.0.0/8", "192.0.2.7", "2001:db8::/32"})
	for _, tc := range []struct {
		name      string
		policy    proxyPolicy
		remote    string
		forwarded []string
		want      string
	}{
		{"no policy uses the peer", newProxyPolicy(nil), "198.51.100.4:5000", []string{"203.0.113.9"}, "198.51.100.4"},
		{"unparsable peer", trusted, "pipe", []string{"203.0.113.9"}, ""},
		{"untrusted peer ignores the header", trusted, "198.51.100.4:5000", []string{"203.0.113.9"}, "198.51.100.4"},
		{"trusted peer without a header", trusted, "10.1.2.3:5000", nil, "10.1.2.3"},
		{"trusted peer with a client", trusted, "10.1.2.3:5000", []string{"203.0.113.9"}, "203.0.113.9"},
		{"nearest untrusted hop wins", trusted, "10.1.2.3:5000", []string{"198.51.100.1, 203.0.113.9, 10.9.9.9"}, "203.0.113.9"},
		{"spoofed leftmost entry is skipped", trusted, "10.1.2.3:5000", []string{"1.1.1.1", "203.0.113.9"}, "203.0.113.9"},
		{"all hops trusted", trusted, "10.1.2.3:5000", []string{"10.5.5.5, 10.6.6.6"}, "10.5.5.5"},
		{"exact address entry", trusted, "192.0.2.7:443", []string{"203.0.113.9"}, "203.0.113.9"},
		{"IPv6 proxy", trusted, "[2001:db8::5]:443", []string{"203.0.113.9"}, "203.0.113.9"},
		{"IPv4-mapped peer", trusted, "[::ffff:10.1.2.3]:5000", []string{"203.0.113.9"}, "203.0.113.9"},
		{"mapped client is normalized", trusted, "10.1.2.3:5000", []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
		{"unparsable hop stops the walk", trusted, "10.1.2.3:5000", []string{"198.51.100.1, unknown, 10.9.9.9"}, "10.9.9.9"},
		{"hop with a port is not an address", trusted, "10.1.2.3:5000", []string{"203.0.113.9:80"}, "10.1.2.3"},
		{"hop with a zone is not an address", trusted, "10.1.2.3:5000", []string{"fe80::1%eth0"}, "10.1.2.3"},
		{"only blanks and tabs are cut", trusted, "10.1.2.3:5000", []string{"203.0.113.9, \t10.9.9.9\v"}, "10.1.2.3"},
		{"empty elements are ignored", trusted, "10.1.2.3:5000", []string{"203.0.113.9, ,"}, "203.0.113.9"},
		{"empty header", trusted, "10.1.2.3:5000", []string{""}, "10.1.2.3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.clientIP(tc.remote, tc.forwarded); got != tc.want {
				t.Fatalf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

// The HTTP API and mcp-http find the client in different code, and both must charge the same budget.
func FuzzClientAddress(f *testing.F) {
	lists := [][]string{
		nil, {"10.0.0.0/8", "192.0.2.7", "2001:db8::/32"}, {"::ffff:10.0.0.0/104"}, {"::ffff:10.1.2.3"}, {"0.0.0.0/0"}, {"::/0"},
		{"fe80::/10", "127.0.0.1", "::1"}, {"2001:DB8:0:0::1", "10.1.2.0/24"},
	}
	peers := []string{"10.1.2.3", "192.0.2.7", "2001:db8::5", "::ffff:10.1.2.3", "198.51.100.4", "::1", "127.0.0.1", "fe80::1", "2001:db8::1"}
	for _, header := range []string{
		"203.0.113.9", "1.1.1.1, 203.0.113.9", "10.5.5.5, 10.6.6.6", "::ffff:203.0.113.9", "2001:DB8:0::9", "a, 10.1.1.1", "203.0.113.9:80", ", ,",
		"fe80::1%eth0", "\t10.1.1.1\v", "\u00a010.1.1.1", "010.1.1.1", "[::1]", "::1.2.3.4", "1.1.1.1\n10.1.1.1", "10.1.1.1 10.2.2.2",
	} {
		for list := range lists {
			for peer := range peers {
				f.Add(header, uint8(list), uint8(peer))
			}
		}
	}
	var got string
	handlers, policies := make([]fasthttp.RequestHandler, len(lists)), make([]proxyPolicy, len(lists))
	for i, list := range lists {
		app := fiber.New(fiber.Config{TrustProxy: true, TrustProxyConfig: fiber.TrustProxyConfig{Proxies: list}, ProxyHeader: fiber.HeaderXForwardedFor, EnableIPValidation: true})
		app.Get("/", func(c fiber.Ctx) error { got = rateLimitKey(c); return nil })
		handlers[i], policies[i] = app.Handler(), newProxyPolicy(list)
	}
	f.Fuzz(func(t *testing.T, header string, list, peer uint8) {
		// No listener passes on these bytes in a header, and a line break separates two headers here.
		if strings.ContainsAny(header, "\r\x00") {
			return
		}
		i, address, values := int(list)%len(lists), peers[int(peer)%len(peers)], strings.Split(header, "\n")
		var req fasthttp.Request
		req.SetRequestURI("/")
		for _, value := range values {
			req.Header.Add(fiber.HeaderXForwardedFor, value)
		}
		var ctx fasthttp.RequestCtx
		ctx.Init(&req, &net.TCPAddr{IP: net.ParseIP(address), Port: 5000}, nil)
		got = "no answer"
		handlers[i](&ctx)
		if remote := normalizeRateLimitIP(policies[i].clientIP(net.JoinHostPort(address, "5000"), values)); got != remote {
			t.Fatalf("proxies %q, peer %s, header %q: the HTTP API charges %q, mcp-http %q", lists[i], address, values, got, remote)
		}
	})
}
