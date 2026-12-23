package server

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/config"
)

// wantExposed checks that a page can read each named header in every answer that
// carries it, and that at least one answer does.
func wantExposed(t *testing.T, answers map[string]http.Header, names ...string) {
	t.Helper()
	for _, name := range names {
		carried := false
		for answer, header := range answers {
			if header.Get(name) == "" {
				continue
			}
			carried = true
			if exposed := strings.Split(header.Get("Access-Control-Expose-Headers"), ", "); !slices.Contains(exposed, name) {
				t.Errorf("%s: %s is not among the exposed headers %q", answer, name, exposed)
			}
		}
		if !carried {
			t.Errorf("no answer carries %s", name)
		}
	}
}

func TestPagesReadTheHeadersOfTheAPI(t *testing.T) {
	const origin, path = "https://app.example.test", "/api/v1/adaptive-plan"
	verified, _ := newVerifiedFixture(t, false)
	verified.CORSAllowedOrigins = []string{origin}
	shared := defaultConfig(t)
	shared.CORSAllowedOrigins, shared.RateLimitMax = []string{origin}, 2
	refused, _ := call(t, newTestApp(t, verified, nil, nil), "POST", path, "", map[string]string{"Origin": origin})
	answers := map[string]http.Header{"no token": refused.Header}
	app := newTestApp(t, shared, nil, nil)
	for _, answer := range []string{"plan", "replayed plan", "refused by the rate limit"} {
		r, _ := call(t, app, "POST", path, `{"failed_topics":["Recursion"],"vark_profile":"visual"}`, map[string]string{
			"Origin": origin, "Content-Type": "application/json", "Idempotency-Key": "k", "X-Internal-Token": shared.InternalToken,
		})
		answers[answer] = r.Header
	}
	wantExposed(t, answers, "X-Request-ID", "Retry-After", "WWW-Authenticate", "Idempotent-Replayed", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset")
}

func TestPagesReadTheHeadersOfMCPHTTP(t *testing.T) {
	const origin = "https://mcp.example.test"
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{cfg: func(c *config.Config) { c.RateLimitMax = 1 }})
	token := fx.issuer.token(t, mcpPublicURL, privateID, callerID, allScopes)
	answers := map[string]http.Header{
		"no token":                  i.call(t, "", "tools/list", "", `{}`, setHeader("Origin", origin)).Header,
		"list":                      i.call(t, token, "tools/list", "", `{}`, setHeader("Origin", origin)).Header,
		"refused by the rate limit": i.call(t, token, "tools/list", "", `{}`, setHeader("Origin", origin)).Header,
	}
	wantExposed(t, answers, "X-Request-ID", "Retry-After", "WWW-Authenticate", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset")
}
