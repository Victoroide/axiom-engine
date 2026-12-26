package llm

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// converseReply is an answer of Bedrock with one text.
func converseReply(text string) string {
	return fmt.Sprintf(`{"output":{"message":{"role":"assistant","content":[{"text":%q}]}},"stopReason":"end_turn"}`, text)
}

const (
	awsAccount   = "123456789012"
	awsRequestID = "0f8fad5b-d9cb-469f-a165-70867728950e"
)

var awsSigner = regexp.MustCompile(`Credential=([^/]+)/[0-9]+/([^/]+)/`)

// awsServer answers for Bedrock, STS, a container and the instance metadata, and
// refuses every other address, for which it is the proxy.
type awsServer struct {
	*httptest.Server
	mu    sync.Mutex
	calls []string
	reply http.HandlerFunc
}

// newAWSServer removes all AWS settings of the environment and leads every service to the server.
func newAWSServer(t *testing.T) *awsServer {
	t.Helper()
	isolateRegionFixtures(t)
	s := &awsServer{reply: func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, converseReply("fine"))
	}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serve(t, w, r) }))
	t.Cleanup(s.Close)
	clearProxies(t)
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(name, s.URL)
	}
	for _, name := range []string{"AWS_ENDPOINT_URL_BEDROCK_RUNTIME", "AWS_ENDPOINT_URL_STS", "AWS_EC2_METADATA_SERVICE_ENDPOINT"} {
		t.Setenv(name, s.URL)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	return s
}

func (s *awsServer) serve(t *testing.T, w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	signer := "nobody"
	if found := awsSigner.FindStringSubmatch(r.Header.Get("Authorization")); found != nil {
		signer = found[1] + "@" + found[2]
	}
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	keys := func(id string) string {
		return fmt.Sprintf(`{"Code":"Success","Type":"AWS-HMAC","AccessKeyId":%q,"SecretAccessKey":"s","Token":"t","Expiration":%q}`, id, expires)
	}
	var call, answer string
	switch path := r.URL.Path; {
	case r.Method == http.MethodConnect || r.URL.IsAbs():
		t.Errorf("a request left for %s", r.Host)
		w.WriteHeader(http.StatusForbidden)
		return
	case strings.HasSuffix(path, "/converse"):
		s.record("bedrock " + signer)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Amzn-Requestid", awsRequestID)
		s.reply(w, r)
		return
	case path == "/latest/api/token":
		w.Header().Set("X-Aws-Ec2-Metadata-Token-Ttl-Seconds", "21600")
		call, answer = "token", "local-token"
	case path == "/latest/dynamic/instance-identity/document":
		call, answer = "document", `{"region":"us-east-2"}`
	case strings.HasPrefix(path, "/latest/meta-data/iam/security-credentials") && strings.HasSuffix(path, "/planner"):
		call, answer = "keys", keys("INSTANCE")
	case strings.HasPrefix(path, "/latest/meta-data/iam/security-credentials"):
		call, answer = "role", "planner"
	case path == "/container":
		call, answer = "container", keys("CONTAINER")
	case path == "/" && strings.Contains(string(body), "Action=Assume"):
		form, _ := url.ParseQuery(string(body))
		action := form.Get("Action")
		w.Header().Set("Content-Type", "text/xml")
		call = action + " " + signer
		answer = fmt.Sprintf(`<%[1]sResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><%[1]sResult><Credentials><AccessKeyId>ROLE</AccessKeyId><SecretAccessKey>s</SecretAccessKey><SessionToken>t</SessionToken><Expiration>%[2]s</Expiration></Credentials></%[1]sResult></%[1]sResponse>`, action, expires)
	default:
		t.Errorf("unexpected request: %s %s", r.Method, path)
		http.NotFound(w, r)
		return
	}
	s.record(call)
	_, _ = io.WriteString(w, answer)
}

func (s *awsServer) record(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, call)
}

func (s *awsServer) seen() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.calls, ", ")
}

// withKeys sets a region and the keys of the user ENV.
func (s *awsServer) withKeys(t *testing.T, attempts string) *bedrock {
	t.Helper()
	for name, value := range map[string]string{"AWS_REGION": "eu-west-1", "AWS_ACCESS_KEY_ID": "ENV", "AWS_SECRET_ACCESS_KEY": "s", "AWS_MAX_ATTEMPTS": attempts} {
		t.Setenv(name, value)
	}
	return newBedrock(config.LLM{Provider: "aws-bedrock", Model: fixtureModel})
}

func TestBedrockFindsCredentialsAndRegion(t *testing.T) {
	const (
		fileKeys = "aws_access_key_id = FILE\naws_secret_access_key = s\n"
		role     = "role_arn = arn:aws:iam::" + awsAccount + ":role/planner\n"
		west     = "region = us-west-2\n"
		envKeys  = "AWS_ACCESS_KEY_ID=ENV AWS_SECRET_ACCESS_KEY=s "
		region   = "AWS_REGION=eu-west-1 "
		instance = "AWS_EC2_METADATA_DISABLED=false "
		web      = "AWS_WEB_IDENTITY_TOKEN_FILE=TOKEN AWS_ROLE_ARN=arn:aws:iam::" + awsAccount + ":role/web "
		box      = "AWS_CONTAINER_CREDENTIALS_FULL_URI=SERVER/container "
		local    = "AWS_PROFILE=local "
	)
	noKeys, noRegion := service.ReasonCredentials, service.ReasonConnection
	for _, tc := range []struct{ name, env, file, calls, reason string }{
		{"variables", envKeys + region + instance, "[default]\n" + fileKeys, "bedrock ENV@eu-west-1", ""},
		{"variables and a missing profile", envKeys + region + "AWS_PROFILE=absent", "", "bedrock ENV@eu-west-1", ""},
		{"a missing profile", region + instance + "AWS_PROFILE=absent", "[default]\n" + fileKeys, "", noKeys},
		{"one key variable", region + "AWS_ACCESS_KEY_ID=ENV", "[default]\n" + fileKeys, "", noKeys},
		{"default profile", "", "[default]\n" + west + fileKeys, "bedrock FILE@us-west-2", ""},
		{"default profile with the long name", "", "[profile default]\n" + west + fileKeys, "bedrock FILE@us-west-2", ""},
		{"empty profile variable", "AWS_PROFILE= ", "[default]\n" + west + fileKeys, "bedrock FILE@us-west-2", ""},
		{"another default profile", "AWS_DEFAULT_PROFILE=local", "[default]\n" + west + fileKeys + "[profile local]\nregion = us-west-1\n", "bedrock FILE@us-west-2", ""},
		{"a profile without a region", local, "[default]\n" + west + "[profile local]\n" + fileKeys, "", noRegion},
		{"region of the instance", local + instance, "[profile local]\n" + fileKeys, "token, document, bedrock FILE@us-east-2", ""},
		{"web identity", region + web, "", "AssumeRoleWithWebIdentity nobody, bedrock ROLE@eu-west-1", ""},
		{"web identity and a profile with keys", region + web, "[default]\n" + fileKeys, "bedrock FILE@eu-west-1", ""},
		{"web identity and a profile with a region", web + box, "[default]\n" + west, "AssumeRoleWithWebIdentity nobody, bedrock ROLE@us-west-2", ""},
		{"container", region + box + instance, "", "container, bedrock CONTAINER@eu-west-1", ""},
		{"container and a profile with keys", region + box, "[default]\n" + fileKeys, "bedrock FILE@eu-west-1", ""},
		{"instance", region + instance, "", "token, role, keys, bedrock INSTANCE@eu-west-1", ""},
		{"instance and its region", instance, "", "token, document, role, keys, bedrock INSTANCE@us-east-2", ""},
		{"role of another profile", local, "[default]\n" + fileKeys + "[profile local]\nsource_profile = default\n" + west + role, "AssumeRole FILE@us-west-2, bedrock ROLE@us-west-2", ""},
		{"role in the region of the instance", local + instance, "[default]\n" + fileKeys + "[profile local]\nsource_profile = default\n" + role, "token, document, AssumeRole FILE@us-east-2, bedrock ROLE@us-east-2", ""},
		{"web identity in the region of the instance", web + instance, "", "token, document, AssumeRoleWithWebIdentity nobody, bedrock ROLE@us-east-2", ""},
		{"role with a missing source", envKeys + local, "[profile local]\nsource_profile = absent\n" + west + role, "", noKeys},
		{"role of a container", local + box, "[profile local]\ncredential_source = EcsContainer\n" + west + role, "container, AssumeRole CONTAINER@us-west-2, bedrock ROLE@us-west-2", ""},
		{"process", "", "[default]\n" + west + `credential_process = echo '{"Version":1,"AccessKeyId":"PROCESS","SecretAccessKey":"s"}'`, "bedrock PROCESS@us-west-2", ""},
		{"role of a process", local, "[profile base]\n" + `credential_process = echo '{"Version":1,"AccessKeyId":"PROCESS","SecretAccessKey":"s"}'` + "\n[profile local]\nsource_profile = base\n" + west + role, "AssumeRole PROCESS@us-west-2, bedrock ROLE@us-west-2", ""},
		{"process that fails", instance, "[default]\n" + west + "credential_process = false\n", "", noKeys},
		{"no region", envKeys, "", "", noRegion},
		{"no credentials", region, "", "", noKeys},
		{"nothing", "", "", "", noKeys},
		{"another scheme than the signature", envKeys + region + "AWS_AUTH_SCHEME_PREFERENCE=httpBearerAuth", "", "bedrock ENV@eu-west-1", ""},
		{"automatic defaults", envKeys + region + instance + "AWS_DEFAULTS_MODE=auto", "", "bedrock ENV@eu-west-1", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAWSServer(t)
			dir := t.TempDir()
			token, file := filepath.Join(dir, "token"), filepath.Join(dir, "config")
			for path, text := range map[string]string{token: "web-token", file: tc.file} {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("AWS_CONFIG_FILE", file)
			for setting := range strings.FieldsSeq(strings.NewReplacer("TOKEN ", token+" ", "SERVER", s.URL).Replace(tc.env)) {
				name, value, _ := strings.Cut(setting, "=")
				t.Setenv(name, value)
			}
			_, err := newBedrock(config.LLM{Provider: "aws-bedrock", Model: fixtureModel}).ask(t.Context(), "p")
			if tc.reason != "" {
				wantFailure(t, err, service.ErrUpstreamUnavailable, tc.reason, 0, awsAccount, "absent", "role/planner", dir)
			} else if err != nil {
				t.Error(err)
			}
			if got := s.seen(); got != tc.calls {
				t.Errorf("requests = %q, want %q", got, tc.calls)
			}
		})
	}
}

func TestBedrockClassifiesFailures(t *testing.T) {
	throttled, rejected, down, invalid := service.ErrThrottled, service.ErrUpstreamRejected, service.ErrUpstreamUnavailable, service.ErrInvalidOutput
	private := `{"message":"` + providerText + ` arn:aws:iam::` + awsAccount + `:role/planner connection reset"}`
	for _, tc := range []struct {
		name       string
		status     int
		code, body string
		attempts   int
		class      error
		want       service.UpstreamError
	}{
		{"throttled", 429, "ThrottlingException", private, 2, throttled, service.UpstreamError{Exception: "ThrottlingException"}},
		{"throttled with another status", 400, "ThrottlingException", private, 2, rejected, service.UpstreamError{Exception: "ThrottlingException"}},
		{"name in the body", 429, "", `{"__type":"com.amazon#ThrottlingException"}`, 2, throttled, service.UpstreamError{Exception: "ThrottlingException"}},
		{"model not ready", 429, "ModelNotReadyException", private, 2, throttled, service.UpstreamError{Exception: "ModelNotReadyException"}},
		{"too many without a known name", 429, "Unknown", private, 1, throttled, service.UpstreamError{Status: 429}},
		{"request timeout", 400, "RequestTimeout", private, 2, rejected, service.UpstreamError{Status: 400}},
		{"unavailable", 503, "ServiceUnavailableException", private, 2, down, service.UpstreamError{Exception: "ServiceUnavailableException"}},
		{"gateway", 502, "", `<html>`, 2, down, service.UpstreamError{Status: 502}},
		{"overloaded", 529, "", private, 1, down, service.UpstreamError{Status: 529}},
		{"model timeout", 408, "ModelTimeoutException", private, 1, down, service.UpstreamError{Exception: "ModelTimeoutException"}},
		{"model error", 424, "ModelErrorException", private, 1, rejected, service.UpstreamError{Exception: "ModelErrorException"}},
		{"refused", 403, "AccessDeniedException", private, 1, rejected, service.UpstreamError{Exception: "AccessDeniedException"}},
		{"expired token", 403, "ExpiredTokenException", private, 1, rejected, service.UpstreamError{Status: 403}},
		{"expired token by its older name", 400, "ExpiredToken", private, 1, rejected, service.UpstreamError{Status: 400}},
		{"quota", 400, "ServiceQuotaExceededException", private, 1, rejected, service.UpstreamError{Exception: "ServiceQuotaExceededException"}},
		{"bad request", 400, "", private, 1, rejected, service.UpstreamError{Status: 400}},
		{"redirect", 307, "", private, 1, rejected, service.UpstreamError{Status: 307}},
		{"redirect to a page", 302, "", private, 1, rejected, service.UpstreamError{Status: 302}},
		{"no JSON", 200, "", `<html>`, 1, invalid, service.UpstreamError{Reason: service.ReasonUnreadableReply}},
		{"half of a JSON value", 200, "", `{"output":`, 1, invalid, service.UpstreamError{Reason: service.ReasonUnreadableReply}},
		{"another success", 204, "", "", 1, invalid, service.UpstreamError{Reason: service.ReasonUnreadableReply}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAWSServer(t)
			s.reply = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", s.URL+"/other")
				if tc.code != "" {
					w.Header().Set("X-Amzn-Errortype", tc.code)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}
			_, err := s.withKeys(t, "2").ask(t.Context(), "p")
			wantFailure(t, err, tc.class, tc.want.Reason, tc.want.Status, awsAccount, awsRequestID, "connection reset")
			var failure *service.UpstreamError
			if errors.As(err, &failure) && failure.Exception != tc.want.Exception {
				t.Errorf("exception = %q, want %q", failure.Exception, tc.want.Exception)
			}
			if got := strings.Count(s.seen(), "bedrock"); got != tc.attempts {
				t.Errorf("attempts = %d, want %d", got, tc.attempts)
			}
		})
	}
}

// After throttling, adaptive mode holds back the next calls too, also after the
// settings were read again.
func TestBedrockAdaptiveModeSlowsAllCalls(t *testing.T) {
	for mode, want := range map[string]int{"standard": 2, "adaptive": 1} {
		t.Run(mode, func(t *testing.T) {
			s := newAWSServer(t)
			s.reply = func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Amzn-Errortype", "ThrottlingException")
				w.WriteHeader(http.StatusTooManyRequests)
			}
			b := s.withKeys(t, "1")
			t.Setenv("AWS_RETRY_MODE", mode)
			_, err := b.ask(t.Context(), "p")
			wantFailure(t, err, service.ErrThrottled, "", 0)
			b.now = func() time.Time { return time.Now().Add(2 * settingsAge) }
			ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
			defer cancel()
			if _, err := b.ask(ctx, "p"); err == nil {
				t.Error("the second call has no error")
			}
			if got := strings.Count(s.seen(), "bedrock"); got != want {
				t.Errorf("requests = %d, want %d", got, want)
			}
		})
	}
}

// A request that was sent is not repeated without an answer, but one that broke off is.
func TestBedrockRepeatsBrokenAnswers(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		attempts     int
		class        error
		reason       string
		status       int
	}{
		{"no answer", "", 1, service.ErrUpstreamUnavailable, service.ReasonConnection, 0},
		{"no HTTP", "hello", 1, service.ErrUpstreamUnavailable, service.ReasonConnection, 0},
		{"part of a reply", "HTTP/1.1 200 OK\r\nContent-Length: 5000\r\n\r\n{", 2, service.ErrUpstreamUnavailable, service.ReasonConnection, 0},
		{"part of a failure", "HTTP/1.1 400 Bad Request\r\nContent-Length: 5000\r\n\r\n{", 2, service.ErrUpstreamRejected, "", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAWSServer(t)
			s.reply = func(w http.ResponseWriter, _ *http.Request) {
				conn, _, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = io.WriteString(conn, tc.answer)
				_ = conn.Close()
			}
			_, err := s.withKeys(t, "2").ask(t.Context(), "p")
			wantFailure(t, err, tc.class, tc.reason, tc.status, s.URL)
			if got := strings.Count(s.seen(), "bedrock"); got != tc.attempts {
				t.Errorf("attempts = %d, want %d", got, tc.attempts)
			}
		})
	}
}

func TestBedrockReadsReplies(t *testing.T) {
	const usage = `"usage":{"inputTokens":7,"outputTokens":9,"totalTokens":16}`
	reply := func(content, end string) string {
		return `{"output":{"message":{"role":"assistant","content":[` + content + `]}},"stopReason":"` + end + `",` + usage + `}`
	}
	const reasoning = `{"reasoningContent":{"reasoningText":{"text":"I think","signature":"x"}}}`
	unreadable, unfinished, limit := service.ReasonUnreadableReply, service.ReasonUnfinishedReply, service.ReasonTokenLimit
	for _, tc := range []struct {
		name, body, text string
		input, output    int64
		reason           string
		repeatable       bool
	}{
		{"text", reply(`{"text":"fine"}`, "end_turn"), "fine", 7, 9, "", false},
		{"stop sequence in capitals", reply(`{"text":"fine"}`, "STOP_SEQUENCE"), "fine", 7, 9, "", false},
		{"reasoning around the text", reply(reasoning+`,{"text":"fi"},{"newBlock":{}},{"text":"ne"},`+reasoning, "end_turn"), "fine", 7, 9, "", false},
		{"no tokens", `{"output":{"message":{"content":[{"text":"fine"}]}},"stopReason":"end_turn"}`, "fine", 0, 0, "", false},
		{"negative tokens", strings.ReplaceAll(reply(`{"text":"fine"}`, "end_turn"), ":7", ":-7"), "fine", 0, 9, "", false},
		{"only reasoning", reply(reasoning, "max_tokens"), "", 7, 9, limit, false},
		{"no content", reply("", "content_filtered"), "", 7, 9, unfinished, false},
		{"message without content", `{"output":{"message":{"role":"assistant"}},"stopReason":"end_turn",` + usage + `}`, "", 0, 0, unreadable, false},
		{"no message", `{"stopReason":"end_turn",` + usage + `}`, "", 0, 0, unreadable, false},
		{"cut", reply(`{"text":"fi"}`, "max_tokens"), "fi", 7, 9, limit, true},
		{"cut before the text", reply(`{"text":""}`, "max_tokens"), "", 7, 9, limit, false},
		{"guardrail", reply(`{"text":"Sorry"}`, "guardrail_intervened"), "Sorry", 7, 9, unfinished, false},
		{"no reason", `{"output":{"message":{"content":[{"text":"fine"}]}},` + usage + `}`, "fine", 7, 9, unfinished, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAWSServer(t)
			s.reply = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) }
			got, err := s.withKeys(t, "1").ask(t.Context(), "p")
			if got.text != tc.text || got.input != tc.input || got.output != tc.output {
				t.Errorf("answer = %+v, want %q with %d and %d tokens", got, tc.text, tc.input, tc.output)
			}
			if tc.reason == "" {
				if err != nil {
					t.Error(err)
				}
				return
			}
			wantFailure(t, err, service.ErrInvalidOutput, tc.reason, 0)
			var failure *service.UpstreamError
			if errors.As(err, &failure) && failure.Repeatable != tc.repeatable {
				t.Errorf("repeatable = %t, want %t", failure.Repeatable, tc.repeatable)
			}
		})
	}
}

func TestBedrockLimitsTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		size int
		fits bool
	}{{"longest", maxAnswerBytes, true}, {"too long", maxAnswerBytes + 1, false}} {
		t.Run(tc.name, func(t *testing.T) {
			s := newAWSServer(t)
			empty := converseReply("")
			body := converseReply(strings.Repeat("x", tc.size-len(empty)))
			s.reply = func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, body) }
			reply, err := s.withKeys(t, "1").ask(t.Context(), "p")
			if tc.fits {
				if err != nil || len(reply.text) != tc.size-len(empty) {
					t.Errorf("text of %d bytes, error = %v", len(reply.text), err)
				}
				return
			}
			wantFailure(t, err, service.ErrInvalidOutput, service.ReasonUnreadableReply, 0)
		})
	}
}

func TestBedrockEndsItsConnectionWithTheCall(t *testing.T) {
	for _, tc := range []struct {
		name, scheme, start string
	}{
		{"handshake", "https://", ""},
		{"header", "http://", ""},
		{"body", "http://", "HTTP/1.1 200 OK\r\nContent-Length: 5000\r\n\r\n{"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newAWSServer(t).withKeys(t, "3")
			address, waiting, closed := silentServer(t, tc.scheme == "http://", tc.start)
			t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", tc.scheme+address)
			ctx, cancel := context.WithCancel(t.Context())
			ended := make(chan error, 1)
			go func() {
				_, err := b.ask(ctx, "p")
				ended <- err
			}()
			<-waiting
			time.Sleep(20 * time.Millisecond) // the client waits too
			start := time.Now()
			cancel()
			for range 2 {
				select {
				case err := <-ended:
					wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0, address)
				case <-closed:
				case <-time.After(5 * time.Second):
					t.Fatal("the call or its connection goes on")
				}
			}
			if took := time.Since(start); took > 250*time.Millisecond {
				t.Errorf("the end took %s", took)
			}
		})
	}
}

// The limit for opening a connection covers the handshake, but not the answer.
func TestBedrockLimitsTheStartOfAConnection(t *testing.T) {
	s := newAWSServer(t)
	s.reply = func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(1500 * time.Millisecond)
		_, _ = io.WriteString(w, converseReply("fine"))
	}
	b := s.withKeys(t, "1")
	b.connect = time.Second
	if _, err := b.ask(t.Context(), "p"); err != nil {
		t.Errorf("an answer that takes longer than the start: %v", err)
	}
	address, _, _ := silentServer(t, false, "")
	t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", "https://"+address)
	b = newBedrock(b.cfg)
	b.connect = 100 * time.Millisecond
	start := time.Now()
	_, err := b.ask(t.Context(), "p")
	wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0, address)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("a silent handshake took %s", took)
	}
}

// One call reads the settings while the others wait, each with its own time limit.
func TestBedrockWaitsForSettingsWithItsOwnLimit(t *testing.T) {
	s := newAWSServer(t)
	b := s.withKeys(t, "1")
	b.turn <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_, err := b.ask(ctx, "p")
	wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0)
	<-b.turn
	if _, err := b.ask(t.Context(), "p"); err != nil || s.seen() != "bedrock ENV@eu-west-1" {
		t.Errorf("requests = %q, error = %v", s.seen(), err)
	}
}

// Calls that wait for the same settings fail together, and a later call tries again.
func TestBedrockSharesAFailureOfItsSettings(t *testing.T) {
	metadata := isolateRegionFixtures(t)
	metadata.rejectToken.Store(true)
	clearProxies(t)
	t.Setenv("AWS_ACCESS_KEY_ID", "ENV")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "s")
	b := newBedrock(config.LLM{Provider: "aws-bedrock", Model: fixtureModel})
	ask := func() {
		_, err := b.ask(t.Context(), "p")
		wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0)
	}
	ask()
	once := metadata.calls.Load()
	b.turn <- struct{}{}
	var calls sync.WaitGroup
	for range 4 {
		calls.Go(ask)
	}
	time.Sleep(100 * time.Millisecond) // all of them wait
	<-b.turn
	calls.Wait()
	if got := metadata.calls.Load(); once == 0 || got != 2*once {
		t.Errorf("requests for the region = %d, want %d", got, 2*once)
	}
	ask()
	if got := metadata.calls.Load(); got != 3*once {
		t.Errorf("requests after a later call = %d, want %d", got, 3*once)
	}
}

func TestBedrockLimitFollowsLLMTimeout(t *testing.T) {
	if got := newBedrock(config.LLM{Timeout: time.Minute}).limit; got != time.Minute+limitMargin {
		t.Errorf("limit = %s", got)
	}
	if got := newBedrock(config.LLM{}).limit; got != callLimit {
		t.Errorf("limit without LLM_TIMEOUT = %s", got)
	}
}

// The API key of Bedrock goes only over TLS, here with an authority of the operator.
func TestBedrockSendsItsAPIKeyOverTLS(t *testing.T) {
	seen := make(chan *http.Request, 1)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r
		_, _ = io.WriteString(w, converseReply("fine"))
	}))
	s.EnableHTTP2 = true
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	t.Cleanup(s.Close)
	plain := newAWSServer(t)
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", fixtureKey)
	model := config.LLM{Provider: "aws-bedrock", Model: fixtureModel}
	_, err := newBedrock(model).ask(t.Context(), "p")
	wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonConnection, 0)
	if plain.seen() != "" {
		t.Errorf("requests without TLS = %q", plain.seen())
	}

	t.Setenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME", s.URL)
	_, err = newBedrock(model).ask(t.Context(), "p")
	wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonTLS, 0, s.URL)
	authority := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(authority, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CA_BUNDLE", authority)
	if _, err = newBedrock(model).ask(t.Context(), "p"); err != nil {
		t.Fatal(err)
	}
	if r := <-seen; r.Header.Get("Authorization") != "Bearer "+fixtureKey {
		t.Errorf("Authorization = %q", r.Header.Get("Authorization"))
	}
}

// Without the profile in AWS_PROFILE, the other variables still count.
func TestBedrockKeepsItsAddressWithoutTheProfile(t *testing.T) {
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, converseReply("fine"))
	}))
	t.Cleanup(model.Close)
	b := newAWSServer(t).withKeys(t, "1")
	if err := os.Unsetenv("AWS_ENDPOINT_URL_BEDROCK_RUNTIME"); err != nil {
		t.Fatal(err)
	}
	authority := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(authority, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"AWS_PROFILE": "absent", "AWS_ENDPOINT_URL": model.URL, "AWS_CA_BUNDLE": authority} {
		t.Setenv(name, value)
	}
	if _, err := b.ask(t.Context(), "p"); err != nil {
		t.Error(err)
	}
}

func TestBedrockNeedsTheAuthoritiesOfItsFile(t *testing.T) {
	s := newAWSServer(t)
	b := s.withKeys(t, "1")
	empty := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(empty, []byte("no certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{empty, empty + ".absent"} {
		t.Setenv("AWS_CA_BUNDLE", file)
		_, err := b.ask(t.Context(), "p")
		wantFailure(t, err, service.ErrUpstreamUnavailable, service.ReasonTLS, 0, empty)
	}
	if s.seen() != "" {
		t.Errorf("requests = %q", s.seen())
	}
}

// The input of the service can carry the messages of MCP, and its error output is the log.
func TestBedrockKeepsInputAndLogFromProcesses(t *testing.T) {
	s := newAWSServer(t)
	dir := t.TempDir()
	path := func(name, text string) string {
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	open := func(name string) *os.File {
		file, err := os.OpenFile(path(name, "message\n"), os.O_RDWR, 0) //nolint:gosec // A file in t.TempDir.
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		return file
	}
	command := path("command", `read -r line
echo "refused for arn:aws:iam::`+awsAccount+`:role/planner" >&2
echo "{\"Version\":1,\"AccessKeyId\":\"PROCESS$line\",\"SecretAccessKey\":\"s\"}"
`)
	t.Setenv("AWS_CONFIG_FILE", path("config", "[default]\nregion = us-west-2\ncredential_process = sh "+command+"\n"))
	input, output := os.Stdin, os.Stderr
	t.Cleanup(func() { os.Stdin, os.Stderr = input, output })
	os.Stdin, os.Stderr = open("input"), open("output")
	if _, err := newBedrock(config.LLM{Provider: "aws-bedrock", Model: fixtureModel}).ask(t.Context(), "p"); err != nil || s.seen() != "bedrock PROCESS@us-west-2" {
		t.Errorf("requests = %q, error = %v", s.seen(), err)
	}
	if text, err := os.ReadFile(filepath.Join(dir, "output")); err != nil || string(text) != "message\n" { //nolint:gosec // A file in t.TempDir.
		t.Errorf("the process wrote %q, error = %v", text, err)
	}
}

func TestBedrockProxies(t *testing.T) {
	clearProxies(t)
	t.Setenv("ALL_PROXY", "http://proxy.example:3128")
	t.Setenv("NO_PROXY", "direct.example")
	client, err := identityClient()
	if err != nil {
		t.Fatal(err)
	}
	choose := client.GetTransport().Proxy
	for target, want := range map[string]string{
		"https://bedrock-runtime.eu-west-1.amazonaws.com": "http://proxy.example:3128",
		"https://sts.eu-west-1.amazonaws.com":             "http://proxy.example:3128",
		"https://direct.example":                          "",
		"http://169.254.169.254":                          "",
		"http://169.254.170.2":                            "",
		"http://[fd00:ec2::254]":                          "",
	} {
		proxy, err := choose(httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if proxy != nil {
			got = proxy.String()
		}
		if got != want {
			t.Errorf("proxy for %s = %q, want %q", target, got, want)
		}
	}
}

// The requests have the content that the library sends, for each kind of model.
func TestBedrockRequestsMatchTheLibrary(t *testing.T) {
	texts := []string{"Recursion", `"quotes" and \ back`, "{{ braces }} {% x %}", "two\nlines\tand a tab", "<b>&amp;</b>", "مقدمة", "प्रोग्रामिंग", "递归 と 再帰", "é e\u0301 \u200d👩‍💻\u2028", "\x7f\u00a0"}
	for _, model := range []string{"amazon.nova-micro-v1:0", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "openai.gpt-5", "openai.gpt-oss-120b-1:0", "arn:aws:bedrock:us-east-1:" + awsAccount + ":inference-profile/us.anthropic.claude-opus-4-1", "arn:aws:bedrock:us-east-1:" + awsAccount + ":application-inference-profile/a1b2 c"} {
		t.Run(model, func(t *testing.T) {
			f := newProviderFixture(t, "aws-bedrock", "ok")
			// The race detector does not see that a request of the library comes later.
			f.mu.Lock()
			f.settings.Model = model
			f.mu.Unlock()
			library := newBAML(f.settings, baml.GenerateTopicReply, baml.NewCollector)
			own := newPlanner(f.settings, askForPlan(newBedrock(f.settings).ask))
			for i, text := range texts {
				r := topicRequest()
				r.Topic, r.PrerequisiteOrder = text, append(slices.Clone(texts[:i]), "end")
				r.GraphContext[0].Object = text
				r.VARKProfile = []string{"visual", ""}[i%2]
				for _, planner := range []*BAML{library, own} {
					if _, err := planner.GenerateTopic(t.Context(), r); err != nil {
						t.Fatal(err)
					}
				}
			}
			requests := f.capturedRequests()
			if len(requests) != 2*len(texts) {
				t.Fatalf("requests = %d, want %d", len(requests), 2*len(texts))
			}
			for i := 0; i < len(requests); i += 2 {
				want, got := bedrockBody(t, requests[i].body), bedrockBody(t, requests[i+1].body)
				if !reflect.DeepEqual(got, want) || requests[i+1].target != requests[i].target {
					t.Errorf("request %d\n got %s %.900v\nwant %s %.900v", i/2, requests[i+1].target, got, requests[i].target, want)
				}
			}
		})
	}
}

// bedrockBody decodes a body. The library adds an empty object for other fields and
// writes the temperature with more digits of the same number.
func bedrockBody(t *testing.T, text string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatal(err)
	}
	if other, found := body["additionalModelRequestFields"].(map[string]any); found && len(other) == 0 {
		delete(body, "additionalModelRequestFields")
	}
	limits, _ := body["inferenceConfig"].(map[string]any)
	if temperature, found := limits["temperature"].(float64); found {
		limits["temperature"] = float32(temperature)
	}
	return body
}
