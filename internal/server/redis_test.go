package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	cryptorand "crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"math/rand/v2"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/alicebob/miniredis/v2/server"
	"github.com/gofiber/fiber/v3"
	redisstorage "github.com/gofiber/storage/redis/v3"
	redisclient "github.com/redis/go-redis/v9"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/idempotency"
	"github.com/Victoroide/axiom-engine/internal/service"
)

func redisConfig(t *testing.T, url string) config.Config {
	t.Helper()
	cfg, err := config.Load(func(key string) string {
		switch key {
		case "AXIOM_AUTH_DISABLED":
			return "true"
		case "REDIS_URL":
			return url
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestRedisSharesRateBudget(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	cfg.RateLimitMax = 1
	first := newTestApp(t, cfg, nil, nil)
	second := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = first.Shutdown(); _ = second.Shutdown() })
	resp, _ := call(t, first, "GET", "/api/v1/tutor/student/s/cognitive-graph?topics=Recursion", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("first status=%d", resp.StatusCode)
	}
	resp, body := call(t, second, "GET", "/api/v1/tutor/student/s/cognitive-graph?topics=Recursion", "", nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("shared budget status=%d want=429 body=%s", resp.StatusCode, body)
	}
}

func TestRedisBudgetIsAtomicAcrossReplicas(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	cfg.RateLimitMax = 5
	testDeadline, _ := t.Deadline()
	ctx, cancel := context.WithDeadline(t.Context(), redisBudgetDeadline(time.Now(), testDeadline))
	defer cancel()
	newReplica := func() *fiber.App {
		client := redisclient.NewClient(&redisclient.Options{
			Addr: redis.Addr(), DialTimeout: 30 * time.Second, ReadTimeout: 30 * time.Second,
			WriteTimeout: 30 * time.Second, ContextTimeoutEnabled: true, MaxRetries: -1,
		})
		t.Cleanup(func() { _ = client.Close() })
		if err := client.Ping(ctx).Err(); err != nil {
			t.Fatalf("wait for replica Redis connection: %v", err)
		}
		storage := redisstorage.NewFromConnectionWithContext(ctx, client)
		logger := slog.New(slog.NewTextHandler(io.Discard, nil))
		admission := newRedisAdmission(cfg, logger, storage)
		return newWithRedisAdmission(cfg, Dependencies{Graph: graph.NewInMemoryGraph()}, logger, admission) //nolint:contextcheck // Construction registers handlers that receive their own request contexts.
	}
	first, second := newReplica(), newReplica()
	t.Cleanup(func() { _ = first.Shutdown(); _ = second.Shutdown() })
	statuses, err := collectRedisBudgetStatuses(ctx, 24, func(i int) (int, error) {
		app := first
		if i%2 == 1 {
			app = second
		}
		resp, _, err := callWithDeadline(ctx, app, http.MethodGet, "/api/v1/tutor/student/s/cognitive-graph?topics=Recursion", "", nil)
		return resp.StatusCode, err
	})
	if err != nil {
		t.Fatal(err)
	}

	admitted := 0
	for _, status := range statuses {
		if status == http.StatusOK {
			admitted++
		} else if status != http.StatusTooManyRequests {
			t.Errorf("status=%d", status)
		}
	}
	if admitted != 5 {
		t.Fatalf("admitted=%d want=5", admitted)
	}
	for _, key := range redis.Keys() {
		if !strings.HasPrefix(key, "axiom:") {
			t.Errorf("unprefixed key %q", key)
		}
	}
}

func redisBudgetDeadline(now, testDeadline time.Time) time.Time {
	deadline := now.Add(30 * time.Second)
	if testDeadline.IsZero() {
		return deadline
	}
	// Leave cleanup time without spending the whole remaining budget.
	reserve := min(time.Second, max(0, testDeadline.Sub(now))/2)
	if reportBy := testDeadline.Add(-reserve); reportBy.Before(deadline) {
		return reportBy
	}
	return deadline
}

type redisBudgetResult struct {
	index  int
	status int
	err    error
}

func collectRedisBudgetStatuses(ctx context.Context, count int, request func(int) (int, error)) ([]int, error) {
	start := make(chan struct{})
	results := make(chan redisBudgetResult, count)
	for i := range count {
		go func() {
			<-start
			status, err := request(i)
			results <- redisBudgetResult{index: i, status: status, err: err}
		}()
	}
	close(start)
	return waitRedisBudgetStatuses(ctx, count, results)
}

func waitRedisBudgetStatuses(ctx context.Context, count int, results <-chan redisBudgetResult) ([]int, error) {
	statuses := make([]int, 0, count)
	var errs []error
	for received := range count {
		var r redisBudgetResult
		select {
		case r = <-results:
		case <-ctx.Done():
			// Keep any ready result even when the deadline wins the select.
			select {
			case r = <-results:
			default:
				return statuses, errors.Join(append(errs, fmt.Errorf("received %d/%d results: %w", received, count, ctx.Err()))...)
			}
		}
		if r.err != nil {
			errs = append(errs, fmt.Errorf("request %d: %w", r.index+1, r.err))
		} else {
			statuses = append(statuses, r.status)
		}
	}
	return statuses, errors.Join(errs...)
}

func TestRedisBudgetDeadline(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name         string
		testDeadline time.Time
		want         time.Time
	}{
		{"short budget", now.Add(500 * time.Millisecond), now.Add(250 * time.Millisecond)},
		{"normal budget", now.Add(4 * time.Second), now.Add(3 * time.Second)},
		{"long budget", now.Add(time.Minute), now.Add(30 * time.Second)},
		{"no deadline", time.Time{}, now.Add(30 * time.Second)},
		{"expired budget", now.Add(-time.Second), now.Add(-time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := redisBudgetDeadline(now, tc.testDeadline); !got.Equal(tc.want) {
				t.Fatalf("collection budget = %s, want %s", got.Sub(now), tc.want.Sub(now))
			}
		})
	}
}

func TestRedisBudgetDrainsReadyResultsAtDeadline(t *testing.T) {
	requestErr := errors.New("request failed")
	// Repeat each schedule because the result and deadline are both ready.
	const trials = 64

	t.Run("incomplete batch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			for range trials {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				results := make(chan redisBudgetResult, 2)
				results <- redisBudgetResult{index: 0, err: requestErr}
				results <- redisBudgetResult{index: 1, status: http.StatusOK}
				<-ctx.Done()
				statuses, err := waitRedisBudgetStatuses(ctx, 3, results)
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, requestErr) || !strings.Contains(err.Error(), "received 2/3 results") {
					t.Fatalf("collection error = %v, want request error and deadline after 2/3 results", err)
				}
				if len(statuses) != 1 || statuses[0] != http.StatusOK {
					t.Fatalf("statuses = %v, want [200]", statuses)
				}
			}
		})
	})

	t.Run("complete batch", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			for range trials {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				results := make(chan redisBudgetResult, 1)
				results <- redisBudgetResult{status: http.StatusOK}
				<-ctx.Done()
				statuses, err := waitRedisBudgetStatuses(ctx, 1, results)
				cancel()
				if err != nil || len(statuses) != 1 || statuses[0] != http.StatusOK {
					t.Fatalf("statuses = %v, error = %v, want [200] and no error", statuses, err)
				}
			}
		})
	})
}

func TestRedisBudgetCollectsRequestErrors(t *testing.T) {
	app := fiber.New()
	app.Get("/ok", func(c fiber.Ctx) error { return c.SendStatus(http.StatusOK) })
	app.Get("/drop", func(c fiber.Ctx) error { return c.Drop() })
	app.Get("/truncated", func(c fiber.Ctx) error {
		c.Response().SkipBody = true
		c.Response().Header.SetContentLength(1)
		return nil
	})

	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	paths := [...]string{"/ok", "/drop", "/truncated"}
	statuses, err := collectRedisBudgetStatuses(ctx, len(paths), func(i int) (int, error) {
		resp, _, err := callWithDeadline(ctx, app, http.MethodGet, paths[i], "", nil)
		return resp.StatusCode, err
	})
	if !errors.Is(err, fiber.ErrTestGotEmptyResponse) || !errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request errors = %v, want dropped and truncated responses before the deadline", err)
	}
	if len(statuses) != 1 || statuses[0] != http.StatusOK {
		t.Fatalf("statuses = %v, want [200]", statuses)
	}
}

func TestRedisBudgetTimesOutOnMissingResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		release := make(chan struct{})
		defer close(release)
		requestErr := errors.New("request failed")
		_, err := collectRedisBudgetStatuses(ctx, 2, func(i int) (int, error) {
			if i == 0 {
				return 0, requestErr
			}
			<-release
			return http.StatusOK, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, requestErr) || !strings.Contains(err.Error(), "received 1/2 results") {
			t.Fatalf("collection error = %v, want request error and deadline after 1/2 results", err)
		}
	})
}

func TestRedisSharesIdempotencyAndExpires(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	cfg.Idempotency.TTL = time.Second
	var calls atomic.Int32
	planner := func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		calls.Add(1)
		return []domain.PlanItem{{Topic: r.Topic}}, nil
	}
	first, second := newTestApp(t, cfg, planner, nil), newTestApp(t, cfg, planner, nil)
	t.Cleanup(func() { _ = first.Shutdown(); _ = second.Shutdown() })
	headers := map[string]string{"Idempotency-Key": "shared"}
	original, body := call(t, first, "POST", "/api/v1/adaptive-plan", validBody, headers)
	replay, replayed := call(t, second, "POST", "/api/v1/adaptive-plan", validBody, headers)
	if original.StatusCode != http.StatusOK || replay.StatusCode != http.StatusOK || replay.Header.Get("Idempotent-Replayed") != "true" || body != replayed || calls.Load() != 2 {
		t.Fatalf("statuses=%d,%d calls=%d replayed=%q", original.StatusCode, replay.StatusCode, calls.Load(), replay.Header.Get("Idempotent-Replayed"))
	}
	mismatch, body := call(t, second, "POST", "/api/v1/adaptive-plan", strings.Replace(validBody, "student-42", "student-43", 1), headers)
	if mismatch.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "idempotency_key_mismatch") {
		t.Fatalf("status=%d body=%s", mismatch.StatusCode, body)
	}
	redis.FastForward(time.Second)
	expired, _ := call(t, second, "POST", "/api/v1/adaptive-plan", validBody, headers)
	if expired.StatusCode != http.StatusOK || expired.Header.Get("Idempotent-Replayed") != "" || calls.Load() != 4 {
		t.Fatalf("expiry status=%d calls=%d", expired.StatusCode, calls.Load())
	}
}

func TestRedisStartupFailure(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	redis.SetError("ERR unavailable")
	start := time.Now()
	app, err := NewWithError(cfg, Dependencies{})
	if err == nil || app != nil || time.Since(start) > 3*time.Second {
		t.Fatalf("app=%v err=%v elapsed=%s", app, err, time.Since(start))
	}
	if strings.Contains(err.Error(), cfg.Redis.URL) {
		t.Fatal("startup error exposes connection URL")
	}
}

// slowFirstAnswer delays the answer to the first command on the server, which
// is the handshake of the first connection, and lets all later ones through.
func slowFirstAnswer(redis *miniredis.Miniredis, delay time.Duration) {
	var first atomic.Bool
	redis.Server().SetPreHook(func(_ *server.Peer, _ string, _ ...string) bool {
		if first.CompareAndSwap(false, true) {
			time.Sleep(delay)
		}
		return false
	})
}

// slowEveryAnswer delays the answer to every command. It counts the
// handshakes, one for each connection the client opens.
func slowEveryAnswer(redis *miniredis.Miniredis, delay time.Duration) *atomic.Int32 {
	var handshakes atomic.Int32
	redis.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
		if strings.EqualFold(cmd, "HELLO") {
			handshakes.Add(1)
		}
		time.Sleep(delay)
		return false
	})
	return &handshakes
}

func TestRedisStartupSurvivesASlowFirstAnswer(t *testing.T) {
	redis := miniredis.RunT(t)
	slowFirstAnswer(redis, 700*time.Millisecond)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	start := time.Now()
	app, err := NewWithError(cfg, Dependencies{})
	elapsed := time.Since(start)
	if err != nil || app == nil {
		t.Fatalf("app=%v err=%v elapsed=%s", app, err, elapsed)
	}
	t.Cleanup(func() { _ = app.Shutdown() })
	if elapsed < 500*time.Millisecond || elapsed >= 3*time.Second {
		t.Fatalf("started after %s, want at least 500ms and less than 3s", elapsed)
	}
}

func TestMCPHTTPStartupSurvivesASlowFirstAnswer(t *testing.T) {
	redis := miniredis.RunT(t)
	slowFirstAnswer(redis, 700*time.Millisecond)
	fx := newMCPFixtureWithRedis(t, "redis://"+redis.Addr())
	start := time.Now()
	fx.start(t, mcpOptions{})
	elapsed := time.Since(start)
	if elapsed < 500*time.Millisecond || elapsed >= 3*time.Second {
		t.Fatalf("started after %s, want at least 500ms and less than 3s", elapsed)
	}
}

func TestRedisStartupGivesUpWhenEveryAnswerIsSlow(t *testing.T) {
	redis := miniredis.RunT(t)
	handshakes := slowEveryAnswer(redis, 700*time.Millisecond)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	start := time.Now()
	app, err := NewWithError(cfg, Dependencies{})
	elapsed := time.Since(start)
	if app != nil || err == nil || err.Error() != "redis startup ping failed: no answer in time" {
		t.Fatalf("app=%v err=%v", app, err)
	}
	// One patient ping with a read timeout of 3 seconds opens one connection.
	// Asking again opens a new one after each timeout.
	if handshakes.Load() < 2 {
		t.Fatalf("handshakes=%d, want at least 2, one for each attempt", handshakes.Load())
	}
	if elapsed < 2500*time.Millisecond || elapsed > 3500*time.Millisecond {
		t.Fatalf("gave up after %s, want 2.5s to 3.5s", elapsed)
	}
}

func TestRedisStartupPausesWhenTheClientAnswersFromAStoredError(t *testing.T) {
	// The server accepts connections and never answers the TLS handshake, so
	// each dial times out. With one connection and one dial attempt, the pool
	// then returns its stored error without dialing.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var held []net.Conn
	var mu sync.Mutex
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	client, err := newRedisClient(config.Redis{URL: "rediss://" + listener.Addr().String() + "?pool_size=1&dialer_retries=1"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	var attempts atomic.Int64
	client.AddHook(redisAttemptCounter{&attempts})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := pingRedis(ctx, client); err == nil {
		t.Fatal("the check passed against a server that never answers")
	}
	// A pause follows each attempt, so no more than 3 seconds divided by the
	// pause fit, whatever the speed of the machine.
	if got, limit := attempts.Load(), int64(3*time.Second/redisStartupPause); got > limit {
		t.Fatalf("attempts=%d, want at most %d", got, limit)
	}
}

type redisAttemptCounter struct{ attempts *atomic.Int64 }

func (redisAttemptCounter) DialHook(next redisclient.DialHook) redisclient.DialHook { return next }

func (c redisAttemptCounter) ProcessHook(next redisclient.ProcessHook) redisclient.ProcessHook {
	return func(ctx context.Context, cmd redisclient.Cmder) error {
		c.attempts.Add(1)
		return next(ctx, cmd)
	}
}

func (redisAttemptCounter) ProcessPipelineHook(next redisclient.ProcessPipelineHook) redisclient.ProcessPipelineHook {
	return next
}

func TestRedisStartupDoesNotRepeatAnErrorReply(t *testing.T) {
	redis := miniredis.RunT(t)
	var pings atomic.Int32
	redis.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
		if !strings.EqualFold(cmd, "PING") {
			return false
		}
		pings.Add(1)
		peer.WriteError("ERR unavailable")
		return true
	})
	cfg := redisConfig(t, "redis://"+redis.Addr())
	app, err := NewWithError(cfg, Dependencies{})
	if app != nil || err == nil || err.Error() != "redis startup ping failed: Redis answered with an error" || pings.Load() != 1 {
		t.Fatalf("app=%v err=%v pings=%d, want one ping", app, err, pings.Load())
	}
}

func selfSignedLoopbackCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), cryptorand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(cryptorand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestRedisStartupFailureCauses(t *testing.T) {
	t.Run("wrong password", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.RequireAuth("expected-secret")
		url := "redis://:canary-wrong-pass@" + mr.Addr()
		start := time.Now()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		elapsed := time.Since(start)
		const want = "redis startup ping failed: authentication failed"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if elapsed >= 500*time.Millisecond {
			t.Fatalf("wrong password waited %s, want immediate failure", elapsed)
		}
		if strings.Contains(err.Error(), "canary-wrong-pass") || strings.Contains(err.Error(), mr.Addr()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("password for server without one", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
			if strings.EqualFold(cmd, "HELLO") {
				peer.WriteError("ERR unknown command 'HELLO'")
				return true
			}
			return false
		})
		url := "redis://:canary-nopass@" + mr.Addr()
		start := time.Now()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		elapsed := time.Since(start)
		const want = "redis startup ping failed: authentication failed"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if elapsed >= 500*time.Millisecond {
			t.Fatalf("unexpected password waited %s, want immediate failure", elapsed)
		}
		if strings.Contains(err.Error(), "canary-nopass") || strings.Contains(err.Error(), mr.Addr()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("password for pre-6 server without one", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
			switch strings.ToUpper(cmd) {
			case "HELLO":
				peer.WriteError("ERR unknown command 'HELLO'")
				return true
			case "AUTH":
				peer.WriteError("ERR Client sent AUTH, but no password is set")
				return true
			}
			return false
		})
		url := "redis://:canary-pre6-nopass@" + mr.Addr()
		start := time.Now()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		elapsed := time.Since(start)
		const want = "redis startup ping failed: authentication failed"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if elapsed >= 500*time.Millisecond {
			t.Fatalf("pre-6 unexpected password waited %s, want immediate failure", elapsed)
		}
		if strings.Contains(err.Error(), "canary-pre6-nopass") || strings.Contains(err.Error(), mr.Addr()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("wrong password on pre-6 server", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.Server().SetPreHook(func(peer *server.Peer, cmd string, _ ...string) bool {
			switch strings.ToUpper(cmd) {
			case "HELLO":
				peer.WriteError("ERR unknown command 'HELLO'")
				return true
			case "AUTH":
				peer.WriteError("ERR invalid password")
				return true
			}
			return false
		})
		url := "redis://:canary-pre6-wrong@" + mr.Addr()
		start := time.Now()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		elapsed := time.Since(start)
		const want = "redis startup ping failed: authentication failed"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if elapsed >= 500*time.Millisecond {
			t.Fatalf("pre-6 wrong password waited %s, want immediate failure", elapsed)
		}
		if strings.Contains(err.Error(), "canary-pre6-wrong") || strings.Contains(err.Error(), mr.Addr()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("loading", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.SetError("LOADING Redis is loading the dataset in memory")
		url := "redis://:canary-loading-pass@" + mr.Addr()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		const want = "redis startup ping failed: Redis is still loading its data"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-loading-pass") || strings.Contains(err.Error(), mr.Addr()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("redis error", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.SetError("ERR canary-redis-detail")
		url := "redis://:canary-err-pass@" + mr.Addr()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		const want = "redis startup ping failed: Redis answered with an error"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-err-pass") || strings.Contains(err.Error(), "canary-redis-detail") {
			t.Fatalf("error leaked credentials or raw reply: %q", err.Error())
		}
	})

	t.Run("silent server", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var held []net.Conn
		var mu sync.Mutex
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				mu.Lock()
				held = append(held, conn)
				mu.Unlock()
			}
		}()
		t.Cleanup(func() {
			_ = ln.Close()
			mu.Lock()
			defer mu.Unlock()
			for _, conn := range held {
				_ = conn.Close()
			}
		})
		url := "redis://:canary-silent-pass@" + ln.Addr().String()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		const want = "redis startup ping failed: no answer in time"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-silent-pass") || strings.Contains(err.Error(), ln.Addr().String()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("untrusted TLS certificate", func(t *testing.T) {
		raw, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ln := tls.NewListener(raw, &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{selfSignedLoopbackCert(t)},
		})
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					_, _ = io.Copy(io.Discard, c)
				}(conn)
			}
		}()
		t.Cleanup(func() { _ = ln.Close() })
		url := "rediss://:canary-tls-pass@" + ln.Addr().String()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		const want = "redis startup ping failed: TLS certificate not accepted"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-tls-pass") || strings.Contains(err.Error(), ln.Addr().String()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	// With TLS 1.3 the refusal comes after the handshake, with TLS 1.2 during it.
	for name, version := range map[string]uint16{"TLS 1.2": tls.VersionTLS12, "TLS 1.3": tls.VersionTLS13} {
		t.Run("client certificate required with "+name, func(t *testing.T) {
			raw, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			certificate := selfSignedLoopbackCert(t)
			ln := tls.NewListener(raw, &tls.Config{
				MinVersion:   version,
				MaxVersion:   version,
				Certificates: []tls.Certificate{certificate},
				ClientAuth:   tls.RequireAnyClientCert,
			})
			go func() {
				for {
					conn, err := ln.Accept()
					if err != nil {
						return
					}
					go func(c net.Conn) {
						defer func() { _ = c.Close() }()
						_, _ = io.Copy(io.Discard, c)
					}(conn)
				}
			}()
			t.Cleanup(func() { _ = ln.Close() })
			options, err := redisclient.ParseURL("rediss://" + ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			leaf, err := x509.ParseCertificate(certificate.Certificate[0])
			if err != nil {
				t.Fatal(err)
			}
			options.TLSConfig.RootCAs = x509.NewCertPool()
			options.TLSConfig.RootCAs.AddCert(leaf)
			client := redisclient.NewClient(options)
			t.Cleanup(func() { _ = client.Close() })
			err = client.Ping(t.Context()).Err()
			const want = "redis startup ping failed: Redis refused the TLS connection, for example because it requires a client certificate"
			if got := redisFailure(err); got != want {
				t.Fatalf("%v is reported as %q, want %q", err, got, want)
			}
			if got := idempotency.FailureClass(err); got != "tls" {
				t.Fatalf("class = %q, want tls", got)
			}
		})
	}

	t.Run("refused connection", func(t *testing.T) {
		addr := freeAddr(t)
		url := "redis://:canary-refused-pass@" + addr
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		const want = "redis startup ping failed: no connection"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-refused-pass") || strings.Contains(err.Error(), addr) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("non-Redis server", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go func(c net.Conn) {
					defer func() { _ = c.Close() }()
					_, _ = c.Write([]byte("HTTP/1.1 400 Bad Request\r\n\r\n"))
				}(conn)
			}
		}()
		t.Cleanup(func() { _ = ln.Close() })
		url := "redis://:canary-nonredis-pass@" + ln.Addr().String()
		app, err := NewWithError(redisConfig(t, url), Dependencies{})
		const want = "redis startup ping failed: unexpected answer, check redis:// or rediss://"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-nonredis-pass") || strings.Contains(err.Error(), ln.Addr().String()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})

	t.Run("mcp-http reports the cause", func(t *testing.T) {
		mr := miniredis.RunT(t)
		mr.RequireAuth("expected-secret")
		url := "redis://:canary-mcp-pass@" + mr.Addr()
		fx := newMCPFixtureWithRedis(t, url)
		cfg := fx.config(t, nil)
		remote := config.MCPHTTP{
			PublicURL: mcpPublicURL, Issuer: fx.issuer.issuer, BindAddr: "127.0.0.1:0", Certificate: fx.cert,
			AllowedOrigins: []string{"https://mcp.example.test"}, Verifier: fx.issuer.verifier(t, mcpPublicURL),
		}
		app, err := NewMCPHTTP(cfg, remote, Dependencies{Graph: graph.NewInMemoryGraph(), Planner: &mcpPlanner{}, Logger: slog.New(slog.DiscardHandler)}, "test")
		const want = "redis startup ping failed: authentication failed"
		if app != nil || err == nil || err.Error() != want {
			t.Fatalf("app=%v err=%v, want %q", app, err, want)
		}
		if strings.Contains(err.Error(), "canary-mcp-pass") || strings.Contains(err.Error(), mr.Addr()) {
			t.Fatalf("error leaked credentials or address: %q", err.Error())
		}
	})
}

func TestRedisScriptTimeoutIsNotRepeatedAtRunTime(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	var scripts atomic.Int32
	redis.Server().SetPreHook(func(_ *server.Peer, cmd string, _ ...string) bool {
		if isScriptCall(cmd) {
			scripts.Add(1)
			time.Sleep(700 * time.Millisecond)
		}
		return false
	})
	resp, body := call(t, app, "GET", "/api/v1/topics", "", nil)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" || scripts.Load() != 1 {
		t.Fatalf("status=%d Retry-After=%q scripts=%d body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), scripts.Load(), body)
	}
}

func TestRedisRuntimeFailureFailsClosed(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	var calls atomic.Int32
	var logs bytes.Buffer
	app := newTestApp(t, cfg, func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		calls.Add(1)
		return []domain.PlanItem{{Topic: r.Topic}}, nil
	}, &logs)
	t.Cleanup(func() { _ = app.Shutdown() })
	redis.SetError("ERR unavailable")
	resp, body := call(t, app, "POST", "/api/v1/adaptive-plan", validBody, map[string]string{"Idempotency-Key": "unavailable"})
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || !strings.Contains(body, "service_unavailable") || calls.Load() != 0 {
		t.Fatalf("status=%d calls=%d body=%s", resp.StatusCode, calls.Load(), body)
	}
	if !strings.Contains(logs.String(), `"operation":"rate_limit.consume"`) {
		t.Fatalf("missing storage operation log: %s", logs.String())
	}
	redis.SetError("")
	resp, _ = call(t, app, "POST", "/api/v1/adaptive-plan", validBody, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("recovery status=%d", resp.StatusCode)
	}
}

func TestRedisCompletionFailureReturnsUnavailable(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	var logs bytes.Buffer
	app := newTestApp(t, cfg, func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		redis.SetError("ERR unavailable")
		return []domain.PlanItem{{Topic: r.Topic}}, nil
	}, &logs)
	t.Cleanup(func() { _ = app.Shutdown() })
	resp, body := call(t, app, "POST", "/api/v1/adaptive-plan", validBody, map[string]string{"Idempotency-Key": "write-failure"})
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" || !strings.Contains(body, "service_unavailable") {
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(logs.String(), `"operation":"idempotency.complete"`) {
		t.Fatalf("missing completion failure log: %s", logs.String())
	}
}

func TestRedisAbortFailureReturnsUnavailable(t *testing.T) {
	redis := miniredis.RunT(t)
	cfg := redisConfig(t, "redis://"+redis.Addr())
	var logs bytes.Buffer
	var calls atomic.Int32
	app := newTestApp(t, cfg, func(_ context.Context, r service.TopicRequest) ([]domain.PlanItem, error) {
		switch calls.Add(1) {
		case 1:
			redis.SetError("ERR unavailable")
			return nil, service.ErrUpstreamRejected
		case 2:
			return nil, service.ErrUpstreamRejected
		default:
			return []domain.PlanItem{{Topic: r.Topic}}, nil
		}
	}, &logs)
	t.Cleanup(func() { _ = app.Shutdown() })
	headers := map[string]string{"Idempotency-Key": "abort-failure"}
	requestBody := strings.Replace(validBody, `"Recursion","Polymorphism"`, `"Recursion"`, 1)
	resp, body := call(t, app, "POST", "/api/v1/adaptive-plan", requestBody, headers)
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") != "1" || !strings.Contains(body, `"error":"service_unavailable"`) {
		t.Fatalf("status=%d retry_after=%q body=%s", resp.StatusCode, resp.Header.Get("Retry-After"), body)
	}
	if !strings.Contains(logs.String(), `"operation":"idempotency.abort"`) {
		t.Fatalf("missing abort failure log: %s", logs.String())
	}
	redis.SetError("")
	redis.FastForward(cfg.RequestTimeout + 3*time.Second)
	resp, body = call(t, app, "POST", "/api/v1/adaptive-plan", requestBody, headers)
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "bad_gateway") {
		t.Fatalf("recovered storage status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = call(t, app, "POST", "/api/v1/adaptive-plan", requestBody, headers)
	if resp.StatusCode != http.StatusOK || calls.Load() != 3 {
		t.Fatalf("failed reservation retained: status=%d calls=%d body=%s", resp.StatusCode, calls.Load(), body)
	}
	replay, replayed := call(t, app, "POST", "/api/v1/adaptive-plan", requestBody, headers)
	if replay.StatusCode != http.StatusOK || replay.Header.Get("Idempotent-Replayed") != "true" || replayed != body || calls.Load() != 3 {
		t.Fatalf("replay status=%d calls=%d body=%s", replay.StatusCode, calls.Load(), replayed)
	}
}

type redisBucketSnapshot struct {
	fields map[string]string
	ttl    time.Duration
}

func newTestRedisWindow(t *testing.T, addr string, logs io.Writer) redisWindow {
	t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	client := redisclient.NewClient(&redisclient.Options{
		Addr:                  addr,
		DialTimeout:           5 * time.Second,
		ReadTimeout:           5 * time.Second,
		WriteTimeout:          5 * time.Second,
		ContextTimeoutEnabled: true,
		MaxRetries:            -1,
	})
	t.Cleanup(func() { _ = client.Close() })
	storage := redisstorage.NewFromConnectionWithContext(t.Context(), client)
	return redisWindow{storage: storage, logger: slog.New(slog.NewJSONHandler(logs, nil))}
}

func snapshotRedisBuckets(t *testing.T, mr *miniredis.Miniredis) map[string]redisBucketSnapshot {
	t.Helper()
	keys := mr.Keys()
	snap := make(map[string]redisBucketSnapshot, len(keys))
	for _, key := range keys {
		hkeys, err := mr.HKeys(key)
		if err != nil {
			t.Fatalf("HKeys(%q): %v", key, err)
		}
		fields := make(map[string]string, len(hkeys))
		for _, field := range hkeys {
			fields[field] = mr.HGet(key, field)
		}
		snap[key] = redisBucketSnapshot{fields: fields, ttl: mr.TTL(key)}
	}
	return snap
}

func restoreRedisBuckets(t *testing.T, mr *miniredis.Miniredis, at time.Time, snap map[string]redisBucketSnapshot) {
	t.Helper()
	mr.ClockTTL(false)
	mr.FlushAll()
	mr.SetTime(at)
	for key, state := range snap {
		for field, value := range state.fields {
			mr.HSet(key, field, value)
		}
		if state.ttl > 0 {
			mr.SetTTL(key, state.ttl)
		}
	}
	mr.ClockTTL(true)
}

func assertRetryAfterExact(t *testing.T, label string, mainMR, probeMR *miniredis.Miniredis, probeWin redisWindow, now time.Time, ip, tenant rateBucket, decision AdmissionDecision) {
	t.Helper()
	if decision.RetryAfter < 1 {
		t.Fatalf("%s: refusal RetryAfter=%d, want >= 1", label, decision.RetryAfter)
	}
	probeTenant := tenant
	if decision.IPLimit == 0 {
		// An IP refusal returns before inspecting the tenant bucket, so its
		// Retry-After governs the earliest retry admitted by the IP bucket.
		probeTenant = rateBucket{}
	}
	snap := snapshotRedisBuckets(t, mainMR)

	// One second before Retry-After must still refuse on a separate copy of the state.
	restoreRedisBuckets(t, probeMR, now, snap)
	probeMR.SetTime(now.Add(time.Duration(decision.RetryAfter-1) * time.Second))
	early := probeWin.admit(t.Context(), ip, probeTenant)
	if early.Status != http.StatusTooManyRequests {
		t.Fatalf("%s: retry at RetryAfter-1 (%ds) got status=%d (RetryAfter=%d), want 429; state=%+v",
			label, decision.RetryAfter-1, early.Status, early.RetryAfter, snap)
	}

	// Exactly Retry-After seconds later must admit on a separate copy of the state.
	restoreRedisBuckets(t, probeMR, now, snap)
	probeMR.SetTime(now.Add(time.Duration(decision.RetryAfter) * time.Second))
	exact := probeWin.admit(t.Context(), ip, probeTenant)
	if exact.Status != http.StatusOK {
		t.Fatalf("%s: retry at RetryAfter (%ds) got status=%d (next RetryAfter=%d), want 200; state=%+v",
			label, decision.RetryAfter, exact.Status, exact.RetryAfter, snap)
	}
}

type retryHistoryStep struct {
	advance    int64
	useOtherIP bool
}

func TestRedisRetryAfterAdmitsAtExactSecond(t *testing.T) {
	mainMR := miniredis.RunT(t)
	probeMR := miniredis.RunT(t)
	mainWin := newTestRedisWindow(t, mainMR.Addr(), nil)
	probeWin := newTestRedisWindow(t, probeMR.Addr(), nil)
	baseTime := time.Unix(1_700_000_000, 0)

	runScenario := func(t *testing.T, name string, ip, otherIP, tenant rateBucket, steps []retryHistoryStep) (refusals int, tenantRefusals int, ipDominated int) {
		t.Helper()
		mainMR.ClockTTL(false)
		mainMR.FlushAll()
		now := baseTime
		mainMR.SetTime(now)
		mainMR.ClockTTL(true)
		for idx, step := range steps {
			now = now.Add(time.Duration(step.advance) * time.Second)
			mainMR.SetTime(now)
			reqIP := ip
			if step.useOtherIP {
				reqIP = otherIP
			}
			decision := mainWin.admit(t.Context(), reqIP, tenant)
			if decision.Status == http.StatusServiceUnavailable {
				t.Fatalf("%s step %d: unexpected 503", name, idx)
			}
			if decision.Status != http.StatusTooManyRequests {
				continue
			}
			refusals++
			if decision.IPLimit > 0 {
				tenantRefusals++
				if decision.IPLimit != reqIP.maximum || decision.IPRemaining < 0 || decision.IPReset < 1 || decision.IPReset > reqIP.window {
					t.Fatalf("%s step %d: bad IP headers on tenant refusal: %+v", name, idx, decision)
				}
				if decision.IPRemaining == 0 && tenant.key != "" {
					// Check whether the tenant bucket alone would already admit at RetryAfter-1,
					// confirming the IP wait governed the combined Retry-After.
					snap := snapshotRedisBuckets(t, mainMR)
					restoreRedisBuckets(t, probeMR, now, snap)
					probeMR.SetTime(now.Add(time.Duration(decision.RetryAfter-1) * time.Second))
					freshIP := rateBucket{key: ipRatePrefix + "fresh-probe", window: reqIP.window, maximum: 1000}
					if probeWin.admit(t.Context(), freshIP, tenant).Status == http.StatusOK {
						ipDominated++
					}
				}
			}
			label := fmt.Sprintf("%s step=%d now=%d ip=(max=%d,w=%d) tenant=(max=%d,w=%d)",
				name, idx, now.Unix(), reqIP.maximum, reqIP.window, tenant.maximum, tenant.window)
			assertRetryAfterExact(t, label, mainMR, probeMR, probeWin, now, reqIP, tenant, decision)
		}
		return refusals, tenantRefusals, ipDominated
	}

	t.Run("ip bucket enumerated", func(t *testing.T) {
		cases := []struct {
			name  string
			ip    rateBucket
			steps []retryHistoryStep
		}{
			{
				name: "max1-window60-repeat-and-rollover",
				ip:   rateBucket{key: ipRatePrefix + "ip-1", window: 60, maximum: 1},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {10, false}, {49, false}, {1, false},
				},
			},
			{
				name: "max1-window1",
				ip:   rateBucket{key: ipRatePrefix + "ip-2", window: 1, maximum: 1},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {1, false}, {0, false},
				},
			},
			{
				name: "max2-window10-burst-exceeds-next-window-r0",
				ip:   rateBucket{key: ipRatePrefix + "ip-3", window: 10, maximum: 2},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {0, false}, {0, false}, {0, false},
					{0, false}, {0, false}, {0, false}, {0, false}, {0, false},
					{0, false}, {0, false}, {0, false}, {0, false}, {0, false},
				},
			},
			{
				name: "max5-window11-current-and-next-window-recovery",
				ip:   rateBucket{key: ipRatePrefix + "ip-4", window: 11, maximum: 5},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {0, false}, {0, false}, {0, false},
					{11, false}, {0, false}, {2, false}, {1, false}, {1, false}, {6, false},
				},
			},
			{
				name: "refusal-at-reset-1",
				ip:   rateBucket{key: ipRatePrefix + "ip-5", window: 10, maximum: 3},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {0, false}, {9, false}, {0, false},
				},
			},
		}
		for _, tc := range cases {
			refusals, _, _ := runScenario(t, tc.name, tc.ip, rateBucket{}, rateBucket{}, tc.steps)
			if refusals == 0 {
				t.Fatalf("%s produced no refusals", tc.name)
			}
		}
	})

	t.Run("tenant bucket enumerated", func(t *testing.T) {
		generousIP := rateBucket{key: ipRatePrefix + "generous", window: 60, maximum: 1000}
		cases := []struct {
			name   string
			tenant rateBucket
			steps  []retryHistoryStep
		}{
			{
				name:   "max1-window60-rollover-current-zero",
				tenant: rateBucket{key: tenantRatePrefix + "t-1", window: 60, maximum: 1},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {30, false}, {29, false}, {1, false}, {30, false},
				},
			},
			{
				name:   "max2-window10-repeated-denials-and-current-window",
				tenant: rateBucket{key: tenantRatePrefix + "t-2", window: 10, maximum: 2},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {0, false}, {3, false}, {7, false}, {4, false}, {0, false},
				},
			},
			{
				name:   "max4-window7-mixed-windows",
				tenant: rateBucket{key: tenantRatePrefix + "t-3", window: 7, maximum: 4},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {0, false}, {0, false}, {0, false},
					{7, false}, {1, false}, {1, false}, {1, false}, {0, false}, {0, false},
				},
			},
		}
		for _, tc := range cases {
			_, tenantRefusals, _ := runScenario(t, tc.name, generousIP, generousIP, tc.tenant, tc.steps)
			if tenantRefusals == 0 {
				t.Fatalf("%s produced no tenant refusals", tc.name)
			}
		}
	})

	t.Run("tenant refusal while ip bucket is used up", func(t *testing.T) {
		cases := []struct {
			name            string
			ip, otherIP     rateBucket
			tenant          rateBucket
			steps           []retryHistoryStep
			wantIPDominated bool
		}{
			{
				name:    "ip-window-longer-than-tenant-window",
				ip:      rateBucket{key: ipRatePrefix + "combo-a", window: 60, maximum: 1},
				otherIP: rateBucket{key: ipRatePrefix + "combo-a-other", window: 60, maximum: 100},
				tenant:  rateBucket{key: tenantRatePrefix + "combo-a", window: 10, maximum: 1},
				// Other IP uses up the 10s tenant bucket; target IP hits IP remaining=0 (120s wait)
				// while tenant refuses (20s wait), so Retry-After must be 120.
				steps:           []retryHistoryStep{{0, true}, {0, false}},
				wantIPDominated: true,
			},
			{
				name:            "tenant-window-longer-than-ip-window",
				ip:              rateBucket{key: ipRatePrefix + "combo-b", window: 10, maximum: 1},
				otherIP:         rateBucket{key: ipRatePrefix + "combo-b-other", window: 10, maximum: 100},
				tenant:          rateBucket{key: tenantRatePrefix + "combo-b", window: 60, maximum: 1},
				steps:           []retryHistoryStep{{0, true}, {0, false}},
				wantIPDominated: false,
			},
			{
				name:    "staggered-sliding-windows-ip-wait-exceeds-tenant-wait",
				ip:      rateBucket{key: ipRatePrefix + "combo-c", window: 20, maximum: 2},
				otherIP: rateBucket{key: ipRatePrefix + "combo-c-other", window: 20, maximum: 100},
				tenant:  rateBucket{key: tenantRatePrefix + "combo-c", window: 10, maximum: 2},
				steps: []retryHistoryStep{
					{0, false}, // ip: 1/2, tenant: 1/2
					{2, true},  // otherIP: tenant 2/2 (expires at 10)
					{1, false}, // ip: 2/2 (remaining=0, wait=27), tenant: refused (wait=12)
				},
				wantIPDominated: true,
			},
			{
				name:    "staggered-previous-window-region-1-for-both",
				ip:      rateBucket{key: ipRatePrefix + "combo-d", window: 12, maximum: 3},
				otherIP: rateBucket{key: ipRatePrefix + "combo-d-other", window: 12, maximum: 100},
				tenant:  rateBucket{key: tenantRatePrefix + "combo-d", window: 10, maximum: 3},
				steps: []retryHistoryStep{
					{0, false}, {0, false}, {0, true}, // ip: 2/3 (exp 12), tenant: 3/3 (exp 10)
					{12, false}, // ip rolls over: prev=2, cur=1, rem=0 (r=6, wait=6); tenant: prev=3, cur=0, reset=8, rem=-1 (r=6, wait=2)
				},
				wantIPDominated: true,
			},
		}
		for _, tc := range cases {
			_, tenantRefusals, ipDominated := runScenario(t, tc.name, tc.ip, tc.otherIP, tc.tenant, tc.steps)
			if tenantRefusals == 0 {
				t.Fatalf("%s produced no tenant refusals", tc.name)
			}
			if tc.wantIPDominated && ipDominated == 0 {
				t.Fatalf("%s expected an IP-dominated tenant refusal", tc.name)
			}
		}
	})

	t.Run("randomized property sweep", func(t *testing.T) {
		rng := rand.New(rand.NewPCG(271, 2026))
		limits := [...]int{1, 2, 3, 4, 5, 7, 10, 13}
		windows := [...]int64{1, 2, 3, 5, 7, 10, 17, 30, 60}
		var totalIPRefusals, totalTenantRefusals, totalIPDominated int
		for trial := range 75 {
			mode := trial % 3
			ipLimit := limits[rng.IntN(len(limits))]
			ipWindow := windows[rng.IntN(len(windows))]
			var ip, otherIP, tenant rateBucket
			switch mode {
			case 0:
				ip = rateBucket{key: fmt.Sprintf("%sprop-%d", ipRatePrefix, trial), window: ipWindow, maximum: ipLimit}
			case 1:
				ip = rateBucket{key: fmt.Sprintf("%sprop-%d", ipRatePrefix, trial), window: 60, maximum: 1000}
				otherIP = ip
				tenant = rateBucket{
					key:     fmt.Sprintf("%sprop-%d", tenantRatePrefix, trial),
					window:  windows[rng.IntN(len(windows))],
					maximum: limits[rng.IntN(len(limits))],
				}
			case 2:
				ip = rateBucket{key: fmt.Sprintf("%sprop-%d", ipRatePrefix, trial), window: ipWindow, maximum: ipLimit}
				otherIP = rateBucket{key: fmt.Sprintf("%sprop-other-%d", ipRatePrefix, trial), window: ipWindow, maximum: 1000}
				tenant = rateBucket{
					key:     fmt.Sprintf("%sprop-%d", tenantRatePrefix, trial),
					window:  windows[rng.IntN(len(windows))],
					maximum: limits[rng.IntN(len(limits))],
				}
			}
			steps := make([]retryHistoryStep, 20)
			for i := range steps {
				var advance int64
				switch rng.IntN(5) {
				case 0, 1:
					advance = 0
				case 2:
					advance = 1 + int64(rng.IntN(3))
				case 3:
					baseW := ipWindow
					if tenant.window > 0 && rng.IntN(2) == 0 {
						baseW = tenant.window
					}
					advance = int64(rng.IntN(int(baseW) + 2))
				default:
					advance = 1
				}
				steps[i] = retryHistoryStep{
					advance:    advance,
					useOtherIP: mode == 2 && rng.IntN(3) == 0,
				}
			}
			refusals, tenantRefusals, ipDominated := runScenario(t, fmt.Sprintf("trial-%d-mode-%d", trial, mode), ip, otherIP, tenant, steps)
			totalIPRefusals += refusals - tenantRefusals
			totalTenantRefusals += tenantRefusals
			totalIPDominated += ipDominated
		}
		if totalIPRefusals == 0 || totalTenantRefusals == 0 || totalIPDominated == 0 {
			t.Fatalf("property sweep coverage incomplete: ipRefusals=%d tenantRefusals=%d ipDominated=%d",
				totalIPRefusals, totalTenantRefusals, totalIPDominated)
		}
	})
}

func TestRedisRetryAfterNonPositiveMaximum(t *testing.T) {
	mr := miniredis.RunT(t)
	now := time.Unix(1_700_000_000, 0)
	mr.SetTime(now)
	mr.ClockTTL(true)
	win := newTestRedisWindow(t, mr.Addr(), nil)

	for _, maxVal := range []int{0, -1, -5} {
		// IP bucket with non-positive maximum (fresh and with existing counts).
		ip := rateBucket{key: fmt.Sprintf("%snonpos-ip-%d", ipRatePrefix, maxVal), window: 60, maximum: maxVal}
		for attempt := range 2 {
			decision := win.admit(t.Context(), ip, rateBucket{})
			if decision.Status != http.StatusTooManyRequests || decision.RetryAfter < 1 || decision.RetryAfter > 2*ip.window {
				t.Fatalf("ip max=%d attempt=%d got %+v", maxVal, attempt, decision)
			}
		}

		// Tenant bucket with non-positive maximum (fresh and with pre-existing counts).
		goodIP := rateBucket{key: fmt.Sprintf("%sgood-ip-%d", ipRatePrefix, maxVal), window: 60, maximum: 10}
		tenant := rateBucket{key: fmt.Sprintf("%snonpos-tenant-%d", tenantRatePrefix, maxVal), window: 60, maximum: maxVal}
		mr.HSet(tenant.key, "current", "3", "previous", "2", "expires", fmt.Sprintf("%d", now.Unix()+30), "window", "60")
		decision := win.admit(t.Context(), goodIP, tenant)
		if decision.Status != http.StatusTooManyRequests || decision.RetryAfter < 1 || decision.RetryAfter > 2*tenant.window ||
			decision.IPLimit != goodIP.maximum || decision.IPReset != goodIP.window {
			t.Fatalf("tenant max=%d got %+v", maxVal, decision)
		}
	}
}

func TestRedisTenantStorageFailurePreservesIPHeaders(t *testing.T) {
	mr := miniredis.RunT(t)
	mr.SetTime(time.Unix(1_700_000_000, 0))
	mr.ClockTTL(true)
	var logs bytes.Buffer
	win := newTestRedisWindow(t, mr.Addr(), &logs)

	ip := rateBucket{key: ipRatePrefix + "storage-fail-ip", window: 60, maximum: 5}
	tenant := rateBucket{key: tenantRatePrefix + "storage-fail-tenant", window: 60, maximum: 5}
	// Trigger a Redis WRONGTYPE error inside pcall(consume, ...) for the tenant key.
	if err := mr.Set(tenant.key, "not-a-hash"); err != nil {
		t.Fatal(err)
	}
	decision := win.admit(t.Context(), ip, tenant)
	if decision.Status != http.StatusServiceUnavailable || decision.RetryAfter != 1 ||
		decision.IPLimit != 5 || decision.IPRemaining != 4 || decision.IPReset != 60 {
		t.Fatalf("tenant storage failure got %+v", decision)
	}
	if !strings.Contains(logs.String(), `"operation":"tenant_quota.consume"`) {
		t.Fatalf("missing tenant storage failure log: %s", logs.String())
	}
}
