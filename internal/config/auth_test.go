package config

import (
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
)

func TestLoadHTTPAuth(t *testing.T) {
	shared := strings.Repeat("s", 32)
	previous := strings.Repeat("p", 32)
	verified := map[string]string{
		"AXIOM_AUTH_MODE":     "verified",
		"AXIOM_AUTH_ISSUER":   "https://issuer.example/tenant",
		"AXIOM_AUTH_AUDIENCE": "https://api.example",
		"AXIOM_AUTH_JWKS_URL": "https://issuer.example/keys",
	}
	for _, tc := range []struct {
		name string
		base map[string]string
		set  map[string]string
		want string
	}{
		{name: "default shared", set: map[string]string{"AXIOM_INTERNAL_TOKEN": shared}},
		{name: "explicit shared and rotation", set: map[string]string{"AXIOM_AUTH_MODE": "shared", "AXIOM_INTERNAL_TOKEN": shared, "AXIOM_INTERNAL_TOKEN_PREVIOUS": previous}},
		{name: "legacy disabled", set: map[string]string{"AXIOM_AUTH_DISABLED": "true"}},
		{name: "unknown mode", set: map[string]string{"AXIOM_AUTH_MODE": "unknown", "AXIOM_INTERNAL_TOKEN": shared}, want: "AXIOM_AUTH_MODE"},
		{name: "shared without token", set: map[string]string{"AXIOM_AUTH_MODE": "shared"}, want: "AXIOM_INTERNAL_TOKEN"},
		{name: "shared with disabled", set: map[string]string{"AXIOM_AUTH_MODE": "shared", "AXIOM_AUTH_DISABLED": "true"}, want: "AXIOM_AUTH_DISABLED"},
		{name: "verified", base: verified},
		{name: "verified with explicit false", base: verified, set: map[string]string{"AXIOM_AUTH_DISABLED": "false"}},
		{name: "verified with disabled", base: verified, set: map[string]string{"AXIOM_AUTH_DISABLED": "true"}, want: "AXIOM_AUTH_DISABLED"},
		{name: "verified with current token", base: verified, set: map[string]string{"AXIOM_INTERNAL_TOKEN": shared}, want: "AXIOM_INTERNAL_TOKEN"},
		{name: "verified with previous token", base: verified, set: map[string]string{"AXIOM_INTERNAL_TOKEN_PREVIOUS": previous}, want: "AXIOM_INTERNAL_TOKEN_PREVIOUS"},
		{name: "missing issuer", base: verified, set: map[string]string{"AXIOM_AUTH_ISSUER": ""}, want: "AXIOM_AUTH_ISSUER"},
		{name: "missing audience", base: verified, set: map[string]string{"AXIOM_AUTH_AUDIENCE": ""}, want: "AXIOM_AUTH_AUDIENCE"},
		{name: "missing key endpoint", base: verified, set: map[string]string{"AXIOM_AUTH_JWKS_URL": ""}, want: "AXIOM_AUTH_JWKS_URL"},
		{name: "insecure issuer", base: verified, set: map[string]string{"AXIOM_AUTH_ISSUER": "http://issuer.example"}, want: "AXIOM_AUTH_ISSUER must be an https URL of at most 1024 visible ASCII characters, without credentials, query or fragment"},
		{name: "issuer with query", base: verified, set: map[string]string{"AXIOM_AUTH_ISSUER": "https://issuer.example?tenant=1"}, want: "AXIOM_AUTH_ISSUER must be an https URL of at most 1024 visible ASCII characters, without credentials, query or fragment"},
		{name: "oversized issuer", base: verified, set: map[string]string{"AXIOM_AUTH_ISSUER": "https://issuer.example/" + strings.Repeat("a", 1024)}, want: "AXIOM_AUTH_ISSUER must be an https URL of at most 1024 visible ASCII characters, without credentials, query or fragment"},
		{name: "non-ASCII issuer", base: verified, set: map[string]string{"AXIOM_AUTH_ISSUER": "https://bücher.example/tenant"}, want: "AXIOM_AUTH_ISSUER must be an https URL of at most 1024 visible ASCII characters, without credentials, query or fragment"},
		{name: "insecure key endpoint", base: verified, set: map[string]string{"AXIOM_AUTH_JWKS_URL": "http://issuer.example/keys"}, want: "AXIOM_AUTH_JWKS_URL must be an https URL of at most 1024 visible ASCII characters, without credentials or fragment"},
		{name: "key endpoint with fragment", base: verified, set: map[string]string{"AXIOM_AUTH_JWKS_URL": "https://issuer.example/keys#k"}, want: "AXIOM_AUTH_JWKS_URL must be an https URL of at most 1024 visible ASCII characters, without credentials or fragment"},
		{name: "invalid audience", base: verified, set: map[string]string{"AXIOM_AUTH_AUDIENCE": "https://api.example with space"}, want: "AXIOM_AUTH_AUDIENCE must be 1 to 1024 visible ASCII characters"},
		{name: "allowed algorithms", base: verified, set: map[string]string{"AXIOM_AUTH_ALGORITHMS": "RS256, ES256"}},
		{name: "explicit ES256", base: verified, set: map[string]string{"AXIOM_AUTH_ALGORITHMS": "ES256"}},
		{name: "unsupported algorithm", base: verified, set: map[string]string{"AXIOM_AUTH_ALGORITHMS": "RS256,HS256"}, want: "AXIOM_AUTH_ALGORITHMS must list RS256, ES256 or both, each once"},
		{name: "duplicate algorithm", base: verified, set: map[string]string{"AXIOM_AUTH_ALGORITHMS": "RS256,RS256"}, want: "AXIOM_AUTH_ALGORITHMS must list RS256, ES256 or both, each once"},
		{name: "empty algorithm entry", base: verified, set: map[string]string{"AXIOM_AUTH_ALGORITHMS": "RS256,"}, want: "AXIOM_AUTH_ALGORITHMS must list RS256, ES256 or both, each once"},
		{name: "custom claims and registered clients", base: verified, set: map[string]string{
			"AXIOM_AUTH_TENANT_CLAIM": "org", "AXIOM_AUTH_SCOPE_CLAIM": "permissions",
			"AXIOM_AUTH_CLIENT_ID_CLAIM": "client_id", "AXIOM_AUTH_REGISTERED_CLIENTS": "one,two",
		}},
		{name: "untyped tokens allowed", base: verified, set: map[string]string{"AXIOM_AUTH_ALLOW_UNTYPED_TOKENS": "true"}},
		{name: "untyped tokens neither allowed nor refused", base: verified, set: map[string]string{"AXIOM_AUTH_ALLOW_UNTYPED_TOKENS": "yes"}, want: "AXIOM_AUTH_ALLOW_UNTYPED_TOKENS must be true or false"},
		{name: "overlapping tenant and scope", base: verified, set: map[string]string{"AXIOM_AUTH_SCOPE_CLAIM": "tenant_id"}, want: "AXIOM_AUTH_TENANT_CLAIM, AXIOM_AUTH_SCOPE_CLAIM and AXIOM_AUTH_CLIENT_ID_CLAIM must be different names (defaults: tenant_id for the tenant, scope for the scope) of 1 to 128 visible ASCII characters, and none of iss, aud, exp, nbf, iat, sub, jti, cnf"},
		{name: "reserved subject claim", base: verified, set: map[string]string{"AXIOM_AUTH_TENANT_CLAIM": "sub"}, want: "AXIOM_AUTH_TENANT_CLAIM, AXIOM_AUTH_SCOPE_CLAIM and AXIOM_AUTH_CLIENT_ID_CLAIM must be different names (defaults: tenant_id for the tenant, scope for the scope) of 1 to 128 visible ASCII characters, and none of iss, aud, exp, nbf, iat, sub, jti, cnf"},
		{name: "malformed claim", base: verified, set: map[string]string{"AXIOM_AUTH_TENANT_CLAIM": "tenant id"}, want: "AXIOM_AUTH_TENANT_CLAIM, AXIOM_AUTH_SCOPE_CLAIM and AXIOM_AUTH_CLIENT_ID_CLAIM must be different names (defaults: tenant_id for the tenant, scope for the scope) of 1 to 128 visible ASCII characters, and none of iss, aud, exp, nbf, iat, sub, jti, cnf"},
		{name: "missing clients", base: verified, set: map[string]string{"AXIOM_AUTH_CLIENT_ID_CLAIM": "client_id"}, want: "AXIOM_AUTH_CLIENT_ID_CLAIM and AXIOM_AUTH_REGISTERED_CLIENTS must be set together"},
		{name: "missing client claim", base: verified, set: map[string]string{"AXIOM_AUTH_REGISTERED_CLIENTS": "one"}, want: "AXIOM_AUTH_CLIENT_ID_CLAIM and AXIOM_AUTH_REGISTERED_CLIENTS must be set together"},
		{name: "too many clients without client claim", base: verified, set: map[string]string{"AXIOM_AUTH_REGISTERED_CLIENTS": numberedClients(257)}, want: "AXIOM_AUTH_CLIENT_ID_CLAIM and AXIOM_AUTH_REGISTERED_CLIENTS must be set together"},
		{name: "duplicate clients", base: verified, set: map[string]string{"AXIOM_AUTH_CLIENT_ID_CLAIM": "client_id", "AXIOM_AUTH_REGISTERED_CLIENTS": "one,one"}, want: "AXIOM_AUTH_REGISTERED_CLIENTS must list at most 256 different client IDs of 1 to 128 visible ASCII characters"},
		{name: "invalid client", base: verified, set: map[string]string{"AXIOM_AUTH_CLIENT_ID_CLAIM": "client_id", "AXIOM_AUTH_REGISTERED_CLIENTS": "one,"}, want: "AXIOM_AUTH_REGISTERED_CLIENTS must list at most 256 different client IDs of 1 to 128 visible ASCII characters"},
		{name: "too many clients", base: verified, set: map[string]string{"AXIOM_AUTH_CLIENT_ID_CLAIM": "client_id", "AXIOM_AUTH_REGISTERED_CLIENTS": numberedClients(257)}, want: "AXIOM_AUTH_REGISTERED_CLIENTS must list at most 256 different client IDs of 1 to 128 visible ASCII characters"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := make(map[string]string)
			maps.Copy(env, tc.base)
			maps.Copy(env, tc.set)
			_, err := Load(func(key string) string { return env[key] })
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error=%v, want %q", err, tc.want)
			}
		})
	}
}

func TestLoadHTTPAuthRejectsStrayVerifierSettings(t *testing.T) {
	for _, key := range []string{
		"AXIOM_AUTH_ISSUER", "AXIOM_AUTH_AUDIENCE", "AXIOM_AUTH_JWKS_URL", "AXIOM_AUTH_ALGORITHMS",
		"AXIOM_AUTH_TENANT_CLAIM", "AXIOM_AUTH_SCOPE_CLAIM", "AXIOM_AUTH_CLIENT_ID_CLAIM", "AXIOM_AUTH_REGISTERED_CLIENTS",
		"AXIOM_AUTH_ALLOW_UNTYPED_TOKENS",
	} {
		t.Run(key, func(t *testing.T) {
			for _, base := range []map[string]string{
				{"AXIOM_INTERNAL_TOKEN": strings.Repeat("s", 32)},
				{"AXIOM_AUTH_MODE": "shared", "AXIOM_INTERNAL_TOKEN": strings.Repeat("s", 32)},
				{"AXIOM_AUTH_DISABLED": "true"},
			} {
				env := maps.Clone(base)
				env[key] = "stray"
				_, err := Load(func(key string) string { return env[key] })
				if err == nil || !strings.Contains(err.Error(), key) {
					t.Errorf("error=%v, want %s", err, key)
				}
			}
		})
	}
}

// TestLoadUntypedTokens covers both verifiers: the one of the HTTP API and the one that
// mcp-http builds for its own audience.
func TestLoadUntypedTokens(t *testing.T) {
	for value, want := range map[string]bool{"": false, "false": false, "true": true} {
		env := mcpHTTPEnv(t)
		env["AXIOM_AUTH_ALLOW_UNTYPED_TOKENS"] = value
		cfg, remote, err := loadMCPHTTP(env)
		if err != nil {
			t.Fatal(err)
		}
		if api, mcp := cfg.VerifiedAuth.AllowsUntyped(), remote.Verifier.AllowsUntyped(); api != want || mcp != want {
			t.Errorf("%q: HTTP API %t and mcp-http %t, want %t", value, api, mcp, want)
		}
	}
}

func TestLoadHTTPAuthErrorsOmitSettingValues(t *testing.T) {
	verified := map[string]string{
		"AXIOM_AUTH_MODE":     "verified",
		"AXIOM_AUTH_ISSUER":   "https://issuer.example/tenant",
		"AXIOM_AUTH_AUDIENCE": "https://api.example",
		"AXIOM_AUTH_JWKS_URL": "https://issuer.example/keys",
	}
	for _, tc := range []struct {
		name   string
		set    map[string]string
		canary string
		want   string
	}{
		{
			name:   "issuer",
			set:    map[string]string{"AXIOM_AUTH_ISSUER": "http://canary-issuer-value.example/tenant"},
			canary: "canary-issuer-value",
			want:   "AXIOM_AUTH_ISSUER must be an https URL of at most 1024 visible ASCII characters, without credentials, query or fragment",
		},
		{
			name:   "jwks url",
			set:    map[string]string{"AXIOM_AUTH_JWKS_URL": "https://canary-jwks-user@issuer.example/keys"},
			canary: "canary-jwks-user",
			want:   "AXIOM_AUTH_JWKS_URL must be an https URL of at most 1024 visible ASCII characters, without credentials or fragment",
		},
		{
			name:   "audience",
			set:    map[string]string{"AXIOM_AUTH_AUDIENCE": "canary-audience-value with space"},
			canary: "canary-audience-value",
			want:   "AXIOM_AUTH_AUDIENCE must be 1 to 1024 visible ASCII characters",
		},
		{
			name:   "algorithms",
			set:    map[string]string{"AXIOM_AUTH_ALGORITHMS": "CANARY_ALG"},
			canary: "CANARY_ALG",
			want:   "AXIOM_AUTH_ALGORITHMS must list RS256, ES256 or both, each once",
		},
		{
			name:   "tenant claim",
			set:    map[string]string{"AXIOM_AUTH_TENANT_CLAIM": "canary tenant claim"},
			canary: "canary",
			want:   "AXIOM_AUTH_TENANT_CLAIM, AXIOM_AUTH_SCOPE_CLAIM and AXIOM_AUTH_CLIENT_ID_CLAIM must be different names (defaults: tenant_id for the tenant, scope for the scope) of 1 to 128 visible ASCII characters, and none of iss, aud, exp, nbf, iat, sub, jti, cnf",
		},
		{
			name:   "scope claim",
			set:    map[string]string{"AXIOM_AUTH_SCOPE_CLAIM": "canary scope claim"},
			canary: "canary",
			want:   "AXIOM_AUTH_TENANT_CLAIM, AXIOM_AUTH_SCOPE_CLAIM and AXIOM_AUTH_CLIENT_ID_CLAIM must be different names (defaults: tenant_id for the tenant, scope for the scope) of 1 to 128 visible ASCII characters, and none of iss, aud, exp, nbf, iat, sub, jti, cnf",
		},
		{
			name:   "client id claim without clients",
			set:    map[string]string{"AXIOM_AUTH_CLIENT_ID_CLAIM": "canary-client-claim"},
			canary: "canary-client-claim",
			want:   "AXIOM_AUTH_CLIENT_ID_CLAIM and AXIOM_AUTH_REGISTERED_CLIENTS must be set together",
		},
		{
			name:   "registered clients without claim",
			set:    map[string]string{"AXIOM_AUTH_REGISTERED_CLIENTS": "canary-client-id"},
			canary: "canary-client-id",
			want:   "AXIOM_AUTH_CLIENT_ID_CLAIM and AXIOM_AUTH_REGISTERED_CLIENTS must be set together",
		},
		{
			name:   "registered clients invalid",
			set:    map[string]string{"AXIOM_AUTH_CLIENT_ID_CLAIM": "client_id", "AXIOM_AUTH_REGISTERED_CLIENTS": "canary-client-id,canary-client-id"},
			canary: "canary-client-id",
			want:   "AXIOM_AUTH_REGISTERED_CLIENTS must list at most 256 different client IDs of 1 to 128 visible ASCII characters",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := maps.Clone(verified)
			maps.Copy(env, tc.set)
			_, err := Load(func(key string) string { return env[key] })
			if err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), tc.canary) {
				t.Fatalf("error %q leaked value %q", err.Error(), tc.canary)
			}
		})
	}
}

func TestVerifiedAuthErrorFallback(t *testing.T) {
	inner := errors.New("auth: invalid key refresh limits or clock skew")
	err := verifiedAuthError(inner)
	if err == nil || !errors.Is(err, inner) || err.Error() != "AXIOM_AUTH_MODE=verified: "+inner.Error() {
		t.Fatalf("error = %v, want wrapped fallback with AXIOM_AUTH_MODE=verified: prefix", err)
	}
}

func numberedClients(count int) string {
	clients := make([]string, count)
	for i := range count {
		clients[i] = fmt.Sprintf("client-%d", i)
	}
	return strings.Join(clients, ",")
}
