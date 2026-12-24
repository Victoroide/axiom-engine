package mcpserver

import (
	"encoding/json"
	"net/http"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// earlierProtocolVersions are the revisions before July 2026 that the remote
// endpoint also answers, newest first. The ones before them allow several
// messages in one body.
var earlierProtocolVersions = []string{"2025-11-25", "2025-06-18"}

const notificationCanceled = "notifications/cancelled" //nolint:misspell // The protocol spells it this way.

// earlierMethods are the messages that only the earlier revisions have, with
// whether they need an answer. The others change nothing, because the endpoint
// keeps nothing between two requests.
var earlierMethods = map[string]bool{"initialize": true, "ping": true, "notifications/initialized": false, notificationCanceled: false, "notifications/roots/list_changed": false}

// currentMeta is the metadata that the current revision needs in each request.
const currentMeta = `{"` + mcp.MetaKeyProtocolVersion + `":"` + streamableProtocolVersion + `","` + mcp.MetaKeyClientCapabilities + `":{}}`

// earlierParams are the parameters that tell what an earlier request asks for.
type earlierParams struct {
	Version json.RawMessage `json:"protocolVersion"`
	Name    json.RawMessage `json:"name"`
	Meta    struct {
		Version json.RawMessage `json:"io.modelcontextprotocol/protocolVersion"`
	} `json:"_meta"`
}

// readEarlier reads the parameters of a request and reports whether its client
// speaks an earlier revision. Only the current one names the revision in the
// metadata of each request. An earlier client names it in the header, but some
// leave it out after the handshake.
func readEarlier(header http.Header, request streamableEnvelope) (params earlierParams, earlier bool) {
	versions := header.Values(protocolVersionHeader)
	if len(versions) > 1 || len(versions) == 1 && !slices.Contains(earlierProtocolVersions, versions[0]) {
		return params, false
	}
	if len(request.Params) != 0 && decodeFields(request.Params, &params) != nil {
		return params, false
	}
	return params, len(params.Meta.Version) == 0
}

// classifyEarlier maps a message of an earlier revision to its operation, or to
// the JSON-RPC error that rejects it before any work.
func classifyEarlier(request streamableEnvelope, params earlierParams) (operation Operation, failure *jsonrpc.Error) {
	call := len(request.ID) != 0
	if answered, known := earlierMethods[request.Method]; known && answered == call {
		if request.Method == "initialize" && (len(params.Version) == 0 || params.Version[0] != '"') {
			return operation, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "initialize needs a protocolVersion"}
		}
		return Operation{Method: request.Method, Scopes: []string{ScopeGraphRead, ScopePlanGenerate}, Earlier: true}, nil
	}
	if call && (request.Method == "tools/list" || request.Method == "tools/call") {
		var name string
		_ = json.Unmarshal(params.Name, &name)
		operation, failure = classify(request.Method, name)
		operation.Earlier = true
		return operation, failure
	}
	return operation, methodNotAvailable()
}

// checkEarlierHeaders refuses an earlier request with headers that name another
// method or tool than its body. An earlier client does not send them, but a proxy
// in front of the endpoint can decide by them.
func checkEarlierHeaders(header http.Header, operation Operation) *jsonrpc.Error {
	if methods := header.Values(methodHeader); len(methods) > 1 || len(methods) == 1 && methods[0] != operation.Method {
		return streamableHeaderMismatch(methodHeader)
	}
	if names := header.Values(nameHeader); operation.Tool != "" && (len(names) > 1 || len(names) == 1 && !matchesStreamableName(names[0], operation.Tool)) {
		return streamableHeaderMismatch(nameHeader)
	}
	return nil
}

// answerEarlier answers the messages that only the earlier revisions have. It
// reports false for a request that the library has to answer.
func answerEarlier(w http.ResponseWriter, request streamableEnvelope, initialized mcp.InitializeResult) bool {
	answered, known := earlierMethods[request.Method]
	if !known {
		return false
	}
	if !answered {
		w.WriteHeader(http.StatusAccepted)
		return true
	}
	var result any = struct{}{}
	if request.Method == "initialize" {
		var params earlierParams
		_ = decodeFields(request.Params, &params)
		if _ = json.Unmarshal(params.Version, &initialized.ProtocolVersion); !slices.Contains(earlierProtocolVersions, initialized.ProtocolVersion) {
			initialized.ProtocolVersion = earlierProtocolVersions[0]
		}
		result = initialized
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result})
	return true
}

// currentRequest writes a request of an earlier revision in the current form and
// sets the headers that belong to it. It names the tool that was authorized, so
// the library cannot read another one from the body than the gate did. Every
// parameter that the endpoint does not use is left out.
func currentRequest(header http.Header, id json.RawMessage, request streamableEnvelope, tool string) []byte {
	var params struct {
		Cursor    json.RawMessage `json:"cursor"`
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = decodeFields(request.Params, &params)
	header.Set(protocolVersionHeader, streamableProtocolVersion)
	header.Set(methodHeader, request.Method)
	header.Del(nameHeader)
	field, value := "", params.Cursor
	if tool != "" {
		header.Set(nameHeader, tool)
		if field, value = `,"name":"`+tool+`","arguments":`, params.Arguments; len(value) == 0 {
			value = json.RawMessage(`{}`)
		}
	} else if len(value) != 0 {
		field = `,"cursor":`
	}
	head := `{"jsonrpc":"2.0","id":` + string(id) + `,"method":"` + request.Method + `","params":{"_meta":` + currentMeta + field
	return slices.Concat([]byte(head), []byte(value), []byte(`}}`))
}
