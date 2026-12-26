// Package server constructs the service HTTP application.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/gofiber/fiber/v3"
	"github.com/gofiber/fiber/v3/middleware/adaptor"
	"github.com/gofiber/fiber/v3/middleware/cors"
	"github.com/gofiber/fiber/v3/middleware/helmet"
	"github.com/gofiber/fiber/v3/middleware/limiter"
	"github.com/gofiber/fiber/v3/middleware/recover"
	"github.com/gofiber/fiber/v3/middleware/requestid"
	"github.com/google/uuid"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/api"
	"github.com/Victoroide/axiom-engine/internal/auth"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/idempotency"
	"github.com/Victoroide/axiom-engine/internal/metrics"
	"github.com/Victoroide/axiom-engine/internal/service"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

var clientRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// exposedHeaders lets pages of allowed origins read what the API reference tells
// clients to use. The HTTP API and mcp-http both send these headers.
var exposedHeaders = []string{"X-Request-ID", "Retry-After", "WWW-Authenticate", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset"}

var errRecoveredPanic = errors.New("route handler panicked")

var previousTokenWarnings = &previousTokenLogGate{}

type previousTokenLogGate struct {
	mu   sync.Mutex
	last time.Time
}

func (g *previousTokenLogGate) allow(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.last.IsZero() && now.Sub(g.last) < time.Minute {
		return false
	}
	g.last = now
	return true
}

// Dependencies supplies the curriculum, external planner, logger and optional link policy.
type Dependencies struct {
	Graph              *graph.InMemoryGraph // Used for startup-only graphs when Curriculum is nil.
	Curriculum         *graph.Curriculum
	GraphReloadCounts  func() (published, failed uint64)
	Planner            service.Planner
	Logger             *slog.Logger
	ResourceLinkPolicy service.ResourceLinkPolicy
}

// New constructs an application without opening a listener.
// It panics on storage initialization failure; NewWithError returns that error.
func New(cfg config.Config, deps Dependencies) *fiber.App {
	app, err := NewWithError(cfg, deps)
	if err != nil {
		panic(err)
	}
	return app
}

// NewWithError constructs an application after checking optional shared storage.
func NewWithError(cfg config.Config, deps Dependencies) (*fiber.App, error) {
	logger := deps.Logger
	if logger == nil {
		logger = slog.Default()
	}
	admission, err := NewRedisAdmission(cfg, logger)
	if err != nil {
		return nil, err
	}
	return newWithRedisAdmission(cfg, deps, logger, admission), nil
}

func newWithRedisAdmission(cfg config.Config, deps Dependencies, logger *slog.Logger, admission *RedisAdmission) *fiber.App {
	var recorder *metrics.Metrics
	if cfg.MetricsEnabled {
		recorder = metrics.New()
		if deps.GraphReloadCounts != nil {
			recorder.RegisterGraphReload(deps.GraphReloadCounts)
		}
	}
	errorHandler := newErrorHandler(logger)
	app := newApp(cfg, errorHandler)
	app.State().Set(listenerSettingsKey, listenerSettings{mode: cfg.HTTPListener, logger: logger})
	app.State().Set(traceSettingsKey, traceSettings{capture: cfg.Tracing.CaptureContent(), langsmith: cfg.LangSmith.Enabled})
	app.State().Set(drainStateKey, &drainState{delay: cfg.ShutdownDrainDelay})
	useMiddleware(app, cfg, logger, errorHandler, recorder)
	registerPublicRoutes(app, cfg)
	if recorder != nil {
		app.Get("/metrics", adaptor.HTTPHandler(recorder.Handler()))
	}
	registerAPI(app, cfg, deps, logger, recorder, admission)
	app.State().Set(routesKey, app.GetRoutes(true))
	wrapHTTPHandler(app, cfg, logger, errorHandler, recorder)
	if admission != nil {
		app.Hooks().OnPostShutdown(func(_ error) error { return admission.Close() })
	}
	return app
}

// wrapHTTPHandler answers and records the requests that Fiber runs no middleware
// for, because the router does not know their method. It also checks the token of a
// request before a longer body is read.
func wrapHTTPHandler(app *fiber.App, cfg config.Config, logger *slog.Logger, errorHandler fiber.ErrorHandler, recorder *metrics.Metrics) {
	tracing := cfg.Tracing.Enabled || cfg.LangSmith.Enabled
	methods := make(map[string]struct{}, len(app.Config().RequestMethods))
	for _, method := range app.Config().RequestMethods {
		methods[method] = struct{}{}
	}
	unrouted := func(ctx *fasthttp.RequestCtx, answer func(fiber.Ctx) error) {
		start := time.Now()
		c := app.AcquireCtx(ctx)
		defer app.ReleaseCtx(c)
		setRequestContext(c)
		id := c.Get("X-Request-ID")
		if !clientRequestIDPattern.MatchString(id) {
			id = uuid.NewString()
		}
		c.Set("X-Request-ID", id)
		if tracing {
			span := startRequestTrace(c)
			defer span.End()
			defer finishRequestTrace(c, span, nil)
		}
		setSecurityHeaders(c, securityHeaders)
		if err := answer(c); err != nil {
			logger.ErrorContext(c.Context(), "request.failed", "request_id", id, "error_class", "internal_error")
		}
		captureHTTP(c).observe(logger, recorder, start, clientLeft(c))
	}
	server := app.Server()
	handler, reject := server.Handler, server.ErrorHandler
	server.Handler = func(ctx *fasthttp.RequestCtx) {
		if cfg.VerifiedAuth != nil && nativeCredentialTrailer(&ctx.Request.Header) {
			ctx.SetUserValue(credentialTrailerKey{}, true)
			defer ctx.RemoveUserValue(credentialTrailerKey{})
		}
		if _, ok := methods[string(ctx.Method())]; ok {
			handler(ctx)
			return
		}
		unrouted(ctx, func(c fiber.Ctx) error { return errorHandler(c, fiber.ErrNotImplemented) })
	}
	if !cfg.AuthDisabled {
		server.HeaderReceived = limitBodyWithoutToken(cfg, app.Config().BodyLimit)
	}
	server.ErrorHandler = func(ctx *fasthttp.RequestCtx, err error) {
		// Only the client's connection can fail while a request is read. Fiber
		// answers 502 for that, which would count as a failure of the service.
		var broken net.Error
		if errors.As(err, &broken) && !broken.Timeout() {
			err = io.ErrUnexpectedEOF
		}
		if conn, ok := ctx.Conn().(*discardConn); ok && errors.Is(err, fasthttp.ErrBodyTooLarge) {
			conn.unread.Store(true)
		}
		if header := &ctx.Request.Header; !cfg.AuthDisabled && errors.Is(err, fasthttp.ErrBodyTooLarge) && header.ContentLength() <= app.Config().BodyLimit && !hasCredential(header) {
			// Only the limit for a caller without a token was exceeded.
			ctx.Request.ResetBody()
			server.Handler(ctx)
			ctx.Response.SkipBody = ctx.IsHead()
			return
		}
		if _, ok := methods[string(ctx.Method())]; ok {
			reject(ctx, err)
			return
		}
		unrouted(ctx, func(fiber.Ctx) error { reject(ctx, err); return nil })
	}
}

// securityHeaders configures the helmet middleware for every routed response.
var securityHeaders = helmet.ConfigDefault

// setSecurityHeaders writes the headers the helmet middleware sets for cfg, for
// responses answered before the middleware chain runs.
func setSecurityHeaders(c fiber.Ctx, cfg helmet.Config) {
	for _, header := range [...][2]string{
		{fiber.HeaderXXSSProtection, cfg.XSSProtection},
		{fiber.HeaderXContentTypeOptions, cfg.ContentTypeNosniff},
		{fiber.HeaderXFrameOptions, cfg.XFrameOptions},
		{"Cross-Origin-Embedder-Policy", cfg.CrossOriginEmbedderPolicy},
		{"Cross-Origin-Opener-Policy", cfg.CrossOriginOpenerPolicy},
		{"Cross-Origin-Resource-Policy", cfg.CrossOriginResourcePolicy},
		{"Origin-Agent-Cluster", cfg.OriginAgentCluster},
		{"Referrer-Policy", cfg.ReferrerPolicy},
		{"X-DNS-Prefetch-Control", cfg.XDNSPrefetchControl},
		{"X-Download-Options", cfg.XDownloadOptions},
		{"X-Permitted-Cross-Domain-Policies", cfg.XPermittedCrossDomain},
		{fiber.HeaderPermissionsPolicy, cfg.PermissionPolicy},
	} {
		if header[1] != "" {
			c.Set(header[0], header[1])
		}
	}
	if cfg.ContentSecurityPolicy != "" {
		name := fiber.HeaderContentSecurityPolicy
		if cfg.CSPReportOnly {
			name = fiber.HeaderContentSecurityPolicyReportOnly
		}
		c.Set(name, cfg.ContentSecurityPolicy)
	}
	if c.Secure() && cfg.HSTSMaxAge > 0 {
		value := "max-age=" + strconv.Itoa(cfg.HSTSMaxAge)
		if !cfg.HSTSExcludeSubdomains {
			value += "; includeSubDomains"
		}
		if cfg.HSTSPreloadEnabled {
			value += "; preload"
		}
		c.Set(fiber.HeaderStrictTransportSecurity, value)
	}
}

func newApp(cfg config.Config, errorHandler fiber.ErrorHandler) *fiber.App {
	return fiber.New(fiber.Config{
		AppName:            "axiom-engine",
		BodyLimit:          64 * 1024,
		ReadTimeout:        cfg.ReadTimeout,
		WriteTimeout:       cfg.WriteTimeout,
		IdleTimeout:        cfg.IdleTimeout,
		JSONEncoder:        json.Marshal,
		JSONDecoder:        json.Unmarshal,
		ErrorHandler:       errorHandler,
		TrustProxy:         true,
		TrustProxyConfig:   fiber.TrustProxyConfig{Proxies: cfg.TrustedProxies},
		ProxyHeader:        fiber.HeaderXForwardedFor,
		EnableIPValidation: true,
	})
}

func useMiddleware(app *fiber.App, cfg config.Config, logger *slog.Logger, errorHandler fiber.ErrorHandler, recorder *metrics.Metrics) {
	app.Use(func(c fiber.Ctx) error {
		setRequestContext(c)
		if status := c.Response().StatusCode(); status >= 400 {
			c.Locals(parserRejectionKey{}, parserRejection{status: status, route: rejectedRoute(c)})
		}
		return c.Next()
	})
	app.Use(func(c fiber.Ctx) error {
		if !clientRequestIDPattern.MatchString(c.Get("X-Request-ID")) {
			c.Request().Header.Del("X-Request-ID")
		}
		return c.Next()
	})
	app.Use(requestid.New())
	if cfg.Tracing.Enabled || cfg.LangSmith.Enabled {
		app.Use(traceRequest)
	}
	app.Use(func(c fiber.Ctx) error {
		start := time.Now()
		err := c.Next()
		if err != nil {
			if handleErr := errorHandler(c, err); handleErr != nil {
				return handleErr
			}
		}
		keepParserAnswer(c)

		observation := captureHTTP(c)
		if done := api.StreamCompletion(c); done != nil {
			go func() { observation.observe(logger, recorder, start, <-done) }()
		} else {
			observation.observe(logger, recorder, start, clientLeft(c))
		}
		return nil
	})
	app.Use(recover.New(recover.Config{PanicHandler: func(fiber.Ctx, any) error {
		return errRecoveredPanic
	}}))
	app.Use(helmet.New(securityHeaders))
	if len(cfg.CORSAllowedOrigins) > 0 {
		app.Use(cors.New(cors.Config{AllowOrigins: cfg.CORSAllowedOrigins, AllowMethods: []string{"GET", "POST", "HEAD", "OPTIONS"}, AllowHeaders: []string{"Origin", "Content-Type", "Accept", "Authorization", "X-Internal-Token", "X-Request-ID", "Idempotency-Key"}, ExposeHeaders: slices.Concat(exposedHeaders, []string{"Idempotent-Replayed"}), MaxAge: 3600}))
	}
}

type bridgedRequest interface {
	requestContext() context.Context
	requestRejection() int
	clientLeft() bool
}

func bridgeRequest(c fiber.Ctx) bridgedRequest {
	peer, _ := c.RequestCtx().Conn().(bridgedRequest)
	return peer
}

func setRequestContext(c fiber.Ctx) {
	if peer := bridgeRequest(c); peer != nil {
		c.SetContext(peer.requestContext())
		if status := peer.requestRejection(); status != 0 {
			c.Status(status)
		}
	} else if base, ok := fiber.GetState[context.Context](c.App().State(), requestContextKey); ok {
		c.SetContext(base)
	}
}

// clientLeft reports that the peer closed the connection before the answer. The
// bridge notes it for a rejected request, whose middleware has a live context.
func clientLeft(c fiber.Ctx) bool {
	peer := bridgeRequest(c)
	return api.ClientDisconnected(c.Context()) || (peer != nil && peer.clientLeft())
}

type httpObservation struct {
	ctx         context.Context
	route       string
	routeMethod string
	method      string
	ip          string
	requestID   string
	status      int
	reason      string
	tokenCheck  string
}

func captureHTTP(c fiber.Ctx) httpObservation {
	observation := httpObservation{ctx: c.Context(), route: "unmatched", routeMethod: "unmatched", method: strings.Clone(traceMethod(c.Method())), ip: strings.Clone(c.IP()), requestID: strings.Clone(c.GetRespHeader("X-Request-ID")), status: c.Response().StatusCode()}
	if observation.status == fiber.StatusTooManyRequests {
		observation.reason, _ = c.Locals(limitReasonKey{}).(string)
	}
	if observation.status == fiber.StatusUnauthorized {
		observation.tokenCheck, _ = c.Locals(tokenCheckKey{}).(string)
	}
	if route := requestRoute(c); route != nil {
		observation.route, observation.routeMethod = route.Path, observation.method
	}
	return observation
}

func (o httpObservation) observe(logger *slog.Logger, recorder *metrics.Metrics, start time.Time, disconnected bool) {
	elapsed := time.Since(start)
	if recorder != nil {
		recorder.ObserveHTTP(o.route, o.routeMethod, o.status, elapsed)
	}
	attrs := []any{"request_id", o.requestID, "method", o.method, "path", o.route, "status", o.status, "duration_ms", float64(elapsed.Microseconds()) / 1000, "ip", o.ip}
	if o.reason != "" {
		attrs = append(attrs, "reason", o.reason)
	}
	if o.tokenCheck != "" {
		attrs = append(attrs, "token_check", o.tokenCheck)
	}
	if disconnected {
		attrs = append(attrs, "client_disconnected", true)
	}
	logger.InfoContext(o.ctx, "http.access", attrs...)
}

func registerPublicRoutes(app *fiber.App, cfg config.Config) {
	app.Get("/health", healthHandler)
	app.Get("/livez", livenessHandler)
	app.Get("/readyz", readinessHandler)
	if !cfg.SwaggerEnabled {
		return
	}
	registerReference(app)
}

func registerAPI(app *fiber.App, cfg config.Config, deps Dependencies, logger *slog.Logger, recorder *metrics.Metrics, admission *RedisAdmission) {
	if cfg.AuthDisabled {
		logger.Warn("auth.disabled")
	} else if cfg.VerifiedAuth == nil {
		app.Use("/api/v1", internalTokenMiddleware(tokenDigests(cfg.InternalToken, cfg.InternalTokenPrevious), logger, recorder))
	}
	limitConfig := limiter.Config{Max: cfg.RateLimitMax, Expiration: cfg.RateLimitWindow, LimiterMiddleware: memoryWindow{}, KeyGenerator: rateLimitKey, LimitReached: func(c fiber.Ctx) error {
		c.Locals(limitReasonKey{}, limitReasonAddress)
		return c.Status(fiber.StatusTooManyRequests).JSON(rateLimitExceeded)
	}}
	if admission != nil {
		limitConfig.Storage = admission.storage
		limitConfig.LimiterMiddleware = admission.redisWindow
	}
	limit := limiter.New(limitConfig)
	verified := verifiedAccess{verifier: cfg.VerifiedAuth, limit: limit}
	if cfg.TenantQuota != nil {
		verified.admission = admission
	}
	if cfg.VerifiedAuth == nil {
		app.Use("/api/v1", limit)
	} else {
		logKeyRefreshFailures(cfg.VerifiedAuth, logger)
		app.Use("/api/v1", verified.authorize)
	}
	app.Use("/api/v1", receiveBody, limitAnswers())
	var resourceLinks *service.ResourceLinkChecker
	if cfg.ResourceLinks.Enabled {
		resourceLinks = service.NewResourceLinkChecker(cfg.ResourceLinks.Timeout, deps.ResourceLinkPolicy, recorder)
	}
	curriculum := deps.Curriculum
	if curriculum == nil {
		curriculum = graph.StaticCurriculum(deps.Graph)
	}
	reasoning := service.NewReasoningServiceWithCurriculum(curriculum, deps.Planner, service.Options{ResourceLinks: resourceLinks, ApprovedLinksOnly: cfg.ResourceLinks.ApprovedOnly, PromptBudget: cfg.PromptBudget, PreserveDisplayJoins: cfg.PreserveDisplayJoins, LLMTimeout: cfg.LLMTimeout, MaxFailedTopics: cfg.MaxFailedTopics, MaxMasteredTopics: cfg.Mastery.MaxTopics, MaxConcurrency: cfg.LLMMaxConcurrency, MaxRetriesPerPlan: cfg.LLMRetriesPerPlan, QueueTimeout: cfg.LLMQueueTimeout, Logger: logger, Metrics: recorder})
	var replay fiber.Handler
	if cfg.Idempotency.TTL > 0 {
		var store idempotency.Store = idempotency.NewMemory(cfg.Idempotency.TTL, cfg.Idempotency.MaxEntries)
		if admission != nil {
			store = idempotency.NewRedis(admission.storage.Conn(), cfg.Idempotency.TTL, cfg.RequestTimeout+3*time.Second)
		}
		replay = api.Idempotency(store, replayNamespace(cfg), logger)
	}
	api.NewHandler(reasoning, curriculum, cfg.RequestTimeout, cfg.MaxFailedTopics, cfg.Mastery.MaxTopics, cfg.MaxStudyOrderTargets(), logger).RegisterRoutes(app, replay)
}

// healthHandler provides the legacy liveness alias.
// @Summary Health check
// @ID getHealth
// @Description Alias of /livez, reporting process liveness without authorization.
// @Tags System
// @Produce json
// @Success 200 {object} domain.HealthResponse
// @Failure 400 {object} domain.ErrorResponse "Malformed HTTP request"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout"
// @Failure 413 {object} domain.ErrorResponse "Request body exceeds 64 KiB"
// @Failure 431 {object} domain.ErrorResponse "Request headers exceed the server limit"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Router /health [get]
func healthHandler(c fiber.Ctx) error { return livenessHandler(c) }

// livenessHandler reports process liveness.
// @Summary Liveness probe
// @ID getLivez
// @Description Return process liveness, including during shutdown draining, without authorization.
// @Tags System
// @Produce json
// @Success 200 {object} domain.HealthResponse
// @Failure 400 {object} domain.ErrorResponse "Malformed HTTP request"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout"
// @Failure 413 {object} domain.ErrorResponse "Request body exceeds 64 KiB"
// @Failure 431 {object} domain.ErrorResponse "Request headers exceed the server limit"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Router /livez [get]
func livenessHandler(c fiber.Ctx) error { return c.JSON(domain.HealthResponse{Status: "ok"}) }

// readinessHandler reports whether the process is accepting traffic.
// @Summary Readiness probe
// @ID getReadyz
// @Description Return local readiness without authorization or upstream calls; report draining during shutdown.
// @Tags System
// @Produce json
// @Success 200 {object} domain.HealthResponse
// @Failure 400 {object} domain.ErrorResponse "Malformed HTTP request"
// @Failure 408 {object} domain.ErrorResponse "Request not read within the 10 s read timeout"
// @Failure 413 {object} domain.ErrorResponse "Request body exceeds 64 KiB"
// @Failure 503 {object} domain.HealthResponse "Server draining"
// @Failure 431 {object} domain.ErrorResponse "Request headers exceed the server limit"
// @Header all {string} X-Request-ID "Resolved request correlation identifier"
// @Router /readyz [get]
func readinessHandler(c fiber.Ctx) error {
	state := fiber.MustGetState[*drainState](c.App().State(), drainStateKey)
	if state.draining.Load() {
		return c.Status(fiber.StatusServiceUnavailable).JSON(domain.HealthResponse{Status: "draining"})
	}
	return c.JSON(domain.HealthResponse{Status: "ok"})
}

func newErrorHandler(logger *slog.Logger) fiber.ErrorHandler {
	return func(c fiber.Ctx, err error) error {
		status := fiber.StatusInternalServerError
		var fiberErr *fiber.Error
		if errors.As(err, &fiberErr) {
			status = fiberErr.Code
		}
		if peer := bridgeRequest(c); peer != nil && peer.requestRejection() != 0 {
			status = peer.requestRejection()
		}
		code := strings.ReplaceAll(strings.ToLower(http.StatusText(status)), " ", "_")
		message := http.StatusText(status)
		// A 501 reflects the client's choice of method; its access record is enough.
		if status >= 500 && status != fiber.StatusNotImplemented {
			if status == 500 {
				code = "internal_error"
			}
			if errors.Is(err, errRecoveredPanic) {
				telemetry.LogRequestPanic(c.Context(), logger, "panic.recovered", requestid.FromContext(c))
			} else {
				logger.ErrorContext(c.Context(), "request.failed", "request_id", c.GetRespHeader("X-Request-ID"), "error_class", code)
			}
		}
		if status == 413 {
			code = "payload_too_large"
		}
		// Parser-level failures may precede request middleware.
		if c.GetRespHeader("X-Request-ID") == "" {
			c.Set("X-Request-ID", uuid.NewString())
		}
		return c.Status(status).JSON(domain.ErrorResponse{Error: code, Details: message})
	}
}

const routesKey = "routes"

type parserRejectionKey struct{}

// parserRejection describes a request that the HTTP parser refused, for example
// because its body is too large or never arrived. Fiber sets the parser's status,
// runs the middleware but no route handler, and then writes the parser's answer.
type parserRejection struct {
	status int
	route  *fiber.Route // nil if the request names no route
}

// rejectedRoute finds the route of a request that the parser refused, because
// Fiber reports no endpoint for it. A HEAD request uses the route of GET.
func rejectedRoute(c fiber.Ctx) *fiber.Route {
	routes, _ := fiber.GetState[[]fiber.Route](c.App().State(), routesKey)
	for i := range routes {
		route := &routes[i]
		methodMatches := route.Method == c.Method() || (c.Method() == fiber.MethodHead && route.Method == fiber.MethodGet)
		if methodMatches && fiber.RoutePatternMatch(c.Path(), route.Path, c.App().Config()) {
			return route
		}
	}
	return nil
}

// requestRoute returns the route that the request names, or nil.
func requestRoute(c fiber.Ctx) *fiber.Route {
	if endpoint := c.Endpoint(); endpoint != nil {
		return endpoint
	}
	rejection, _ := c.Locals(parserRejectionKey{}).(parserRejection)
	return rejection.route
}

// keepParserAnswer discards what the middleware answered to a request that the
// parser refused, such as a 401 or 429. The middleware checks and charges the
// caller as always, but the client gets the parser's answer, so the records must
// show that status. Neither waiting nor another token makes the request
// acceptable. The trace reads its error type from the body.
func keepParserAnswer(c fiber.Ctx) {
	rejection, rejected := c.Locals(parserRejectionKey{}).(parserRejection)
	if !rejected {
		return
	}
	response := c.Status(rejection.status).Response()
	response.Header.Del(fiber.HeaderRetryAfter)
	response.Header.Del(fiber.HeaderWWWAuthenticate)
	response.ResetBody()
}

func rateLimitKey(c fiber.Ctx) string {
	return normalizeRateLimitIP(c.IP())
}

func normalizeRateLimitIP(ip string) string {
	address, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	address = address.Unmap()
	if address.Is6() {
		return netip.PrefixFrom(address, 64).Masked().String()
	}
	return address.String()
}

func tokenDigests(tokens ...string) [][sha256.Size]byte {
	digests := make([][sha256.Size]byte, 0, len(tokens))
	for _, token := range tokens {
		if token != "" {
			digests = append(digests, sha256.Sum256([]byte(token)))
		}
	}
	return digests
}

// matchToken compares with every accepted token, so that the time does not tell which
// one matched. The previous token is the second one.
func matchToken(expected [][sha256.Size]byte, provided string) (valid, previous bool) {
	digest := sha256.Sum256([]byte(provided))
	matched, previousMatched := 0, 0
	for i := range expected {
		match := subtle.ConstantTimeCompare(digest[:], expected[i][:])
		matched |= match
		if i == 1 {
			previousMatched = match
		}
	}
	return provided != "" && matched == 1, previousMatched == 1
}

func internalTokenMiddleware(expected [][sha256.Size]byte, logger *slog.Logger, recorder *metrics.Metrics) fiber.Handler {
	return func(c fiber.Ctx) error {
		valid, previous := matchToken(expected, presentedCredential(&c.Request().Header))
		if !valid {
			return c.Status(fiber.StatusUnauthorized).JSON(domain.ErrorResponse{Error: "unauthorized", Details: "missing or invalid internal token"})
		}
		if previous {
			recorder.ObservePreviousToken()
			if previousTokenWarnings.allow(time.Now()) {
				logger.WarnContext(c.Context(), "auth.previous_token_used", "request_id", requestid.FromContext(c))
			}
		}
		return c.Next()
	}
}

func presentedCredential(header *fasthttp.RequestHeader) string {
	provided := string(header.Peek("X-Internal-Token"))
	if provided == "" {
		if scheme, token, ok := strings.Cut(string(header.Peek("Authorization")), " "); ok && strings.EqualFold(scheme, "Bearer") {
			provided = token
		}
	}
	return provided
}

func hasCredential(header *fasthttp.RequestHeader) bool {
	return len(header.PeekAll("X-Internal-Token")) != 0 || len(header.PeekAll("Authorization")) != 0
}

// bodyWithoutToken is how much of a body the service reads for a caller without a
// valid token. The end of a shorter body still decides the status of a broken request.
const bodyWithoutToken = 4 << 10

// limitBodyWithoutToken checks the token of a request whose body is longer, or of
// unknown length, before the body is read. It removes a token that is not valid, so
// the middleware refuses the request even if the token would be valid a moment later,
// and leaves the check that failed in tokenCheckHeader for the access record.
// A token that cannot be checked, because no keys are available, stays.
func limitBodyWithoutToken(cfg config.Config, limit int) func(*fasthttp.RequestHeader) fasthttp.RequestConfig {
	digests := tokenDigests(cfg.InternalToken, cfg.InternalTokenPrevious)
	verify := func(header *fasthttp.RequestHeader) (valid bool, check string) {
		if cfg.VerifiedAuth == nil {
			matched, _ := matchToken(digests, presentedCredential(header))
			return matched, ""
		}
		_, err := cfg.VerifiedAuth.Verify(context.Background(), verifiedBearer(header))
		return !errors.Is(err, auth.ErrInvalidToken), failedTokenCheck(err)
	}
	return func(header *fasthttp.RequestHeader) (request fasthttp.RequestConfig) {
		// The length is -1 for a chunked body and -2 without a body.
		if length := header.ContentLength(); (length != -1 && length <= bodyWithoutToken) || length > limit {
			return request
		}
		valid, check := verify(header)
		if valid {
			return request
		}
		header.Del("X-Internal-Token")
		header.Del("Authorization")
		if check != "" {
			header.Set(tokenCheckHeader, check)
		}
		request.MaxRequestBodySize = bodyWithoutToken
		return request
	}
}
