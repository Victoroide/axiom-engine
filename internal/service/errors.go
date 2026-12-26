package service

import (
	"errors"
	"fmt"
	"time"
)

// ErrThrottled indicates an upstream capacity limit.
var ErrThrottled = fmt.Errorf("upstream throttled: %w", ErrUpstream)

// ErrUpstreamUnavailable indicates an upstream server, transport or timeout failure.
var ErrUpstreamUnavailable = fmt.Errorf("upstream unavailable: %w", ErrUpstream)

// ErrUpstreamRejected indicates an upstream rejection other than throttling.
var ErrUpstreamRejected = fmt.Errorf("upstream rejected request: %w", ErrUpstream)

// ErrTooManyLargeAnswers indicates that a caller, or all callers together, have
// too much of large answers open.
var ErrTooManyLargeAnswers = errors.New("too many large answers are open")

// ErrInvalidOutput indicates an unusable upstream response.
var ErrInvalidOutput = fmt.Errorf("invalid upstream output: %w", ErrUpstream)

// Reasons of an UpstreamError.
const (
	ReasonConnection      = "connection"
	ReasonCredentials     = "credentials"
	ReasonProxy           = "proxy"
	ReasonTLS             = "tls"
	ReasonTokenLimit      = "token_limit"
	ReasonUnfinishedReply = "unfinished_reply"
	ReasonUnreadableReply = "unreadable_reply"
)

// UpstreamError adds to an upstream error what the provider or its client
// reported. Reason, Exception and Status hold values from fixed sets or a
// number and are safe to log. Err can contain prompts and replies and is not.
// Repeatable marks a reply of the model that another call can replace. It is
// false for a reply without text, which can be a refusal.
type UpstreamError struct {
	Class      error
	Reason     string
	Exception  string
	Status     int
	Repeatable bool
	Err        error
}

// Error returns the class and the original message.
func (e *UpstreamError) Error() string { return fmt.Sprintf("%v: %v", e.Class, e.Err) }

// Unwrap keeps the class and the original error available.
func (e *UpstreamError) Unwrap() []error { return []error{e.Class, e.Err} }

// ErrPlannerPanic indicates a panic in the planner or around its call. The request fails with an
// internal error; the panic does not stop the process or count against the circuit.
var ErrPlannerPanic = errors.New("planner panicked")

var errLoggedPlannerPanic = fmt.Errorf("recovered %w", ErrPlannerPanic)

// PromptBudgetError indicates that the complete curriculum input exceeds a limit.
type PromptBudgetError struct{}

func (*PromptBudgetError) Error() string {
	return "curriculum context exceeds the prompt budget; send fewer failed_topics if there are several, or mastered_topics that the learner already knows; if neither helps, the topic needs a larger prompt budget"
}

// PlannerPanicLogged reports whether the service recovered and logged the panic.
func PlannerPanicLogged(err error) bool {
	return errors.Is(err, errLoggedPlannerPanic)
}

// TopicError identifies a failed topic without formatting the upstream payload.
type TopicError struct {
	Topic string
	cause error
}

// Error returns a bounded description independent of upstream error content.
func (e *TopicError) Error() string { return "topic planning failed" }

// Unwrap preserves classification and cancellation causes.
func (e *TopicError) Unwrap() error { return e.cause }

// UnavailableError carries the backoff for a temporary capacity failure.
type UnavailableError struct {
	RetryAfter time.Duration
	Err        error
}

// Error returns a bounded availability description.
func (e *UnavailableError) Error() string { return "reasoning temporarily unavailable" }

// Unwrap preserves the underlying failure classification.
func (e *UnavailableError) Unwrap() error { return e.Err }
