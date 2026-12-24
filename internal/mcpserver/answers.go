package mcpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/service"
)

// LargeAnswerBytes is the size from which an answer counts toward the limits of
// OpenAnswers. A curriculum of a few hundred topics has larger ones only with long
// approved explanations, names or links.
const LargeAnswerBytes = 256 << 10

// OpenAnswers limits the memory of large answers that their clients have not read
// yet, for each caller and for all together. Each caller always has room for one.
type OpenAnswers struct{ open arrivingBodies }

// NewOpenAnswers returns the limit for the answers of one server.
func NewOpenAnswers() *OpenAnswers {
	return &OpenAnswers{arrivingBodies{bytes: map[string]int64{}}}
}

// Admit reserves room for an answer of this length and never waits. If it reports
// true, the caller of Admit must call release when the answer is written.
func (o *OpenAnswers) Admit(caller string, length int) (release func(), ok bool) {
	return o.open.admit(caller, int64(length), int64(length))
}

// These marks stand for a large answer in the message that the SDK encodes. They
// are random, so no other text of a message can contain them.
var textMark, structuredMark = rand.Text(), rand.Text()

type answerKey struct{}

// answerWriter writes the large answer of a request in the place of its marks. The
// SDK would copy the answer several times, and keep a copy until the client has
// read it.
type answerWriter struct {
	http.ResponseWriter
	// admit is nil if the answers have no limit.
	admit func(length int) (release func(), ok bool)

	mu      sync.Mutex
	data    []byte
	release func()
	ended   bool
}

func (w *answerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// hold keeps the answer until it is written. It reports false if there is no room
// for it. A free answer needs none.
func (w *answerWriter) hold(data []byte, free bool) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ended {
		// The client has left, so nobody reads the answer.
		return true
	}
	if !free && w.admit != nil {
		release, ok := w.admit(len(data))
		if !ok {
			return false
		}
		w.release = release
	}
	w.data = data
	return true
}

// end returns the room of the answer when the request ends.
func (w *answerWriter) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ended = true
	if w.release != nil {
		w.release()
	}
}

func (w *answerWriter) Write(p []byte) (int, error) {
	head, rest, large := bytes.Cut(p, []byte(textMark))
	between, tail, complete := bytes.Cut(rest, []byte(`"`+structuredMark+`"`))
	if !large || !complete {
		return w.ResponseWriter.Write(p)
	}
	w.mu.Lock()
	data := w.data
	w.mu.Unlock()
	_, err := w.ResponseWriter.Write(head)
	if err == nil {
		err = writeQuoted(w.ResponseWriter, data)
	}
	for _, part := range [][]byte{between, data, tail} {
		if err == nil {
			_, err = w.ResponseWriter.Write(part)
		}
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// writeQuoted writes encoded JSON as the content of a JSON string. The encoder has
// already escaped every other character that a string cannot contain.
func writeQuoted(w http.ResponseWriter, data []byte) error {
	const size = 16 << 10
	buffer := make([]byte, 0, 2*size)
	for part := range slices.Chunk(data, size) {
		buffer = buffer[:0]
		for _, c := range part {
			if c == '"' || c == '\\' {
				buffer = append(buffer, '\\')
			}
			buffer = append(buffer, c)
		}
		if _, err := w.Write(buffer); err != nil {
			return err
		}
	}
	return nil
}

// toolAnswer builds the result of a tool from its encoded answer. The text repeats
// the structured content for clients that read only text. A free answer is never
// refused: all requests share it, or model calls were made for it.
func toolAnswer(ctx context.Context, data []byte, free bool) (*mcp.CallToolResult, error) {
	text, structured := textMark, `"`+structuredMark+`"`
	if w, ok := ctx.Value(answerKey{}).(*answerWriter); !ok || len(data) < LargeAnswerBytes {
		text = string(data)
		structured = text
	} else if !w.hold(data, free) {
		return nil, &service.UnavailableError{RetryAfter: time.Second, Err: service.ErrTooManyLargeAnswers}
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}, StructuredContent: json.RawMessage(structured)}, nil
}
