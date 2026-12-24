package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	redisstorage "github.com/gofiber/storage/redis/v3"
	"github.com/redis/go-redis/v9"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
)

func openRedis(cfg config.Redis, logger *slog.Logger) (*redisstorage.Storage, error) {
	if cfg.URL == "" {
		return nil, nil
	}
	useRedisLogger(logger)
	client, err := newRedisClient(cfg)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := pingRedis(ctx, client); err != nil {
		_ = client.Close()
		return nil, errors.New(redisFailure(err))
	}
	return redisstorage.NewFromConnectionWithContext(ctx, client), nil
}

func redisFailure(err error) string {
	var (
		redisErr redis.Error
		netErr   net.Error
		certErr  *tls.CertificateVerificationError
		opErr    *net.OpError
	)
	switch {
	case isRedisAuthFailure(err):
		return "redis startup ping failed: authentication failed"
	case redis.IsLoadingError(err):
		return "redis startup ping failed: Redis is still loading its data"
	case errors.As(err, &redisErr):
		return "redis startup ping failed: Redis answered with an error"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "redis startup ping failed: no answer in time"
	case errors.As(err, &certErr):
		return "redis startup ping failed: TLS certificate not accepted"
	case errors.As(err, &opErr):
		return "redis startup ping failed: no connection"
	default:
		return "redis startup ping failed: unexpected answer, check redis:// or rediss://"
	}
}

func isRedisAuthFailure(err error) bool {
	if redis.IsAuthError(err) {
		return true
	}
	var redisErr redis.Error
	if !errors.As(err, &redisErr) {
		return false
	}
	msg := redisErr.Error()
	return strings.HasPrefix(msg, "ERR AUTH ") ||
		msg == "ERR Client sent AUTH, but no password is set" ||
		msg == "ERR invalid password"
}

// newRedisClient applies the limits for requests after the URL, so the URL
// cannot change them.
func newRedisClient(cfg config.Redis) (*redis.Client, error) {
	options, err := redis.ParseURL(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("invalid Redis configuration")
	}
	options.DialTimeout = time.Second
	options.ReadTimeout = 500 * time.Millisecond
	options.WriteTimeout = 500 * time.Millisecond
	options.ContextTimeoutEnabled = true
	options.MaxRetries = -1
	return redis.NewClient(options), nil
}

// redisStartupPause separates two attempts of the startup check.
const redisStartupPause = 50 * time.Millisecond

// pingRedis checks that Redis answers within the timeouts used for requests.
// It asks again after a timeout, because one slow answer says little about a
// service that is about to run for days. Any other failure is final. It pauses
// between attempts because the client can answer from a stored dial error
// without waiting.
func pingRedis(ctx context.Context, client *redis.Client) error {
	for {
		err := client.Ping(ctx).Err()
		var timeout net.Error
		if err == nil || ctx.Err() != nil || !errors.As(err, &timeout) || !timeout.Timeout() {
			return err
		}
		pause := time.NewTimer(redisStartupPause)
		select {
		case <-ctx.Done():
			pause.Stop()
			return err
		case <-pause.C:
		}
	}
}

type redisWindow struct {
	storage *redisstorage.Storage
	logger  *slog.Logger
}

const ipRatePrefix = "axiom:rate:"

type rateBucket struct {
	key     string
	window  int64
	maximum int
}

// ipRateBucket names the window in the key, so a changed window applies at once
// and services with different windows do not start each other's budget again.
func ipRateBucket(ipKey string, maximum int, window time.Duration) rateBucket {
	return rateBucket{key: ipRatePrefix + window.String() + ":" + ipKey, window: max(1, int64(window/time.Second)), maximum: maximum}
}

// Apply IP and tenant decisions in order within one Redis operation.
var rateScript = redis.NewScript(`
local now = tonumber(redis.call('TIME')[1])
local function retryAfter(current, previous, reset, window, maximum)
 if maximum < 1 then
  return reset + window
 end
 if current + 1 <= maximum and previous > 0 then
  local r = math.floor((maximum - current - 1) * window / previous)
  if r >= 1 then
   return math.max(1, reset - math.min(r, reset))
  end
 end
 local r = window
 if current > 0 then
  r = math.min(window, math.floor((maximum - 1) * window / current))
 end
 return reset + window - r
end
local function consume(key, window, maximum, storesWindow)
 local values = redis.call('HMGET', key, 'current', 'previous', 'expires', 'window')
 local current = tonumber(values[1]) or 0
 local previous = tonumber(values[2]) or 0
 local expires = tonumber(values[3]) or (now + window)
 -- Reset tenant counts when their stored duration differs or is missing.
 if storesWindow and tonumber(values[4]) ~= window then
  current, previous, expires = 0, 0, now + window
 end
 if now >= expires then
  if now - expires >= window then
   previous = 0
   expires = now + window
  else
   previous = current
   expires = expires + window
  end
  current = 0
 end
 local reset = expires - now
 local next = current + 1
 local remaining = maximum - next - math.ceil(previous * reset / window)
 local stored = current
 -- Only admissions count and extend the expiry, so a client that keeps sending
 -- at its limit is not refused for longer than one that waits.
 if remaining >= 0 then
  if storesWindow then
   redis.call('HSET', key, 'current', next, 'previous', previous, 'expires', expires, 'window', window)
  else
   redis.call('HSET', key, 'current', next, 'previous', previous, 'expires', expires)
  end
  redis.call('EXPIRE', key, reset + window)
  stored = next
 end
 local retry = 0
 if remaining <= 0 then
  retry = retryAfter(stored, previous, reset, window, maximum)
 end
 return remaining, reset, retry
end

local remaining, reset, retry = consume(KEYS[1], tonumber(ARGV[1]), tonumber(ARGV[2]), false)
if remaining < 0 then
 return {remaining, retry}
end
if #KEYS == 1 then
 return {remaining, reset}
end
local ok, tenantRemaining, tenantReset, tenantRetry = pcall(consume, KEYS[2], tonumber(ARGV[3]), tonumber(ARGV[4]), true)
if not ok then
 -- A zero reset signals a tenant storage failure after IP admission.
 return {remaining, reset, 0, 0}
end
if tenantRemaining < 0 then
 return {remaining, reset, tenantRemaining, math.max(tenantRetry, retry)}
end
return {remaining, reset, tenantRemaining, tenantReset}
`)

func (r redisWindow) New(cfg *limiter.Config) fiber.Handler {
	return func(c fiber.Ctx) error {
		decision := r.admit(c.Context(), ipRateBucket(cfg.KeyGenerator(c), cfg.Max, cfg.Expiration), rateBucket{})
		decision.writeHeaders(c)
		switch decision.Status {
		case http.StatusOK:
			return c.Next()
		case http.StatusTooManyRequests:
			return cfg.LimitReached(c)
		default:
			return c.Status(decision.Status).JSON(decision.Refusal)
		}
	}
}

func (r redisWindow) admit(ctx context.Context, ip, tenant rateBucket) AdmissionDecision {
	keys, args := []string{ip.key}, []any{ip.window, ip.maximum}
	if tenant.key != "" {
		keys = append(keys, tenant.key)
		args = append(args, tenant.window, tenant.maximum)
	}
	values, err := rateScript.Run(ctx, r.storage.Conn(), keys, args...).Int64Slice()
	if err != nil || (len(values) != 2 && len(values) != 4) {
		return r.undecided(ctx, "rate_limit.consume", err)
	}
	if values[0] < 0 {
		return AdmissionDecision{Status: http.StatusTooManyRequests, Reason: limitReasonAddress, RetryAfter: values[1], Refusal: rateLimitExceeded}
	}
	decision := AdmissionDecision{Status: http.StatusOK, IPLimit: ip.maximum, IPRemaining: values[0], IPReset: values[1]}
	if tenant.key != "" {
		switch {
		case len(values) != 4 || values[3] <= 0:
			failed := r.undecided(ctx, "tenant_quota.consume", nil)
			decision.Status, decision.RetryAfter, decision.Refusal = failed.Status, failed.RetryAfter, failed.Refusal
		case values[2] < 0:
			decision.Status, decision.Reason, decision.RetryAfter, decision.Refusal = http.StatusTooManyRequests, limitReasonTenant, values[3], rateLimitExceeded
		}
	}
	return decision
}

// undecided refuses a request that the script did not decide. If the request
// has ended, the answer is the cancellation. The failure is recorded unless it
// is just the ended context, which says nothing about Redis. A deadline error
// alone does not prove that the request ended: Redis connection timeouts return
// one too.
func (r redisWindow) undecided(ctx context.Context, operation string, err error) AdmissionDecision {
	ended := ctx.Err()
	if ended == nil || !errors.Is(err, ended) {
		r.logger.ErrorContext(ctx, "storage.failed", "operation", operation)
	}
	if ended == nil {
		return AdmissionDecision{Status: http.StatusServiceUnavailable, RetryAfter: 1, Refusal: admissionUnavailable}
	}
	failure := api.CancellationFailure(ctx)
	return AdmissionDecision{Status: failure.Status, RetryAfter: int64(failure.RetryAfter / time.Second), Refusal: failure.Response}
}

func (d AdmissionDecision) writeHeaders(c fiber.Ctx) {
	d.setHeaders(c.Set)
}

func (d AdmissionDecision) setHeaders(set func(key, value string)) {
	if d.IPLimit > 0 {
		set("X-RateLimit-Limit", strconv.Itoa(d.IPLimit))
		set("X-RateLimit-Remaining", strconv.FormatInt(d.IPRemaining, 10))
		set("X-RateLimit-Reset", strconv.FormatInt(d.IPReset, 10))
	}
	if d.RetryAfter > 0 {
		set("Retry-After", strconv.FormatInt(d.RetryAfter, 10))
	}
}
