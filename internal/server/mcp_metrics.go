package server

import (
	"errors"
	"log/slog"
	"net"
	"net/http"

	"golang.org/x/net/netutil"

	"github.com/Victoroide/axiom-engine/internal/metrics"
)

const mcpMetricsMaxConnections = 16

// metricsHandler serves the exposition at GET and HEAD /metrics and nothing else.
func metricsHandler(recorder *metrics.Metrics) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", recorder.Handler())
	return mux
}

// serveMetrics serves plaintext metrics on ln without authentication. A failure
// is logged and does not stop the endpoint. The returned function closes the
// listener and every connection at once, so a slow scraper cannot delay
// shutdown, and waits for the server to end.
func (m *MCPHTTP) serveMetrics(ln net.Listener) (stop func()) {
	srv := &http.Server{
		Handler:        metricsHandler(m.metrics),
		ReadTimeout:    m.cfg.ReadTimeout,
		WriteTimeout:   m.cfg.WriteTimeout,
		IdleTimeout:    m.cfg.IdleTimeout,
		MaxHeaderBytes: 16 * 1024,
		// Connection errors name remote addresses. Keep them out of the default log.
		ErrorLog: slog.NewLogLogger(m.logger.Handler(), slog.LevelDebug),
	}
	m.logger.Info("mcp.metrics_listening", "address", ln.Addr().String())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		if err := srv.Serve(netutil.LimitListener(ln, mcpMetricsMaxConnections)); !errors.Is(err, http.ErrServerClosed) {
			m.logger.Error("mcp.metrics_failed", "error", err)
			// A scraper with an open connection must also see the target down.
			_ = srv.Close()
		}
	}()
	return func() {
		_ = srv.Close()
		<-ended
	}
}
