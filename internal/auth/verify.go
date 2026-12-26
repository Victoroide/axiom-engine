package auth

import (
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

const (
	maxTokenBytes    = 8 * 1024
	maxAudienceBytes = 1024
	maxIdentityBytes = 128
	maxAudiences     = 16
	maxScopes        = 32
	maxScopeBytes    = 128
	maxUnixTime      = 253402300799 // End of year 9999.
)

var (
	// ErrInvalidToken covers malformed, untrusted and expired access tokens.
	ErrInvalidToken = errors.New("auth: invalid access token")
	// ErrInsufficientScope means a verified token lacks a required scope.
	ErrInsufficientScope = errors.New("auth: insufficient scope")
)

// InvalidTokenError names the check that an access token did not pass. It matches
// ErrInvalidToken and has the same text, so only a caller that asks for Check sees it.
type InvalidTokenError struct {
	// Check is missing, format, type, algorithm, key, signature, issuer, sender,
	// audience, client, expired, time, tenant, caller or scope, and never a part of
	// the token.
	Check string
}

func (InvalidTokenError) Error() string { return ErrInvalidToken.Error() }

// Is reports whether target is ErrInvalidToken.
func (InvalidTokenError) Is(target error) bool { return target == ErrInvalidToken }

func refused(check string) error { return InvalidTokenError{Check: check} }

// KeysUnavailableError means that no unexpired key set with a usable key exists,
// so the token was not checked.
type KeysUnavailableError struct {
	RetryAfter time.Duration // Until the next key refresh may start, at least one second.
}

func (KeysUnavailableError) Error() string { return "auth: verification keys unavailable" }

// RefreshFailure describes a failed key refresh without the key endpoint, a proxy,
// the issuer or any token.
type RefreshFailure struct {
	Class     string        // One of timeout, connection, proxy, tls, status and key_set.
	Status    int           // The HTTP status of the key endpoint for the class status, or of the proxy for the class proxy, otherwise zero.
	KeysValid time.Duration // How long the cached keys remain usable, zero without usable keys.
}

// Principal contains only the identities selected by the issuer mapping.
// Keep these values within the authorization boundary.
type Principal struct {
	issuer, tenant, caller string
	scopes                 string // The token's validated, space-delimited scope list.
}

// Issuer returns the configured issuer that authenticated the caller.
func (p Principal) Issuer() string { return p.issuer }

// Tenant returns the authenticated tenant identifier from the mapped claim.
func (p Principal) Tenant() string { return p.tenant }

// Caller returns the verified subject or registered client identifier.
func (p Principal) Caller() string { return p.caller }

// HasScope reports whether the verified token carries the exact scope.
func (p Principal) HasScope(scope string) bool {
	if scope == "" {
		return false
	}
	for granted := range strings.SplitSeq(p.scopes, " ") {
		if granted == scope {
			return true
		}
	}
	return false
}

// String redacts a principal formatted directly with %v or %+v.
func (Principal) String() string { return "[verified principal]" }

// GoString redacts a principal formatted directly with %#v.
func (p Principal) GoString() string { return p.String() }

// MarshalJSON omits principal fields from serialized diagnostics.
func (Principal) MarshalJSON() ([]byte, error) { return []byte("{}"), nil }

// Verifier authenticates signed access tokens for one issuer and resource
// audience. Reuse it across requests to share the key cache.
type Verifier struct {
	issuer, audience string
	algorithms       []jose.SignatureAlgorithm
	claims           claimMapping
	skew             time.Duration
	now              func() time.Time
	untyped          bool // Also accept tokens whose type is JWT or missing.
	keys             keyCache
}

// AllowsUntyped reports whether the verifier also accepts tokens whose type is JWT
// or missing.
func (v *Verifier) AllowsUntyped() bool { return v.untyped }

// ObserveRefreshFailures sets the function that receives each failed key
// refresh, in place of any earlier one. It runs after the callers that waited
// for the refresh are released, so it does not delay them.
func (v *Verifier) ObserveRefreshFailures(observe func(RefreshFailure)) {
	v.keys.mu.Lock()
	defer v.keys.mu.Unlock()
	v.keys.observe = observe
}

// Verify checks a compact signed access token and every required scope. Any
// error returns a zero principal. It returns an InvalidTokenError for a refused
// token, and a KeysUnavailableError if it had no keys to check the token with.
// Verify can be called concurrently.
func (v *Verifier) Verify(ctx context.Context, compact string, requiredScopes ...string) (Principal, error) {
	if err := ctx.Err(); err != nil {
		return Principal{}, err
	}
	if compact == "" {
		return Principal{}, refused("missing")
	}
	if len(compact) > maxTokenBytes || strings.ContainsAny(compact, " \t\r\n") {
		return Principal{}, refused("format")
	}
	header, ok := tokenHeader(compact)
	typed := accessTokenType(header)
	switch {
	case !ok:
		return Principal{}, refused("format")
	case !typed && (!v.untyped || !withoutType(header)):
		return Principal{}, refused("type")
	case !slices.Contains(v.algorithms, jose.SignatureAlgorithm(stringValue(header["alg"]))):
		return Principal{}, refused("algorithm")
	}
	signed, err := jose.ParseSignedCompact(compact, v.algorithms)
	if err != nil {
		return Principal{}, refused("format")
	}
	protected := signed.Signatures[0].Protected
	if !identifier(protected.KeyID, maxIdentityBytes) {
		return Principal{}, refused("key")
	}
	key, err := v.keys.lookup(ctx, v.now, protected.KeyID, protected.Algorithm)
	if err != nil {
		return Principal{}, err
	}
	payload, err := signed.Verify(key)
	if err != nil {
		return Principal{}, refused("signature")
	}
	if err := ctx.Err(); err != nil {
		return Principal{}, err
	}
	return v.verifyClaims(payload, typed, requiredScopes)
}

// tokenHeader reads the header of a token and refuses one with a parameter that
// brings its own key or asks for a rule that the verifier does not know.
func tokenHeader(compact string) (map[string]jsontext.Value, bool) {
	encoded, _, ok := strings.Cut(compact, ".")
	if !ok {
		return nil, false
	}
	headerJSON, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil, false
	}
	var header map[string]jsontext.Value
	if json.Unmarshal(headerJSON, &header) != nil {
		return nil, false
	}
	for _, name := range []string{"jku", "jwk", "x5u", "x5c", "crit", "b64"} {
		if _, present := header[name]; present {
			return nil, false
		}
	}
	return header, true
}

func accessTokenType(header map[string]jsontext.Value) bool {
	typ := stringValue(header["typ"])
	return strings.EqualFold(typ, "at+jwt") || strings.EqualFold(typ, "application/at+jwt")
}

// withoutType reports a header that does not say what kind of token follows. JWT says
// no more than a missing type. Every other value names another kind or is malformed.
func withoutType(header map[string]jsontext.Value) bool {
	typ, present := header["typ"]
	return !present || strings.EqualFold(stringValue(typ), "JWT")
}

func (v *Verifier) verifyClaims(payload []byte, typed bool, requiredScopes []string) (Principal, error) {
	var claims map[string]jsontext.Value
	if json.Unmarshal(payload, &claims) != nil {
		return Principal{}, refused("format")
	}
	tenant, caller, now := stringValue(claims[v.claims.tenant]), v.claims.caller(claims), v.now()
	switch {
	case stringValue(claims["iss"]) != v.issuer:
		return Principal{}, refused("issuer")
	case claims["cnf"] != nil:
		return Principal{}, refused("sender")
	case !validAudience(claims["aud"], v.audience):
		return Principal{}, refused("audience")
	case !typed && !issuedToClient(claims):
		return Principal{}, refused("client")
	case expired(claims, now, v.skew):
		return Principal{}, refused("expired")
	case !validTime(claims, now, v.skew):
		return Principal{}, refused("time")
	case !ValidTenant(tenant):
		return Principal{}, refused("tenant")
	case !identifier(caller, maxIdentityBytes):
		return Principal{}, refused("caller")
	}
	scopes, ok := tokenScopes(claims[v.claims.scope])
	if !ok {
		return Principal{}, refused("scope")
	}
	for _, scope := range requiredScopes {
		if !slices.Contains(scopes, scope) {
			return Principal{}, ErrInsufficientScope
		}
	}
	return Principal{issuer: v.issuer, tenant: tenant, caller: caller, scopes: strings.Join(scopes, " ")}, nil
}

// issuedToClient tells an access token without a type from the usual ID token, which
// has its client in its audience or does not name it. The token must name its client,
// and no name that it gives may be in the audience, which the caller has already
// validated. An ID token for another audience than its client passes, so the issuer
// must not write one with the audience and the scopes of the service.
func issuedToClient(claims map[string]jsontext.Value) bool {
	named := false
	for _, name := range []string{"client_id", "azp", "appid", "cid"} {
		raw, present := claims[name]
		if !present {
			continue
		}
		client := stringValue(raw)
		if client == "" || validAudience(claims["aud"], client) {
			return false
		}
		named = true
	}
	return named
}

func (mapping claimMapping) caller(claims map[string]jsontext.Value) string {
	subject := stringValue(claims["sub"])
	if mapping.clientID == "" {
		return subject
	}
	client := stringValue(claims[mapping.clientID])
	_, registered := mapping.registeredClients[client]
	if !registered || (claims["sub"] != nil && subject != client) {
		return ""
	}
	return client
}

func validAudience(raw jsontext.Value, audience string) bool {
	if raw.Kind() == '"' {
		return stringValue(raw) == audience
	}
	var audiences []string
	if json.Unmarshal(raw, &audiences) != nil || len(audiences) > maxAudiences {
		return false
	}
	seen := make(map[string]struct{}, len(audiences))
	for _, candidate := range audiences {
		if _, duplicate := seen[candidate]; duplicate || !identifier(candidate, maxAudienceBytes) {
			return false
		}
		seen[candidate] = struct{}{}
	}
	_, matched := seen[audience]
	return matched
}

// expired reports an expiry in the past. A missing or malformed one is not valid
// either, but waiting for a new token would not help there.
func expired(claims map[string]jsontext.Value, now time.Time, skew time.Duration) bool {
	expiry, ok := numericDate(claims["exp"])
	return ok && !now.Before(expiry.Add(skew))
}

func validTime(claims map[string]jsontext.Value, now time.Time, skew time.Duration) bool {
	expiry, ok := numericDate(claims["exp"])
	if !ok || !now.Before(expiry.Add(skew)) {
		return false
	}
	for _, name := range []string{"nbf", "iat"} {
		if raw := claims[name]; raw != nil {
			start, ok := numericDate(raw)
			if !ok || start.After(now.Add(skew)) || !start.Before(expiry) {
				return false
			}
		}
	}
	return true
}

func numericDate(raw jsontext.Value) (time.Time, bool) {
	var seconds int64
	if json.Unmarshal(raw, &seconds) != nil || seconds <= 0 || seconds > maxUnixTime {
		return time.Time{}, false
	}
	return time.Unix(seconds, 0), true
}

// tokenScopes reads a space-delimited string or a list of strings, and reports whether
// the claim is well-formed. A token without the claim, or with an empty one, is valid
// and has no scopes.
func tokenScopes(raw jsontext.Value) ([]string, bool) {
	var scopes []string
	switch {
	case raw == nil || string(raw) == `""`:
		return nil, true
	case raw.Kind() == '[':
		if json.Unmarshal(raw, &scopes) != nil {
			return nil, false
		}
	default:
		scopes = strings.SplitN(stringValue(raw), " ", maxScopes+1)
	}
	if len(scopes) > maxScopes {
		return nil, false
	}
	for i, scope := range scopes {
		if !identifier(scope, maxScopeBytes) || strings.ContainsAny(scope, `"\`) || slices.Contains(scopes[:i], scope) {
			return nil, false
		}
	}
	return scopes, true
}

func stringValue(raw jsontext.Value) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

// ValidTenant reports whether a value can identify a tenant in a verified claim.
func ValidTenant(value string) bool { return identifier(value, maxIdentityBytes) }

func identifier(value string, maxBytes int) bool {
	if len(value) == 0 || len(value) > maxBytes {
		return false
	}
	for i := range len(value) {
		if value[i] < '!' || value[i] > '~' {
			return false
		}
	}
	return true
}
