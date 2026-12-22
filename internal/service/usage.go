package service

import "context"

type tokenUsageKey struct{}

func withTokenUsage(ctx context.Context, record func(input, output int64)) context.Context {
	return context.WithValue(ctx, tokenUsageKey{}, record)
}

// RecordsTokenUsage reports whether RecordTokenUsage has an effect for this
// call, so a planner can avoid collecting usage that nothing reads.
func RecordsTokenUsage(ctx context.Context) bool {
	_, ok := ctx.Value(tokenUsageKey{}).(func(input, output int64))
	return ok
}

// RecordTokenUsage counts the tokens that a provider reported for one planner
// call. It works after the call context ends. Values below one add nothing.
func RecordTokenUsage(ctx context.Context, input, output int64) {
	if record, ok := ctx.Value(tokenUsageKey{}).(func(input, output int64)); ok {
		record(input, output)
	}
}
