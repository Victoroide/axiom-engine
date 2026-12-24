package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const largeToolTimeout = 20 * time.Second

// decodingProbe stops large requests while they hold their share, before the
// library decodes the arguments.
type decodingProbe struct {
	holding atomic.Int32
	entered atomic.Int32
	open    chan struct{}
}

func (p *decodingProbe) middleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if call, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && len(call.Arguments) > 4*smallBodyBytes {
			p.entered.Add(1)
			p.holding.Add(1)
			<-p.open
			p.holding.Add(-1)
		}
		return next(ctx, method, req)
	}
}

func largeBodyHandler(t *testing.T, planner service.Planner, probe *decodingProbe) http.Handler {
	t.Helper()
	return largeBodyHandlerFor(t, planner, probe, nil)
}

func largeBodyHandlerFor(t *testing.T, planner service.Planner, probe *decodingProbe, caller func(*http.Request) string) http.Handler {
	t.Helper()
	cfg := streamableConfig(t)
	cfg.RequestTimeout, cfg.LLMMaxConcurrency = largeToolTimeout, 16
	s := newServer(cfg, graph.StaticCurriculum(graph.NewInMemoryGraph()), planner, streamableLogger(), "test-version", mcp.ServerOptions{
		SupportedProtocolVersions: []string{streamableProtocolVersion}, Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	}, nil, nil)
	if probe != nil {
		s.AddReceivingMiddleware(probe.middleware)
	}
	return newStreamableHandler(s, streamableLogger(), streamableOptions{
		bodyLimit: requestBodyLimit(cfg), toolTimeout: cfg.RequestTimeout, requestTimeout: cfg.RequestTimeout + time.Second,
		negotiate: true, origins: &OriginPolicy{}, gate: &recordingGate{}, caller: caller,
	})
}

// largeTopic is a valid topic that makes a request large, because the tools
// ignore white space around a name.
var largeTopic = `["Recursion` + strings.Repeat(" ", 800_000) + `"]`

func largeCall(t *testing.T, tool, arguments string) *http.Request {
	t.Helper()
	return streamableRequest(t, "http://mcp.example.test/mcp", "tools/call", tool, streamableMessage("tools/call", julyProtocol, `{"name":"`+tool+`","arguments":`+arguments+`}`))
}

func largeOrder(t *testing.T) *http.Request {
	t.Helper()
	return largeCall(t, "get_study_order", `{"target_topics":`+largeTopic+`}`)
}

// servedReply is an answer that may be read once done is closed.
type servedReply struct {
	*httptest.ResponseRecorder
	done chan struct{}
	took time.Duration
}

func serveInBackground(h http.Handler, r *http.Request) *servedReply {
	reply := &servedReply{ResponseRecorder: httptest.NewRecorder(), done: make(chan struct{})}
	start := time.Now()
	go func() {
		defer close(reply.done)
		h.ServeHTTP(reply, r)
		reply.took = time.Since(start)
	}()
	return reply
}

func (r *servedReply) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func (r *servedReply) wantResult(t *testing.T) {
	t.Helper()
	<-r.done
	if r.Code != http.StatusOK || strings.Contains(r.Body.String(), `"isError":true`) || !strings.Contains(r.Body.String(), `"result"`) {
		t.Fatalf("status = %d, body = %.300s", r.Code, r.Body)
	}
}

func TestLargeBodiesShareALimitWhileTheyAreDecoded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := &decodingProbe{open: make(chan struct{})}
		h := largeBodyHandler(t, &countingPlanner{}, probe)

		// Senders that announce a body and send nothing hold no share.
		slow, senders := make([]*servedReply, 10), make([]*io.PipeWriter, 10)
		for i := range slow {
			r := largeOrder(t)
			r.Body, senders[i] = io.Pipe()
			slow[i] = serveInBackground(h, r)
		}
		large := make([]*servedReply, 8)
		for i := range large {
			large[i] = serveInBackground(h, largeOrder(t))
		}
		synctest.Wait()
		if got := probe.holding.Load(); got != 2 {
			t.Errorf("%d bodies of 800 kB are decoded at the same time, want 2", got)
		}
		// Small requests do not wait for the large ones, nor does a long list of
		// usual names.
		list := `["Recursion"` + strings.Repeat(`,"`+strings.Repeat(" ", 120)+`"`, 500) + `]`
		small := []*servedReply{
			serveInBackground(h, largeCall(t, "get_study_order", `{"target_topics":["Recursion"]}`)),
			serveInBackground(h, largeCall(t, "list_topics", `{"q":"`+strings.Repeat("x", smallBodyBytes-1000)+`"}`)),
			serveInBackground(h, largeCall(t, "get_study_order", `{"target_topics":["Recursion"],"mastered_topics":`+list+`}`)),
		}
		synctest.Wait()
		for i, reply := range small {
			if !reply.finished() {
				t.Errorf("small request %d waits behind large ones", i+1)
			}
		}
		close(probe.open)
		for _, reply := range small {
			reply.wantResult(t)
		}
		for _, reply := range large {
			reply.wantResult(t)
		}
		for i := range slow {
			_ = senders[i].CloseWithError(io.ErrUnexpectedEOF)
			<-slow[i].done
		}
	})
}

// Objects and arrays count more than their length.
func TestLargeBodiesOfNestedValuesAreDecodedAlone(t *testing.T) {
	for name, value := range map[string]string{"objects": `{"":0}`, "arrays": `[]`, "nested arrays": `[[[[[[[[]]]]]]]]`} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				probe := &decodingProbe{open: make(chan struct{})}
				h := largeBodyHandler(t, &countingPlanner{}, probe)
				arguments := `{"target_topics":["Recursion"],"other":[` + strings.Repeat(value+",", 500_000/len(value)) + `0]}`
				replies := make([]*servedReply, 3)
				for i := range replies {
					replies[i] = serveInBackground(h, largeCall(t, "get_study_order", arguments))
				}
				synctest.Wait()
				if got := probe.holding.Load(); got != 1 {
					t.Errorf("%d bodies are decoded at the same time, want 1", got)
				}
				close(probe.open)
				for _, reply := range replies {
					<-reply.done
					if reply.Code != http.StatusOK || !strings.Contains(reply.Body.String(), "validation_error") {
						t.Fatalf("status = %d, body = %.300s", reply.Code, reply.Body)
					}
				}
			})
		})
	}
}

// The limit counts every level of a request, wherever it is, and no text.
func TestBodyDepth(t *testing.T) {
	h := largeBodyHandler(t, &countingPlanner{}, nil)
	const valid = `{"name":"get_study_order","arguments":{"target_topics":["Recursion"]}}`
	metadata := func(value string) string {
		return strings.Replace(streamableMessage("tools/call", julyProtocol, valid), `"_meta":{`, `"_meta":{"io.example/value":`+value+`,`, 1)
	}
	nested := func(levels int, open, end string) string {
		return strings.Repeat(open, levels) + "0" + strings.Repeat(end, levels)
	}
	// The request, its parameters and the metadata are three levels.
	const free = maxBodyDepth - 3
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"arrays":             {metadata(nested(free, "[", "]")), http.StatusOK},
		"objects":            {metadata(nested(free, `{"":`, "}")), http.StatusOK},
		"side by side":       {metadata("[" + strings.Repeat("[[]],", 100) + "0]"), http.StatusOK},
		"brackets in text":   {metadata(`"\\\"` + strings.Repeat("[{", 100) + `\\"`), http.StatusOK},
		"arrays too deep":    {metadata(nested(free+1, "[", "]")), http.StatusBadRequest},
		"objects too deep":   {metadata(nested(free+1, `{"":`, "}")), http.StatusBadRequest},
		"deep after text":    {metadata(`["\"}]","\\",` + nested(free, "[", "]") + `]`), http.StatusBadRequest},
		"arguments too deep": {streamableMessage("tools/call", julyProtocol, strings.Replace(valid, `["Recursion"]`, nested(free+1, "[", "]"), 1)), http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			reply := serveInBackground(h, streamableRequest(t, "http://mcp.example.test/mcp", "tools/call", "get_study_order", tc.body))
			if tc.status == http.StatusOK {
				reply.wantResult(t)
				return
			}
			<-reply.done
			var answer struct {
				ID    int
				Error struct {
					Code    int
					Message string
				}
			}
			if err := json.Unmarshal(reply.Body.Bytes(), &answer); err != nil || reply.Code != tc.status || answer.ID != 1 || answer.Error.Code != jsonrpc.CodeInvalidRequest || !strings.Contains(answer.Error.Message, "deeper than 32 levels") {
				t.Fatalf("status = %d, body = %.300s", reply.Code, reply.Body)
			}
		})
	}
}

func TestLargeBodyThatWaitsTooLong(t *testing.T) {
	for name, tc := range map[string]struct {
		end    func(cancel context.CancelCauseFunc)
		took   time.Duration
		status int
	}{
		"deadline":            {func(context.CancelCauseFunc) {}, largeToolTimeout, http.StatusServiceUnavailable},
		"shutdown":            {func(cancel context.CancelCauseFunc) { cancel(errors.New("server shutting down")) }, 0, http.StatusServiceUnavailable},
		"client that is gone": {func(cancel context.CancelCauseFunc) { cancel(nil) }, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				probe := &decodingProbe{open: make(chan struct{})}
				h := largeBodyHandler(t, &countingPlanner{}, probe)
				first := []*servedReply{serveInBackground(h, largeOrder(t)), serveInBackground(h, largeOrder(t))}
				synctest.Wait()
				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				waiting := serveInBackground(h, largeOrder(t).WithContext(ctx))
				synctest.Wait()
				if waiting.finished() {
					t.Error("the third large body did not wait")
				}
				tc.end(cancel)
				<-waiting.done
				if waiting.took != tc.took {
					t.Errorf("the request ended after %v, want %v", waiting.took, tc.took)
				}
				if tc.status == 0 {
					if waiting.Body.Len() != 0 || len(waiting.Header()) != 0 {
						t.Errorf("answer to nobody = %v %s", waiting.Header(), waiting.Body)
					}
				} else {
					var failure domain.ErrorResponse
					if err := json.Unmarshal(waiting.Body.Bytes(), &failure); err != nil || failure.Error != "service_unavailable" {
						t.Errorf("body = %s: %v", waiting.Body, err)
					}
					if waiting.Code != tc.status || waiting.Header().Get("Retry-After") != "1" || waiting.Header().Get("Content-Type") != "application/json" {
						t.Errorf("status = %d, headers = %v", waiting.Code, waiting.Header())
					}
				}
				if got := probe.entered.Load(); got != 2 {
					t.Errorf("%d requests reached the server, want 2", got)
				}
				// Nothing is left behind: the limit is whole again.
				close(probe.open)
				for _, reply := range first {
					<-reply.done
				}
				for range 3 {
					serveInBackground(h, largeOrder(t)).wantResult(t)
				}
			})
		})
	}
}

// Decoding goes on after its client has left, so the share stays in use. This
// relies on the library, whose handler returns only when the call has ended.
func TestLargeBodyKeepsItsShareWhenTheClientLeaves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := &decodingProbe{open: make(chan struct{})}
		h := largeBodyHandler(t, &countingPlanner{}, probe)
		ctx, cancel := context.WithCancel(t.Context())
		left := []*servedReply{serveInBackground(h, largeOrder(t).WithContext(ctx)), serveInBackground(h, largeOrder(t).WithContext(ctx))}
		synctest.Wait()
		cancel()
		next := serveInBackground(h, largeOrder(t))
		synctest.Wait()
		if got := probe.entered.Load(); got != 2 {
			t.Errorf("%d large bodies are decoded at the same time, want 2", got)
		}
		close(probe.open)
		next.wantResult(t)
		for _, reply := range left {
			<-reply.done
		}
	})
}

// A plan can wait long for its model. Then its arguments are decoded.
func TestLargePlansHoldNoShareWhileTheyWaitForTheModel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		answer := make(chan struct{})
		planner := &countingPlanner{next: func(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			<-answer
			return successfulPlanner(ctx, req)
		}}
		h := largeBodyHandler(t, planner, nil)
		plans := make([]*servedReply, 6)
		for i := range plans {
			plans[i] = serveInBackground(h, largeCall(t, "generate_study_plan", `{"vark_profile":"visual","failed_topics":`+largeTopic+`}`))
		}
		synctest.Wait()
		if got := int(planner.calls.Load()); got != len(plans) {
			t.Errorf("%d plans reached the model, want %d", got, len(plans))
		}
		close(answer)
		for _, plan := range plans {
			plan.wantResult(t)
		}
	})
}

// The wait belongs to the time that the settings give a tool call.
func TestLargeBodyWaitCountsTowardTheToolDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		probe := &decodingProbe{open: make(chan struct{})}
		planner := &countingPlanner{next: func(ctx context.Context, _ service.TopicRequest) ([]domain.PlanItem, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		}}
		h := largeBodyHandler(t, planner, probe)
		for range 2 {
			serveInBackground(h, largeOrder(t))
		}
		synctest.Wait()
		plan := serveInBackground(h, largeCall(t, "generate_study_plan", `{"vark_profile":"visual","failed_topics":`+largeTopic+`}`))
		time.Sleep(largeToolTimeout * 3 / 4)
		close(probe.open)
		<-plan.done
		if plan.took != largeToolTimeout || !strings.Contains(plan.Body.String(), "gateway_timeout") {
			t.Fatalf("the plan ended after %v, want %v; body = %.300s", plan.took, largeToolTimeout, plan.Body)
		}
	})
}

type blockedWriter struct {
	*httptest.ResponseRecorder
	writing atomic.Bool
	open    chan struct{}
}

func (w *blockedWriter) Write(p []byte) (int, error) {
	w.writing.Store(true)
	<-w.open
	return w.ResponseRecorder.Write(p)
}

// A client that does not read its answer must not hold up others, also if the
// tool never ran.
func TestLargeBodyShareIsFreeBeforeTheAnswerIsWritten(t *testing.T) {
	for name, arguments := range map[string]string{
		"answer":            `{"target_topics":` + largeTopic + `}`,
		"refused arguments": `{"target_topics":1,"mastered_topics":` + largeTopic + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := largeBodyHandler(t, &countingPlanner{}, nil)
				open := make(chan struct{})
				var unread sync.WaitGroup
				for i := range 3 {
					w := &blockedWriter{ResponseRecorder: httptest.NewRecorder(), open: open}
					r := largeCall(t, "get_study_order", arguments)
					if i == 0 {
						r.Header.Set("Accept", "text/event-stream, application/json;q=0.5")
					}
					unread.Go(func() { h.ServeHTTP(w, r) })
					synctest.Wait()
					if !w.writing.Load() {
						t.Errorf("answer %d is not written", i+1)
					}
				}
				close(open)
				unread.Wait()
			})
		})
	}
}

// Every way through the handler returns the share.
func TestLargeBodySharesReturn(t *testing.T) {
	// One request takes more than half of the limit, so that a second one waits if
	// the first keeps its share.
	padding := `"io.example/padding":["` + strings.Repeat(" ", 700_000) + `"` + strings.Repeat(",{}", 40_000) + `],`
	if cost, _ := measureBody([]byte(padding)); cost <= largeBodiesBytes/2 {
		t.Fatalf("a request takes %d of %d", cost, largeBodiesBytes)
	}
	plain := func(method, name, params string) func(*testing.T) *http.Request {
		return func(t *testing.T) *http.Request {
			body := strings.Replace(streamableMessage(method, julyProtocol, params), `"_meta":{`, `"_meta":{`+padding, 1)
			return streamableRequest(t, "http://mcp.example.test/mcp", method, name, body)
		}
	}
	requests := map[string]func(*testing.T) *http.Request{
		"server/discover": plain("server/discover", "", `{}`),
		"tools/list":      plain("tools/list", "", `{}`),
		"bad parameters":  plain("tools/list", "", `{"cursor":1}`),
		"no arguments":    plain("tools/call", "get_topic_path", `{"name":"get_topic_path"}`),
		"rewritten ID": func(t *testing.T) *http.Request {
			body := strings.Replace(streamableMessage("tools/list", julyProtocol, `{}`), `"id":1`, `"id":1e2`, 1)
			return streamableRequest(t, "http://mcp.example.test/mcp", "tools/list", "", strings.Replace(body, `"_meta":{`, `"_meta":{`+padding, 1))
		},
		"refused by the library": func(t *testing.T) *http.Request {
			r := plain("tools/list", "", `{}`)(t)
			r.Header.Set("Accept", "application/json")
			return r
		},
	}
	for tool, arguments := range map[string]string{
		"generate_study_plan": `{"failed_topics":["Recursion"],"vark_profile":"visual"}`,
		"get_cognitive_graph": `{"topics":["Recursion"]}`,
		"get_next_topics":     `{}`,
		"get_study_order":     `{"target_topics":["Recursion"]}`,
		"get_topic_to_check":  `{"failed_topics":["Recursion"]}`,
		"get_topic_path":      `{"topic":"Recursion"}`,
		"list_topics":         `{}`,
	} {
		requests[tool] = plain("tools/call", tool, `{"name":"`+tool+`","arguments":`+arguments+`}`)
	}
	for name, request := range requests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := largeBodyHandler(t, &countingPlanner{}, nil)
				var first string
				for i := range 2 {
					reply := serveInBackground(h, request(t))
					<-reply.done
					answer := fmt.Sprintf("%d %.200s", reply.Code, reply.Body)
					if i == 0 {
						first = answer
					}
					if reply.took != 0 || reply.Code == http.StatusServiceUnavailable || answer != first {
						t.Fatalf("answer %d after %v = %s, first = %s", i+1, reply.took, answer, first)
					}
				}
			})
		})
	}
}
