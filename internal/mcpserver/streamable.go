package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	streamableProtocolVersion = "2026-07-28"
	protocolVersionHeader     = "Mcp-Protocol-Version"
	methodHeader              = "Mcp-Method"
	nameHeader                = "Mcp-Name"
	streamableIntegerID       = "_"
	streamableEncodedID       = `"` + streamableIntegerID + `"`

	// maxRequestIDBytes limits a request ID as the body writes it, with quotes.
	// Known clients send counters and UUIDs.
	maxRequestIDBytes = 256
	// maxTopicBytes is the longest name in JSON: up to 12 bytes for each escaped
	// character, two quotes and a comma.
	maxTopicBytes = 12*graph.MaxNameRunes + 3
	// maxOtherBodyBytes is for the metadata, the other arguments and white space.
	maxOtherBodyBytes = 64 << 10
)

// requestBodyLimit fits every request that names as many topics as the two
// limits allow together. A study order can have two lists of MAX_MASTERED_TOPICS.
// They share this space, about 784 bytes for a name, and 128 characters with one
// JSON escape each need 771. More space would only let a caller use more memory.
// It stays within the limit of the SDK, which reads the body again.
func requestBodyLimit(cfg config.Config) int64 {
	const most = mcp.DefaultMaxRequestBodyBytes
	topics := min(cfg.MaxFailedTopics, most/maxTopicBytes) + min(cfg.Mastery.MaxTopics, most/maxTopicBytes)
	return int64(min(maxOtherBodyBytes+topics*maxTopicBytes, most))
}

// NewStreamableHTTPHandler constructs a stateless July 2026 MCP handler. Reuse
// the handler across requests so they share the tool registry and reasoning limits.
// With a configured write timeout, response writer wrappers must expose
// SetWriteDeadline or Unwrap. The handler rejects requests if setup fails.
func NewStreamableHTTPHandler(cfg config.Config, g *graph.InMemoryGraph, planner service.Planner, logger *slog.Logger, version string, jsonResponse bool) http.Handler {
	return NewStreamableHTTPHandlerWithCurriculum(cfg, graph.StaticCurriculum(g), planner, logger, version, jsonResponse)
}

// NewStreamableHTTPHandlerWithCurriculum serves tools on the current snapshot.
func NewStreamableHTTPHandlerWithCurriculum(cfg config.Config, curriculum *graph.Curriculum, planner service.Planner, logger *slog.Logger, version string, jsonResponse bool) http.Handler {
	s := newServer(cfg, curriculum, planner, logger, version, mcp.ServerOptions{
		SupportedProtocolVersions: []string{streamableProtocolVersion},
		Capabilities:              &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	}, nil, nil)
	return streamableHTTPHandler(s, logger, cfg, jsonResponse)
}

func streamableHTTPHandler(s *mcp.Server, logger *slog.Logger, cfg config.Config, jsonResponse bool) http.Handler {
	return newStreamableHandler(s, logger, streamableOptions{bodyLimit: requestBodyLimit(cfg), writeTimeout: cfg.WriteTimeout, toolTimeout: cfg.RequestTimeout, jsonResponse: jsonResponse})
}

// streamableOptions selects the unexposed same-origin handler by default. With
// an origin policy and a gate it serves a protected remote endpoint.
type streamableOptions struct {
	bodyLimit      int64
	writeTimeout   time.Duration
	readTimeout    time.Duration
	requestTimeout time.Duration
	// toolTimeout bounds a tool call, with the time that a large body waits.
	toolTimeout  time.Duration
	jsonResponse bool
	// negotiate answers with an event stream if the client ranks it above JSON.
	negotiate bool
	origins   *OriginPolicy
	gate      Gate
	// caller names the authenticated caller. Without it, the bodies of the open
	// requests have no limit.
	caller func(*http.Request) string
	// earlier answers initialize requests of the revisions before July 2026. If it
	// is nil, clients of these revisions are refused.
	earlier *mcp.InitializeResult
}

func newStreamableHandler(s *mcp.Server, logger *slog.Logger, opts streamableOptions) http.Handler {
	sdk := sdkHandler(s, logger, opts, opts.jsonResponse || opts.negotiate)
	eventStream := sdk
	if opts.negotiate {
		eventStream = sdkHandler(s, logger, opts, false)
	}
	s.AddReceivingMiddleware(releaseLargeBody)
	large := newLargeBodies(opts.toolTimeout)
	arriving, answers := &arrivingBodies{bytes: map[string]int64{}}, NewOpenAnswers()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originAllowed := validStreamableOrigin(r)
		if opts.origins != nil {
			originAllowed = opts.origins.Allows(r.Header)
		}
		if !originAllowed {
			http.Error(w, "Forbidden: invalid Origin", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if opts.gate != nil {
			var ok bool
			if r, ok = opts.gate.Authenticate(w, r); !ok {
				return
			}
		}
		controller := http.NewResponseController(w)
		if opts.writeTimeout > 0 {
			if err := controller.SetWriteDeadline(time.Now().Add(opts.writeTimeout)); err != nil {
				http.Error(w, "Unable to set MCP response write deadline", http.StatusInternalServerError)
				return
			}
		}
		if opts.readTimeout > 0 {
			if err := controller.SetReadDeadline(time.Now().Add(opts.readTimeout)); err != nil {
				http.Error(w, "Unable to set MCP request read deadline", http.StatusInternalServerError)
				return
			}
		}
		caller, arrived := "", func() {}
		if opts.caller != nil {
			caller = opts.caller(r)
			var ok bool
			if arrived, ok = arriving.admit(caller, r.ContentLength, opts.bodyLimit); !ok {
				writeSaturated(w)
				return
			}
			defer arrived()
		}
		body := readStreamableBody(w, r, opts.bodyLimit)
		if body == nil {
			return
		}
		// From here on, the body counts with the length it has.
		defer arriving.keep(caller, len(body))()
		arrived()
		request, ok := decodeStreamableEnvelope(body)
		if !ok {
			http.Error(w, "malformed MCP request", http.StatusBadRequest)
			return
		}
		rewriteID, validID := streamableID(request.ID)
		if !validID {
			writeStreamableError(w, http.StatusBadRequest, nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: fmt.Sprintf("request ID must be a string or integer of at most %d bytes", maxRequestIDBytes)})
			return
		}
		operation, name, failure := opts.check(r.Header, request)
		if failure != nil {
			writeStreamableError(w, http.StatusBadRequest, request.ID, failure)
			return
		}
		if opts.gate != nil && !opts.gate.Authorize(w, r, operation) {
			return
		}
		cost, depth := measureBody(body)
		if depth > maxBodyDepth {
			writeStreamableError(w, http.StatusBadRequest, request.ID, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: fmt.Sprintf("request nests objects and arrays deeper than %d levels", maxBodyDepth)})
			return
		}
		if operation.Earlier && answerEarlier(w, request, *opts.earlier) {
			return
		}
		if opts.requestTimeout > 0 {
			ctx, cancel := context.WithTimeout(r.Context(), opts.requestTimeout)
			defer cancel()
			r = r.WithContext(ctx)
		}
		// Only one of the two is used below. Do not keep both during the wait.
		if rewriteID || operation.Earlier {
			body = nil
		} else {
			request.Params = nil
		}
		ctx, release, ok := large.admit(r.Context(), w, cost)
		if !ok {
			return
		}
		defer release()
		answer := &answerWriter{ResponseWriter: w}
		if opts.caller != nil {
			answer.admit = func(length int) (func(), bool) { return answers.Admit(caller, length) }
		}
		defer answer.end()
		w = answer
		r = r.Clone(context.WithValue(ctx, answerKey{}, answer))
		// The July transport ignores resume cursors. Older bindings reject this
		// header on POST, which the SDK also does on its July path.
		r.Header.Del("Last-Event-ID")
		if name != "" {
			r.Header.Set(nameHeader, name)
		}
		id := request.ID
		if rewriteID {
			id = json.RawMessage(streamableEncodedID)
			w = &streamableResponseIDWriter{ResponseWriter: w, id: request.ID, subscription: request.Method == "subscriptions/listen"}
		}
		if operation.Earlier {
			body = currentRequest(r.Header, id, request, operation.Tool)
		} else if rewriteID {
			id, _ := jsonrpc.MakeID(streamableIntegerID)
			var err error
			body, err = jsonrpc.EncodeMessage(&jsonrpc.Request{ID: id, Method: request.Method, Params: request.Params})
			if err != nil {
				http.Error(w, "invalid MCP request", http.StatusBadRequest)
				return
			}
		}
		r.ContentLength = int64(len(body))
		r.Body = io.NopCloser(bytes.NewReader(body))
		if opts.negotiate && prefersEventStream(r.Header) {
			eventStream.ServeHTTP(w, r)
			return
		}
		sdk.ServeHTTP(w, r)
	})
}

// check validates the form of a request. It returns the operation, which stays
// empty without a gate, and for the current revision the name in the headers.
func (opts streamableOptions) check(header http.Header, request streamableEnvelope) (operation Operation, name string, failure *jsonrpc.Error) {
	if params, earlier := readEarlier(header, request); earlier && opts.earlier != nil {
		if operation, failure = classifyEarlier(request, params); failure == nil {
			failure = checkEarlierHeaders(header, operation)
		}
		return operation, "", failure
	}
	name, failure = validateStreamableHeaders(header, request)
	if failure != nil && request.Method == "initialize" {
		failure = initializeFailure(request.Params, failure)
	}
	if failure == nil && opts.gate != nil {
		operation, failure = classify(request.Method, name)
	}
	return operation, name, failure
}

// sdkHandler builds the SDK handler. A configured origin policy is also given
// to the SDK, which then trusts exactly those origins, and the host check
// moves to the caller, which knows the public authority.
func sdkHandler(s *mcp.Server, logger *slog.Logger, opts streamableOptions, jsonResponse bool) http.Handler {
	var handler http.Handler = mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, &mcp.StreamableHTTPOptions{
		Stateless:                    true,
		JSONResponse:                 jsonResponse,
		Logger:                       libraryLogger(logger),
		PropagateRequestCancellation: true,
		DisableLocalhostProtection:   opts.origins != nil,
		// The body has already passed the limit. In the current form, a request of
		// an earlier revision is a little longer.
		MaxRequestBodyBytes: opts.bodyLimit + maxOtherBodyBytes,
	})
	if opts.origins != nil {
		protection := http.NewCrossOriginProtection()
		for _, origin := range opts.origins.allowed {
			if err := protection.AddTrustedOrigin(origin); err != nil {
				logger.Error("mcp.origin_invalid", "error_class", "invalid_origin")
			}
		}
		handler = protection.Handler(handler)
	}
	return handler
}

func validStreamableOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	scheme, defaultPort := "http", ":80"
	if r.TLS != nil {
		scheme, defaultPort = "https", ":443"
	}
	return len(origins) == 1 && strings.EqualFold(origins[0], scheme+"://"+strings.TrimSuffix(r.Host, defaultPort))
}

func readStreamableBody(w http.ResponseWriter, r *http.Request, limit int64) []byte {
	if r.Body == nil {
		http.Error(w, "POST requires a body", http.StatusBadRequest)
		return nil
	}
	reader := http.MaxBytesReader(w, r.Body, limit)
	body, err := io.ReadAll(reader)
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			// Some clients read the answer only after they have sent the whole body.
			_, _ = io.CopyN(io.Discard, r.Body, mcp.DefaultMaxRequestBodyBytes)
			writeStreamableError(w, http.StatusRequestEntityTooLarge, nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidRequest, Message: fmt.Sprintf("request body exceeds the limit of %d bytes", limit)})
			return nil
		}
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			http.Error(w, "request body was not received in time", http.StatusRequestTimeout)
			return nil
		}
		http.Error(w, "failed to read body", http.StatusBadRequest)
		return nil
	}
	_ = reader.Close()
	return body
}

// The envelope check rejects trailing messages and retains the original ID
// before SDK decoding can convert a JSON number to float64.
type streamableEnvelope struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func decodeStreamableEnvelope(body []byte) (streamableEnvelope, bool) {
	var request streamableEnvelope
	err := decodeFields(body, &request)
	return request, err == nil && request.Version == "2.0" && request.Method != ""
}

// decodeFields reads the fields of a JSON object that target names, in exactly
// that case, and keeps no other. The last of several equal names counts.
func decodeFields(data []byte, target any) error {
	return jsonv2.Unmarshal(data, target, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
}

func validateStreamableHeaders(header http.Header, request streamableEnvelope) (string, *jsonrpc.Error) {
	versions := header.Values(protocolVersionHeader)
	if len(versions) != 1 || versions[0] == "" {
		return "", streamableHeaderMismatch(protocolVersionHeader)
	}
	var params struct {
		Name json.RawMessage `json:"name"`
		URI  json.RawMessage `json:"uri"`
		Meta json.RawMessage `json:"_meta"`
	}
	var meta struct {
		Version json.RawMessage `json:"io.modelcontextprotocol/protocolVersion"`
	}
	if len(request.Params) != 0 && decodeFields(request.Params, &params) != nil {
		return "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid MCP request parameters"}
	}
	if len(params.Meta) != 0 && decodeFields(params.Meta, &meta) != nil {
		return "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid MCP request metadata"}
	}
	if declared := meta.Version; len(request.ID) != 0 || len(declared) != 0 {
		var version string
		if json.Unmarshal(declared, &version) != nil || version == "" {
			return "", &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "missing or invalid body protocol version"}
		}
		if version != versions[0] {
			return "", streamableHeaderMismatch(protocolVersionHeader)
		}
	}
	if methods := header.Values(methodHeader); len(methods) != 1 || methods[0] != request.Method {
		return "", streamableHeaderMismatch(methodHeader)
	}
	var name string
	switch request.Method {
	case "tools/call", "prompts/get", "resources/read":
		rawName := params.Name
		if request.Method == "resources/read" {
			rawName = params.URI
		}
		names := header.Values(nameHeader)
		if len(names) != 1 || json.Unmarshal(rawName, &name) != nil || name == "" || !matchesStreamableName(names[0], name) {
			return "", streamableHeaderMismatch(nameHeader)
		}
	}
	if versions[0] != streamableProtocolVersion {
		return "", unsupportedVersion(versions[0], "unsupported protocol version")
	}
	return name, nil
}

// unsupportedVersion repeats the requested version only if it is short, because
// the caller chooses it.
func unsupportedVersion(requested, message string) *jsonrpc.Error {
	if len(requested) > 64 {
		requested = ""
	}
	data, _ := json.Marshal(mcp.UnsupportedProtocolVersionData{Supported: []string{streamableProtocolVersion}, Requested: requested})
	return &jsonrpc.Error{Code: mcp.CodeUnsupportedProtocolVersion, Message: message, Data: data}
}

// initializeFailure answers a client of an earlier revision. Such a client shows
// its user only the message, so the message names the revision. A client that
// asks for the supported revision keeps its own failure.
func initializeFailure(raw json.RawMessage, failure *jsonrpc.Error) *jsonrpc.Error {
	var params struct{ ProtocolVersion string }
	_ = json.Unmarshal(raw, &params)
	if params.ProtocolVersion == streamableProtocolVersion {
		return failure
	}
	return unsupportedVersion(params.ProtocolVersion, "unsupported protocol version: this endpoint requires MCP protocol revision "+streamableProtocolVersion)
}

func matchesStreamableName(header, name string) bool {
	if value, ok := strings.CutPrefix(header, "=?base64?"); ok {
		if encoded, ok := strings.CutSuffix(value, "?="); ok {
			decoded, err := base64.StdEncoding.DecodeString(encoded)
			return err == nil && string(decoded) == name
		}
	}
	return header == name
}

func streamableHeaderMismatch(header string) *jsonrpc.Error {
	return &jsonrpc.Error{Code: mcp.CodeHeaderMismatch, Message: header + " must appear once and match the request body"}
}

func writeStreamableError(w http.ResponseWriter, status int, id json.RawMessage, failure *jsonrpc.Error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id,omitempty"`
		Error   *jsonrpc.Error  `json:"error"`
	}{"2.0", id, failure})
}

func streamableID(id json.RawMessage) (rewrite, valid bool) {
	if len(id) > maxRequestIDBytes {
		return false, false
	}
	if len(id) == 0 || id[0] == '"' {
		return false, true
	}
	if id[0] != '-' && (id[0] < '0' || id[0] > '9') {
		return false, false
	}
	if bytes.ContainsAny(id, ".eE") {
		integer := isStreamableInteger(string(id))
		return integer, integer
	}
	n, err := strconv.ParseInt(string(id), 10, 64)
	return err != nil || n < -(1<<53) || n > 1<<53, true
}

// isStreamableInteger tests a valid JSON number using its minimum exponent for
// integrality. Counting digits keeps work bounded by the encoded number size.
func isStreamableInteger(number string) bool {
	mantissa, exponent := number, "0"
	if i := strings.IndexAny(number, "eE"); i >= 0 {
		mantissa, exponent = number[:i], number[i+1:]
	}
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(mantissa, "-"), ".")
	minimum := len(strings.TrimRight(fraction, "0"))
	if minimum == 0 {
		digits := strings.TrimRight(whole, "0")
		if digits == "" {
			return true
		}
		minimum = len(digits) - len(whole)
	}
	value, err := strconv.ParseInt(exponent, 10, 64)
	if err != nil {
		// A valid exponent outside int64 exceeds the digit count in either direction.
		return exponent[0] != '-'
	}
	return value >= int64(minimum)
}

// The SDK writes each JSON response or SSE message in one call. Replace its
// synthetic ID in the response envelope and protocol subscription metadata.
type streamableResponseIDWriter struct {
	http.ResponseWriter
	id           json.RawMessage
	subscription bool
}

func (w *streamableResponseIDWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *streamableResponseIDWriter) Write(p []byte) (int, error) {
	const prefix = "event: message\ndata: "
	payload, event := bytes.CutPrefix(p, []byte(prefix))
	if event {
		payload = bytes.TrimSuffix(payload, []byte("\n\n"))
	}
	var message map[string]json.RawMessage
	if err := json.Unmarshal(payload, &message); err != nil {
		return w.ResponseWriter.Write(p)
	}
	changed := string(message["id"]) == streamableEncodedID
	if changed {
		message["id"] = w.id
	}
	if w.subscription {
		restored, err := restoreStreamableSubscriptionID(message, w.id)
		if err != nil {
			return 0, err
		}
		changed = changed || restored
	}
	if !changed {
		return w.ResponseWriter.Write(p)
	}
	data, err := json.Marshal(message)
	if err != nil {
		return 0, err
	}
	if event {
		data = append(append([]byte(prefix), data...), '\n', '\n')
	}
	n, err := w.ResponseWriter.Write(data)
	if err != nil {
		return 0, err
	}
	if n != len(data) {
		return 0, io.ErrShortWrite
	}
	return len(p), nil
}

func restoreStreamableSubscriptionID(message map[string]json.RawMessage, id json.RawMessage) (bool, error) {
	field := "result"
	if len(message["method"]) != 0 {
		field = "params"
	}
	var payload, meta map[string]json.RawMessage
	if len(message[field]) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(message[field], &payload); err != nil {
		return false, err
	}
	if len(payload["_meta"]) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(payload["_meta"], &meta); err != nil {
		return false, err
	}
	if string(meta[mcp.MetaKeySubscriptionID]) != streamableEncodedID {
		return false, nil
	}
	meta[mcp.MetaKeySubscriptionID] = id
	var err error
	payload["_meta"], err = json.Marshal(meta)
	if err != nil {
		return false, err
	}
	message[field], err = json.Marshal(payload)
	return err == nil, err
}
