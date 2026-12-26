package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/mcpserver"
	"github.com/Victoroide/axiom-engine/internal/metrics"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

const (
	// unmatchedRoute names every request that reached neither path.
	unmatchedRoute    = "unmatched"
	mcpAllowedHeaders = "Authorization, Content-Type, Accept, Mcp-Protocol-Version, Mcp-Method, Mcp-Name"
	// mcpAnswerGrace is how much longer a request lasts than the tool call in it,
	// so that a call that reached REQUEST_TIMEOUT can still be answered.
	mcpAnswerGrace = time.Second
)

var mcpExposedHeaders = strings.Join(exposedHeaders, ", ")

// MCPHTTP serves the protected remote MCP endpoint and its resource metadata.
// It is a separate listener from the HTTP API and shares only the verified
// identity settings and the Redis request budgets.
type MCPHTTP struct {
	cfg       config.Config
	remote    config.MCPHTTP
	logger    *slog.Logger
	admission *RedisAdmission
	lifecycle *mcpserver.Lifecycle
	proxies   proxyPolicy
	origins   mcpserver.OriginPolicy
	endpoint  http.Handler
	metrics   *metrics.Metrics
	metadata  []byte
	authority string
}

// NewMCPHTTP constructs the remote endpoint without opening a listener. It
// checks the shared request storage, so it fails before anything is served if
// Redis, the tenant quota or the verifier is not usable.
func NewMCPHTTP(cfg config.Config, remote config.MCPHTTP, deps Dependencies, version string) (*MCPHTTP, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	if cfg.TenantQuota == nil || remote.Verifier == nil || remote.PublicURL == "" {
		return nil, errors.New("remote MCP requires a tenant quota, a verifier and a public URL")
	}
	admission, err := NewRedisAdmission(cfg, logger)
	if err != nil {
		return nil, err
	}
	m := &MCPHTTP{
		cfg: cfg, remote: remote, logger: logger, admission: admission,
		lifecycle: mcpserver.NewLifecycle(context.Background()),
		proxies:   newProxyPolicy(cfg.TrustedProxies),
		origins:   mcpserver.NewOriginPolicy(remote.AllowedOrigins...),
		authority: strings.ToLower(remote.Authority()),
	}
	logKeyRefreshFailures(remote.Verifier, logger)
	if remote.MetricsAddr != "" {
		m.metrics = metrics.New()
		if deps.GraphReloadCounts != nil {
			m.metrics.RegisterGraphReload(deps.GraphReloadCounts)
		}
	} else if cfg.MetricsEnabled {
		logger.Warn("mcp.metrics_off", "detail", "METRICS_ENABLED=true has no effect with mcp-http until MCP_METRICS_ADDR is set")
	}
	gate := &mcpGate{verifier: remote.Verifier, admission: admission, proxies: m.proxies, metadata: remote.MetadataURL()}
	curriculum := deps.Curriculum
	if curriculum == nil {
		curriculum = graph.StaticCurriculum(deps.Graph)
	}
	m.endpoint, err = mcpserver.NewRemoteHandler(cfg, curriculum, deps.Planner, logger, version, mcpserver.RemoteOptions{
		Gate: gate, Caller: mcpCaller, Origins: m.origins, RequestTimeout: cfg.RequestTimeout + mcpAnswerGrace, ReadTimeout: cfg.ReadTimeout, Lifecycle: m.lifecycle, Metrics: m.metrics,
	})
	if err != nil {
		_ = admission.Close()
		return nil, err
	}
	m.metadata, err = json.Marshal(oauthex.ProtectedResourceMetadata{
		Resource:               remote.PublicURL,
		AuthorizationServers:   []string{remote.Issuer},
		ScopesSupported:        []string{mcpserver.ScopeGraphRead, mcpserver.ScopePlanGenerate},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "AxiomEngine tools",
	})
	if err != nil {
		_ = admission.Close()
		return nil, err
	}
	return m, nil
}

// Handler returns the endpoint's HTTP handler. Serve wraps it with TLS.
func (m *MCPHTTP) Handler() http.Handler { return http.HandlerFunc(m.serveHTTP) }

// Close releases the shared request storage.
func (m *MCPHTTP) Close() error { return m.admission.Close() }

type mcpResponse struct {
	http.ResponseWriter
	ctx    context.Context
	status int
	// undelivered is set when a write or a flush failed, or when the client had
	// left before a write was made. A client that leaves once a write succeeded
	// can have the complete answer, so that alone does not count.
	undelivered atomic.Bool
}

func (w *mcpResponse) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.noteDeparture()
	w.ResponseWriter.WriteHeader(status)
}

func (w *mcpResponse) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.noteDeparture()
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		w.undelivered.Store(true)
	}
	return n, err
}

func (w *mcpResponse) Flush() {
	if err := http.NewResponseController(w.ResponseWriter).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		w.undelivered.Store(true)
	}
}

// noteDeparture runs before a write, which cannot reach a client that has left.
func (w *mcpResponse) noteDeparture() {
	if api.ClientDisconnected(w.ctx) {
		w.undelivered.Store(true)
	}
}

// clientDisconnected tells that the answer did not reach the client. A drain or
// a deadline that ends the request is not the client leaving, unless a write
// failed. Without a written status, a client that left is all there is to see.
func (w *mcpResponse) clientDisconnected() bool {
	return w.undelivered.Load() || (w.status == 0 && api.ClientDisconnected(w.ctx))
}

// Unwrap lets the handler set deadlines on the underlying connection.
func (w *mcpResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// finalStatus is the status that the access record and the metric share. The
// protocol handler can return without writing one when the request ends. A tool
// call that times out or that shutdown cuts off is answered before that, so this
// is rare and not a server error: the caller left, the drain ended while the
// request was open, or net/http answered 200.
func (w *mcpResponse) finalStatus(ctx context.Context) int {
	switch {
	case w.status != 0:
		return w.status
	case ctx.Err() != nil:
		return api.CancellationFailure(ctx).Status
	}
	return http.StatusOK
}

func (m *MCPHTTP) serveHTTP(rw http.ResponseWriter, r *http.Request) {
	start := time.Now()
	id := uuid.NewString()
	info := &mcpRequest{}
	route := unmatchedRoute
	ctx, method, ip := r.Context(), r.Method, m.proxies.clientIP(r.RemoteAddr, r.Header.Values("X-Forwarded-For"))
	w := &mcpResponse{ResponseWriter: rw, ctx: ctx}
	defer func() {
		if recovered := recover(); recovered != nil {
			if err, ok := recovered.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(recovered)
			}
			telemetry.LogRequestPanic(ctx, m.logger, "panic.recovered", id)
			if w.status == 0 {
				writeMCPJSON(w, http.StatusInternalServerError, domain.ErrorResponse{Error: "internal_error", Details: "Internal Server Error"})
			}
		}
		elapsed, status := time.Since(start), w.finalStatus(ctx)
		m.observe(route, method, status, elapsed)
		m.logger.InfoContext(ctx, "mcp.access", mcpAccess(id, method, route, status, elapsed, ip, info, w.clientDisconnected())...)
	}()
	h := w.Header()
	h.Set("X-Request-ID", id)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	if r.ProtoMajor == 1 && r.Body != http.NoBody {
		// Otherwise net/http sends an answer only after the rest of the body has
		// arrived. Authenticate removes the header, because then the body is read.
		h.Set("Connection", "close")
	}
	if !m.hostAllowed(r.Host) {
		writeMCPJSON(w, http.StatusForbidden, domain.ErrorResponse{Error: "forbidden", Details: "unexpected host"})
		return
	}
	if !m.origins.Allows(r.Header) {
		writeMCPJSON(w, http.StatusForbidden, domain.ErrorResponse{Error: "forbidden", Details: "unexpected origin"})
		return
	}
	// Metadata is cacheable, and the allowed origin changes its headers.
	h.Add("Vary", "Origin")
	origin := r.Header.Get("Origin")
	if origin != "" {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Expose-Headers", mcpExposedHeaders)
	}
	switch r.URL.Path {
	case config.MCPEndpointPath:
		route = config.MCPEndpointPath
		if origin != "" && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			m.preflight(w, http.MethodPost)
			return
		}
		r = r.WithContext(context.WithValue(telemetry.WithRequestID(r.Context(), id), mcpRequestKey{}, info))
		m.endpoint.ServeHTTP(w, r)
	case config.MCPMetadataPath:
		route = "metadata"
		switch {
		case origin != "" && r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "":
			m.preflight(w, "GET, HEAD")
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			h.Set("Content-Type", "application/json")
			h.Set("Cache-Control", "public, max-age=300")
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				_, _ = w.Write(m.metadata)
			}
		default:
			h.Set("Allow", "GET, HEAD, OPTIONS")
			writeMCPJSON(w, http.StatusMethodNotAllowed, domain.ErrorResponse{Error: "method_not_allowed", Details: "Method Not Allowed"})
		}
	default:
		writeMCPJSON(w, http.StatusNotFound, domain.ErrorResponse{Error: "not_found", Details: "Not Found"})
	}
}

// preflight answers a browser's permission check. It names what an allowed
// origin may send and never reaches authentication or a tool.
func (m *MCPHTTP) preflight(w http.ResponseWriter, methods string) {
	h := w.Header()
	h.Set("Access-Control-Allow-Methods", methods)
	h.Set("Access-Control-Allow-Headers", mcpAllowedHeaders)
	h.Set("Access-Control-Max-Age", "600")
	w.WriteHeader(http.StatusNoContent)
}

// hostAllowed accepts only the configured public authority, so a request
// reaching the listener under another name, such as through DNS rebinding, is
// refused. The default HTTPS port may be written or omitted.
func (m *MCPHTTP) hostAllowed(host string) bool {
	host = strings.ToLower(host)
	return host == m.authority || (!strings.Contains(m.authority, ":") && host == m.authority+":443") ||
		(strings.HasPrefix(m.authority, "[") && strings.HasSuffix(m.authority, "]") && host == m.authority+":443")
}

// observe counts one request under labels that a caller cannot extend.
func (m *MCPHTTP) observe(route, method string, status int, elapsed time.Duration) {
	label := unmatchedRoute
	if route != unmatchedRoute {
		label = traceMethod(method)
	}
	m.metrics.ObserveHTTP(route, label, status, elapsed)
}

func mcpAccess(id, method, route string, status int, elapsed time.Duration, ip string, info *mcpRequest, disconnected bool) []any {
	attrs := []any{"request_id", id, "method", traceMethod(method), "path", route, "status", status, "duration_ms", float64(elapsed.Microseconds()) / 1000, "ip", ip}
	if info.method != "" {
		attrs = append(attrs, "rpc_method", info.method)
	}
	if info.tool != "" {
		attrs = append(attrs, "tool", info.tool)
	}
	if info.earlier {
		attrs = append(attrs, "older_revision", true)
	}
	if info.reason != "" {
		attrs = append(attrs, "reason", info.reason)
	}
	if info.tokenCheck != "" {
		attrs = append(attrs, "token_check", info.tokenCheck)
	}
	if disconnected {
		attrs = append(attrs, "client_disconnected", true)
	}
	return attrs
}
