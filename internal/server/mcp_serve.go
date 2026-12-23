package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/Victoroide/axiom-engine/internal/api"
)

// mcpToolMargin is how long before SHUTDOWN_TIMEOUT the running tools stop. They
// have 300 ms to answer while their requests are still open. Then every other
// request ends (see requestMargin).
const mcpToolMargin = 2100 * time.Millisecond

// Run listens on the configured addresses and serves until ctx is canceled.
// An address that cannot be bound fails here, before anything is served.
func (m *MCPHTTP) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.remote.BindAddr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	if m.remote.MetricsAddr == "" {
		return m.Serve(ctx, ln)
	}
	metricsLn, err := (&net.ListenConfig{}).Listen(ctx, "tcp", m.remote.MetricsAddr)
	if err != nil {
		_ = ln.Close()
		return fmt.Errorf("metrics listen: %w", err)
	}
	return m.serve(ctx, ln, metricsLn)
}

// Serve serves TLS 1.2 or newer on ln until ctx is canceled, then stops
// accepting, lets admitted requests finish for the shutdown timeout and cancels
// the rest shortly before it ends. It closes ln.
func (m *MCPHTTP) Serve(ctx context.Context, ln net.Listener) error {
	return m.serve(ctx, ln, nil)
}

// serve also serves metrics on metricsLn, unless it is nil. The metrics server
// answers until the drain has ended and never changes the result. serve closes
// both listeners.
func (m *MCPHTTP) serve(ctx context.Context, ln, metricsLn net.Listener) error {
	defer func() { _ = ln.Close() }()
	if metricsLn != nil {
		defer func() { _ = metricsLn.Close() }()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	base, cancelCause := context.WithCancelCause(context.WithoutCancel(ctx))
	cancel := func() {
		cancelCause(api.ErrServerDraining)
		m.lifecycle.Cancel()
	}
	defer cancel()
	handler := &trackedHandler{Handler: m.Handler()}
	srv := &http.Server{
		Handler:        handler,
		TLSConfig:      &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{m.remote.Certificate}},
		ReadTimeout:    m.cfg.ReadTimeout,
		WriteTimeout:   m.cfg.WriteTimeout,
		IdleTimeout:    m.cfg.IdleTimeout,
		MaxHeaderBytes: 16 * 1024,
		HTTP2:          &http2Limits,
		// Handshake failures name remote addresses. Keep them out of the default log.
		ErrorLog:    slog.NewLogLogger(m.logger.Handler(), slog.LevelDebug),
		BaseContext: func(net.Listener) context.Context { return api.WithPeerCancellation(base) },
	}
	if metricsLn != nil {
		stopMetrics := m.serveMetrics(metricsLn)
		defer stopMetrics()
	}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.ServeTLS(ln, "", "") }()
	m.logger.Info("mcp.listening", "address", ln.Addr().String(), "resource", m.remote.PublicURL, "origins", len(m.remote.AllowedOrigins))
	select {
	case err := <-stopped:
		// Connections accepted before the failure outlive the listener. Set the
		// cause first, so their requests do not count as clients that left.
		cancel()
		handler.closeServer(srv)
		return err
	case <-ctx.Done():
	}
	m.lifecycle.StopAccepting()
	toolTimer := time.AfterFunc(m.cfg.ShutdownTimeout-mcpToolMargin, m.lifecycle.Cancel)
	defer toolTimer.Stop()
	shutdownCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), m.cfg.ShutdownTimeout)
	defer stop()
	cancelTimer := time.AfterFunc(m.cfg.ShutdownTimeout-requestMargin, func() {
		cancel()
		// Shutdown asks only the HTTP/2 connections to close that exist when it is
		// called. Ask again for those whose handshake ended later.
		_ = srv.Shutdown(shutdownCtx)
	})
	defer cancelTimer.Stop()
	shutdownErr := srv.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		handler.closeServer(srv)
	}
	serveErr := <-stopped
	if serveErr != nil && !errors.Is(serveErr, net.ErrClosed) && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", serveErr)
	}
	if shutdownErr != nil {
		return fmt.Errorf("shutdown: %w", shutdownErr)
	}
	return nil
}
