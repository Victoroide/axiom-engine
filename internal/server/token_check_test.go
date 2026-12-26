package server

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// tokensByCheck returns one refused token for each check, by the word of the check.
// The key of signer is published as keyID. Every value that only the token knows
// contains canary.
func tokensByCheck(t *testing.T, signer jose.Signer, keyID, issuer, audience string) map[string]string {
	t.Helper()
	valid := map[string]any{
		"iss": issuer, "aud": audience, "exp": time.Now().Add(time.Hour).Unix(),
		"tenant_id": "tenant-canary", "sub": "caller-canary", "scope": "graph:read plan:generate",
	}
	with := func(name string, value any) map[string]any {
		claims := maps.Clone(valid)
		claims[name] = value
		return claims
	}
	untyped, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte(strings.Repeat("s", 32))}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	_, algorithm := verifiedSigningKeyWith(t, keyID, jose.ES256)
	_, unpublished := verifiedSigningKey(t, "key-canary")
	_, forger := verifiedSigningKey(t, keyID)
	return map[string]string{
		"missing":   "",
		"format":    "token-canary",
		"type":      signVerifiedClaims(t, untyped, valid),
		"algorithm": signVerifiedClaims(t, algorithm, valid),
		"key":       signVerifiedClaims(t, unpublished, valid),
		"signature": signVerifiedClaims(t, forger, valid),
		"issuer":    signVerifiedClaims(t, signer, with("iss", "https://issuer-canary.example")),
		"sender":    signVerifiedClaims(t, signer, with("cnf", map[string]string{"jkt": "sender-canary"})),
		"audience":  signVerifiedClaims(t, signer, with("aud", "https://audience-canary.example")),
		"expired":   signVerifiedClaims(t, signer, with("exp", time.Now().Add(-time.Hour).Unix())),
		"time":      signVerifiedClaims(t, signer, with("exp", "time-canary")),
		"tenant":    signVerifiedClaims(t, signer, with("tenant_id", "tenant canary")),
		"caller":    signVerifiedClaims(t, signer, with("sub", "caller canary")),
		"scope":     signVerifiedClaims(t, signer, with("scope", "scope-canary  scope-canary")),
	}
}

// recordedChecks returns token_check by request ID, without the records that lack it.
func recordedChecks(t *testing.T, logs, message string) map[string]any {
	t.Helper()
	checks := map[string]any{}
	for line := range strings.Lines(logs) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if check, ok := record["token_check"]; ok && record["msg"] == message {
			checks[record["request_id"].(string)] = check
		}
	}
	return checks
}

// assertSecretsUnlogged searches the records with the message. Case does not count,
// because a listener changes the case of header names.
func assertSecretsUnlogged(t *testing.T, logs, message string, secrets ...string) {
	t.Helper()
	records := 0
	for line := range strings.Lines(logs) {
		if !strings.Contains(line, `"msg":"`+message+`"`) {
			continue
		}
		records++
		for _, secret := range append(secrets, "canary", tokenCheckHeader) {
			if strings.Contains(strings.ToLower(line), strings.ToLower(secret)) {
				t.Errorf("a record contains %q: %s", secret, line)
			}
		}
	}
	if records == 0 {
		t.Errorf("no %s records", message)
	}
}

// sameRefusal keeps the first answer of each kind and compares the others with it.
type sameRefusal map[string]string

func (s sameRefusal) check(t *testing.T, kind, request string, reply mcpReply) {
	t.Helper()
	header := reply.Header.Clone()
	header.Del("X-Request-Id")
	header.Del("Date")
	answer := fmt.Sprint(reply.Status, header, reply.Body)
	if first, seen := s[kind]; seen && first != answer {
		t.Errorf("%s: answer %s, want %s", request, answer, first)
	} else {
		s[kind] = answer
	}
	if strings.Contains(strings.ToLower(answer), strings.ToLower(tokenCheckHeader)) {
		t.Errorf("%s: the answer contains the internal header", request)
	}
}

func TestWireTokenCheckInAccessRecord(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg, fixture := newVerifiedFixture(t, false)
		cfg.HTTPListener, cfg.RateLimitMax = listener, 1000
		var logs syncBuffer
		addr, _, _ := startWireApp(t, cfg, func(_ context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			return wireItems(req), nil
		}, &logs)
		type request struct {
			want   string
			status int
			header http.Header
		}
		bearer := func(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }
		valid := fixture.token(t, fixture.signer, "tenant-canary", "caller-canary", "plan:generate")
		requests := map[string]request{
			"valid token":       {"", http.StatusOK, bearer(valid)},
			"without the scope": {"", http.StatusForbidden, bearer(fixture.token(t, fixture.signer, "tenant-canary", "caller-canary", "graph:read"))},
			"two tokens":        {"missing", http.StatusUnauthorized, http.Header{"Authorization": {"Bearer " + valid, "Bearer " + valid}}},
			"another scheme":    {"missing", http.StatusUnauthorized, http.Header{"Authorization": {"Basic canary"}}},
			"names a check":     {"missing", http.StatusUnauthorized, http.Header{"Token_check": {"audience"}, "X-Token-Check": {"audience"}}},
		}
		for word, token := range tokensByCheck(t, fixture.signer, "first-key", fixture.issuer, verifiedAudience) {
			requests[word] = request{word, http.StatusUnauthorized, bearer(token)}
			if token == "" {
				requests[word] = request{word, http.StatusUnauthorized, http.Header{}}
			}
		}
		clients := map[string]*http.Client{"HTTP/1.1": {Transport: &http.Transport{DisableKeepAlives: true}, Timeout: wireSocketWait}}
		if listener == config.HTTPListenerNetHTTP {
			clients["HTTP/2"] = http2Client(t)
		}
		long := wireTopicBody + strings.Repeat(" ", 9<<10)
		want, answers := map[string]any{}, sameRefusal{}
		for protocol, client := range clients {
			for size, body := range map[string]struct {
				text   string
				length int64
			}{"short": {wireTopicBody, int64(len(wireTopicBody))}, "long": {long, int64(len(long))}, "chunked": {long, -1}} {
				for name, request := range requests {
					id := fmt.Sprintf("check-%d", len(want))
					kind := protocol + " " + size
					header := request.header.Clone()
					header.Set("X-Request-ID", id)
					reply := sendHTTP2(t, client, addr, wirePlan, strings.NewReader(body.text), body.length, header)
					if reply.Status != request.status || fmt.Sprintf("HTTP/%d", reply.Proto) != strings.TrimSuffix(protocol, ".1") {
						t.Errorf("%s, %s: status=%d over HTTP/%d body=%s, want %d", kind, name, reply.Status, reply.Proto, reply.Body, request.status)
					}
					if request.status == http.StatusUnauthorized {
						answers.check(t, kind, name, reply)
					}
					want[id] = request.want
					if record := accessRecord(t, logs.String(), id); record.Status != request.status {
						t.Errorf("%s, %s: record=%+v, want status %d", kind, name, record, request.status)
					}
				}
			}
		}
		got := recordedChecks(t, logs.String(), "http.access")
		for id, word := range want {
			if recorded, ok := got[id]; ok != (word != "") || (ok && recorded != word) {
				t.Errorf("%s: token_check=%v, want %q", id, recorded, word)
			}
		}
		assertSecretsUnlogged(t, logs.String(), "http.access", fixture.issuer, verifiedAudience)
	})
}

// TestTokenCheckHeaderCannotBeGuessed expects a random name. A client that knows the
// name could write its own words into the access record.
func TestTokenCheckHeaderCannotBeGuessed(t *testing.T) {
	if !regexp.MustCompile(`^X-[A-Z2-7]{26,}$`).MatchString(tokenCheckHeader) {
		t.Errorf("header %q, want a random name", tokenCheckHeader)
	}
}

func TestWireSharedTokenHasNoTokenCheck(t *testing.T) {
	forEachListener(t, func(t *testing.T, listener config.HTTPListener) {
		cfg := defaultConfig(t)
		cfg.HTTPListener, cfg.AuthDisabled, cfg.InternalToken = listener, false, strings.Repeat("s", 40)
		var logs syncBuffer
		addr, _, _ := startWireApp(t, cfg, nil, &logs)
		for _, body := range []string{wireTopicBody, strings.Repeat(" ", 9<<10)} {
			reply := sendHTTP2(t, &http.Client{Timeout: wireSocketWait}, addr, wirePlan, strings.NewReader(body), int64(len(body)), http.Header{"Authorization": {"Bearer wrong"}})
			if reply.Status != http.StatusUnauthorized {
				t.Errorf("status=%d, want 401", reply.Status)
			}
		}
		if got := recordedChecks(t, logs.String(), "http.access"); len(got) != 0 {
			t.Errorf("token_check=%v, want none in shared mode", got)
		}
	})
}

func TestMCPTokenCheckInAccessRecord(t *testing.T) {
	fx := newMCPFixture(t)
	i := fx.start(t, mcpOptions{})
	want, answers := map[string]string{}, sameRefusal{}
	for word, token := range tokensByCheck(t, fx.issuer.signer, "mcp-key-1", fx.issuer.issuer, mcpPublicURL) {
		reply := i.call(t, token, "tools/list", "", `{}`)
		if reply.Status != http.StatusUnauthorized {
			t.Errorf("%s: status=%d body=%s, want 401", word, reply.Status, reply.Body)
		}
		// The challenge tells only whether a token arrived.
		answers.check(t, fmt.Sprint(token == ""), word, reply)
		want[reply.Header.Get("X-Request-Id")] = word
	}
	valid := i.call(t, fx.issuer.token(t, mcpPublicURL, "tenant-canary", "caller-canary", "graph:read"), "tools/list", "", `{}`)
	denied := i.call(t, fx.issuer.token(t, mcpPublicURL, "tenant-canary", "caller-canary", ""), "tools/list", "", `{}`)
	malformed := i.call(t, "one, two", "tools/list", "", `{}`)
	if valid.Status != http.StatusOK || denied.Status != http.StatusForbidden || malformed.Status != http.StatusBadRequest {
		t.Errorf("status=%d, %d and %d, want 200, 403 and 400", valid.Status, denied.Status, malformed.Status)
	}
	i.waitRecords(t, "mcp.access", len(want)+3)
	got := recordedChecks(t, i.logs.String(), "mcp.access")
	if len(got) != len(want) {
		t.Errorf("%d records have token_check, want %d", len(got), len(want))
	}
	for id, word := range want {
		if got[id] != word {
			t.Errorf("token_check=%v, want %s", got[id], word)
		}
	}
	assertSecretsUnlogged(t, i.logs.String(), "mcp.access", fx.issuer.issuer, mcpPublicURL)
}
