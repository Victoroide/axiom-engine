package service

import (
	"sync/atomic"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

type planOptions struct {
	progress func(domain.TopicProgress)
	retries  *atomic.Int64 // second tries that the plan has left
}

// PlanOption configures one plan generation call.
type PlanOption func(*planOptions)

// WithProgress reports completed topic calls, including failed calls with zero
// items. The callback can be invoked concurrently and must return promptly.
func WithProgress(callback func(domain.TopicProgress)) PlanOption {
	return func(options *planOptions) { options.progress = callback }
}
