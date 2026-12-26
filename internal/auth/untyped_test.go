package auth

import (
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	jose "github.com/go-jose/go-jose/v4"
)

// untypedFixture signs tokens with any header and names the outcome for a verifier.
type untypedFixture struct {
	config Config
	key    signingKey
}

func newUntypedFixture(t *testing.T) untypedFixture {
	t.Helper()
	key := newSigningKey(t, "current", jose.ES256)
	material := jwks(t, key.jwk)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(material) }))
	t.Cleanup(server.Close)
	return untypedFixture{fixtureConfig(server), key}
}

func (f untypedFixture) sign(t *testing.T, header map[jose.HeaderKey]any, claims map[string]any) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: f.key.private}, &jose.SignerOptions{ExtraHeaders: header})
	if err != nil {
		t.Fatal(err)
	}
	return sign(t, signingKey{signer: signer}, claims)
}

// outcome is accepted, scope missing or the check that failed.
func outcome(t *testing.T, config Config, token, scope string) string {
	t.Helper()
	verifier, _ := fixtureVerifier(t, config)
	_, err := verifier.Verify(t.Context(), token, scope)
	refusal, refused := errors.AsType[InvalidTokenError](err)
	switch {
	case err == nil:
		return "accepted"
	case errors.Is(err, ErrInsufficientScope):
		return "scope missing"
	case refused:
		return refusal.Check
	}
	t.Fatal(err)
	return ""
}

// TestVerifyTokensOfKnownIssuers covers tokens in the shape that each issuer documents.
// Without the setting, all of them are refused for their type.
func TestVerifyTokensOfKnownIssuers(t *testing.T) {
	const (
		api       = "https://api.example/axiom"
		entraAPI  = "00000000-0000-4000-8000-000000000001"
		entraApp  = "00000000-0000-4000-8000-000000000002"
		directory = "00000000-0000-4000-8000-000000000003"
		none      = "none"
		line      = "graph:read plan:generate"
	)
	list := []string{"graph:read", "plan:generate"}
	fixture := newUntypedFixture(t)
	issuer := fixture.config.Issuer
	refresh, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS512, Key: jose.JSONWebKey{Key: []byte(strings.Repeat("s", 64)), KeyID: "current"}}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		t.Fatal(err)
	}
	type claims = map[string]any
	for _, tc := range []struct {
		name, typ               string
		audience, tenant, scope string // Settings of the service.
		claims                  claims
		signer                  jose.Signer // The key of the issuer if nil.
		want                    string
	}{
		{name: "Hydra, scopes as a string", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": []string{api}, "client_id": "platform", "sub": "platform", "tenant_id": "school", "scope": line, "ext": claims{"tenant_id": "school"}}, want: "accepted"},
		{name: "Hydra, scopes as a list", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scp", claims: claims{"aud": []string{api}, "client_id": "platform", "sub": "platform", "tenant_id": "school", "scp": list}, want: "accepted"},
		{name: "Hydra, ID token", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scp", claims: claims{"aud": []string{"platform"}, "sub": "ana", "at_hash": "x", "sid": "s", "tenant_id": "school"}, want: "audience"},
		{name: "Entra ID, person", typ: "JWT", audience: entraAPI, tenant: "tid", scope: "scp", claims: claims{"aud": entraAPI, "azp": entraApp, "azpacr": "0", "sub": "ana", "tid": directory, "scp": line, "ver": "2.0"}, want: "accepted"},
		{name: "Entra ID, one registration for service and client", typ: "JWT", audience: entraAPI, tenant: "tid", scope: "scp", claims: claims{"aud": entraAPI, "azp": entraAPI, "sub": "ana", "tid": directory, "scp": line, "ver": "2.0"}, want: "client"},
		{name: "Entra ID, program with app roles", typ: "JWT", audience: entraAPI, tenant: "tid", scope: "roles", claims: claims{"aud": entraAPI, "azp": entraApp, "azpacr": "1", "oid": "program", "sub": "program", "tid": directory, "roles": list, "ver": "2.0"}, want: "accepted"},
		{name: "Entra ID, program without a role", typ: "JWT", audience: entraAPI, tenant: "tid", scope: "roles", claims: claims{"aud": entraAPI, "azp": entraApp, "sub": "program", "tid": directory, "ver": "2.0"}, want: "scope missing"},
		{name: "Entra ID, ID token of a shared registration", typ: "JWT", audience: entraAPI, tenant: "tid", scope: "roles", claims: claims{"aud": entraAPI, "sub": "ana", "tid": directory, "roles": list, "preferred_username": "ana@example.test", "ver": "2.0"}, want: "client"},
		{name: "Entra ID, ID token of another application", typ: "JWT", audience: entraAPI, tenant: "tid", scope: "roles", claims: claims{"aud": entraApp, "sub": "ana", "tid": directory, "roles": list, "ver": "2.0"}, want: "audience"},
		{name: "Entra ID, person at the remote MCP endpoint", typ: "JWT", audience: "https://mcp.example/mcp", tenant: "tid", scope: "scp", claims: claims{"aud": entraAPI, "azp": entraApp, "sub": "ana", "tid": directory, "scp": line, "ver": "2.0"}, want: "audience"},
		{name: "Okta, person", typ: none, audience: api, tenant: "tenant_id", scope: "scp", claims: claims{"ver": 1, "aud": api, "cid": "platform", "uid": "ana", "sub": "ana", "auth_time": 1467142021, "scp": list, "tenant_id": "school"}, want: "accepted"},
		{name: "Okta, program", typ: none, audience: api, tenant: "tenant_id", scope: "scp", claims: claims{"ver": 1, "aud": api, "cid": "platform", "sub": "platform", "scp": list, "tenant_id": "school"}, want: "accepted"},
		{name: "Okta, ID token", typ: none, audience: api, tenant: "tenant_id", scope: "scp", claims: claims{"ver": 1, "aud": "platform", "sub": "ana", "at_hash": "x", "amr": []string{"pwd"}, "tenant_id": "school"}, want: "audience"},
		{name: "Cognito, person", typ: none, audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": api, "client_id": "platform", "sub": "ana", "token_use": "access", "version": 2, "scope": "openid " + line, "tenant_id": "school"}, want: "accepted"},
		{name: "Cognito, scopes with the name of the resource", typ: none, audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": api, "client_id": "platform", "sub": "ana", "token_use": "access", "scope": api + "/graph:read " + api + "/plan:generate", "tenant_id": "school"}, want: "scope missing"},
		{name: "Cognito, program", typ: none, audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"client_id": "platform", "sub": "platform", "token_use": "access", "scope": line, "tenant_id": "school"}, want: "audience"},
		{name: "Cognito, ID token", typ: none, audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": "platform", "sub": "ana", "token_use": "id", "tenant_id": "school"}, want: "audience"},
		{name: "Keycloak, type not changed", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": []string{api, "account"}, "azp": "platform", "sub": "ana", "typ": "Bearer", "scope": "profile " + line + " email", "tenant_id": "school"}, want: "accepted"},
		{name: "Keycloak, ID token that names the service", typ: "JWT", audience: api, tenant: "tenant_id", scope: "groups", claims: claims{"aud": []string{"web", api}, "azp": "web", "sub": "ana", "typ": "ID", "groups": list, "tenant_id": "school"}, want: "client"},
		{name: "Keycloak, refresh token", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": issuer, "azp": "web", "sub": "ana", "typ": "Refresh", "scope": line, "tenant_id": "school"}, signer: refresh, want: "algorithm"},
		{name: "logout token without its type", typ: "JWT", audience: "web", tenant: "tenant_id", scope: "scope", claims: claims{"aud": "web", "sub": "ana", "sid": "s", "events": claims{"backchannel-logout": claims{}}, "tenant_id": "school"}, want: "client"},
		{name: "logout token", typ: "logout+jwt", audience: "web", tenant: "tenant_id", scope: "scope", claims: claims{"aud": "web", "sub": "ana", "events": claims{}}, want: "type"},
		{name: "grant for another authorization server", typ: "oauth-id-jag+jwt", audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": api, "client_id": "platform", "sub": "ana", "scope": line, "tenant_id": "school"}, want: "type"},
		{name: "token for another API", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": "https://other.example", "client_id": "platform", "sub": "ana", "scope": line, "tenant_id": "school"}, want: "audience"},
		{name: "authentik", typ: "JWT", audience: "web", tenant: "tenant_id", scope: "scope", claims: claims{"aud": "web", "azp": "web", "uid": "u", "sub": "ana", "scope": line, "tenant_id": "school"}, want: "client"},
		{name: "Zitadel", typ: "JWT", audience: "299", tenant: "tenant_id", scope: "scope", claims: claims{"aud": []string{"301@project", "299"}, "client_id": "301@project", "sub": "ana", "scope": line, "tenant_id": "school"}, want: "client"},
		{name: "FusionAuth", typ: "JWT", audience: "application", tenant: "tid", scope: "scope", claims: claims{"aud": "application", "applicationId": "application", "sub": "ana", "scope": line, "tid": "school"}, want: "client"},
		{name: "Google, ID token for a server", typ: "JWT", audience: "server", tenant: "hd", scope: "scope", claims: claims{"aud": "server", "azp": "android", "sub": "1100", "hd": "school.example"}, want: "scope missing"},
		{name: "GitHub, token of a workflow", typ: "JWT", audience: api, tenant: "repository_owner", scope: "scope", claims: claims{"aud": api, "sub": "repo:o/r:ref:refs/heads/main", "repository_owner": "somebody"}, want: "client"},
		{name: "Kubernetes, service account", typ: none, audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": []string{api}, "sub": "system:serviceaccount:a:b"}, want: "client"},
		{name: "Auth0, default profile", typ: "JWT", audience: api, tenant: "tenant_id", scope: "scope", claims: claims{"aud": []string{api, "https://login.example/userinfo"}, "azp": "platform", "sub": "auth0|123456", "scope": "openid " + line, "tenant_id": "school"}, want: "accepted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokenClaims := claims{"iss": issuer, "iat": testTime.Unix() - 5, "nbf": testTime.Unix() - 5, "exp": testTime.Unix() + 300}
			maps.Copy(tokenClaims, tc.claims)
			var token string
			switch {
			case tc.signer != nil:
				token = sign(t, signingKey{signer: tc.signer}, tokenClaims)
			case tc.typ == none:
				token = fixture.sign(t, nil, tokenClaims)
			default:
				token = fixture.sign(t, map[jose.HeaderKey]any{"typ": tc.typ}, tokenClaims)
			}
			config := fixture.config
			config.Audience, config.Claims = tc.audience, ClaimMapping{Tenant: tc.tenant, Scope: tc.scope}
			if got := outcome(t, config, token, "graph:read"); got != "type" {
				t.Errorf("without the setting: %s, want type", got)
			}
			config.AllowUntyped = true
			if got := outcome(t, config, token, "graph:read"); got != tc.want {
				t.Errorf("with the setting: %s, want %s", got, tc.want)
			}
		})
	}
}

// TestVerifyUntypedHeader accepts only a missing type and JWT, and only with the setting.
func TestVerifyUntypedHeader(t *testing.T) {
	fixture := newUntypedFixture(t)
	claims := claimsFor(fixture.config.Issuer)
	claims["client_id"] = "platform"
	type header = map[jose.HeaderKey]any
	for name, tc := range map[string]struct {
		header    header
		off, with string
	}{
		"missing":              {nil, "type", "accepted"},
		"JWT":                  {header{"typ": "JWT"}, "type", "accepted"},
		"lower case":           {header{"typ": "jwt"}, "type", "accepted"},
		"access token":         {header{"typ": "at+jwt"}, "accepted", "accepted"},
		"access token, long":   {header{"typ": "application/at+jwt"}, "accepted", "accepted"},
		"empty":                {header{"typ": ""}, "type", "type"},
		"null":                 {header{"typ": nil}, "type", "type"},
		"number":               {header{"typ": 1}, "type", "type"},
		"list":                 {header{"typ": []string{"JWT"}}, "type", "type"},
		"padded":               {header{"typ": "JWT "}, "type", "type"},
		"long form of JWT":     {header{"typ": "application/jwt"}, "type", "type"},
		"proof of possession":  {header{"typ": "dpop+jwt"}, "type", "type"},
		"security event":       {header{"typ": "secevent+jwt"}, "type", "type"},
		"introspection answer": {header{"typ": "token-introspection+jwt"}, "type", "type"},
		"internal type":        {header{"typ": "application/okta-internal-at+jwt"}, "type", "type"},
	} {
		t.Run(name, func(t *testing.T) {
			token, config := fixture.sign(t, tc.header, claims), fixture.config
			if got := outcome(t, config, token, "graph:read"); got != tc.off {
				t.Errorf("without the setting: %s, want %s", got, tc.off)
			}
			config.AllowUntyped = true
			if got := outcome(t, config, token, "graph:read"); got != tc.with {
				t.Errorf("with the setting: %s, want %s", got, tc.with)
			}
		})
	}
	_, rest, _ := strings.Cut(fixture.sign(t, nil, claims), ".")
	twice := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","kid":"current","typ":"JWT","typ":"at+jwt"}`)) + "." + rest
	config := fixture.config
	config.AllowUntyped = true
	if got := outcome(t, config, twice, "graph:read"); got != "format" {
		t.Errorf("type given twice: %s, want format", got)
	}
}

// TestVerifyUntypedClient covers the names of the client, which tell an access token
// from an ID token. A token with the type at+jwt does not need them.
func TestVerifyUntypedClient(t *testing.T) {
	fixture := newUntypedFixture(t)
	config := fixture.config
	config.AllowUntyped = true
	for name, tc := range map[string]struct {
		claims map[string]any
		want   string
	}{
		"none":                         {nil, "client"},
		"client_id":                    {map[string]any{"client_id": "platform"}, "accepted"},
		"azp":                          {map[string]any{"azp": "platform"}, "accepted"},
		"appid":                        {map[string]any{"appid": "platform"}, "accepted"},
		"cid":                          {map[string]any{"cid": "platform"}, "accepted"},
		"two names":                    {map[string]any{"client_id": "platform", "azp": "platform"}, "accepted"},
		"list":                         {map[string]any{"client_id": []string{"platform"}}, "client"},
		"number":                       {map[string]any{"client_id": 7}, "client"},
		"null":                         {map[string]any{"client_id": nil}, "client"},
		"empty":                        {map[string]any{"client_id": ""}, "client"},
		"one of two is malformed":      {map[string]any{"client_id": "platform", "azp": nil}, "client"},
		"the audience":                 {map[string]any{"client_id": testAudience}, "client"},
		"one of two is the audience":   {map[string]any{"client_id": testAudience, "azp": "other"}, "client"},
		"the second is the audience":   {map[string]any{"client_id": "other", "azp": testAudience}, "client"},
		"in the list of audiences":     {map[string]any{"cid": "platform", "aud": []string{testAudience, "platform"}}, "client"},
		"not in the list of audiences": {map[string]any{"cid": "platform", "aud": []string{testAudience, "other"}}, "accepted"},
	} {
		t.Run(name, func(t *testing.T) {
			claims := claimsFor(config.Issuer)
			maps.Copy(claims, tc.claims)
			if got := outcome(t, config, fixture.sign(t, nil, claims), "graph:read"); got != tc.want {
				t.Errorf("untyped: %s, want %s", got, tc.want)
			}
			if got := outcome(t, config, sign(t, fixture.key, claims), "graph:read"); got != "accepted" {
				t.Errorf("at+jwt: %s, want accepted", got)
			}
		})
	}
}

// TestVerifyScopeList expects the rules of the string form for a list of scopes.
func TestVerifyScopeList(t *testing.T) {
	fixture := newUntypedFixture(t)
	limit := makeClients(maxScopes)
	for name, tc := range map[string]struct {
		scopes any
		want   string
	}{
		"two":                 {[]string{"plan:read", "graph:read"}, "accepted"},
		"32":                  {append([]string{"graph:read"}, limit[1:]...), "accepted"},
		"33":                  {append([]string{"graph:read"}, limit...), "scope"},
		"33 in a string":      {"graph:read " + strings.Join(limit, " "), "scope"},
		"empty list":          {[]string{}, "scope missing"},
		"another scope":       {[]string{"graph:read:all"}, "scope missing"},
		"space in an entry":   {[]string{"plan:read graph:read"}, "scope"},
		"empty entry":         {[]string{"graph:read", ""}, "scope"},
		"given twice":         {[]string{"graph:read", "graph:read"}, "scope"},
		"number in the list":  {[]any{"graph:read", 1}, "scope"},
		"null in the list":    {[]any{"graph:read", nil}, "scope"},
		"list in the list":    {[]any{"graph:read", []string{"plan:read"}}, "scope"},
		"quote in an entry":   {[]string{"graph:read", `a"b`}, "scope"},
		"over 128 characters": {[]string{"graph:read", strings.Repeat("s", 129)}, "scope"},
		"object":              {map[string]string{"graph:read": "graph:read"}, "scope"},
	} {
		t.Run(name, func(t *testing.T) {
			claims := claimsFor(fixture.config.Issuer)
			claims["scope"] = tc.scopes
			if got := outcome(t, fixture.config, sign(t, fixture.key, claims), "graph:read"); got != tc.want {
				t.Errorf("%s, want %s", got, tc.want)
			}
		})
	}
	claims := claimsFor(fixture.config.Issuer)
	claims["scope"] = []string{"plan:read", "graph:read"}
	verifier, _ := fixtureVerifier(t, fixture.config)
	principal, err := verifier.Verify(t.Context(), sign(t, fixture.key, claims))
	if err != nil {
		t.Fatal(err)
	}
	if !principal.HasScope("plan:read") || !principal.HasScope("graph:read") || principal.HasScope("plan:read graph:read") {
		t.Error("the principal does not have exactly the scopes of the list")
	}
}
