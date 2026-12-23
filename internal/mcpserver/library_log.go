package mcpserver

import (
	"context"
	"log/slog"
)

// libraryLog passes on the errors of the MCP library, each as its message
// without attributes. The records of the service itself describe the requests.
type libraryLog struct{ next slog.Handler }

func libraryLogger(logger *slog.Logger) *slog.Logger {
	return slog.New(libraryLog{logger.Handler()})
}

func (l libraryLog) Enabled(ctx context.Context, level slog.Level) bool {
	return level >= slog.LevelError && l.next.Enabled(ctx, level)
}

func (l libraryLog) Handle(ctx context.Context, r slog.Record) error {
	return l.next.Handle(ctx, slog.NewRecord(r.Time, r.Level, r.Message, r.PC))
}

func (l libraryLog) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l libraryLog) WithGroup(string) slog.Handler      { return l }
