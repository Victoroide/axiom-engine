package llm

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/net/http/httpproxy"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	// connectTimeout covers DNS, a proxy and the TLS handshake together.
	connectTimeout = 10 * time.Second
	// callLimit ends a call for which LLM_TIMEOUT is not known.
	callLimit = 5 * time.Minute
	// limitMargin is how long after LLM_TIMEOUT the client itself ends a call.
	limitMargin = 5 * time.Second
	// maxAnswerBytes is far above a reply with the most tokens that the settings allow.
	maxAnswerBytes = 2 << 20
	// maxAnswerParts limits the parts of an answer, and the values in the plan of a reply.
	// Each one takes much more memory than its text. A reply has fewer than its tokens.
	maxAnswerParts = 100_000
	// maxAnswerHeaderBytes limits the header of an answer in the same way.
	maxAnswerHeaderBytes = 1 << 20
	maxRedirects         = 10
)

// The errors of a call say what happened in words of their own. Those of net/http
// can contain addresses and passwords of proxies, and an answer can contain anything.
var (
	errNoAnswer       = errors.New("no complete answer from the model server")
	errAnswerTooLarge = fmt.Errorf("the answer of the model server is longer than %d bytes", maxAnswerBytes)
	errAnswerParts    = fmt.Errorf("the answer of the model server has more than %d parts", maxAnswerParts)
	errAnswerFormat   = errors.New("the answer of the model server has another format")
	errNoText         = errors.New("the answer of the model server has no text")
	errProxyRefused   = errors.New("a proxy refused to open a connection to the model server")
)

// client sends one prompt in one request to every provider except Bedrock.
type client struct {
	cfg     config.LLM
	agent   string
	connect time.Duration
	limit   time.Duration
	roots   *x509.CertPool
	proxy   func(*http.Request) (*url.URL, error)
}

// format is how one provider wants a request and writes its answer.
type format struct {
	address string
	header  http.Header
	body    any
	read    func([]byte) (answer, error)
}

// answer is what every provider returns: the text of the model, why it ended, and
// the tokens. The text can come together with an error. A missing finish reason is
// nil, and for some providers that is not the same as an empty one.
type answer struct {
	text          string
	finish        *string
	input, output int64
}

// newClient reads the certificates and proxies of the environment once.
func newClient(cfg config.LLM, version string) *client {
	c := &client{cfg: cfg, agent: "axiom-engine", connect: connectTimeout, limit: callLimit, roots: extraRoots(os.Getenv("SSL_CERT_FILE")), proxy: environmentProxy()}
	if cfg.Timeout > 0 {
		c.limit = cfg.Timeout + limitMargin
	}
	if version != "" {
		c.agent += "/" + version
	}
	return c
}

// extraRoots returns the authorities of the system and those in the file that
// SSL_CERT_FILE names. On macOS, Go leaves out those of the system if the variable is
// set. Without a file, nil stands for the system.
func extraRoots(file string) *x509.CertPool {
	if file == "" {
		return nil
	}
	certificates, err := os.ReadFile(file) //nolint:gosec // The operator names the certificate file.
	if err != nil {
		return nil
	}
	roots, err := x509.SystemCertPool()
	if err != nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM(certificates)
	return roots
}

// environmentProxy follows HTTP_PROXY, HTTPS_PROXY and NO_PROXY. ALL_PROXY counts
// where the first two say nothing.
func environmentProxy() func(*http.Request) (*url.URL, error) {
	settings := httpproxy.FromEnvironment()
	all := cmp.Or(os.Getenv("ALL_PROXY"), os.Getenv("all_proxy"))
	settings.HTTPProxy, settings.HTTPSProxy = cmp.Or(settings.HTTPProxy, all), cmp.Or(settings.HTTPSProxy, all)
	choose := settings.ProxyFunc()
	return func(r *http.Request) (*url.URL, error) { return choose(r.URL) }
}

// askForPlan sends the prompt for one topic and records its content and its tokens.
func askForPlan(ask func(context.Context, string) (answer, error)) askFunc {
	return func(ctx context.Context, span trace.Span, r service.TopicRequest) (string, error) {
		prompt := writePrompt(r)
		reply, err := ask(ctx, prompt)
		captureContent(ctx, span, []promptMessage{{"user", prompt}}, reply.text)
		span.SetAttributes(attribute.Int64("gen_ai.usage.input_tokens", reply.input), attribute.Int64("gen_ai.usage.output_tokens", reply.output))
		service.RecordTokenUsage(ctx, reply.input, reply.output)
		return reply.text, err
	}
}

// ask returns the reply of the model to one prompt. A reply that was cut at the
// token limit comes back with its error.
func (c *client) ask(ctx context.Context, prompt string) (answer, error) {
	var f format
	switch c.cfg.Provider {
	case "anthropic":
		f = c.anthropicFormat(prompt)
	case "google-ai":
		f = c.googleFormat(prompt)
	default:
		f = c.openAIFormat(prompt)
	}
	data, err := c.post(ctx, f)
	if err != nil {
		return answer{}, err
	}
	reply, err := f.read(data)
	if err != nil {
		return reply, &service.UpstreamError{Class: service.ErrInvalidOutput, Reason: service.ReasonUnreadableReply, Err: err}
	}
	return finished(c.cfg.Provider, reply)
}

// finished returns the reply with an error if the model did not end it normally.
func finished(provider string, reply answer) (answer, error) {
	if reason := unfinished(provider, reply.finish); reason != "" {
		// An empty reply can be a refusal or used up by reasoning.
		repeatable := reason == service.ReasonTokenLimit && strings.TrimSpace(reply.text) != ""
		return reply, &service.UpstreamError{Class: service.ErrInvalidOutput, Reason: reason, Repeatable: repeatable, Err: errors.New("the model did not finish its reply")}
	}
	return reply, nil
}

// post returns the body of a successful answer. It never repeats a request.
func (c *client) post(ctx context.Context, f format) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	body, err := json.Marshal(f.body)
	if err != nil {
		return nil, err
	}
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		_ = info.Conn.SetDeadline(time.Time{}) // The connection is open, so only the limit of the call counts.
	}})
	request, err := http.NewRequestWithContext(traced, http.MethodPost, f.address, bytes.NewReader(body))
	if err != nil {
		return nil, unavailable(err)
	}
	request.Header = f.header
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("User-Agent", c.agent)
	response, err := (&http.Client{Transport: c.transport(ctx), CheckRedirect: stayWithProvider}).Do(request)
	if err != nil {
		return nil, unavailable(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, statusError(response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxAnswerBytes+1))
	switch {
	case len(data) > maxAnswerBytes:
		return nil, unreadable(errAnswerTooLarge)
	case err != nil:
		return nil, unavailable(err)
	case bytes.Count(data, []byte(",")) > maxAnswerParts:
		return nil, unreadable(errAnswerParts)
	}
	return data, nil
}

// transport opens one connection for one call and closes it when ctx ends.
func (c *client) transport(ctx context.Context) *http.Transport {
	return &http.Transport{
		Proxy:                  c.proxy,
		OnProxyConnectResponse: refusedByProxy,
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: maxAnswerHeaderBytes,
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: c.roots},
		// The transport goes on with a handshake after its call has ended, so the
		// connection follows the context of the call instead.
		DialContext: func(_ context.Context, network, address string) (net.Conn, error) {
			end := time.Now().Add(c.connect)
			conn, err := (&net.Dialer{Deadline: end}).DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			context.AfterFunc(ctx, func() { _ = conn.Close() })
			return conn, conn.SetDeadline(end)
		},
	}
}

// stayWithProvider follows a redirect only if the same server gets the same request
// again, or its HTTPS address instead of HTTP. The request carries the API key.
func stayWithProvider(next *http.Request, before []*http.Request) error {
	from, to := before[len(before)-1].URL, next.URL
	same := from.Scheme == to.Scheme && port(from) == port(to)
	secured := from.Scheme == "http" && port(from) == "80" && to.Scheme == "https" && port(to) == "443"
	if next.Method != http.MethodPost || to.User != nil || !strings.EqualFold(from.Hostname(), to.Hostname()) || !same && !secured || len(before) > maxRedirects {
		return http.ErrUseLastResponse
	}
	return nil
}

func port(u *url.URL) string {
	if u.Port() == "" && u.Scheme == "https" {
		return "443"
	}
	return cmp.Or(u.Port(), "80")
}

// proxyRefusal is the status with which a proxy refuses to open a tunnel to an https
// address. net/http alone returns only a text, which can name the proxy.
type proxyRefusal int

func (proxyRefusal) Error() string { return errProxyRefused.Error() }

// refusedByProxy keeps the status of a proxy that does not open the tunnel and nothing
// else of its answer.
func refusedByProxy(_ context.Context, _ *url.URL, _ *http.Request, response *http.Response) error {
	if response.StatusCode == http.StatusOK {
		return nil
	}
	return proxyRefusal(response.StatusCode)
}

// proxyFailure classes a refusal by its status like an answer of the model server, but
// a status that is no error still counts as a rejection: the tunnel did not open.
func proxyFailure(status int) error {
	class := service.ErrUpstreamRejected
	var answered *service.UpstreamError
	if errors.As(statusError(status), &answered) {
		class = answered.Class
	}
	return &service.UpstreamError{Class: class, Reason: service.ReasonProxy, Status: status, Err: errProxyRefused}
}

// unavailable returns the error of a call without a complete answer. The text of err
// stays out.
func unavailable(err error) error {
	var refusal proxyRefusal
	if errors.As(err, &refusal) {
		return proxyFailure(int(refusal))
	}
	reason := service.ReasonConnection
	var certificate *tls.CertificateVerificationError
	if errors.As(err, &certificate) {
		reason = service.ReasonTLS
	}
	return &service.UpstreamError{Class: service.ErrUpstreamUnavailable, Reason: reason, Err: errNoAnswer}
}

// statusError returns the class of an HTTP status. The text of the provider stays out.
func statusError(status int) error {
	err := fmt.Errorf("the model server answered with HTTP status %d", status)
	var class error
	switch {
	case status == http.StatusTooManyRequests:
		class = service.ErrThrottled
	case status == http.StatusRequestTimeout, status >= 500 && status <= 599:
		class = service.ErrUpstreamUnavailable
	case status >= 400 && status <= 499, slices.Contains([]int{301, 302, 303, 307, 308}, status):
		// The client did not follow such a redirect, and it would arrive again.
		class = service.ErrUpstreamRejected
	default:
		return err
	}
	return &service.UpstreamError{Class: class, Status: status, Err: err}
}

// unfinished returns the reason of a reply that did not end normally. A missing
// finish reason passes. Compatible servers have several names for a normal end, so
// for them only the other ends count that OpenAI, Mistral, DeepSeek and vLLM
// document, except tool calls, which no request asks for.
func unfinished(provider string, reason *string) string {
	if reason == nil {
		return ""
	}
	finish := strings.ToLower(*reason)
	var complete bool
	switch provider {
	case "openai", "google-ai":
		complete = finish == "stop"
	case "anthropic", "aws-bedrock":
		complete = finish == "end_turn" || finish == "stop_sequence"
	default:
		complete = !slices.Contains([]string{"length", "max_tokens", "content_filter", "model_length", "error", "insufficient_system_resource", "abort", "aborted", "repetition"}, finish)
	}
	switch {
	case complete:
		return ""
	case finish == "length", finish == "max_tokens":
		return service.ReasonTokenLimit
	default:
		return service.ReasonUnfinishedReply
	}
}

// tokens is a count in an answer. One that cannot be read is 0, like a missing one.
type tokens int64

// UnmarshalJSON never fails, because a count does not justify losing the reply.
func (t *tokens) UnmarshalJSON(data []byte) error {
	var count float64
	if json.Unmarshal(data, &count) == nil && count >= 0 && count < 1<<53 {
		*t = tokens(count)
	}
	return nil
}

// textPart is a piece of text as OpenAI and Anthropic write it.
type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// joinText returns the text of a reply in parts. Those of other types are reasoning,
// references and tool calls.
func joinText(parts []textPart) string {
	var text strings.Builder
	for _, part := range parts {
		if part.Type == "text" {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}
