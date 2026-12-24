package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	redisstorage "github.com/gofiber/storage/redis/v3"

	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
)

const tenantRatePrefix = "axiom:tenant-rate:v1:"

var (
	rateLimitExceeded    = domain.ErrorResponse{Error: "rate_limit_exceeded", Details: "too many requests"}
	admissionUnavailable = domain.ErrorResponse{Error: "service_unavailable", Details: "rate limit storage temporarily unavailable"}
)

// The reason that an access record gives for an answer 429: the budget of the
// client address or the quota of the tenant. The answer to the caller is the
// same for both.
const (
	limitReasonAddress = "address"
	limitReasonTenant  = "tenant"
)

type limitReasonKey struct{}

// AdmissionDecision reports whether a request may proceed. Refusal is the
// response body for every status other than 200. The IP header values are
// present if the IP admitted the request. Reason names the budget behind a 429
// for the access record. Delays are in seconds.
type AdmissionDecision struct {
	Status      int
	Reason      string
	IPLimit     int
	IPRemaining int64
	IPReset     int64
	RetryAfter  int64
	Refusal     domain.ErrorResponse
}

// RedisAdmission applies the same shared budgets across HTTP transports.
type RedisAdmission struct {
	redisWindow
	ipMaximum int
	ipWindow  time.Duration
	tenant    *config.TenantQuota
}

// NewRedisAdmission opens shared request storage and checks that it is reachable.
// It returns nil when Redis is unconfigured and tenant quotas are disabled.
func NewRedisAdmission(cfg config.Config, logger *slog.Logger) (*RedisAdmission, error) {
	if cfg.TenantQuota != nil && (cfg.AuthDisabled || cfg.VerifiedAuth == nil || cfg.Redis.URL == "" || cfg.TenantQuota.Window() == 0) {
		return nil, fmt.Errorf("tenant quotas require a valid policy, verified authentication and Redis")
	}
	if logger == nil {
		logger = slog.Default()
	}
	storage, err := openRedis(cfg.Redis, logger)
	if err != nil || storage == nil {
		return nil, err
	}
	return newRedisAdmission(cfg, logger, storage), nil
}

func newRedisAdmission(cfg config.Config, logger *slog.Logger, storage *redisstorage.Storage) *RedisAdmission {
	return &RedisAdmission{
		redisWindow: redisWindow{storage: storage, logger: logger},
		ipMaximum:   cfg.RateLimitMax, ipWindow: cfg.RateLimitWindow, tenant: cfg.TenantQuota,
	}
}

// Close releases the shared storage connection.
func (a *RedisAdmission) Close() error {
	return errors.Join(a.storage.Close(), a.storage.Conn().Close())
}

// AdmitIP checks only the IP budget, for protocol traffic that runs no tool.
// It shares the IP bucket that Admit uses. The caller must authenticate the
// request and resolve the trusted client IP first.
func (a *RedisAdmission) AdmitIP(ctx context.Context, ip string) AdmissionDecision {
	return a.admit(ctx, ipRateBucket(normalizeRateLimitIP(ip), a.ipMaximum, a.ipWindow), rateBucket{})
}

// Admit checks the IP and then the optional tenant budget for one action.
// The caller must authenticate, check scope and resolve the trusted client IP
// before calling Admit. Use it once before replay or dispatch.
func (a *RedisAdmission) Admit(ctx context.Context, ip string, principal auth.Principal) AdmissionDecision {
	var tenant rateBucket
	if a.tenant != nil {
		if principal.Issuer() == "" || principal.Tenant() == "" {
			return AdmissionDecision{Status: http.StatusServiceUnavailable, RetryAfter: 1, Refusal: admissionUnavailable}
		}
		tenant = rateBucket{
			key:     fmt.Sprintf("%s%x", tenantRatePrefix, identityDigest(principal.Issuer(), principal.Tenant())),
			window:  int64(a.tenant.Window() / time.Second),
			maximum: a.tenant.Maximum(principal.Tenant()),
		}
	}
	return a.admit(ctx, ipRateBucket(normalizeRateLimitIP(ip), a.ipMaximum, a.ipWindow), tenant)
}
