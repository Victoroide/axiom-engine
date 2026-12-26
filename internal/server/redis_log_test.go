package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	redislogging "github.com/redis/go-redis/v9/logging"
)

// logRecords parses every line of logs as one JSON record.
func logRecords(t *testing.T, logs string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.Lines(logs) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line is not JSON: %s", line)
		}
		records = append(records, record)
	}
	return records
}

func recordsNamed(records []map[string]any, message string) []map[string]any {
	var found []map[string]any
	for _, record := range records {
		if record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

func TestRedisClientLogsThroughTheServiceLogger(t *testing.T) {
	t.Cleanup(redislogging.Enable)
	redis := miniredis.RunT(t)
	address := redis.Addr()
	_, port, _ := net.SplitHostPort(address)
	redis.Close()
	var logs syncBuffer
	cfg := redisConfig(t, "redis://user:hunter2-password@"+address)
	if admission, err := NewRedisAdmission(cfg, slog.New(slog.NewJSONHandler(&logs, nil))); err == nil {
		_ = admission.Close()
		t.Fatal("the start succeeded without Redis")
	}
	records := logRecords(t, logs.String())
	found := recordsNamed(records, "redis.client_failed")
	if len(found) != 1 || found[0]["level"] != "WARN" || found[0]["error_class"] != "connection" {
		t.Fatalf("records = %v, want one WARN redis.client_failed with the class connection", records)
	}
	for _, secret := range []string{"hunter2", "user", "127.0.0.1", port} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("the log contains %q: %s", secret, logs.String())
		}
	}
}

func TestStoppedRedisDoesNotFloodTheLog(t *testing.T) {
	t.Cleanup(redislogging.Enable)
	redis := miniredis.RunT(t)
	var logs syncBuffer
	admission, err := NewRedisAdmission(redisConfig(t, "redis://"+redis.Addr()), slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admission.Close() })
	redis.Close()
	const requests = 6
	for range requests {
		if decision := admission.AdmitIP(t.Context(), "192.0.2.1"); decision.Status != 503 {
			t.Fatalf("status = %d, want 503", decision.Status)
		}
	}
	records := logRecords(t, logs.String())
	if got := len(recordsNamed(records, "storage.failed")); got != requests {
		t.Errorf("%d storage.failed records for %d requests", got, requests)
	}
	if got := len(recordsNamed(records, "redis.client_failed")); got != 1 {
		t.Errorf("%d redis.client_failed records for %d requests, want 1: %s", got, requests, logs.String())
	}
}

func TestRefusalOfRedisIsNamedInTheLog(t *testing.T) {
	redis := miniredis.RunT(t)
	var logs syncBuffer
	admission, err := NewRedisAdmission(redisConfig(t, "redis://"+redis.Addr()), slog.New(slog.NewJSONHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admission.Close() })
	redis.SetError("NOPERM User axiom has no permissions to run the 'evalsha' command")
	if decision := admission.AdmitIP(t.Context(), "192.0.2.1"); decision.Status != 503 {
		t.Fatalf("status = %d, want 503", decision.Status)
	}
	found := recordsNamed(logRecords(t, logs.String()), "storage.failed")
	if len(found) != 1 || found[0]["operation"] != "rate_limit.consume" || found[0]["error_class"] != "permission" {
		t.Errorf("records = %v, want one of rate_limit.consume with the class permission", found)
	}
	if strings.Contains(logs.String(), "axiom has") {
		t.Errorf("the log has the text of Redis: %s", logs.String())
	}
}

func TestRedisLogLimitsAndCountsRecords(t *testing.T) {
	var logs syncBuffer
	now := time.Unix(1000, 0)
	l := &redisLog{logger: slog.New(slog.NewJSONHandler(&logs, nil)), now: func() time.Time { return now }}
	dial := fmt.Errorf("dial tcp 10.1.2.3:6379: %w", &net.OpError{Op: "dial", Err: errors.New("connection refused")})
	for range 1000 {
		l.Printf(context.Background(), "redis: failed to dial after %d attempts: %v", 5, dial)
	}
	now = now.Add(redisLogInterval - time.Nanosecond)
	l.Printf(context.Background(), "redis: failed to dial after %d attempts: %v", 5, dial)
	now = now.Add(time.Nanosecond)
	l.Printf(context.Background(), "redis: failed to dial after %d attempts: %v", 5, dial)
	l.Printf(context.Background(), "redis: failed to dial after %d attempts: %v", 5, dial)
	found := recordsNamed(logRecords(t, logs.String()), "redis.client_failed")
	if len(found) != 2 {
		t.Fatalf("%d records, want 2: %s", len(found), logs.String())
	}
	// The first message is written, 999 follow at once and one just before the
	// interval ends. The message after the interval is written with that count.
	if _, counted := found[0]["suppressed"]; counted || found[1]["suppressed"] != float64(1000) {
		t.Errorf("suppressed = %v and %v, want none and 1000", found[0]["suppressed"], found[1]["suppressed"])
	}
	if strings.Contains(logs.String(), "10.1.2.3") || strings.Contains(logs.String(), "6379") {
		t.Errorf("the log names the address: %s", logs.String())
	}
}

func TestRedisLogClasses(t *testing.T) {
	for name, tc := range map[string]struct {
		args []any
		want string
	}{
		"refused":       {[]any{5, &net.OpError{Op: "dial", Err: errors.New("refused")}}, "connection"},
		"timeout":       {[]any{5, &net.DNSError{IsTimeout: true}}, "timeout"},
		"certificate":   {[]any{5, &tls.CertificateVerificationError{}}, "tls"},
		"another error": {[]any{5, errors.New("WRONGPASS invalid username-password pair")}, "other"},
		"no error":      {[]any{5}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var logs syncBuffer
			l := &redisLog{logger: slog.New(slog.NewJSONHandler(&logs, nil)), now: time.Now}
			l.Printf(context.Background(), "redis: %d %v", tc.args...)
			records := logRecords(t, logs.String())
			if len(records) != 1 {
				t.Fatalf("records = %v", records)
			}
			if got, _ := records[0]["error_class"].(string); got != tc.want {
				t.Errorf("error_class = %q, want %q", got, tc.want)
			}
		})
	}
}
