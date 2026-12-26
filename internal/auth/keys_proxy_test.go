package auth

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// A proxy that does not open the tunnel to the key endpoint is named with its status,
// and nothing else of its answer reaches the failure.
func TestKeyRefreshNamesARefusingProxy(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	for _, status := range []int{http.StatusProxyAuthRequired, http.StatusForbidden, http.StatusServiceUnavailable} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Proxy-Authenticate", "Basic realm=secret-realm")
				w.WriteHeader(status)
				_, _ = w.Write([]byte("body-secret"))
			}))
			defer proxy.Close()
			address, err := url.Parse(proxy.URL)
			if err != nil {
				t.Fatal(err)
			}
			address.User = url.UserPassword("operator", "hunter2")
			config := fixtureConfig(server)
			transport := server.Client().Transport.(*http.Transport).Clone()
			transport.Proxy = http.ProxyURL(address)
			config.Transport = transport
			verifier, _ := fixtureVerifier(t, config)
			seen := make(chan RefreshFailure, 1)
			verifier.ObserveRefreshFailures(func(f RefreshFailure) { seen <- f })
			_, err = verifier.Verify(t.Context(), sign(t, newSigningKey(t, "k", "ES256"), claimsFor(config.Issuer)))
			if _, unavailable := errors.AsType[KeysUnavailableError](err); !unavailable {
				t.Errorf("error = %v, want the keys to be unavailable", err)
			}
			var failure RefreshFailure
			select {
			case failure = <-seen:
				if failure.Class != "proxy" || failure.Status != status || failure.KeysValid != 0 {
					t.Errorf("failure = %+v, want class proxy and status %d", failure, status)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("no failure was reported")
			}
			for _, secret := range []string{"operator", "hunter2", "secret-realm", "body-secret", "127.0.0.1", server.URL} {
				if strings.Contains(fmt.Sprintf("%v %+v", err, failure), secret) {
					t.Errorf("the failure contains %q", secret)
				}
			}
		})
	}
}

// Only a transport of net/http can name a proxy. The copy leaves the original alone.
func TestKeyTransport(t *testing.T) {
	original := &http.Transport{}
	if got, ok := keyTransport(original).(*http.Transport); !ok || got == original || got.OnProxyConnectResponse == nil || original.OnProxyConnectResponse != nil {
		t.Errorf("transport = %v, want a copy with the status of a proxy", got)
	}
	if got, ok := keyTransport(nil).(*http.Transport); !ok || got == http.DefaultTransport || got.OnProxyConnectResponse == nil {
		t.Errorf("default transport = %v, want a copy of it with the status of a proxy", got)
	}
	other := &otherTransport{}
	if got := keyTransport(other); got != http.RoundTripper(other) {
		t.Errorf("another round tripper was replaced by %T", got)
	}
}

type otherTransport struct{}

func (*otherTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil } //nolint:nilnil // It is never called.
