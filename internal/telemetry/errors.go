package telemetry

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"
)

// exportFailure says which receiver did not get spans and why, in fixed words. The
// error of the exporter stays out, because it can hold the address and the answer.
type exportFailure struct{ destination, reason string }

func (exportFailure) Error() string { return "trace export failed" }

// exporterLimit is the text of the error with which the OTLP exporter ends an export at
// its own time limit. That error has no type, and the context of the caller goes on.
const exporterLimit = "exporter export timeout"

// exportReason names why an export failed. The SDK keeps a refusing HTTP status only
// in a text beside the address, so it is not reported.
func exportReason(ctx context.Context, err error) string {
	var (
		typed       interface{ ErrorType() string }
		request     *url.Error
		certificate *tls.CertificateVerificationError
		record      tls.RecordHeaderError
		network     *net.OpError
	)
	switch {
	case errors.As(err, &typed) && typed.ErrorType() == "rejected":
		return "partial"
	case outOfTime(ctx, err):
		return "timeout"
	case errors.As(err, &certificate), errors.As(err, &record), errors.Is(err, http.ErrSchemeMismatch),
		errors.As(err, &network) && network.Op == "remote error":
		return "tls"
	case errors.As(err, &network), errors.As(err, &request), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection"
	}
	return "refused"
}

// outOfTime reports whether err names nothing but an end of the time or of the service.
// The SDK repeats some calls until the time is over and then joins that end with the
// failure of the last call, which is the reason.
func outOfTime(ctx context.Context, err error) bool {
	causes := []error{errors.Unwrap(err)}
	if joined, ok := any(err).(interface{ Unwrap() []error }); ok {
		causes = joined.Unwrap()
	}
	if len(causes) > 0 && causes[0] != nil {
		return !slices.ContainsFunc(causes, func(cause error) bool { return !outOfTime(ctx, cause) })
	}
	var limit interface{ Timeout() bool }
	return errors.As(err, &limit) && limit.Timeout() || errors.Is(err, context.Canceled) ||
		ctx.Err() != nil && errors.Is(err, context.Cause(ctx)) || err.Error() == exporterLimit
}

type exportErrorHandler struct {
	mu     sync.Mutex
	next   map[string]time.Time // By receiver, or empty for an error of the SDK.
	logger *slog.Logger
}

func (h *exportErrorHandler) Handle(err error) {
	failure, _ := errors.AsType[exportFailure](err)
	h.mu.Lock()
	now := time.Now()
	if now.Before(h.next[failure.destination]) {
		h.mu.Unlock()
		return
	}
	if h.next == nil {
		h.next = map[string]time.Time{}
	}
	h.next[failure.destination] = now.Add(time.Minute)
	h.mu.Unlock()
	// Export workers can log during shutdown. Contain a failure in their log sink.
	defer func() { _ = recover() }()
	attrs := []any{"error_class", "trace_export_failed"}
	if failure.destination != "" {
		attrs = append(attrs, "destination", failure.destination, "reason", failure.reason)
	}
	h.logger.Warn("tracing.export_failed", attrs...)
}
