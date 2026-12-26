package llm

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/ratelimit"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// settingsAge is how long the region, the profile and the credentials of the
// environment and of the files count before they are read again.
const settingsAge = time.Minute

// maxDelay is the longest wait before the next attempt of a call.
const maxDelay = 20 * time.Second

var (
	// errNotConnected marks a request that was never sent.
	errNotConnected = errors.New("no connection to the model server")
	// errBrokenAnswer marks an answer that began and then broke off.
	errBrokenAnswer = errors.New("the answer of the model server broke off")
)

// bedrock sends one prompt to a model on Amazon Bedrock.
type bedrock struct {
	cfg     config.LLM
	connect time.Duration
	limit   time.Duration
	now     func() time.Time
	// turn has room for the one call that reads or replaces the fields after it.
	turn     chan struct{}
	settings *bedrockSettings
	loaded   time.Time
	failure  error
	failed   time.Time
}

func newBedrock(cfg config.LLM) *bedrock {
	b := &bedrock{cfg: cfg, connect: connectTimeout, limit: callLimit, now: time.Now, turn: make(chan struct{}, 1)}
	if cfg.Timeout > 0 {
		b.limit = cfg.Timeout + limitMargin
	}
	return b
}

// ask returns the reply of the model to one prompt. A reply that was cut at the
// token limit comes back with its error.
func (b *bedrock) ask(ctx context.Context, prompt string) (answer, error) {
	ctx, cancel := context.WithTimeout(ctx, b.limit)
	defer cancel()
	settings, err := b.current(ctx)
	if err != nil {
		return answer{}, err
	}
	limits := &types.InferenceConfiguration{MaxTokens: aws.Int32(int32(min(b.cfg.OutputTokens(), math.MaxInt32)))} //nolint:gosec // The number fits after min.
	if sendsTemperature(b.cfg) {
		limits.Temperature = aws.Float32(plannerTemperature)
	}
	output, err := settings.client.Converse(ctx, &bedrockruntime.ConverseInput{
		ModelId:         &b.cfg.Model,
		Messages:        []types.Message{{Role: types.ConversationRoleUser, Content: []types.ContentBlock{&types.ContentBlockMemberText{Value: prompt}}}},
		InferenceConfig: limits,
	}, func(o *bedrockruntime.Options) { o.Retryer = settings.retryer })
	if err != nil {
		return answer{}, bedrockFailure(err)
	}
	return readConverse(output)
}

// current returns the settings of the last minute or reads them again. A call that
// waits for another one ends with its own context. It shares a failure of the other
// call, because silent instance metadata would otherwise hold up one call after the
// other. A later call tries again.
func (b *bedrock) current(ctx context.Context) (*bedrockSettings, error) {
	asked := b.now()
	select {
	case b.turn <- struct{}{}:
		defer func() { <-b.turn }()
	case <-ctx.Done():
		return nil, unavailable(ctx.Err())
	}
	if b.settings != nil && b.now().Sub(b.loaded) < settingsAge {
		return b.settings, nil
	}
	if b.failure != nil && b.failed.After(asked) {
		return nil, b.failure
	}
	settings, err := loadBedrock(ctx, b.cfg.BedrockRegion, b.connect)
	if err != nil {
		if ctx.Err() == nil {
			b.failure, b.failed = err, b.now()
		}
		return nil, err
	}
	if last := b.settings; last != nil && last.mode == settings.mode && last.attempts == settings.attempts {
		settings.retryer = last.retryer
	}
	b.settings, b.loaded = settings, b.now()
	return settings, nil
}

// newRetryer gives every call all its attempts, also when many calls fail at the same
// time. In adaptive mode, throttling slows down all calls, so they share the retryer.
func newRetryer(attempts int, mode aws.RetryMode) aws.Retryer {
	options := func(o *retry.StandardOptions) {
		if attempts > 0 {
			o.MaxAttempts = attempts
		}
		o.RateLimiter = ratelimit.None
		o.Retryables = []retry.IsErrorRetryable{retry.IsErrorRetryableFunc(repeats)}
		// Up to 1, 2, 4 seconds and so on. The SDK alone waits only up to 50
		// milliseconds after a server error, which a short outage outlasts.
		delay := retry.NewExponentialJitterBackoff(maxDelay)
		o.Backoff = retry.BackoffDelayerFunc(func(attempt int, err error) (time.Duration, error) { return delay.BackoffDelay(attempt-1, err) })
	}
	if mode == aws.RetryModeAdaptive {
		return retry.NewAdaptiveMode(func(o *retry.AdaptiveModeOptions) { o.StandardOptions = append(o.StandardOptions, options) })
	}
	return retry.NewStandard(options)
}

// repeats decides by the status and the name of a failure, never by its text, so a
// refused request is sent once. A request that was sent and got no answer at all is
// not repeated either, because the model can still be working on it.
func repeats(err error) aws.Ternary {
	status := answerStatus(err)
	if status == 0 {
		// A proxy that refuses with a 4xx status, for example for a wrong password, would
		// refuse again.
		var refusal proxyRefusal
		if errors.As(err, &refusal) && errors.Is(proxyFailure(int(refusal)), service.ErrUpstreamRejected) {
			return aws.FalseTernary
		}
		return aws.BoolTernary(errors.Is(err, errNotConnected))
	}
	var named smithy.APIError
	if errors.As(err, &named) {
		switch name := named.ErrorCode(); name {
		case "ModelNotReadyException", "RequestTimeout", "RequestTimeoutException":
			return aws.TrueTernary
		default:
			if _, throttled := retry.DefaultThrottleErrorCodes[name]; throttled {
				return aws.TrueTernary
			}
		}
	}
	return aws.BoolTernary(errors.Is(err, errBrokenAnswer) || slices.Contains([]int{500, 502, 503, 504}, status))
}

// answerStatus returns the HTTP status of the answer of Bedrock, or 0 without one.
func answerStatus(err error) int {
	var response interface{ HTTPStatusCode() int }
	if errors.Is(err, errNoCredentials) || !errors.As(err, &response) {
		return 0
	}
	return response.HTTPStatusCode()
}

// bedrockExceptions are the names that a log record can show, by their lower case.
var bedrockExceptions = map[string]string{
	"accessdeniedexception":         "AccessDeniedException",
	"internalserverexception":       "InternalServerException",
	"modelerrorexception":           "ModelErrorException",
	"modelnotreadyexception":        "ModelNotReadyException",
	"modeltimeoutexception":         "ModelTimeoutException",
	"resourcenotfoundexception":     "ResourceNotFoundException",
	"servicequotaexceededexception": "ServiceQuotaExceededException",
	"serviceunavailableexception":   "ServiceUnavailableException",
	"throttlingexception":           "ThrottlingException",
	"validationexception":           "ValidationException",
}

// bedrockFailure returns the class of a failed call. The errors of the SDK stay out,
// because they contain request identifiers and can contain accounts and roles.
func bedrockFailure(err error) error {
	status := answerStatus(err)
	switch {
	case errors.Is(err, errNoCredentials):
		return withoutCredentials()
	case errors.Is(err, errAnswerTooLarge):
		return unreadable(errAnswerTooLarge)
	case errors.Is(err, errAnswerParts):
		return unreadable(errAnswerParts)
	case status == 0, status <= 299 && errors.Is(err, errBrokenAnswer):
		return unavailable(err)
	case status <= 299:
		return unreadable(errAnswerFormat)
	}
	failure := statusError(status)
	var named smithy.APIError
	var upstream *service.UpstreamError
	if errors.As(err, &named) && errors.As(failure, &upstream) {
		if name := bedrockExceptions[strings.ToLower(named.ErrorCode())]; name != "" {
			upstream.Exception, upstream.Status = name, 0
		}
	}
	return failure
}

func unreadable(err error) error {
	return &service.UpstreamError{Class: service.ErrInvalidOutput, Reason: service.ReasonUnreadableReply, Err: err}
}

// readConverse takes the text, the end and the tokens out of an answer. Reasoning
// does not count as text, but its tokens do.
func readConverse(output *bedrockruntime.ConverseOutput) (answer, error) {
	message, _ := output.Output.(*types.ConverseOutputMemberMessage)
	if message == nil || message.Value.Content == nil {
		return answer{}, unreadable(errNoText)
	}
	// An answer without a reason has an empty one, which does not count as a normal end.
	reply := answer{finish: aws.String(string(output.StopReason))}
	var parts strings.Builder
	var last *types.ContentBlockMemberText
	for _, block := range message.Value.Content {
		// In place of a block that it does not know, the SDK repeats the one before it.
		if text, ok := block.(*types.ContentBlockMemberText); ok && text != last {
			parts.WriteString(text.Value)
			last = text
		}
	}
	reply.text = parts.String()
	if usage := output.Usage; usage != nil {
		reply.input, reply.output = int64(max(aws.ToInt32(usage.InputTokens), 0)), int64(max(aws.ToInt32(usage.OutputTokens), 0))
	}
	return finished("aws-bedrock", reply)
}

// bedrockTransport opens one connection for each request and limits its answer.
type bedrockTransport struct {
	base    *http.Transport
	connect time.Duration
}

func newBedrockTransport(base *http.Transport, connect time.Duration) *bedrockTransport {
	base.DisableKeepAlives = true
	base.MaxResponseHeaderBytes = maxAnswerHeaderBytes
	// The copy from the SDK already offers HTTP/2 in its handshake.
	base.Protocols = &http.Protocols{}
	base.Protocols.SetHTTP1(true)
	base.TLSClientConfig.NextProtos = nil
	base.OnProxyConnectResponse = refusedByProxy
	return &bedrockTransport{base, connect}
}

// Do sends one request of the SDK.
func (t *bedrockTransport) Do(request *http.Request) (*http.Response, error) {
	ctx := request.Context()
	transport := t.base.Clone()
	// The transport goes on with a handshake after its call has ended, so the
	// connection follows the context of the call instead.
	transport.DialContext = func(_ context.Context, network, address string) (net.Conn, error) {
		end := time.Now().Add(t.connect)
		conn, err := (&net.Dialer{Deadline: end}).DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		context.AfterFunc(ctx, func() { _ = conn.Close() })
		return conn, conn.SetDeadline(end)
	}
	connected := false
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		connected = true
		_ = info.Conn.SetDeadline(time.Time{}) // The connection is open, so only the limit of the call counts.
	}})
	// A signed request belongs to one address, so no redirect is followed.
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request.WithContext(traced)) //nolint:gosec // The operator chooses the address, through the region or AWS_ENDPOINT_URL.
	switch {
	case err != nil && !connected:
		// The cause tells a refused certificate from other failures.
		return nil, errors.Join(errNotConnected, err)
	case err != nil:
		return nil, errNoAnswer
	}
	response.Body = &answerBody{ReadCloser: response.Body, left: maxAnswerBytes, parts: maxAnswerParts}
	return response, nil
}

// answerBody refuses an answer that is too long and marks one that breaks off. The
// decoder reports a complete answer with half a JSON value in the same way as a break.
type answerBody struct {
	io.ReadCloser
	left, parts int
}

// Read returns errors without the text of the connection.
func (b *answerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.left -= n
	b.parts -= bytes.Count(p[:n], []byte(","))
	switch {
	case b.left < 0:
		return 0, errAnswerTooLarge
	case b.parts < 0:
		return 0, errAnswerParts
	case err != nil && !errors.Is(err, io.EOF):
		return n, errBrokenAnswer
	}
	return n, err
}
