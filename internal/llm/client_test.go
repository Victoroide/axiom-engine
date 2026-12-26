package llm

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// wantFailure checks the class and the details of an error, and that it shows no secret.
func wantFailure(t *testing.T, err, class error, reason string, status int, secrets ...string) {
	t.Helper()
	var upstream *service.UpstreamError
	if !errors.Is(err, class) || !errors.As(err, &upstream) || upstream.Reason != reason || upstream.Status != status {
		t.Errorf("error = %v, details = %+v, want %v with reason %q and status %d", err, upstream, class, reason, status)
	}
	for _, secret := range append(secrets, fixtureKey, providerText) {
		if err != nil && strings.Contains(fmt.Sprintf("%v %+v", err, upstream), secret) {
			t.Errorf("error contains %q: %v", secret, err)
		}
	}
}

func okServer(t *testing.T, seen func(*http.Request)) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(okHandler(seen))
	t.Cleanup(s.Close)
	return s
}

func okHandler(seen func(*http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			seen(r)
		}
		_, _ = io.WriteString(w, completionResponse("openai", "fine", "stop", false))
	}
}

func TestClientNamesOnlyTheService(t *testing.T) {
	for version, want := range map[string]string{"v9.9.9": "axiom-engine/v9.9.9", "": "axiom-engine"} {
		for _, provider := range ownProviders {
			var got http.Header
			s := okServer(t, func(r *http.Request) { got = r.Header.Clone() })
			_, _ = newClient(ownSettings(provider, s.URL), version).ask(t.Context(), "p")
			if got.Get("User-Agent") != want {
				t.Errorf("%s: User-Agent = %q, want %q", provider, got.Get("User-Agent"), want)
			}
			for _, field := range []string{"User-Agent", "Content-Type", "Content-Length", "Accept-Encoding", "Connection", "Authorization", "X-Api-Key", "X-Goog-Api-Key", "Anthropic-Version"} {
				got.Del(field)
			}
			if len(got) != 0 {
				t.Errorf("%s: more header fields: %v", provider, got)
			}
		}
	}
}

func TestClientUsesTheAddressesOfTheProviders(t *testing.T) {
	for provider, want := range map[string]string{
		"openai": "https://api.openai.com/v1/chat/completions", "ollama": "http://localhost:11434/v1/chat/completions",
		"anthropic": "https://api.anthropic.com/v1/messages", "google-ai": "https://generativelanguage.googleapis.com/v1beta/models/m:generateContent",
	} {
		c := newClient(config.LLM{Provider: provider, Model: "m", APIKey: "k"}, "")
		f := c.openAIFormat("p")
		switch provider {
		case "anthropic":
			f = c.anthropicFormat("p")
		case "google-ai":
			f = c.googleFormat("p")
		}
		if f.address != want {
			t.Errorf("%s: address = %s, want %s", provider, f.address, want)
		}
	}
}

func TestClientFollowsRedirectsOnlyToTheSameServer(t *testing.T) {
	var foreign atomic.Int32
	other := okServer(t, func(*http.Request) { foreign.Add(1) })
	_, otherPort, err := net.SplitHostPort(strings.TrimPrefix(other.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"openai", "anthropic", "google-ai"} {
		for _, tc := range []struct {
			name, location string
			code           int
			followed       bool
		}{
			{"same server", "/moved", 307, true},
			{"same server for good", "/moved", 308, true},
			{"same server as GET", "/moved", 302, false},
			{"same server for good as GET", "/moved", 301, false},
			{"another port", other.URL + "/moved", 307, false},
			{"another host", "http://localhost:" + otherPort + "/moved", 308, false},
			{"with a password", "http://user:secret@HOST/moved", 307, false},
			{"loop", "/start", 307, false},
			{"no location", "", 307, false},
		} {
			t.Run(provider+"/"+tc.name, func(t *testing.T) {
				var calls atomic.Int32
				var first, last []byte
				var s *httptest.Server
				s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					body, _ := io.ReadAll(r.Body)
					if r.URL.Path == "/moved" {
						last = body
						_, _ = io.WriteString(w, completionResponse(provider, "fine", normalEnd(provider), false))
						return
					}
					first = body
					if tc.location != "" {
						w.Header().Set("Location", strings.Replace(tc.location, "HOST", strings.TrimPrefix(s.URL, "http://"), 1))
					}
					w.WriteHeader(tc.code)
				}))
				defer s.Close()
				reply, err := newClient(ownSettings(provider, s.URL), "").ask(t.Context(), "p")
				if tc.followed {
					if err != nil || reply.text != "fine" || len(first) == 0 || string(first) != string(last) {
						t.Errorf("reply = %+v, error = %v, bodies %q and %q", reply, err, first, last)
					}
					return
				}
				wantFailure(t, err, service.ErrUpstreamRejected, "", tc.code, "secret", s.URL)
				if want := int32(1); tc.name != "loop" && calls.Load() != want {
					t.Errorf("calls = %d, want %d", calls.Load(), want)
				}
			})
		}
	}
	if foreign.Load() != 0 {
		t.Errorf("another server got %d requests", foreign.Load())
	}
}

func TestStayWithProviderSchemes(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		followed bool
	}{
		{"http://a.example/v1", "https://a.example/v1", true},
		{"http://a.example/v1", "https://A.example:443/v1", true},
		{"https://a.example/v1", "https://a.example:443/v2", true},
		{"https://a.example/v1", "http://a.example/v1", false},
		{"https://a.example/v1", "http://a.example:443/v1", false},
		{"http://a.example/v1", "https://a.example:8443/v1", false},
		{"http://a.example:8080/v1", "https://a.example/v1", false},
		{"https://a.example/v1", "https://b.example/v1", false},
		{"https://a.example/v1", "https://a.example.b.example/v1", false},
	} {
		var requests [2]*http.Request
		for i, address := range []string{tc.from, tc.to} {
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address, nil)
			if err != nil {
				t.Fatal(err)
			}
			requests[i] = request
		}
		if err := stayWithProvider(requests[1], requests[:1]); (err == nil) != tc.followed {
			t.Errorf("%s to %s: error = %v, want followed = %t", tc.from, tc.to, err, tc.followed)
		}
	}
}

// tlsServer returns a server and the file with its certificate.
func tlsServer(t *testing.T, highest uint16) (*httptest.Server, string) {
	t.Helper()
	// On Linux, Go reads SSL_CERT_FILE once, so it must do that before a test sets it.
	if _, err := x509.SystemCertPool(); err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(okHandler(nil))
	s.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: highest} //nolint:gosec // An old server that the client must refuse.
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return s, file
}

func TestClientChecksCertificates(t *testing.T) {
	t.Run("unknown authority", func(t *testing.T) {
		s, _ := tlsServer(t, 0)
		t.Setenv("SSL_CERT_FILE", "")
		_, err := newClient(ownSettings("openai", s.URL), "").ask(t.Context(), "p")
		wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonTLS, 0, s.URL)
	})
	t.Run("authority of the operator", func(t *testing.T) {
		s, file := tlsServer(t, 0)
		t.Setenv("SSL_CERT_FILE", file)
		if reply, err := newClient(ownSettings("openai", s.URL), "").ask(t.Context(), "p"); err != nil || reply.text != "fine" {
			t.Errorf("reply = %+v, error = %v", reply, err)
		}
	})
	t.Run("another name", func(t *testing.T) {
		s, file := tlsServer(t, 0)
		t.Setenv("SSL_CERT_FILE", file)
		_, err := newClient(ownSettings("openai", strings.Replace(s.URL, "127.0.0.1", "localhost", 1)), "").ask(t.Context(), "p")
		wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonTLS, 0)
	})
	t.Run("TLS 1.1", func(t *testing.T) {
		s, file := tlsServer(t, tls.VersionTLS11)
		t.Setenv("SSL_CERT_FILE", file)
		_, err := newClient(ownSettings("openai", s.URL), "").ask(t.Context(), "p")
		wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0)
	})
	t.Run("file that cannot be read", func(t *testing.T) {
		if extraRoots(filepath.Join(t.TempDir(), "missing.pem")) != nil {
			t.Error("a missing file replaced the certificates of the system")
		}
	})
}

// proxyServer answers plain requests itself and opens tunnels to target.
type proxyServer struct {
	*httptest.Server
	mu      sync.Mutex
	targets []string
	users   []string
	keys    []string
}

func newProxyServer(t *testing.T, tunnel string) *proxyServer {
	t.Helper()
	p := &proxyServer{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.targets = append(p.targets, r.Method+" "+r.RequestURI)
		p.users = append(p.users, r.Header.Get("Proxy-Authorization"))
		p.keys = append(p.keys, r.Header.Get("Authorization"))
		p.mu.Unlock()
		if r.Method != http.MethodConnect {
			okHandler(nil)(w, r)
			return
		}
		if tunnel == "" {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		server, err := (&net.Dialer{}).DialContext(r.Context(), "tcp", tunnel)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = server.Close() }()
		w.WriteHeader(http.StatusOK)
		conn, buffered, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = conn.Close() }()
		go func() { _, _ = io.Copy(server, buffered) }()
		_, _ = io.Copy(conn, server)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *proxyServer) seen() (targets, users, keys string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.targets, "|"), strings.Join(p.users, "|"), strings.Join(p.keys, "|")
}

func clearProxies(t *testing.T) {
	t.Helper()
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY", "REQUEST_METHOD"} {
		t.Setenv(name, "")
		t.Setenv(strings.ToLower(name), "")
	}
}

func TestClientProxies(t *testing.T) {
	const host = "http://model.example"
	for _, tc := range []struct {
		name     string
		settings map[string]string
		proxied  bool
	}{
		{"HTTP_PROXY", map[string]string{"HTTP_PROXY": "PROXY"}, true},
		{"http_proxy", map[string]string{"http_proxy": "PROXY"}, true},
		{"ALL_PROXY", map[string]string{"ALL_PROXY": "PROXY"}, true},
		{"all_proxy", map[string]string{"all_proxy": "PROXY"}, true},
		{"ALL_PROXY beside HTTPS_PROXY", map[string]string{"ALL_PROXY": "PROXY", "HTTPS_PROXY": "http://127.0.0.1:1"}, true},
		{"HTTP_PROXY before ALL_PROXY", map[string]string{"ALL_PROXY": "http://127.0.0.1:1", "HTTP_PROXY": "PROXY"}, true},
		{"NO_PROXY", map[string]string{"ALL_PROXY": "PROXY", "NO_PROXY": "model.example"}, false},
		{"NO_PROXY for a domain", map[string]string{"HTTP_PROXY": "PROXY", "no_proxy": ".example"}, false},
		{"NO_PROXY for another host", map[string]string{"HTTP_PROXY": "PROXY", "NO_PROXY": "other.example"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearProxies(t)
			p := newProxyServer(t, "")
			for name, value := range tc.settings {
				t.Setenv(name, strings.Replace(value, "PROXY", strings.Replace(p.URL, "http://", "http://operator:secret@", 1), 1))
			}
			c := newClient(ownSettings("openai", host), "")
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, host, nil)
			if err != nil {
				t.Fatal(err)
			}
			chosen, err := c.proxy(request)
			if err != nil || (chosen != nil) != tc.proxied {
				t.Fatalf("proxy = %v, error = %v, want one = %t", chosen, err, tc.proxied)
			}
			if !tc.proxied {
				return
			}
			if reply, err := c.ask(t.Context(), "p"); err != nil || reply.text != "fine" {
				t.Fatalf("reply = %+v, error = %v", reply, err)
			}
			targets, users, _ := p.seen()
			if targets != "POST "+host+"/v1/chat/completions" || users != "Basic "+base64.StdEncoding.EncodeToString([]byte("operator:secret")) {
				t.Errorf("proxy got %q from %q", targets, users)
			}
		})
	}
	t.Run("loopback needs none", func(t *testing.T) {
		clearProxies(t)
		t.Setenv("ALL_PROXY", "http://127.0.0.1:1")
		if reply, err := newClient(ownSettings("ollama", okServer(t, nil).URL), "").ask(t.Context(), "p"); err != nil || reply.text != "fine" {
			t.Errorf("reply = %+v, error = %v", reply, err)
		}
	})
}

// A tunnel hides the key from the proxy, and no error names the password of the proxy.
func TestClientTunnelsThroughProxies(t *testing.T) {
	s, file := tlsServer(t, 0)
	for _, tc := range []struct{ name, tunnel, proxy string }{
		{"open", strings.TrimPrefix(s.URL, "https://"), ""},
		{"refused", "", ""},
		{"nobody there", "", "http://operator:secret@127.0.0.1:1"},
		{"unknown scheme", "", "gopher://operator:secret@127.0.0.1:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearProxies(t)
			t.Setenv("SSL_CERT_FILE", file)
			p := newProxyServer(t, tc.tunnel)
			address := tc.proxy
			if address == "" {
				address = strings.Replace(p.URL, "http://", "http://operator:secret@", 1)
			}
			t.Setenv("ALL_PROXY", address)
			// The certificate of the test server names example.com.
			reply, err := newClient(ownSettings("openai", "https://example.com"), "").ask(t.Context(), "p")
			targets, users, keys := p.seen()
			if tc.proxy == "" && (targets != "CONNECT example.com:443" || users == "" || keys != "") {
				t.Errorf("proxy got %q from %q with keys %q", targets, users, keys)
			}
			if tc.tunnel != "" {
				if err != nil || reply.text != "fine" {
					t.Errorf("reply = %+v, error = %v", reply, err)
				}
				return
			}
			if tc.name == "refused" {
				// The proxy answers 407, and its status says so.
				wantFailure(t, err, service.ErrUpstreamRejected, service.ReasonProxy, http.StatusProxyAuthRequired, "secret", "operator", "example.com")
				return
			}
			wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0, "secret", "operator", "example.com")
		})
	}
}

func TestClientLimitsTheAnswer(t *testing.T) {
	valid := completionResponse("openai", "fine", "stop", false)
	for _, tc := range []struct {
		name   string
		length int
		packed bool
		ok     bool
	}{
		{"at the limit", maxAnswerBytes, false, true},
		{"over the limit", maxAnswerBytes + 1, false, false},
		{"packed at the limit", maxAnswerBytes, true, true},
		{"packed over the limit", 64 << 20, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var written atomic.Int64
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				var out io.Writer = w
				if tc.packed {
					w.Header().Set("Content-Encoding", "gzip")
					packer := gzip.NewWriter(w)
					defer func() { _ = packer.Close() }()
					out = packer
				}
				n, _ := io.WriteString(out, valid)
				written.Add(int64(n))
				space := []byte(strings.Repeat(" ", 1<<16))
				for left := tc.length - n; left > 0; {
					n, err := out.Write(space[:min(left, len(space))])
					if err != nil {
						return
					}
					left -= n
					written.Add(int64(n))
				}
			}))
			defer s.Close()
			reply, err := newClient(ownSettings("openai", s.URL), "").ask(t.Context(), "p")
			if tc.ok {
				if err != nil || reply.text != "fine" {
					t.Errorf("reply = %+v, error = %v", reply, err)
				}
				return
			}
			wantFailure(t, err, service.ErrInvalidOutput, service.ReasonUnreadableReply, 0)
		})
	}
	t.Run("long header", func(t *testing.T) {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Long", strings.Repeat("x", 2*maxAnswerHeaderBytes))
			_, _ = io.WriteString(w, valid)
		}))
		defer s.Close()
		_, err := newClient(ownSettings("openai", s.URL), "").ask(t.Context(), "p")
		wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0)
	})
}

// silentServer accepts connections, answers the first request with the text of
// start, and then says nothing. closed gets the time at which the client left.
func silentServer(t *testing.T, readRequest bool, start string) (address string, waiting <-chan struct{}, closed <-chan time.Time) {
	t.Helper()
	var listen net.ListenConfig
	l, err := listen.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready, left := make(chan struct{}), make(chan time.Time, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		reader := bufio.NewReader(conn)
		if readRequest {
			request, err := http.ReadRequest(reader)
			if err != nil {
				return
			}
			_, _ = io.Copy(io.Discard, request.Body)
			_, _ = io.WriteString(conn, start)
		} else {
			_, _ = reader.Peek(1) // the client has begun its handshake
		}
		close(ready)
		_, _ = io.Copy(io.Discard, reader)
		left <- time.Now()
	}()
	t.Cleanup(func() { _ = l.Close(); <-done })
	return l.Addr().String(), ready, left
}

func TestClientEndsItsConnectionWithTheCall(t *testing.T) {
	const half = "HTTP/1.1 200 OK\r\nContent-Length: 500\r\n\r\n{"
	for _, tc := range []struct {
		name, scheme, start string
	}{{"during the handshake", "https", ""}, {"before the answer", "http", ""}, {"during the answer", "http", half}} {
		t.Run(tc.name+"/canceled", func(t *testing.T) {
			address, waiting, closed := silentServer(t, tc.scheme == "http", tc.start)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			returned := make(chan time.Time, 1)
			go func() {
				_, _ = newClient(ownSettings("openai", tc.scheme+"://"+address), "").ask(ctx, "p")
				returned <- time.Now()
			}()
			<-waiting
			canceled := time.Now()
			cancel()
			for name, end := range map[string]<-chan time.Time{"call": returned, "connection": closed} {
				select {
				case at := <-end:
					if at.Sub(canceled) > providerCancelTolerance {
						t.Errorf("the %s ended %s after the cancellation", name, at.Sub(canceled))
					}
				case <-time.After(5 * time.Second):
					t.Fatalf("the %s goes on after the cancellation", name)
				}
			}
		})
		t.Run(tc.name+"/own limit", func(t *testing.T) {
			address, _, closed := silentServer(t, tc.scheme == "http", tc.start)
			c := newClient(ownSettings("openai", tc.scheme+"://"+address), "")
			c.limit = 300 * time.Millisecond
			_, err := c.ask(t.Context(), "p")
			wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0, address)
			<-closed
		})
	}
}

// The limit for the opening of a connection covers a proxy and the TLS handshake, but
// not the time in which the model writes.
func TestClientLimitsTheOpeningOfAConnection(t *testing.T) {
	const opening = time.Second
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(opening + opening/2)
		okHandler(nil)(w, r)
	})
	plain, secure := httptest.NewServer(slow), httptest.NewTLSServer(slow)
	t.Cleanup(plain.Close)
	t.Cleanup(secure.Close)
	for _, tc := range []struct {
		name, address string
		silent, proxy bool
	}{{"slow answer", plain.URL, false, false}, {"slow answer with TLS", secure.URL, false, false}, {"handshake", "", true, false}, {"proxy", "https://model.example", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newClient(ownSettings("openai", tc.address), "")
			c.connect, c.roots = opening, x509.NewCertPool()
			c.roots.AddCert(secure.Certificate())
			if tc.silent {
				server, _, _ := silentServer(t, false, "")
				if tc.proxy {
					c.proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: server})
				} else {
					c.cfg.BaseURL = "https://" + server
				}
			}
			start := time.Now()
			reply, err := c.ask(t.Context(), "p")
			if !tc.silent {
				if err != nil || reply.text != "fine" {
					t.Errorf("reply = %+v, error = %v", reply, err)
				}
				return
			}
			wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0)
			if spent := time.Since(start); spent < opening || spent > c.limit/2 {
				t.Errorf("the call ended after %s, want about %s", spent, opening)
			}
		})
	}
}

func TestClientOpensOneConnectionForEachCall(t *testing.T) {
	var mu sync.Mutex
	opened, ended := 0, make(chan struct{}, 10)
	s := httptest.NewUnstartedServer(okHandler(nil))
	s.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			mu.Lock()
			opened++
			mu.Unlock()
		case http.StateClosed:
			ended <- struct{}{}
		}
	}
	s.Start()
	defer s.Close()
	c := newClient(ownSettings("openai", s.URL), "")
	for i := range 3 {
		if _, err := c.ask(t.Context(), "p"); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the connection stays open after the call")
		}
		mu.Lock()
		if opened != i+1 {
			t.Errorf("%d connections for %d calls", opened, i+1)
		}
		mu.Unlock()
	}
}

func TestClientLimitFollowsLLMTimeout(t *testing.T) {
	for timeout, want := range map[time.Duration]time.Duration{0: callLimit, 15 * time.Second: 20 * time.Second, 24 * time.Hour: 24*time.Hour + limitMargin} {
		if got := newClient(config.LLM{Provider: "openai", Timeout: timeout}, "").limit; got != want {
			t.Errorf("LLM_TIMEOUT %s: limit = %s, want %s", timeout, got, want)
		}
	}
}

// The model is a part of the address at Google and must not change the rest of it.
func TestClientKeepsTheModelInsideThePath(t *testing.T) {
	c := newClient(config.LLM{Provider: "google-ai", Model: "a?key=b#c%2F", BaseURL: "https://a.example/v1beta"}, "")
	u, err := url.Parse(c.googleFormat("p").address)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "/v1beta/models/a?key=b#c%2F:generateContent" {
		t.Errorf("address = %+v, error = %v", u, err)
	}
}
