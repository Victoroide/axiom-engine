package server

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"

	"github.com/Victoroide/axiom-engine/internal/api"
)

type httpPeerKey struct{}

// http2Limits applies to each HTTP/2 connection. Clients can send frames of up to
// 16 KiB, the default of the protocol, and 100 requests at the same time, the
// smallest number that the protocol recommends.
var http2Limits = http.HTTP2Config{MaxReadFrameSize: 16 << 10, MaxConcurrentStreams: 100}

func newHTTPServer(app *fiber.App, drain context.Context) *http.Server {
	// Prepare the router once. The server handler also applies the application's
	// policy for HTTP methods Fiber cannot route.
	_ = app.Handler()
	fiberServer := app.Server()
	cfg := app.Config()
	var protocols http.Protocols
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	base := api.WithPeerCancellation(drain)
	bridge := &httpBridge{dispatch: fiberServer.Handler, reject: fiberServer.ErrorHandler, received: fiberServer.HeaderReceived, limit: int64(cfg.BodyLimit), logger: fiberServer.Logger}
	return &http.Server{
		Handler:      bridge,
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
		IdleTimeout:  cfg.IdleTimeout,
		// net/http adds 4 KiB to this value for HTTP/1.1, but only 320 bytes for
		// HTTP/2, where each header field also counts 32 bytes.
		MaxHeaderBytes:               8 * 1024,
		DisableGeneralOptionsHandler: true,
		Protocols:                    &protocols,
		HTTP2:                        &http2Limits,
		BaseContext:                  func(net.Listener) context.Context { return base },
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			socket, _ := conn.(*httpReadConn)
			return context.WithValue(ctx, httpPeerKey{}, &httpPeer{local: conn.LocalAddr(), remote: conn.RemoteAddr(), socket: socket})
		},
	}
}

// httpPeer exposes socket metadata and the request context to Fiber. Fiber
// cannot read or write a socket that net/http may be sharing across streams.
type httpPeer struct {
	local, remote net.Addr
	incoming      context.Context
	socket        *httpReadConn
	rejection     int
	left          bool
}

func (p *httpPeer) requestContext() context.Context { return p.incoming }
func (p *httpPeer) requestRejection() int           { return p.rejection }
func (p *httpPeer) clientLeft() bool                { return p.left }
func (p *httpPeer) LocalAddr() net.Addr             { return p.local }
func (p *httpPeer) RemoteAddr() net.Addr            { return p.remote }
func (*httpPeer) Read([]byte) (int, error)          { return 0, io.ErrClosedPipe }
func (*httpPeer) Write([]byte) (int, error)         { return 0, io.ErrClosedPipe }
func (*httpPeer) Close() error                      { return io.ErrClosedPipe }
func (*httpPeer) SetDeadline(time.Time) error       { return io.ErrClosedPipe }
func (*httpPeer) SetReadDeadline(time.Time) error   { return io.ErrClosedPipe }
func (*httpPeer) SetWriteDeadline(time.Time) error {
	return io.ErrClosedPipe
}

type httpTLSPeer struct {
	*httpPeer
	state *tls.ConnectionState
}

func (*httpTLSPeer) Handshake() error                       { return nil }
func (p *httpTLSPeer) ConnectionState() tls.ConnectionState { return *p.state }

type httpBridge struct {
	dispatch fasthttp.RequestHandler
	reject   func(*fasthttp.RequestCtx, error)
	received func(*fasthttp.RequestHeader) fasthttp.RequestConfig // Can be nil.
	logger   fasthttp.Logger
	limit    int64
}

type httpExchange struct {
	ctx     fasthttp.RequestCtx
	peer    httpPeer
	tlsPeer httpTLSPeer
	buffer  [4096]byte
}

var httpExchanges = sync.Pool{New: func() any { return new(httpExchange) }}

func (h *httpBridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	exchange := httpExchanges.Get().(*httpExchange)
	fctx := &exchange.ctx
	peer, _ := r.Context().Value(httpPeerKey{}).(*httpPeer)
	if peer != nil {
		exchange.peer = *peer
	}
	exchange.peer.incoming = r.Context()
	var conn net.Conn = &exchange.peer
	if r.TLS != nil {
		exchange.tlsPeer = httpTLSPeer{httpPeer: &exchange.peer, state: r.TLS}
		conn = &exchange.tlsPeer
	}
	fctx.Init2(conn, h.logger, true)
	defer func() {
		fctx.Request.Reset()
		fctx.Response.Reset()
		exchange.peer = httpPeer{}
		exchange.tlsPeer = httpTLSPeer{}
		httpExchanges.Put(exchange)
	}()

	// net/http moves chunked declarations to Trailer before the first body
	// read. With fixed-length framing, the raw header still holds the list.
	if declarations := r.Header["Trailer"]; r.ProtoMajor == 1 && (len(r.Trailer) != 0 || len(declarations) != 0) {
		if err := validateHTTP1Trailers(r.Trailer, declarations); err != nil {
			// Reject like a Fiber header error before copying request metadata.
			w.Header().Set("Connection", "close")
			h.reject(fctx, err)
			writeHTTPResponse(w, r.Method, &fctx.Response, exchange.buffer[:])
			return
		}
	}

	req := &fctx.Request
	req.Header.SetMethod(r.Method)
	target := r.RequestURI
	if !strings.HasPrefix(target, "/") {
		target = r.URL.RequestURI()
	}
	req.SetRequestURI(target)
	req.Header.SetHost(r.Host)
	switch {
	case r.ProtoMajor == 2:
		req.Header.SetProtocol("HTTP/2")
	case r.Proto != "HTTP/1.1":
		req.Header.SetProtocol(r.Proto)
	}
	for name, values := range r.Header {
		if name == "X-Forwarded-For" && len(values) > 1 {
			// Keep the proxy chain in wire order even if Fiber deletes a
			// different header and rearranges its header buffer.
			req.Header.Set(name, strings.Join(values, ", "))
			continue
		}
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	// A client can read an HTTP/2 answer while it still sends, so receiveBody
	// reads the body after the checks that need only the headers. This includes a
	// declared length of 0, because such a body can stay open too.
	if r.ProtoMajor == 2 && r.ContentLength <= h.limit {
		_, internal := r.Trailer["X-Internal-Token"]
		_, bearer := r.Trailer["Authorization"]
		if internal || bearer {
			fctx.SetUserValue(credentialTrailerKey{}, true)
			defer fctx.RemoveUserValue(credentialTrailerKey{})
		}
		fctx.SetUserValue(unreadBodyKey{}, func() error { return readHTTPBody(req, r, h.limit, exchange.buffer[:]) })
		defer fctx.RemoveUserValue(unreadBodyKey{})
		h.dispatch(fctx)
		writeHTTPResponse(w, r.Method, &fctx.Response, exchange.buffer[:])
		return
	}
	limit := h.limit
	if h.received != nil && r.Body != http.NoBody {
		if r.ContentLength < 0 {
			// net/http has removed Transfer-Encoding from the headers.
			req.Header.SetContentLength(-1)
		}
		if lower := h.received(&req.Header).MaxRequestBodySize; lower > 0 {
			limit = int64(lower)
		}
	}
	socket := exchange.peer.socket
	before := socket.readFailure()
	err := readHTTPBody(req, r, limit, exchange.buffer[:])
	if err == nil && r.ProtoMajor == 1 && r.ContentLength < 0 && len(r.Trailer) != 0 {
		err = validateHTTP1Trailers(r.Trailer, nil)
	}
	if err != nil {
		if r.ProtoMajor == 1 {
			// A rejected body can still be arriving. Send the error without
			// waiting for net/http to drain unread bytes for keep-alive.
			w.Header().Set("Connection", "close")
		}
		timedOut := httpBodyTimedOut(err)
		if r.ProtoMajor == 1 && r.ContentLength < 0 && !timedOut {
			status := http1TrailerStatus(err, socket.readErrorSince(before))
			timedOut = status == http.StatusRequestTimeout
			if status == http.StatusRequestHeaderFieldsTooLarge {
				// Fiber can recognize its own buffer error type. Carry the
				// equivalent status from net/http through middleware replay.
				exchange.peer.rejection = status
			}
		}
		if timedOut {
			err = fasthttp.ErrTimeout
		} else {
			exchange.peer.left = api.ClientDisconnected(r.Context())
		}
		// net/http cancels the request when it cannot read from the socket, also
		// at the server's own deadline. The middleware still checks the caller
		// and charges the request, as it does for a request that Fiber reads.
		exchange.peer.incoming = context.WithoutCancel(r.Context())
		req.ResetBody()
		h.reject(fctx, err)
	} else {
		if len(r.Trailer.Values("X-Internal-Token")) != 0 || len(r.Trailer.Values("Authorization")) != 0 {
			fctx.SetUserValue(credentialTrailerKey{}, true)
			defer fctx.RemoveUserValue(credentialTrailerKey{})
		}
		stop := func() {}
		if r.ProtoMajor == 1 {
			exchange.peer.incoming, stop = socket.watchHTTP1Peer(r.Context())
			defer stop()
		}
		h.dispatch(fctx)
		if fctx.Response.BodyStream() == nil || fctx.Response.Header.ContentLength() >= 0 {
			// The answer is complete, so no work is left that a client which leaves
			// could end. The client can take long to read it.
			stop()
		}
	}
	writeHTTPResponse(w, r.Method, &fctx.Response, exchange.buffer[:])
	if r.ProtoMajor == 1 && errors.Is(err, fasthttp.ErrBodyTooLarge) {
		_ = http.NewResponseController(w).Flush()
		if socket != nil {
			// The end of the stream lets the client close first, as with Fiber.
			_ = socket.CloseWrite()
		}
		_, _ = io.CopyN(io.Discard, r.Body, discardLimit)
	}
}

// unreadBodyKey holds the function that reads the body of a request which the
// bridge dispatched before its body.
type unreadBodyKey struct{}

// receiveBody reads a body that the bridge left unread. It runs after the caller
// and the limits are checked, and only for a request that names a route.
func receiveBody(c fiber.Ctx) error {
	read, unread := c.RequestCtx().UserValue(unreadBodyKey{}).(func() error)
	if !unread || requestRoute(c) == nil {
		return c.Next()
	}
	switch err := read(); {
	case err == nil:
		return c.Next()
	case errors.Is(err, fasthttp.ErrBodyTooLarge):
		return fiber.ErrRequestEntityTooLarge
	case httpBodyTimedOut(err):
		return fiber.ErrRequestTimeout
	default:
		return fiber.ErrBadRequest
	}
}

func readHTTPBody(req *fasthttp.Request, r *http.Request, limit int64, buffer []byte) error {
	if r.ContentLength > limit {
		return fasthttp.ErrBodyTooLarge
	}
	if r.Body == nil || r.Body == http.NoBody {
		return nil
	}
	// A known, small body can use the exchange buffer through dispatch. The
	// response writer can reuse the buffer once the middleware has returned.
	if r.ContentLength > 0 && r.ContentLength <= int64(len(buffer)) {
		body := buffer[:r.ContentLength]
		if _, err := io.ReadFull(r.Body, body); err != nil {
			return err
		}
		req.SetBodyRaw(body)
		req.Header.SetContentLength(len(body))
		return nil
	}
	maxRead := limit + 1
	if r.ContentLength > 0 {
		maxRead = r.ContentLength
	}
	body := io.LimitedReader{R: r.Body, N: maxRead}
	n, err := io.CopyBuffer(req.BodyWriter(), &body, buffer)
	if n > limit {
		return fasthttp.ErrBodyTooLarge
	}
	req.Header.SetContentLength(int(n))
	return err
}

func httpBodyTimedOut(err error) bool {
	var timeout net.Error
	return errors.As(err, &timeout) && timeout.Timeout()
}

func validateHTTP1Trailers(trailers http.Header, declarations []string) error {
	// Use Fiber's field policy without moving any request headers into trailers.
	var fields fasthttp.RequestHeader
	for name := range trailers {
		if err := fields.SetTrailer(name); err != nil {
			return err
		}
	}
	for _, names := range declarations {
		if err := fields.SetTrailer(names); err != nil {
			return err
		}
	}
	return nil
}

// http1TrailerStatus returns the status for a trailer that did not arrive in
// time or is too large, and 0 for any other body error, which Fiber answers with
// 400. Trailer lookahead replaces a socket error with a framing error, so consult
// the underlying read before classifying a full buffer.
func http1TrailerStatus(err, socketErr error) int {
	switch err.Error() {
	case "http: unexpected EOF reading trailer", "http: suspiciously long trailer after chunked body":
		if httpBodyTimedOut(socketErr) {
			return http.StatusRequestTimeout
		}
		if socketErr == nil && err.Error() == "http: suspiciously long trailer after chunked body" {
			return http.StatusRequestHeaderFieldsTooLarge
		}
	case "message too large":
		return http.StatusRequestHeaderFieldsTooLarge
	}
	return 0
}

func writeHTTPResponse(w http.ResponseWriter, method string, resp *fasthttp.Response, buffer []byte) {
	headers := w.Header()
	copyHTTPResponseHeaders(headers, &resp.Header)
	status := resp.StatusCode()
	if stream := resp.BodyStream(); stream != nil {
		defer func() { _ = resp.CloseBodyStream() }()
		w.WriteHeader(status)
		if method != http.MethodHead {
			writer := httpFlushWriter{ResponseWriter: w, controller: http.NewResponseController(w)}
			_, _ = io.CopyBuffer(writer, stream, buffer)
		}
		return
	}
	body := resp.Body()
	if status >= 200 && status != http.StatusNoContent && status != http.StatusNotModified && headers.Get("Content-Length") == "" {
		headers.Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(status)
	if method != http.MethodHead {
		_, _ = w.Write(body)
	}
}

func copyHTTPResponseHeaders(dst http.Header, src *fasthttp.ResponseHeader) {
	// net/http can use the headers after the Fiber response returns to
	// its pool. Copy the bytes once and give each header its own value slice.
	var encoded strings.Builder
	encoded.Grow(512)
	var offsets [24][2]int
	fields := offsets[:0]
	for key, value := range src.All() {
		if string(key) == "Transfer-Encoding" {
			continue
		}
		encoded.Write(key)
		keyEnd := encoded.Len()
		encoded.Write(value)
		fields = append(fields, [2]int{keyEnd, encoded.Len()})
	}
	data := encoded.String()
	values := make([]string, len(fields))
	start := 0
	for i, end := range fields {
		key := http.CanonicalHeaderKey(data[start:end[0]])
		value := data[end[0]:end[1]]
		if existing := dst[key]; len(existing) != 0 {
			dst[key] = append(existing, value)
		} else {
			values[i] = value
			dst[key] = values[i : i+1 : i+1]
		}
		start = end[1]
	}
}

type httpFlushWriter struct {
	http.ResponseWriter
	controller *http.ResponseController
}

func (w httpFlushWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if err != nil {
		return n, err
	}
	return n, w.controller.Flush()
}
