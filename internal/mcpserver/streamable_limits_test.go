package mcpserver

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// The checks read a few fields and keep nothing else.
func TestStreamableChecksKeepOnlyTheFieldsTheyUse(t *testing.T) {
	var keys strings.Builder
	for i := range 20_000 {
		keys.WriteString(`"` + strconv.Itoa(i) + `":0,`)
	}
	message := streamableMessage("tools/list", julyProtocol, `{}`)
	header := http.Header{"Mcp-Protocol-Version": {julyProtocol}, "Mcp-Method": {"tools/list"}}
	for _, object := range []string{`{"jsonrpc"`, `"params":{`, `"_meta":{`} {
		position := strings.Index(message, object) + strings.Index(object, "{") + 1
		body := []byte(message[:position] + keys.String() + message[position:])
		allocations := testing.AllocsPerRun(5, func() {
			request, ok := decodeStreamableEnvelope(body)
			if !ok {
				t.Fatal("the envelope was refused")
			}
			if _, failure := validateStreamableHeaders(header, request); failure != nil {
				t.Fatal(failure)
			}
		})
		if allocations > 100 {
			t.Errorf("20,000 more keys after %s cost %.0f allocations", object, allocations)
		}
	}
}

// Names count in exactly their case, and the last of several equal names wins.
func TestStreamableEnvelopeFieldNames(t *testing.T) {
	for _, tc := range []struct {
		name, body, method, params string
		refused                    bool
	}{
		{"other case", `{"jsonrpc":"2.0","method":"tools/list","METHOD":"tools/call","params":{},"Params":{"name":"x"}}`, "tools/list", `{}`, false},
		{"repeated", `{"jsonrpc":"2.0","method":"tools/call","method":"tools/list","params":{"name":"x"},"params":{}}`, "tools/list", `{}`, false},
		{"escaped", `{"jsonrpc":"2.0","meth\u006fd":"tools/list","params":{}}`, "tools/list", `{}`, false},
		{"invalid UTF-8", `{"jsonrpc":"2.0","method":"tools/list","params":{"q":"` + "\xff" + `"}}`, "tools/list", `{"q":"` + "\xff" + `"}`, false},
		{"other version", `{"jsonrpc":"1.0","method":"tools/list","params":{}}`, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, ok := decodeStreamableEnvelope([]byte(tc.body))
			if ok == tc.refused {
				t.Fatalf("accepted = %t", ok)
			}
			if ok && (request.Method != tc.method || string(request.Params) != tc.params) {
				t.Fatalf("method = %q, params = %q", request.Method, request.Params)
			}
		})
	}
}
