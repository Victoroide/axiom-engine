package auth

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

// failureOf asks the server at url the way the key refresh does and returns
// the class of the failure together with the error text, which the class must
// not repeat.
func failureOf(t *testing.T, client *http.Client, url string) (class, text string) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err == nil {
		_ = response.Body.Close()
		t.Fatalf("the request to %s succeeded", url)
	}
	failure := requestFailure(err)
	if failure.Status != 0 || failure.KeysValid != 0 {
		t.Errorf("failure = %+v, want only a class", failure)
	}
	return failure.Class, err.Error()
}

func TestRequestFailureNamesAHandshakeFailure(t *testing.T) {
	// A certificate that no trusted authority signed.
	untrusted := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer untrusted.Close()
	// An address that answers plain HTTP to a TLS client.
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer plain.Close()
	// A server that wants a client certificate, so it ends the handshake with an alert.
	strict := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	strict.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	strict.StartTLS()
	defer strict.Close()
	// An address that answers with bytes that are no TLS record.
	garbage, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = garbage.Close() }()
	go func() {
		for {
			conn, err := garbage.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("not a record\r\n\r\n"))
			_ = conn.Close()
		}
	}()

	trusting := untrusted.Client()
	for name, tc := range map[string]struct {
		client *http.Client
		url    string
	}{
		"certificate not trusted":    {&http.Client{}, untrusted.URL},
		"plain HTTP on an HTTPS URL": {&http.Client{}, "https://" + plain.Listener.Addr().String()},
		"alert from the server":      {trusting, strict.URL},
		"bytes that are no record":   {&http.Client{}, "https://" + garbage.Addr().String()},
	} {
		t.Run(name, func(t *testing.T) {
			class, text := failureOf(t, tc.client, tc.url)
			if class != "tls" {
				t.Errorf("class = %q, want tls; error: %s", class, text)
			}
		})
	}
}

func TestRequestFailureKeepsTheOtherClasses(t *testing.T) {
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	class, text := failureOf(t, &http.Client{}, "https://"+address)
	if class != "connection" {
		t.Errorf("a refused connection has class %q, want connection; error: %s", class, text)
	}
}

// timeoutError is a failure of the handshake that is also a timeout.
type timeoutError struct{ error }

func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestRequestFailureTimeoutWinsOverTLS(t *testing.T) {
	err := timeoutError{&tls.CertificateVerificationError{}}
	if got := requestFailure(err).Class; got != "timeout" {
		t.Errorf("class = %q, want timeout", got)
	}
}
