package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
)

// notifyShutdown returns the signals that end the process. They include SIGHUP
// unless it reloads the curriculum or the process inherited it ignored, as from
// nohup. Catching it would undo that.
func notifyShutdown(cfg config.Config) chan os.Signal {
	signals := make(chan os.Signal, 3) // Two hangups leave room for a SIGTERM.
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	if !cfg.GraphReloadEnabled && !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(signals, syscall.SIGHUP)
		// Nobody reads this channel. It keeps SIGHUP caught after signals is
		// stopped, so that a later one cannot cut the drain.
		signal.Notify(make(chan os.Signal, 1), syscall.SIGHUP)
	}
	return signals
}

// restoreSignals gives SIGINT and SIGTERM their defaults back, so that a second
// one ends the process, and delivers again what was already waiting. After a
// SIGHUP it does not: systemd and closing terminals send both signals at once,
// and together they ask for one shutdown.
func restoreSignals(signals chan os.Signal, first os.Signal) {
	signal.Stop(signals)
	for len(signals) > 0 {
		again := <-signals
		if first == syscall.SIGHUP {
			continue
		}
		if p, err := os.FindProcess(os.Getpid()); err == nil {
			_ = p.Signal(again)
		}
	}
}

func loadServingCurriculum(cfg config.Config) (*graph.Curriculum, error) {
	if !cfg.GraphReloadEnabled {
		g, err := graph.Load(cfg.GraphFile)
		if err != nil {
			return nil, fmt.Errorf("GRAPH_FILE: %w", err)
		}
		return graph.StaticCurriculum(g), nil
	}
	initial, err := graph.LoadSnapshot(context.Background(), cfg.GraphFile)
	if err != nil {
		return nil, fmt.Errorf("initial GRAPH_FILE is not usable: %w", err)
	}
	return graph.NewCurriculum(initial), nil
}

type graphReload struct {
	path       string
	curriculum *graph.Curriculum
	logger     *slog.Logger
	signals    chan os.Signal
	done       chan struct{}
	cancel     context.CancelFunc
	mu         sync.Mutex // Serializes publication with cancellation at shutdown.
	published  atomic.Uint64
	failed     atomic.Uint64
}

func startGraphReload(cfg config.Config, curriculum *graph.Curriculum, logger *slog.Logger) *graphReload {
	if !cfg.GraphReloadEnabled {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &graphReload{path: cfg.GraphFile, curriculum: curriculum, logger: logger, signals: make(chan os.Signal, 1), done: make(chan struct{}), cancel: cancel}
	signal.Notify(r.signals, syscall.SIGHUP)
	r.log(ctx, "loaded", nil)
	go r.run(ctx, graph.LoadSnapshot)
	return r
}

func (r *graphReload) run(ctx context.Context, load func(context.Context, string) (*graph.Snapshot, error)) {
	defer close(r.done)
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-r.signals:
			if ctx.Err() != nil {
				return
			}
		}
		next, err := load(ctx, r.path)
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			r.log(ctx, "canceled", nil)
			return
		}
		outcome := "unchanged"
		switch {
		case err != nil:
			r.failed.Add(1)
			outcome = "failed"
		case r.curriculum.Publish(next):
			r.published.Add(1)
			outcome = "published"
		}
		r.mu.Unlock()
		r.log(ctx, outcome, err)
	}
}

func (r *graphReload) counts() (published, failed uint64) {
	return r.published.Load(), r.failed.Load()
}

// log names only the class of err, because its text can quote the path and the
// curriculum.
func (r *graphReload) log(ctx context.Context, outcome string, err error) {
	published, failed := r.counts()
	level := slog.LevelInfo
	attrs := []slog.Attr{slog.String("outcome", outcome), slog.String("graph_revision", r.curriculum.Current().Revision()),
		slog.Uint64("published_total", published), slog.Uint64("failed_total", failed)}
	if err != nil {
		level = slog.LevelWarn
		attrs = append(attrs, slog.String("error_class", graph.LoadFailureClass(err)))
	}
	r.logger.LogAttrs(ctx, level, "graph.reload", attrs...)
}

func (r *graphReload) stop() {
	if r != nil {
		r.mu.Lock()
		r.cancel()
		r.mu.Unlock()
	}
}

func (r *graphReload) close(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.stop()
	defer signal.Stop(r.signals)
	select {
	case <-r.done:
		return nil
	case <-ctx.Done():
		// A worker that already finished needs no time from the shutdown budget.
		select {
		case <-r.done:
			return nil
		default:
			return ctx.Err()
		}
	}
}

func finishServing(reload *graphReload, traces *traceLifecycle) error {
	reload.stop()
	ctx, cancel := traces.shutdownContext()
	defer cancel()
	// The canceled loader can finish concurrently. Keep SIGHUP intercepted
	// through the trace flush so a late signal cannot interrupt it.
	traces.flush(ctx)
	if err := reload.close(ctx); err != nil {
		return fmt.Errorf("shutdown: wait for curriculum reload: %w", err)
	}
	return nil
}
