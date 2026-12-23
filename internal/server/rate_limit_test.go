package server

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/utils/v2"
	"github.com/google/uuid"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/api"
)

const limitedPath = "/api/v1/topics/Recursion/path"

var limitedPeer = &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 1234}

// limitedClient sends one request from one address.
type limitedClient func(target string) (status int, header http.Header)

func fiberClient(app *fiber.App) limitedClient {
	_ = app.Handler() // Prepares the router.
	handler := app.Server().Handler
	return func(target string) (int, http.Header) {
		var ctx fasthttp.RequestCtx
		ctx.Init(&fasthttp.Request{}, limitedPeer, nil)
		ctx.Request.SetRequestURI(target)
		handler(&ctx)
		header := http.Header{}
		copyHTTPResponseHeaders(header, &ctx.Response.Header)
		return ctx.Response.StatusCode(), header
	}
}

func netHTTPClient(app *fiber.App) limitedClient {
	handler := newHTTPServer(app, context.Background()).Handler
	return func(target string) (int, http.Header) {
		peer := &httpPeer{local: limitedPeer, remote: limitedPeer}
		req := httptest.NewRequestWithContext(context.WithValue(context.Background(), httpPeerKey{}, peer), http.MethodGet, target, nil)
		req.ProtoMajor, req.ProtoMinor = 2, 0 // HTTP/2 needs no socket to watch.
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Header()
	}
}

// mcpClient ignores the target and lists the tools, which uses only the budget
// of the address.
func mcpClient(t *testing.T, redis *miniredis.Miniredis, maximum int, window time.Duration) limitedClient {
	t.Helper()
	f := newMCPFixtureWithRedis(t, "redis://"+redis.Addr())
	i := f.build(t, mcpOptions{settings: map[string]string{"RATE_LIMIT_MAX": strconv.Itoa(maximum), "RATE_LIMIT_WINDOW": window.String()}})
	token := f.issuer.token(t, mcpPublicURL, "tenant", "caller", "graph:read")
	return func(string) (int, http.Header) {
		req := mcpRequestFor(t, "tools/list", "", `{}`, token)
		req.RemoteAddr = limitedPeer.String()
		rec := deadlineRecorder{httptest.NewRecorder()}
		i.app.Handler().ServeHTTP(rec, req)
		return rec.Code, rec.Header()
	}
}

// limitedApp builds the HTTP API with its limiter in redis, or in memory if
// redis is nil. Its additional routes fail after the limiter admitted them.
func limitedApp(t *testing.T, redis *miniredis.Miniredis, maximum int, window time.Duration) *fiber.App {
	t.Helper()
	cfg := defaultConfig(t)
	if redis != nil {
		cfg = redisConfig(t, "redis://"+redis.Addr())
	}
	cfg.AuthDisabled, cfg.InternalToken = true, ""
	cfg.RateLimitMax, cfg.RateLimitWindow = maximum, window
	app := newTestApp(t, cfg, nil, nil)
	t.Cleanup(func() { _ = app.Shutdown() })
	app.Get("/api/v1/fails/status/:status<int>", func(c fiber.Ctx) error {
		return fiber.NewError(fiber.Params[int](c, "status"))
	})
	app.Get("/api/v1/fails/answered", func(c fiber.Ctx) error { return c.Status(fiber.StatusUnauthorized).SendString("refused") })
	app.Get("/api/v1/fails/error", func(fiber.Ctx) error { return errors.New("failed") })
	app.Get("/api/v1/fails/panic", func(fiber.Ctx) error { panic("failed") })
	app.Get("/api/v1/fails/left", func(c fiber.Ctx) error {
		ctx, leave := context.WithCancel(api.WithPeerCancellation(c.Context()))
		leave()
		c.SetContext(ctx)
		return api.WriteRequestCancellation(c, ctx)
	})
	return app
}

// limitedService is a service with one of the limiters. Only wait moves the time
// that the limiter sees.
type limitedService struct {
	send     limitedClient
	wait     func(time.Duration)
	inMemory bool
}

type limiterTest func(t *testing.T, service limitedService)

// eachHTTPLimiter runs test for the limiter in memory and the one in Redis,
// behind both listeners.
func eachHTTPLimiter(t *testing.T, maximum int, window time.Duration, test limiterTest) {
	t.Helper()
	for _, listener := range []struct {
		name   string
		client func(*fiber.App) limitedClient
	}{{"fiber", fiberClient}, {"net-http", netHTTPClient}} {
		t.Run("memory/"+listener.name, func(t *testing.T) {
			send := listener.client(limitedApp(t, nil, maximum, window))
			utils.StopTimeStampUpdater() // Without it the limiter reads the clock itself.
			synctest.Test(t, func(t *testing.T) {
				// The store of the limiter drops expired entries by the real time, so
				// the time of the test starts in the future.
				time.Sleep(time.Until(time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)))
				test(t, limitedService{send: send, wait: time.Sleep, inMemory: true})
			})
		})
		t.Run("redis/"+listener.name, func(t *testing.T) {
			redis, wait := redisClock(t)
			test(t, limitedService{send: listener.client(limitedApp(t, redis, maximum, window)), wait: wait})
		})
	}
}

// eachLimiter also runs test for the remote MCP endpoint, which needs Redis.
func eachLimiter(t *testing.T, maximum int, window time.Duration, test limiterTest) {
	t.Helper()
	eachHTTPLimiter(t, maximum, window, test)
	t.Run("redis/mcp-http", func(t *testing.T) {
		redis, wait := redisClock(t)
		test(t, limitedService{send: mcpClient(t, redis, maximum, window), wait: wait})
	})
}

func redisClock(t *testing.T) (*miniredis.Miniredis, func(time.Duration)) {
	t.Helper()
	redis := miniredis.RunT(t)
	now := time.Unix(1_700_000_000, 0)
	redis.SetTime(now)
	redis.ClockTTL(true)
	return redis, func(d time.Duration) { now = now.Add(d); redis.SetTime(now) }
}

// At the start of a window the requests of the one before still count in full.
// So a client that sends exactly at the limit loses a request or two.
func TestRateLimitDoesNotCountRefusals(t *testing.T) {
	for _, tc := range []struct{ perMinute, fewest int }{{45, 45}, {48, 48}, {50, 48}, {60, 49}, {100, 49}} {
		t.Run(fmt.Sprintf("%d a minute", tc.perMinute), func(t *testing.T) {
			eachLimiter(t, 50, time.Minute, func(t *testing.T, service limitedService) {
				admitted := make([]int, 4)
				for i := range len(admitted) * tc.perMinute {
					if status, _ := service.send(limitedPath); status == http.StatusOK {
						admitted[i/tc.perMinute]++
					}
					service.wait(time.Minute / time.Duration(tc.perMinute))
				}
				for _, n := range admitted {
					if n < tc.fewest || n > 50 {
						t.Fatalf("admitted for each minute = %v, want %d to 50", admitted, tc.fewest)
					}
				}
			})
		})
	}
}

func TestRateLimitRecoversAfterABurst(t *testing.T) {
	eachLimiter(t, 50, time.Minute, func(t *testing.T, service limitedService) {
		admitted, retry := 0, ""
		for range 500 {
			status, header := service.send(limitedPath)
			switch {
			case status == http.StatusOK:
				admitted++
			case retry == "":
				retry = header.Get("Retry-After")
			case header.Get("Retry-After") != retry:
				t.Fatalf("Retry-After changed from %s to %s without a change of time", retry, header.Get("Retry-After"))
			}
		}
		seconds, err := strconv.Atoi(retry)
		if err != nil || admitted != 50 {
			t.Fatalf("admitted=%d Retry-After=%q, want 50 and a number", admitted, retry)
		}
		for second := 1; second <= seconds; second++ {
			service.wait(time.Second)
			status, header := service.send(limitedPath)
			if want := second == seconds; (status == http.StatusOK) != want {
				t.Fatalf("second %d of %d: status=%d Retry-After=%q", second, seconds, status, header.Get("Retry-After"))
			}
		}
	})
}

// Whatever happens to a request after the limiter admitted it, it counts once.
func TestRateLimitCountsAdmittedRequestsThatFail(t *testing.T) {
	failures := []struct {
		target string
		status int
	}{
		{"/api/v1/tutor/student/s/cognitive-graph", http.StatusBadRequest},
		{"/api/v1/topics/Unknown/path", http.StatusUnprocessableEntity},
		{"/api/v1/unknown", http.StatusNotFound},
		{"/api/v1/fails/status/400", http.StatusBadRequest},
		{"/api/v1/fails/status/401", http.StatusUnauthorized},
		{"/api/v1/fails/status/404", http.StatusNotFound},
		{"/api/v1/fails/status/429", http.StatusTooManyRequests},
		{"/api/v1/fails/status/500", http.StatusInternalServerError},
		{"/api/v1/fails/answered", http.StatusUnauthorized},
		{"/api/v1/fails/error", http.StatusInternalServerError},
		{"/api/v1/fails/panic", http.StatusInternalServerError},
		{"/api/v1/fails/left", http.StatusRequestTimeout},
	}
	maximum := 2 * len(failures)
	eachHTTPLimiter(t, maximum, time.Minute, func(t *testing.T, service limitedService) {
		for i, failure := range failures {
			if status, _ := service.send(failure.target); status != failure.status {
				t.Fatalf("%s: status=%d, want %d", failure.target, status, failure.status)
			}
			status, header := service.send(limitedPath)
			if left := strconv.Itoa(maximum - 2*(i+1)); status != http.StatusOK || header.Get("X-RateLimit-Remaining") != left {
				t.Fatalf("after %s: status=%d remaining=%q, want 200 and %s", failure.target, status, header.Get("X-RateLimit-Remaining"), left)
			}
		}
		for _, target := range []string{limitedPath, "/api/v1/fails/panic", "/api/v1/unknown"} {
			if status, header := service.send(target); status != http.StatusTooManyRequests || header.Get("Retry-After") == "" {
				t.Fatalf("%s over the limit: status=%d headers=%v", target, status, header)
			}
		}
	})
}

// limitModel states the rule from the times of the admitted requests alone.
// Windows follow each other from the first request after an idle time. The
// requests of the window before count by the part of it that is still to come,
// rounded up.
type limitModel struct {
	maximum, window, start int64
	admitted               []int64
	// refusalTurns: the limiter in memory also moves on to the next window when it
	// refuses a request, so a window can start without a request in it. Redis is
	// not written then. It only shows after an idle time.
	refusalTurns bool
}

func (m *limitModel) decide(now int64) (remaining, reset, start int64) {
	start = m.start
	switch {
	case len(m.admitted) == 0 || now >= start+2*m.window:
		start = now
	case now >= start+m.window:
		start += m.window
	}
	reset = start + m.window - now
	var current, previous int64
	for _, at := range m.admitted {
		if at >= start {
			current++
		} else if at >= start-m.window {
			previous++
		}
	}
	return m.maximum - current - 1 - (previous*reset+m.window-1)/m.window, reset, start
}

func (m *limitModel) send(now int64) (admitted bool, remaining, reset int64) {
	remaining, reset, start := m.decide(now)
	if remaining >= 0 || m.refusalTurns {
		m.start = start
	}
	if remaining >= 0 {
		m.admitted = append(m.admitted, now)
	}
	return remaining >= 0, remaining, reset
}

// retryAfter tries every second after a refusal.
func (m *limitModel) retryAfter(now int64) int64 {
	for wait := int64(1); ; wait++ {
		if remaining, _, _ := m.decide(now + wait); remaining >= 0 {
			return wait
		}
	}
}

// most is the largest number of requests that the rule admits within any one
// window for a client that it never refuses: all but one at the end of a window
// that one request opened, and then what each second of the next one allows. A
// window that a refusal opened leaves out the one request.
func (m *limitModel) most() int64 {
	if m.refusalTurns {
		return max(m.maximum, 2*m.maximum-(2*m.maximum+m.window-1)/m.window)
	}
	return max(m.maximum, 2*m.maximum-1-(2*(m.maximum-1)+m.window-1)/m.window)
}

func TestRateLimitFollowsTheModel(t *testing.T) {
	for _, tc := range []struct{ maximum, window int64 }{{1, 1}, {1, 7}, {2, 1}, {3, 10}, {5, 4}, {7, 3}, {13, 30}, {50, 60}} {
		t.Run(fmt.Sprintf("%d in %ds", tc.maximum, tc.window), func(t *testing.T) {
			eachLimiter(t, int(tc.maximum), time.Duration(tc.window)*time.Second, func(t *testing.T, service limitedService) {
				model := &limitModel{maximum: tc.maximum, window: tc.window, refusalTurns: service.inMemory}
				followModel(t, service, model, rand.New(rand.NewPCG(360, 2026)))
			})
		})
	}
}

func followModel(t *testing.T, service limitedService, model *limitModel, rng *rand.Rand) {
	t.Helper()
	var elapsed, pause time.Duration
	window := time.Duration(model.window) * time.Second
	refusals := 0
	for i := range 250 {
		if pause == 0 {
			switch rng.IntN(20) {
			case 0:
				pause = rng.N(3 * window)
			case 1, 2, 3, 4:
				pause = rng.N(2 * time.Second)
			}
		}
		service.wait(pause)
		elapsed += pause
		pause = 0
		now := int64(elapsed / time.Second)
		admitted, remaining, reset := model.send(now)
		status, header := service.send(limitedPath)
		if admitted {
			if status != http.StatusOK || header.Get("X-RateLimit-Remaining") != strconv.FormatInt(remaining, 10) || header.Get("X-RateLimit-Reset") != strconv.FormatInt(reset, 10) {
				t.Fatalf("request %d at %v: status=%d headers=%v, want 200, %d left and reset in %d", i, elapsed, status, header, remaining, reset)
			}
			continue
		}
		refusals++
		retry := model.retryAfter(now)
		if status != http.StatusTooManyRequests || header.Get("Retry-After") != strconv.FormatInt(retry, 10) {
			t.Fatalf("request %d at %v: status=%d headers=%v, want 429 and Retry-After %d", i, elapsed, status, header, retry)
		}
		// Go on right at the announced second, or just before it.
		switch wait := time.Duration(now+retry)*time.Second - elapsed; rng.IntN(8) {
		case 0:
			pause = wait
		case 1:
			pause = wait - time.Millisecond
		}
	}
	if refusals == 0 {
		t.Fatal("no request was refused")
	}
	model.checkMost(t)
}

func (m *limitModel) checkMost(t *testing.T) (most int64) {
	t.Helper()
	for i, end := range m.admitted {
		held := int64(0)
		for _, at := range m.admitted[:i+1] {
			if at > end-m.window {
				held++
			}
		}
		if held > m.most() {
			t.Fatalf("%d requests admitted in the %d seconds up to %d, want at most %d", held, m.window, end, m.most())
		}
		most = max(most, held)
	}
	return most
}

// The refusal after a minute opens a window in memory, so the 50 requests at its
// end do not count in full for the next one.
func TestRateLimitAfterAWindowThatARefusalOpened(t *testing.T) {
	eachLimiter(t, 50, time.Minute, func(t *testing.T, service limitedService) {
		model := &limitModel{maximum: 50, window: 60, refusalTurns: service.inMemory}
		now := int64(0)
		for _, step := range []struct{ pause, requests int64 }{{0, 50}, {60, 1}, {119, 50}, {59, 50}} {
			service.wait(time.Duration(step.pause) * time.Second)
			now += step.pause
			for i := range step.requests {
				admitted, _, _ := model.send(now)
				if status, _ := service.send(limitedPath); (status == http.StatusOK) != admitted {
					t.Fatalf("request %d at %ds: status=%d, want admitted=%t", i+1, now, status, admitted)
				}
			}
		}
		want := int64(50)
		if service.inMemory {
			want = 98
		}
		if most := model.checkMost(t); most != want {
			t.Fatalf("%d requests admitted within a minute, want %d", most, want)
		}
	})
}

func TestRedisRateLimitIsSharedByInstances(t *testing.T) {
	redis, wait := redisClock(t)
	instances := []limitedClient{
		fiberClient(limitedApp(t, redis, 50, time.Minute)),
		netHTTPClient(limitedApp(t, redis, 50, time.Minute)),
		mcpClient(t, redis, 50, time.Minute),
	}
	admitted := make([]int, 5)
	for i := range len(admitted) * 120 {
		if status, _ := instances[i%len(instances)](limitedPath); status == http.StatusOK {
			admitted[i/120]++
		}
		wait(time.Minute / 120)
	}
	for _, n := range admitted {
		if n < 49 || n > 50 {
			t.Fatalf("admitted for each minute by three instances = %v, want 49 or 50", admitted)
		}
	}
}

func TestRedisIsNotWrittenForARefusal(t *testing.T) {
	redis, wait := redisClock(t)
	send := fiberClient(limitedApp(t, redis, 2, time.Minute))
	send(limitedPath)
	for key, bucket := range snapshotRedisBuckets(t, redis) {
		if bucket.ttl != 2*time.Minute {
			t.Fatalf("%s expires in %v, want two windows", key, bucket.ttl)
		}
	}
	send(limitedPath)
	wait(time.Minute) // The refusals below come in the next window.
	before := snapshotRedisBuckets(t, redis)
	for range 5 {
		if status, _ := send(limitedPath); status != http.StatusTooManyRequests {
			t.Fatalf("status=%d, want 429", status)
		}
	}
	if after := snapshotRedisBuckets(t, redis); !reflect.DeepEqual(after, before) {
		t.Fatalf("a refusal changed Redis from %v to %v", before, after)
	}
}

func TestRedisAppliesAChangedWindowAtOnce(t *testing.T) {
	redis, _ := redisClock(t)
	send := fiberClient(limitedApp(t, redis, 50, time.Hour))
	for range 60 {
		send(limitedPath)
	}
	changed := fiberClient(limitedApp(t, redis, 50, time.Minute))
	if status, header := changed(limitedPath); status != http.StatusOK || header.Get("X-RateLimit-Remaining") != "49" || header.Get("X-RateLimit-Reset") != "60" {
		t.Fatalf("first request after the change: status=%d headers=%v", status, header)
	}
}

// Services with different windows have separate budgets. A caller that goes back
// and forth between them must not start either one again.
func TestRedisKeepsTheBudgetsOfDifferentWindowsApart(t *testing.T) {
	redis, wait := redisClock(t)
	services := []limitedClient{
		fiberClient(limitedApp(t, redis, 5, time.Hour)),
		mcpClient(t, redis, 5, time.Minute),
	}
	admitted := make([]int, len(services))
	for i := range 60 {
		if status, _ := services[i%2](limitedPath); status == http.StatusOK {
			admitted[i%2]++
		}
		if i%10 == 9 {
			wait(time.Second)
		}
	}
	if admitted[0] != 5 || admitted[1] != 5 {
		t.Fatalf("admitted=%v, want 5 for each window", admitted)
	}
}

func TestIPRateBucketKeyNamesTheWindow(t *testing.T) {
	const ip = "2001:db8::/64"
	seen := map[string]time.Duration{ipRatePrefix + ip: 0} // The key of 0.4.0 and earlier.
	for _, window := range []time.Duration{
		time.Nanosecond, time.Microsecond, time.Millisecond, 500 * time.Millisecond, time.Second, 1001 * time.Millisecond, 1500 * time.Millisecond,
		time.Minute, time.Minute + time.Nanosecond, 61 * time.Second, time.Hour, 24 * time.Hour,
	} {
		key := ipRateBucket(ip, 50, window).key
		if other, taken := seen[key]; taken {
			t.Errorf("windows %v and %v share the key %q", window, other, key)
		}
		seen[key] = window
		if !strings.HasPrefix(key, ipRatePrefix) || !strings.HasSuffix(key, ":"+ip) {
			t.Errorf("key=%q", key)
		}
	}
	if a, b := ipRateBucket(ip, 50, time.Minute), ipRateBucket(ip, 100, 60*time.Second); a.key != b.key {
		t.Errorf("one window has the keys %q and %q", a.key, b.key)
	}
}

// While instances of 0.4.0 run beside this version, they add their refusals to
// a key of their own. It must neither refuse requests here nor live longer.
func TestRedisLeavesTheKeysOfEarlierVersionsToExpire(t *testing.T) {
	redis, wait := redisClock(t)
	old := ipRatePrefix + limitedPeer.IP.String()
	redis.HSet(old, "current", "900", "previous", "50", "expires", strconv.FormatInt(1_700_000_000+30, 10))
	redis.SetTTL(old, 90*time.Second)
	send := fiberClient(limitedApp(t, redis, 50, time.Minute))
	admitted := 0
	for range 90 {
		if status, _ := send(limitedPath); status == http.StatusOK {
			admitted++
		}
		if !redis.Exists(old) || redis.HGet(old, "current") != "900" {
			t.Fatalf("the earlier key changed: %v", redis.Keys())
		}
		wait(time.Second)
	}
	if admitted < 74 || redis.Exists(old) {
		t.Fatalf("admitted=%d of 90 in a minute and a half, keys=%v", admitted, redis.Keys())
	}
}

// A real server keeps its own time, so the caller sends until it is admitted in
// a second and a third window without ever pausing for long.
func TestRealRedisAdmitsACallerThatDoesNotStop(t *testing.T) {
	limiter := newTestRedisWindow(t, strings.TrimPrefix(testRedisURL(t), "redis://"), nil)
	bucket := ipRateBucket(uuid.NewString(), 5, 2*time.Second)
	admitted := 0
	for deadline := time.Now().Add(20 * time.Second); admitted < 12; time.Sleep(20 * time.Millisecond) {
		decision := limiter.admit(t.Context(), bucket, rateBucket{})
		switch decision.Status {
		case http.StatusOK:
			admitted++
		case http.StatusTooManyRequests:
		default:
			t.Fatalf("decision=%+v", decision)
		}
		if time.Now().After(deadline) {
			t.Fatalf("admitted %d requests in 20 s at a limit of 5 in 2 s", admitted)
		}
	}
}
