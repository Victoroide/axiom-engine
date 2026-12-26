package idempotency

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

// The texts are those of Redis 7.4 and Valkey 9.2, also from within a script.
func TestFailureClassNamesTheRefusalOfRedis(t *testing.T) {
	for text, want := range map[string]string{
		"NOPERM User axiom has no permissions to run the 'evalsha' command":                                                   "permission",
		"ERR ACL failure in script: User axiom has no permissions to run the 'hset' command script: 5e3b, on @user_script:1.": "permission",
		"NOAUTH Authentication required.":                               "auth",
		"WRONGPASS invalid username-password pair or user is disabled.": "auth",
		"OOM command not allowed when used memory > 'maxmemory'.":       "memory",
		"READONLY You can't write against a read only replica.":         "read_only",
		"ERR invalid password":                                          "auth",
		"ERR Client sent AUTH, but no password is set":                  "auth",
		"MISCONF Redis is configured to save RDB snapshots":             "refused",
	} {
		t.Run(want, func(t *testing.T) {
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
			t.Cleanup(func() { _ = client.Close() })
			store := NewRedis(client, time.Hour, time.Minute)
			server.SetError(text)
			_, _, err := store.Begin(t.Context(), "key", "fingerprint")
			if got := FailureClass(err); got != want {
				t.Errorf("FailureClass(%v) = %q, want %q", err, got, want)
			}
		})
	}
}

// Redis 6.2 words a refusal inside a script as the error of the script runner, with the
// place in the script twice. Its texts come from luaRedisGenericCommand of Redis 6.2.
func TestFailureClassNamesTheRefusalOfRedis62InsideAScript(t *testing.T) {
	const run = "ERR Error running script (call to f_6c0a1a5a7b6f3d9c8d2d1b0e4f5a6b7c8d9e0f1a): @user_script:3: "
	const place = "@user_script: 3: "
	for name, tc := range map[string]struct{ text, want string }{
		"command":                  {run + place + "The user executing the script can't run this command or subcommand", "permission"},
		"key":                      {run + place + "The user executing the script can't access at least one of the keys mentioned in the command arguments", "permission"},
		"memory":                   {run + place + "-OOM command not allowed when used memory > 'maxmemory'.", "memory"},
		"error of a script":        {run + "user_script:3: The user executing the script can't run this command or subcommand", "refused"},
		"memory error of a script": {run + "user_script:3: -OOM command not allowed when used memory > 'maxmemory'.", "refused"},
		"another call":             {run + place + "Unknown Redis command called from Lua script", "refused"},
		"text of the runner alone": {"The user executing the script can't run this command or subcommand", "refused"},
		"no script name":           {"ERR Error running script (call to f_6c0a): @user_script:3: " + place + "-OOM command not allowed when used memory > 'maxmemory'.", "refused"},
		"another code":             {"MISCONF " + run[len("ERR "):] + place + "The user executing the script can't run this command or subcommand", "refused"},
	} {
		t.Run(name, func(t *testing.T) {
			server := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
			t.Cleanup(func() { _ = client.Close() })
			server.SetError(tc.text)
			_, _, err := NewRedis(client, time.Hour, time.Minute).Begin(t.Context(), "key", "fingerprint")
			if got := FailureClass(err); got != tc.want {
				t.Errorf("FailureClass(%v) = %q, want %q", err, got, tc.want)
			}
		})
	}
}

func TestFailureClassNamesAConnectionThatRedisCloses(t *testing.T) {
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Read(make([]byte, 1024))
			_ = conn.Close()
		}
	}()
	client := redis.NewClient(&redis.Options{Addr: listener.Addr().String(), MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	_, _, err = NewRedis(client, time.Hour, time.Minute).Begin(t.Context(), "key", "fingerprint")
	if got := FailureClass(err); got != "connection" {
		t.Errorf("FailureClass(%v) = %q, want connection", err, got)
	}
}

func TestFailureClassNamesTheConnection(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"deadline":    {fmt.Errorf("begin: %w", context.DeadlineExceeded), "timeout"},
		"pool":        {redis.ErrPoolTimeout, "timeout"},
		"refused":     {&net.OpError{Op: "dial", Err: errors.New("refused")}, "connection"},
		"certificate": {&tls.CertificateVerificationError{}, "tls"},
		"no error":    {nil, "other"},
		"another one": {errors.New("unexpected"), "other"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := FailureClass(tc.err); got != tc.want {
				t.Errorf("FailureClass = %q, want %q", got, tc.want)
			}
		})
	}
}
