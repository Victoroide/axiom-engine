package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
)

type (
	verifiedReplayKey    struct{}
	verifiedPrincipalKey struct{}
)
type credentialTrailerKey struct{}

// tokenCheckKey holds the check that an access token did not pass, for the access
// record. The answer does not name it.
type tokenCheckKey struct{}

// tokenCheckHeader carries that check from limitBodyWithoutToken, which removes the
// token, to the middleware. The name is random, so a client cannot send the field.
var tokenCheckHeader = "X-" + rand.Text()

// failedTokenCheck is empty for an error that does not refuse the token.
func failedTokenCheck(err error) string {
	refusal, _ := errors.AsType[auth.InvalidTokenError](err)
	return refusal.Check
}

// Fiber discards trailers before routing. Capture only credential presence
// from the original request, including a field with an empty value.
func nativeCredentialTrailer(headers *fasthttp.RequestHeader) bool {
	if len(headers.PeekTrailerKeys()) != 0 {
		for line := range bytes.SplitSeq(headers.TrailerHeader(), []byte("\r\n")) {
			name, _, _ := bytes.Cut(line, []byte(":"))
			if bytes.EqualFold(name, []byte("X-Internal-Token")) || bytes.EqualFold(name, []byte("Authorization")) {
				return true
			}
		}
	}
	return false
}

// keysUnavailable answers a request whose token could not be checked. It is not
// an authentication challenge, because the token can be valid.
var keysUnavailable = domain.ErrorResponse{Error: "service_unavailable", Details: "access token keys temporarily unavailable"}

func retryAfterSeconds(err auth.KeysUnavailableError) string {
	return strconv.FormatInt(wholeSeconds(err.RetryAfter), 10)
}

func wholeSeconds(d time.Duration) int64 { return int64((d + time.Second - 1) / time.Second) }

// logKeyRefreshFailures writes one record for each failed key refresh. The
// limit on key refreshes also limits the records.
func logKeyRefreshFailures(verifier *auth.Verifier, logger *slog.Logger) {
	verifier.ObserveRefreshFailures(func(failure auth.RefreshFailure) {
		level := slog.LevelWarn
		if failure.KeysValid == 0 {
			level = slog.LevelError
		}
		attrs := []slog.Attr{slog.String("error_class", failure.Class), slog.Int64("keys_valid_seconds", wholeSeconds(failure.KeysValid))}
		if failure.Status != 0 {
			attrs = append(attrs, slog.Int("status", failure.Status))
		}
		logger.LogAttrs(context.Background(), level, "auth.key_refresh_failed", attrs...)
	})
}

type verifiedAccess struct {
	verifier  *auth.Verifier
	limit     fiber.Handler
	admission *RedisAdmission
}

func (a *verifiedAccess) authorize(c fiber.Ctx) error {
	endpoint := requestRoute(c)
	if endpoint == nil {
		return c.Next()
	}
	scope, _, _ := strings.Cut(endpoint.Name, "/")
	ctx := c.Context()
	var bearer string
	if c.RequestCtx().UserValue(credentialTrailerKey{}) == nil {
		bearer = verifiedBearer(&c.Request().Header)
	}
	principal, err := a.verifier.Verify(ctx, bearer, scope)
	unavailable, noKeys := errors.AsType[auth.KeysUnavailableError](err)
	switch {
	case ctx.Err() != nil:
		return api.WriteRequestCancellation(c, ctx)
	case errors.Is(err, auth.ErrInsufficientScope):
		challenge := `Bearer error="insufficient_scope"`
		if scope != "" {
			challenge += `, scope="` + scope + `"`
		}
		c.Set("WWW-Authenticate", challenge)
		return c.Status(fiber.StatusForbidden).JSON(domain.ErrorResponse{Error: "insufficient_scope", Details: "access token lacks the required scope"})
	case noKeys:
		c.Set(fiber.HeaderRetryAfter, retryAfterSeconds(unavailable))
		return c.Status(fiber.StatusServiceUnavailable).JSON(keysUnavailable)
	case err != nil:
		c.Locals(tokenCheckKey{}, cmp.Or(strings.Clone(c.Get(tokenCheckHeader)), failedTokenCheck(err)))
		c.Set("WWW-Authenticate", "Bearer")
		return c.Status(fiber.StatusUnauthorized).JSON(domain.ErrorResponse{Error: "unauthorized", Details: "missing or invalid access token"})
	}
	c.Locals(verifiedPrincipalKey{}, principal)
	if len(c.Request().Header.PeekAll("Idempotency-Key")) != 0 {
		c.Locals(verifiedReplayKey{}, verifiedNamespace(principal))
	}
	return a.admit(c, principal)
}

func (a *verifiedAccess) admit(c fiber.Ctx, principal auth.Principal) error {
	if a.admission == nil {
		return a.limit(c)
	}
	decision := a.admission.Admit(c.Context(), c.IP(), principal)
	decision.writeHeaders(c)
	if decision.Status != fiber.StatusOK {
		c.Locals(limitReasonKey{}, decision.Reason)
		return c.Status(decision.Status).JSON(decision.Refusal)
	}
	return c.Next()
}

func verifiedBearer(headers *fasthttp.RequestHeader) string {
	if len(headers.PeekAll("X-Internal-Token")) != 0 {
		return ""
	}
	values := headers.PeekAll("Authorization")
	if len(values) != 1 {
		return ""
	}
	scheme, token, found := strings.Cut(string(values[0]), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || strings.Contains(token, ",") {
		return ""
	}
	return strings.TrimLeft(token, " ")
}

func verifiedNamespace(principal auth.Principal) string {
	return fmt.Sprintf("verified-v1:%x", identityDigest(principal.Issuer(), principal.Tenant(), principal.Caller()))
}

func identityDigest(values ...string) [sha256.Size]byte {
	size := 8 * len(values)
	for _, value := range values {
		size += len(value)
	}
	framed := make([]byte, 0, size)
	for _, value := range values {
		framed = binary.BigEndian.AppendUint64(framed, uint64(len(value)))
		framed = append(framed, value...)
	}
	return sha256.Sum256(framed)
}

func replayNamespace(cfg config.Config) func(fiber.Ctx) string {
	switch {
	case cfg.VerifiedAuth != nil:
		return func(c fiber.Ctx) string { return c.Locals(verifiedReplayKey{}).(string) }
	case cfg.AuthDisabled:
		return func(fiber.Ctx) string { return "anonymous" }
	default:
		return func(c fiber.Ctx) string {
			return fmt.Sprintf("%x", sha256.Sum256([]byte(presentedCredential(&c.Request().Header))))
		}
	}
}
