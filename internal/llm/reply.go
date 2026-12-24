package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/service"
)

// Text that is almost JSON is repaired by the native reader, but only up to these
// sizes. A plan has five levels, and one with 13 items 27 lists, about 700 values and
// 800 quotes.
const (
	maxLooseBytes  = 256 << 10
	maxLooseLevels = 8
	maxLooseLists  = 64
	maxLooseValues = 1024
	maxLooseQuotes = 4096
)

var errReplyTooComplex = errors.New("the reply is not valid JSON and too large to repair")

// repair reads text that is almost JSON. The generated function has no context.
var repair = baml.Parse.GenerateTopicPlan

// parsingError begins the error of a reply that cannot be read, as in the native client.
const parsingError = "Parsing error:"

// generatePlan gets the reply as text, so that readPlan decides how it is read.
func generatePlan(ctx context.Context, graph []types.GraphTuple, topic string, order []string, vark string, opts ...baml.CallOptionFunc) (types.AdaptiveStudyPlan, error) {
	reply, err := baml.GenerateTopicReply(ctx, graph, topic, order, vark, opts...)
	if err != nil {
		return types.AdaptiveStudyPlan{}, err
	}
	return readPlan(reply)
}

// readPlan reads valid JSON itself. The native reader repairs other text if it is small.
func readPlan(reply string) (types.AdaptiveStudyPlan, error) {
	if plan, ok := strictPlan(reply); ok {
		return plan, nil
	}
	err := errReplyTooComplex
	if repairable(reply) {
		var plan types.AdaptiveStudyPlan
		if plan, err = repair(reply, baml.WithEnv(nativeTraceOverrides())); err == nil {
			return plan, nil
		}
	}
	return types.AdaptiveStudyPlan{}, &service.UpstreamError{Class: service.ErrInvalidOutput, Reason: service.ReasonUnreadableReply, Repeatable: strings.TrimSpace(reply) != "", Err: fmt.Errorf("%s %w", parsingError, err)}
}

// strictPlan reads a reply that is one plan in valid JSON, alone or in one code block.
// It accepts only what every reader understands in the same way.
func strictPlan(reply string) (types.AdaptiveStudyPlan, bool) {
	if parts := strings.Split(reply, "```"); len(parts) == 3 && !strings.ContainsAny(parts[0]+parts[2], "{[") {
		_, reply, _ = strings.Cut(parts[1], "\n") // the first line names the language
	}
	decoder := json.NewDecoder(strings.NewReader(reply))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return types.AdaptiveStudyPlan{}, false
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return types.AdaptiveStudyPlan{}, false
	}
	var r strictReader
	items := []types.StudyItem{}
	for _, v := range as[[]any](&r, r.object(value, "items")["items"]) {
		item := r.object(v, "topic", "priority", "prerequisite_chain", "explanation", "resources")
		priority, err := as[json.Number](&r, item["priority"]).Int64()
		if err != nil {
			return types.AdaptiveStudyPlan{}, false
		}
		chain := []string{}
		for _, name := range r.optionalList(item, "prerequisite_chain") {
			chain = append(chain, as[string](&r, name))
		}
		resources := []types.Resource{}
		for _, v := range r.optionalList(item, "resources") {
			link := r.object(v, "title", "url", "resource_type")
			resources = append(resources, types.Resource{Title: as[string](&r, link["title"]), Url: as[string](&r, link["url"]), Resource_type: as[string](&r, link["resource_type"])})
		}
		items = append(items, types.StudyItem{Topic: as[string](&r, item["topic"]), Priority: priority, Prerequisite_chain: chain, Explanation: as[string](&r, item["explanation"]), Resources: resources})
	}
	return types.AdaptiveStudyPlan{Items: items}, !r.failed
}

// strictReader remembers whether a value had another type or an unknown field.
// A missing field has no type, so only optionalList accepts one.
type strictReader struct{ failed bool }

func as[T any](r *strictReader, value any) T {
	typed, ok := value.(T)
	r.failed = r.failed || !ok
	return typed
}

func (r *strictReader) object(value any, fields ...string) map[string]any {
	object := as[map[string]any](r, value)
	for name := range object {
		r.failed = r.failed || !slices.Contains(fields, name)
	}
	return object
}

func (r *strictReader) optionalList(object map[string]any, field string) []any {
	value, found := object[field]
	if !found {
		return nil
	}
	return as[[]any](r, value)
}

// repairable reports whether a reply is small enough to be repaired. Brackets in
// strings count too, because without the right quotes they are not in a string. For
// the same reason a closing bracket ends a level, but not the count of lists and values.
func repairable(reply string) bool {
	if len(reply) > maxLooseBytes {
		return false
	}
	level, lists, values, quotes := 0, 0, 0, 0
	inside := false // after the first bracket
	for i := range len(reply) {
		switch reply[i] {
		case '{', '[':
			inside = true
			level++
			values++
			if reply[i] == '[' {
				lists++
			}
		case '}', ']':
			level = max(level-1, 0)
		case ',', ':':
			if inside {
				values++
			}
		case '"', '\'', '`':
			quotes++
			if strings.HasPrefix(reply[i:], "```") {
				values++
			}
		}
		if level > maxLooseLevels || lists > maxLooseLists || values > maxLooseValues || quotes > maxLooseQuotes {
			return false
		}
	}
	return true
}
