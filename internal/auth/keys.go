package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/tls"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

const (
	maxJWKSBytes = 64 * 1024
	maxKeys      = 64
)

type verificationKey struct {
	algorithm jose.SignatureAlgorithm
	public    crypto.PublicKey
}

type keyCache struct {
	url                          string
	timeout, minInterval, maxAge time.Duration
	client                       *http.Client
	algorithms                   []jose.SignatureAlgorithm

	mu                              sync.Mutex
	keys                            map[string]verificationKey
	renewAt, expiresAt, nextRefresh time.Time
	inFlight                        *keyRefresh
	observe                         func(RefreshFailure)
}

type keyRefresh struct {
	done <-chan struct{}
}

func (c *keyCache) lookup(ctx context.Context, now func() time.Time, id, algorithm string) (crypto.PublicKey, error) {
	c.mu.Lock()
	if err := ctx.Err(); err != nil {
		c.mu.Unlock()
		return nil, err
	}
	start := now()
	if key := c.cachedKey(start, id, algorithm); key != nil {
		// Renew the set while it is still valid, so that a failed refresh can be
		// repeated before the keys expire. This caller does not wait for it.
		if c.inFlight == nil && !start.Before(c.renewAt) && !start.Before(c.nextRefresh) {
			c.startRefresh(start, now) //nolint:contextcheck // The shared refresh must discard caller values and deadlines.
		}
		c.mu.Unlock()
		return key, nil
	}
	refresh := c.inFlight
	if refresh == nil {
		if start.Before(c.nextRefresh) {
			defer c.mu.Unlock()
			return nil, c.missingKey(start)
		}
		refresh = c.startRefresh(start, now) //nolint:contextcheck // The shared refresh must discard caller values and deadlines.
	}
	c.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-refresh.done:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	finished := now()
	key := c.cachedKey(finished, id, algorithm)
	if key == nil {
		return nil, c.missingKey(finished)
	}
	return key, nil
}

// missingKey tells a key that a usable set does not contain from the absence
// of a usable set. The caller holds c.mu.
func (c *keyCache) missingKey(now time.Time) error {
	if now.Before(c.expiresAt) {
		return ErrInvalidToken
	}
	return KeysUnavailableError{RetryAfter: max(time.Second, c.nextRefresh.Sub(now))}
}

// The caller holds c.mu.
func (c *keyCache) cachedKey(now time.Time, id, algorithm string) crypto.PublicKey {
	key := c.keys[id]
	if now.Before(c.expiresAt) && string(key.algorithm) == algorithm {
		return key.public
	}
	return nil
}

// The caller holds c.mu.
func (c *keyCache) startRefresh(start time.Time, now func() time.Time) *keyRefresh {
	// The refresh is shared. Its context carries no particular caller's values,
	// and only its own deadline ends it early, because later callers need the
	// keys even if every current caller leaves.
	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	// Waiters observe the deadline even while the transport is cleaning up.
	refresh := &keyRefresh{done: ctx.Done()}
	c.inFlight = refresh
	c.nextRefresh = start.Add(c.minInterval)
	go func() {
		keys, failure := c.fetch(ctx)
		c.mu.Lock()
		finished := now()
		if ctx.Err() != nil {
			keys, failure = nil, &RefreshFailure{Class: "timeout"}
		}
		if failure == nil {
			c.keys = keys
			c.renewAt = finished.Add(c.maxAge / 2)
			c.expiresAt = finished.Add(c.maxAge)
		} else {
			if keys != nil {
				// The issuer withdrew its usable keys, so the cached ones end now.
				c.keys, c.expiresAt = nil, time.Time{}
			}
			failure.KeysValid = max(0, c.expiresAt.Sub(finished))
		}
		c.inFlight = nil
		observe := c.observe
		c.mu.Unlock()
		// Release the waiting callers before the observer runs.
		cancel()
		if failure != nil && observe != nil {
			observe(*failure)
		}
	}()
	return refresh
}

// fetch returns the published keys. A set that was read but has no usable key
// comes with a failure as well.
func (c *keyCache) fetch(ctx context.Context) (map[string]verificationKey, *RefreshFailure) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, requestFailure(err)
	}
	req.Header.Set("Accept", "application/jwk-set+json, application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, requestFailure(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, &RefreshFailure{Class: "status", Status: resp.StatusCode}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKSBytes+1))
	if err != nil {
		return nil, requestFailure(err)
	}
	if len(data) <= maxJWKSBytes {
		keys := parseKeySet(data)
		for _, key := range keys {
			if slices.Contains(c.algorithms, key.algorithm) {
				return keys, nil
			}
		}
		return keys, &RefreshFailure{Class: "key_set"}
	}
	return nil, &RefreshFailure{Class: "key_set"}
}

// proxyRefusal is the status with which a proxy refuses to open a tunnel to the key
// endpoint. net/http alone returns only a text, which can name the proxy.
type proxyRefusal int

func (proxyRefusal) Error() string { return "auth: a proxy refused the connection" }

func keepProxyStatus(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
	if response.StatusCode == http.StatusOK {
		return nil
	}
	return proxyRefusal(response.StatusCode)
}

// keyTransport returns a copy of transport that names a refusing proxy. A transport
// of another type stays as it is.
func keyTransport(transport http.RoundTripper) http.RoundTripper {
	if transport == nil {
		transport = http.DefaultTransport
	}
	known, ok := transport.(*http.Transport)
	if !ok {
		return transport
	}
	known = known.Clone()
	known.OnProxyConnectResponse = keepProxyStatus
	return known
}

// requestFailure keeps only the class of err, because its text can name the
// key endpoint. A timeout is a timeout even if it happened during the TLS
// handshake.
func requestFailure(err error) *RefreshFailure {
	var timeout net.Error
	var refusal proxyRefusal
	switch {
	case errors.As(err, &refusal):
		return &RefreshFailure{Class: "proxy", Status: int(refusal)}
	case errors.As(err, &timeout) && timeout.Timeout():
		return &RefreshFailure{Class: "timeout"}
	case handshakeFailed(err):
		return &RefreshFailure{Class: "tls"}
	}
	return &RefreshFailure{Class: "connection"}
}

// handshakeFailed tells that the connection reached the server but the TLS
// handshake did not complete: a certificate that cannot be verified, an alert
// from the server, or an address that does not speak TLS.
func handshakeFailed(err error) bool {
	var (
		certificate *tls.CertificateVerificationError
		rejection   *tls.ECHRejectionError
		record      tls.RecordHeaderError
		alert       tls.AlertError
		remote      *net.OpError
	)
	switch {
	case errors.As(err, &certificate), errors.As(err, &rejection), errors.As(err, &record), errors.As(err, &alert),
		errors.Is(err, http.ErrSchemeMismatch):
		return true
	}
	// An alert that the server sent comes as an operation error "remote error".
	return errors.As(err, &remote) && remote.Op == "remote error"
}

// parseKeySet returns nil for a set that cannot be read.
func parseKeySet(data []byte) map[string]verificationKey {
	var set struct {
		Keys []jsontext.Value `json:"keys"`
	}
	if json.Unmarshal(data, &set) != nil || set.Keys == nil || len(set.Keys) > maxKeys {
		return nil
	}
	keys := make(map[string]verificationKey, len(set.Keys))
	for _, entry := range set.Keys {
		id, key := parseKey(entry)
		if key.public == nil {
			continue
		}
		if _, duplicate := keys[id]; duplicate {
			return nil
		}
		keys[id] = key
	}
	return keys
}

func parseKey(entry jsontext.Value) (string, verificationKey) {
	var fields map[string]jsontext.Value
	if json.Unmarshal(entry, &fields) != nil {
		return "", verificationKey{}
	}
	id := stringValue(fields["kid"])
	if !identifier(id, maxIdentityBytes) || (fields["use"] != nil && stringValue(fields["use"]) != "sig") {
		return "", verificationKey{}
	}
	if ops := fields["key_ops"]; ops != nil {
		var values []string
		if json.Unmarshal(ops, &values) != nil || len(values) != 1 || values[0] != "verify" {
			return "", verificationKey{}
		}
	}
	// Reject private parameters before decoding the public key.
	for _, field := range []string{"k", "d", "p", "q", "dp", "dq", "qi", "oth", "priv"} {
		if fields[field] != nil {
			return "", verificationKey{}
		}
	}
	keyType := stringValue(fields["kty"])
	if keyType != "RSA" && keyType != "EC" {
		return "", verificationKey{}
	}
	var jwk jose.JSONWebKey
	if jwk.UnmarshalJSON(entry) != nil {
		return "", verificationKey{}
	}
	key := verificationKey{algorithm: keyAlgorithm(jwk.Key), public: jwk.Key}
	if key.algorithm == "" || (fields["alg"] != nil && jwk.Algorithm != string(key.algorithm)) {
		return "", verificationKey{}
	}
	return id, key
}

func keyAlgorithm(public crypto.PublicKey) jose.SignatureAlgorithm {
	switch key := public.(type) {
	case *rsa.PublicKey:
		if bits := key.N.BitLen(); bits >= 2048 && bits <= 4096 {
			return jose.RS256
		}
	case *ecdsa.PublicKey:
		if key.Curve == elliptic.P256() {
			return jose.ES256
		}
	}
	return ""
}
