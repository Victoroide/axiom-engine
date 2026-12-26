package main

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"testing"
	"time"
)

// otherAddress returns an address of this computer that is not loopback, as a
// request from another machine would reach it. Linux answers on all of 127.0.0.0/8,
// so the tests run there without a network too.
func otherAddress(t *testing.T) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range addresses {
		if ipNet, ok := address.(*net.IPNet); ok && ipNet.IP.To4() != nil && ipNet.IP.IsGlobalUnicast() {
			return ipNet.IP.String()
		}
	}
	if runtime.GOOS == "linux" {
		return "127.0.0.2"
	}
	t.Skip("this computer has no IPv4 address besides loopback")
	return ""
}

func listenPort(t *testing.T, r *graphHTTPReplica) string {
	t.Helper()
	u, err := url.Parse(r.url)
	if err != nil {
		t.Fatal(err)
	}
	return u.Port()
}

// status asks /livez at host and port, and returns the status or the error of the request.
func status(t *testing.T, host, port string) (int, error) {
	t.Helper()
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/livez", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_ = resp.Body.Close()
	return resp.StatusCode, nil
}

// healthcheck runs the command of the program with the settings of the running server.
func healthcheck(t *testing.T, r *graphHTTPReplica) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, err := serverCommand(ctx, r.cmd.Env, "healthcheck").CombinedOutput()
	if err != nil {
		t.Logf("healthcheck output: %s", out)
	}
	return err
}

func startBound(t *testing.T, listener string, bind ...string) *graphHTTPReplica {
	t.Helper()
	r := startGraphHTTPReplica(t, "http", "", "", listener, bind...)
	record := awaitGraphProcessLog(t, r.logs, "server.listening")
	if record["listener"] != listener {
		t.Fatalf("listener = %v, want %s", record["listener"], listener)
	}
	return r
}

func TestHTTPBindAddrLoopbackStart(t *testing.T) {
	other := otherAddress(t)
	for _, listener := range []string{"fiber", "net-http"} {
		t.Run(listener, func(t *testing.T) {
			r := startBound(t, listener, "HTTP_BIND_ADDR=127.0.0.1")
			port := listenPort(t, r)
			if got, err := status(t, "127.0.0.1", port); err != nil || got != http.StatusOK {
				t.Fatalf("request at 127.0.0.1: status=%d err=%v", got, err)
			}
			if got, err := status(t, other, port); err == nil {
				t.Fatalf("request at %s was answered with status %d", other, got)
			}
			if err := healthcheck(t, r); err != nil {
				t.Fatalf("healthcheck: %v", err)
			}
		})
	}
}

func TestHTTPBindAddrOtherAddressStart(t *testing.T) {
	other := otherAddress(t)
	for _, listener := range []string{"fiber", "net-http"} {
		t.Run(listener, func(t *testing.T) {
			r := startBound(t, listener, "HTTP_BIND_ADDR="+other, "HTTP_PROXY=http://127.0.0.1:1", "NO_PROXY=")
			port := listenPort(t, r)
			if got, err := status(t, other, port); err != nil || got != http.StatusOK {
				t.Fatalf("request at %s: status=%d err=%v", other, got, err)
			}
			if got, err := status(t, "127.0.0.1", port); err == nil {
				t.Fatalf("request at 127.0.0.1 was answered with status %d", got)
			}
			// The healthcheck asks at the address in the setting, not at loopback
			// and not through the proxy for model calls.
			if err := healthcheck(t, r); err != nil {
				t.Fatalf("healthcheck: %v", err)
			}
		})
	}
}

func TestHTTPBindAddrIPv6Loopback(t *testing.T) {
	probe, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "[::1]:0")
	if err != nil {
		t.Skipf("this computer has no IPv6 loopback: %v", err)
	}
	_ = probe.Close()
	for _, listener := range []string{"fiber", "net-http"} {
		t.Run(listener, func(t *testing.T) {
			r := startBound(t, listener, "HTTP_BIND_ADDR=::1")
			port := listenPort(t, r)
			if got, err := status(t, "::1", port); err != nil || got != http.StatusOK {
				t.Fatalf("request at ::1: status=%d err=%v", got, err)
			}
			if got, err := status(t, "127.0.0.1", port); err == nil {
				t.Fatalf("request at 127.0.0.1 was answered with status %d", got)
			}
			if err := healthcheck(t, r); err != nil {
				t.Fatalf("healthcheck: %v", err)
			}
		})
	}
}

func TestHTTPBindAddrDefaultAnswersOnEveryAddress(t *testing.T) {
	other := otherAddress(t)
	for _, listener := range []string{"fiber", "net-http"} {
		t.Run(listener, func(t *testing.T) {
			r := startBound(t, listener)
			port := listenPort(t, r)
			for _, host := range []string{"127.0.0.1", other} {
				if got, err := status(t, host, port); err != nil || got != http.StatusOK {
					t.Fatalf("request at %s: status=%d err=%v", host, got, err)
				}
			}
			if err := healthcheck(t, r); err != nil {
				t.Fatalf("healthcheck: %v", err)
			}
		})
	}
}

func TestHTTPBindAddrWildcards(t *testing.T) {
	probe, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "[::1]:0")
	hasIPv6 := err == nil
	if hasIPv6 {
		_ = probe.Close()
	}
	for _, listener := range []string{"fiber", "net-http"} {
		for bind, answersIPv6 := range map[string]bool{"0.0.0.0": false, "::": true} {
			t.Run(listener+" "+bind, func(t *testing.T) {
				if answersIPv6 && !hasIPv6 {
					t.Skip("this computer has no IPv6 loopback")
				}
				r := startBound(t, listener, "HTTP_BIND_ADDR="+bind)
				port := listenPort(t, r)
				if got, err := status(t, "127.0.0.1", port); err != nil || got != http.StatusOK {
					t.Fatalf("request at 127.0.0.1: status=%d err=%v", got, err)
				}
				if got, err := status(t, "::1", port); (err == nil) != answersIPv6 {
					t.Fatalf("request at ::1: status=%d err=%v", got, err)
				}
				if err := healthcheck(t, r); err != nil {
					t.Fatalf("healthcheck: %v", err)
				}
			})
		}
	}
}

func TestHTTPBindAddrRefusedAtStart(t *testing.T) {
	for _, value := range []string{"localhost", "fe80::1%en0", "[::1]", "127.0.0.1:8080", "224.0.0.1", " 127.0.0.1"} {
		t.Run(value, func(t *testing.T) {
			r := startGraphHTTPReplica(t, "http", "", "", "", "HTTP_BIND_ADDR="+value)
			if err := r.wait(t); err == nil {
				t.Fatal("the server started")
			}
			record := awaitGraphProcessLog(t, r.logs, "server.failed")
			if text, _ := record["error"].(string); text == "" || !strings.Contains(text, "HTTP_BIND_ADDR must be one IPv4 or IPv6 address") {
				t.Fatalf("record = %v", record)
			}
		})
	}
}
