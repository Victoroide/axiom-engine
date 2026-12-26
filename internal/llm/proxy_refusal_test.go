package llm

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	proxyUser   = "operator"
	proxyPass   = "hunter2"
	proxyRealm  = "secret-realm"
	proxyBody   = "body-secret"
	modelHost   = "model.example"
	bedrockHost = "amazonaws"
)

// refusingProxy answers every request to open a tunnel with status, and counts them. Its
// header and its body carry text that no log and no caller may get.
func refusingProxy(t *testing.T, status int) (address string, asked *atomic.Int64) {
	t.Helper()
	asked = new(atomic.Int64)
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			asked.Add(1)
		}
		w.Header().Set("Proxy-Authenticate", "Basic realm="+proxyRealm)
		w.Header().Set("Location", "http://"+proxyRealm+".example/")
		w.WriteHeader(status)
		if status != http.StatusNoContent {
			_, _ = w.Write([]byte(proxyBody))
		}
	}))
	t.Cleanup(p.Close)
	return strings.Replace(p.URL, "http://", "http://"+proxyUser+":"+proxyPass+"@", 1), asked
}

// askThrough sends one call to an https address through the proxy and returns the error.
func askThrough(t *testing.T, provider, proxy string) error {
	t.Helper()
	clearProxies(t)
	t.Setenv("HTTPS_PROXY", proxy)
	if provider == "aws-bedrock" {
		isolateRegionFixtures(t)
		for name, value := range map[string]string{"AWS_ACCESS_KEY_ID": "a", "AWS_SECRET_ACCESS_KEY": "b", "AWS_REGION": "us-east-1", "AWS_MAX_ATTEMPTS": "2", "AWS_EC2_METADATA_DISABLED": "true"} {
			t.Setenv(name, value)
		}
		_, err := newBedrock(ownSettings(provider, "")).ask(t.Context(), "p")
		return err
	}
	_, err := newClient(ownSettings(provider, "https://"+modelHost), "").ask(t.Context(), "p")
	return err
}

// A proxy that does not open the tunnel is named with its status, for an HTTP provider
// and for Bedrock. A rejection is asked once, and nothing of the proxy leaves the error.
func TestRefusingProxyIsNamedWithItsStatus(t *testing.T) {
	for _, tc := range []struct {
		status  int
		class   error
		outcome string
		again   bool // Bedrock asks a second time.
	}{
		{http.StatusProxyAuthRequired, service.ErrUpstreamRejected, "rejected", false},
		{http.StatusForbidden, service.ErrUpstreamRejected, "rejected", false},
		{http.StatusRequestTimeout, service.ErrUpstreamUnavailable, "unavailable", true},
		{http.StatusTooManyRequests, service.ErrThrottled, "throttled", true},
		{http.StatusBadGateway, service.ErrUpstreamUnavailable, "unavailable", true},
		{http.StatusServiceUnavailable, service.ErrUpstreamUnavailable, "unavailable", true},
		{http.StatusGatewayTimeout, service.ErrUpstreamUnavailable, "unavailable", true},
		{http.StatusFound, service.ErrUpstreamRejected, "rejected", false},
		{http.StatusNoContent, service.ErrUpstreamRejected, "rejected", false},
	} {
		for _, provider := range []string{"openai", "aws-bedrock"} {
			t.Run(fmt.Sprintf("%d %s", tc.status, provider), func(t *testing.T) {
				proxy, asked := refusingProxy(t, tc.status)
				err := askThrough(t, provider, proxy)
				wantFailure(t, err, tc.class, service.ReasonProxy, tc.status, proxyUser, proxyPass, proxyRealm, proxyBody, modelHost, bedrockHost, "127.0.0.1")
				if got := service.LLMOutcome(err); got != tc.outcome {
					t.Errorf("outcome = %s, want %s", got, tc.outcome)
				}
				want := int64(1)
				if provider == "aws-bedrock" && tc.again {
					want = 2 // AWS_MAX_ATTEMPTS.
				}
				if asked.Load() != want {
					t.Errorf("the proxy was asked %d times, want %d", asked.Load(), want)
				}
			})
		}
	}
}

// A proxy whose answer is no HTTP, or whose header does not end, did not refuse with a
// status. The call ends as a failed connection, without the text of the proxy.
func TestProxyWithoutReadableAnswer(t *testing.T) {
	for _, tc := range []struct{ name, start, repeated string }{
		{"no HTTP", "SSH-2.0-" + proxyBody + "\r\n\r\n", ""},
		{"endless header", "HTTP/1.1 407 " + proxyBody + "\r\n", "A: " + strings.Repeat(proxyBody, 1000) + "\r\n"},
	} {
		for _, provider := range []string{"openai", "aws-bedrock"} {
			t.Run(tc.name+" "+provider, func(t *testing.T) {
				p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					conn, _, err := http.NewResponseController(w).Hijack()
					if err != nil {
						t.Error(err)
						return
					}
					defer func() { _ = conn.Close() }()
					_, err = conn.Write([]byte(tc.start))
					for err == nil && tc.repeated != "" {
						_, err = conn.Write([]byte(tc.repeated))
					}
				}))
				defer p.Close()
				err := askThrough(t, provider, strings.Replace(p.URL, "http://", "http://"+proxyUser+":"+proxyPass+"@", 1))
				wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0, proxyUser, proxyPass, proxyBody, modelHost, bedrockHost, "127.0.0.1")
			})
		}
	}
}

// A refusal of the model server after the tunnel is open keeps its own words: the status
// of the server, with no reason, and not the words of a proxy.
func TestRefusalOfTheModelServerIsNotAProxyRefusal(t *testing.T) {
	s, file := tlsServer(t, 0)
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusProxyAuthRequired, http.StatusTooManyRequests} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			clearProxies(t)
			t.Setenv("SSL_CERT_FILE", file)
			model := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte(providerText))
			}))
			model.TLS = s.TLS
			model.StartTLS()
			defer model.Close()
			p := newProxyServer(t, strings.TrimPrefix(model.URL, "https://"))
			t.Setenv("ALL_PROXY", p.URL)
			_, err := newClient(ownSettings("openai", "https://example.com"), "").ask(t.Context(), "p")
			class := service.ErrUpstreamRejected
			if status == http.StatusTooManyRequests {
				class = service.ErrThrottled
			}
			wantFailure(t, err, class, "", status)
			if targets, _, _ := p.seen(); targets != "CONNECT example.com:443" {
				t.Errorf("proxy got %q", targets)
			}
		})
	}
}
