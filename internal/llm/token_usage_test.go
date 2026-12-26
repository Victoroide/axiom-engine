package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	runtime "github.com/boundaryml/baml/engine/language_client_go/pkg"
	"github.com/gofiber/fiber/v3"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	baml "github.com/Victoroide/axiom-engine/baml_client"
	"github.com/Victoroide/axiom-engine/baml_client/types"
	"github.com/Victoroide/axiom-engine/internal/config"
	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/graph"
	"github.com/Victoroide/axiom-engine/internal/metrics"
	"github.com/Victoroide/axiom-engine/internal/server"
	"github.com/Victoroide/axiom-engine/internal/service"
)

var errCollector = errors.New("collector failure")

// collectorLedger hands out native collectors and records how each one is used.
type collectorLedger struct {
	mu        sync.Mutex
	createErr error
	usageErr  error
	tokenErr  error
	opened    []*ledgerCollector
}

type ledgerCollector struct {
	runtime.Collector
	ledger  *collectorLedger
	read    int
	cleared int
	// released is the number of native call logs that the clears dropped.
	released int64
	misused  bool
}

type unreadableUsage struct{ runtime.Usage }

func (unreadableUsage) InputTokens() (int64, error)  { return 0, errCollector }
func (unreadableUsage) OutputTokens() (int64, error) { return 0, errCollector }

func (l *collectorLedger) open(name string) (runtime.Collector, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.createErr != nil {
		return nil, l.createErr
	}
	native, err := baml.NewCollector(name)
	if err != nil {
		return nil, err
	}
	c := &ledgerCollector{Collector: native, ledger: l}
	l.opened = append(l.opened, c)
	return c, nil
}

func (c *ledgerCollector) Usage() (runtime.Usage, error) {
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	c.read++
	c.misused = c.misused || c.cleared > 0
	if c.ledger.usageErr != nil {
		return nil, c.ledger.usageErr
	}
	usage, err := c.Collector.Usage()
	if err == nil && c.ledger.tokenErr != nil {
		return unreadableUsage{usage}, nil
	}
	return usage, err
}

func (c *ledgerCollector) Clear() (int64, error) {
	c.ledger.mu.Lock()
	defer c.ledger.mu.Unlock()
	c.cleared++
	released, err := c.Collector.Clear()
	c.released += released
	return released, err
}

// assert checks that want collectors were created, each read once and then
// cleared once, and that the clears dropped logs native call logs in total.
func (l *collectorLedger) assert(t *testing.T, want int, logs int64) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.opened) != want {
		t.Errorf("created %d collectors, want %d", len(l.opened), want)
	}
	var released int64
	for i, c := range l.opened {
		if c.read != 1 || c.cleared != 1 || c.misused {
			t.Errorf("collector %d: read %d times, cleared %d times, read after clear = %t; want one read, then one clear", i, c.read, c.cleared, c.misused)
		}
		released += c.released
	}
	if released != logs {
		t.Errorf("clearing released %d native call logs, want %d", released, logs)
	}
}

// ledgerPlanner is the adapter with the collectors of a ledger. Only the native client
// needs one for each call, and collectors is that number.
func ledgerPlanner(cfg config.LLM, ledger *collectorLedger) (planner *BAML, collectors int) {
	if cfg.Provider == "aws-bedrock" {
		return newBAML(cfg, baml.GenerateTopicReply, ledger.open), 1
	}
	return New(cfg), 0
}

func meteredService(planner service.Planner, recorder *metrics.Metrics, timeout time.Duration) *service.ReasoningService {
	return service.NewReasoningService(graph.NewInMemoryGraph(), planner, service.Options{Metrics: recorder, MaxConcurrency: 16, MaxFailedTopics: 10, LLMTimeout: timeout, Logger: slog.New(slog.DiscardHandler)})
}

func recursionPlan() domain.AdaptivePlanRequest {
	return domain.AdaptivePlanRequest{FailedTopics: []string{"Recursion"}, VARKProfile: "visual"}
}

func scrapeMetrics(t *testing.T, recorder *metrics.Metrics) string {
	t.Helper()
	scrape := httptest.NewRecorder()
	recorder.Handler().ServeHTTP(scrape, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	return scrape.Body.String()
}

func assertTokenSeries(t *testing.T, scrape string, input, output int64) {
	t.Helper()
	var got []string
	for line := range strings.Lines(scrape) {
		if strings.HasPrefix(line, "axiom_llm_tokens_total") {
			got = append(got, strings.TrimSpace(line))
		}
	}
	want := fmt.Sprintf(`axiom_llm_tokens_total{direction="input"} %d|axiom_llm_tokens_total{direction="output"} %d`, input, output)
	if strings.Join(got, "|") != want {
		t.Errorf("token series = %q, want %q", strings.Join(got, "|"), want)
	}
}

// spanTokens adds up the usage attributes of the ended provider spans and
// returns how many spans carry both.
func spanTokens(recorder *tracetest.SpanRecorder) (input, output int64, spans int) {
	for _, span := range recorder.Ended() {
		found := 0
		for _, attr := range span.Attributes() {
			switch attr.Key {
			case "gen_ai.usage.input_tokens":
				input += attr.Value.AsInt64()
				found++
			case "gen_ai.usage.output_tokens":
				output += attr.Value.AsInt64()
				found++
			}
		}
		if found == 2 {
			spans++
		}
	}
	return input, output, spans
}

func TestTokenUsageByProviderAndOutcome(t *testing.T) {
	for _, provider := range nativeProviders {
		reported := [2]int64{17, 23}
		if provider == "aws-bedrock" {
			reported = [2]int64{100, 50}
		}
		for _, mode := range []string{"ok", "empty", "garbage", "incomplete", "max-tokens", "no-content", "malformed", "throttle", "unauthorized", "internal", "closed"} {
			want := reported
			switch mode {
			case "no-content", "malformed", "throttle", "unauthorized", "internal", "closed":
				// A reply without any choice is a failed call, and a failed call
				// carries no usage.
				want = [2]int64{}
			}
			if provider == "anthropic" && mode == "no-content" {
				want = reported // Reasoning can use up all tokens before the first text.
			}
			t.Run(provider+"/"+mode, func(t *testing.T) {
				f := newProviderFixture(t, provider, mode)
				_, unmetered := meteredService(New(f.settings), nil, 10*time.Second).GeneratePlan(t.Context(), recursionPlan())
				for _, tracing := range []bool{false, true} {
					var spans *tracetest.SpanRecorder
					if tracing {
						spans = recordProviderSpans(t)
					}
					ledger, recorder := &collectorLedger{}, metrics.New()
					planner, collectors := ledgerPlanner(f.settings, ledger)
					_, err := meteredService(planner, recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan())
					if (err == nil) != (mode == "ok") {
						t.Fatalf("tracing=%t: plan error = %v", tracing, err)
					}
					ledger.assert(t, collectors, int64(collectors))
					assertTokenSeries(t, scrapeMetrics(t, recorder), want[0], want[1])
					if fmt.Sprint(err) != fmt.Sprint(unmetered) {
						t.Errorf("tracing=%t: error = %v, want %v as without metrics", tracing, err, unmetered)
					}
					if !tracing {
						continue
					}
					if input, output, count := spanTokens(spans); input != want[0] || output != want[1] || count != 1 {
						t.Errorf("span usage = (%d, %d) on %d spans, want %v on one", input, output, count, want)
					}
				}
				for _, request := range f.capturedRequests() {
					if strings.Contains(strings.ReplaceAll(request.body, " ", ""), `"stream":true`) {
						t.Error("adapter asked the provider to stream; usage of streamed replies is not covered here")
					}
				}
			})
		}
	}
}

// A refusal, for example, has null content and is still billed.
func TestTokenUsageOfReplyWithoutText(t *testing.T) {
	for _, provider := range nativeProviders {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			want := [2]int64{17, 23}
			var edit func(map[string]any)
			switch provider {
			case "aws-bedrock":
				want = [2]int64{100, 50}
				edit = func(reply map[string]any) {
					reply["output"] = map[string]any{"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"text": ""}}}}
				}
			case "anthropic":
				edit = func(reply map[string]any) {
					reply["content"] = []any{map[string]any{"type": "text", "text": ""}}
				}
			case "google-ai":
				edit = func(reply map[string]any) {
					reply["candidates"] = []any{map[string]any{"index": 0, "content": map[string]any{"role": "model", "parts": []any{}}, "finishReason": "STOP"}}
				}
			default:
				edit = func(reply map[string]any) {
					reply["choices"] = []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": nil}, "finish_reason": "stop"}}
				}
			}
			f.setEditReply(edit)
			ledger, recorder := &collectorLedger{}, metrics.New()
			planner, collectors := ledgerPlanner(f.settings, ledger)
			_, err := meteredService(planner, recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan())
			if !errors.Is(err, service.ErrInvalidOutput) {
				t.Fatalf("plan error = %v, want invalid output", err)
			}
			if upstream := new(service.UpstreamError); errors.As(err, &upstream) && upstream.Repeatable {
				t.Errorf("a possible refusal is repeatable: %v", err)
			}
			ledger.assert(t, collectors, int64(collectors))
			assertTokenSeries(t, scrapeMetrics(t, recorder), want[0], want[1])
		})
	}
}

func TestTokenUsageMissingFromReply(t *testing.T) {
	for _, provider := range nativeProviders {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			f.setEditReply(func(reply map[string]any) {
				delete(reply, "usage")
				delete(reply, "usageMetadata")
			})
			if _, err := meteredService(New(f.settings), nil, 10*time.Second).GeneratePlan(t.Context(), recursionPlan()); err != nil {
				t.Fatalf("unmetered plan error = %v", err)
			}
			ledger, recorder := &collectorLedger{}, metrics.New()
			planner, collectors := ledgerPlanner(f.settings, ledger)
			_, err := meteredService(planner, recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan())
			if err != nil {
				t.Errorf("plan error = %v", err)
			}
			ledger.assert(t, collectors, int64(collectors))
			assertTokenSeries(t, scrapeMetrics(t, recorder), 0, 0)
		})
	}
}

func TestTokenUsageOfGeminiExcludesReasoning(t *testing.T) {
	f := newProviderFixture(t, "google-ai", "ok")
	f.setEditReply(func(reply map[string]any) {
		reply["usageMetadata"] = map[string]any{"promptTokenCount": 17, "candidatesTokenCount": 23, "thoughtsTokenCount": 400, "totalTokenCount": 440}
	})
	recorder := metrics.New()
	if _, err := meteredService(New(f.settings), recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan()); err != nil {
		t.Fatal(err)
	}
	assertTokenSeries(t, scrapeMetrics(t, recorder), 17, 23)
}

// The other providers count reasoning as output and send it before the text.
func TestTokenUsageIncludesReasoning(t *testing.T) {
	for provider, edit := range map[string]func(map[string]any){
		"anthropic": func(reply map[string]any) {
			reply["content"] = append([]any{map[string]any{"type": "thinking", "thinking": "", "signature": "opaque"}}, reply["content"].([]any)...)
			reply["stop_details"] = nil
			reply["usage"] = map[string]any{"input_tokens": 64, "output_tokens": 505, "output_tokens_details": map[string]any{"thinking_tokens": 163}}
		},
		"openai": func(reply map[string]any) {
			message := reply["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
			message["refusal"], message["annotations"] = nil, []any{}
			reply["service_tier"] = "default"
			reply["usage"] = map[string]any{
				"prompt_tokens": 64, "completion_tokens": 505, "total_tokens": 569,
				"prompt_tokens_details":     map[string]any{"cached_tokens": 0, "audio_tokens": 0},
				"completion_tokens_details": map[string]any{"reasoning_tokens": 163, "audio_tokens": 0, "accepted_prediction_tokens": 0, "rejected_prediction_tokens": 0},
			}
		},
		"openai-generic": func(reply map[string]any) {
			message := reply["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)
			message["reasoning_content"], message["reasoning"] = "Functions come first.", "Functions come first."
			reply["usage"] = map[string]any{"prompt_tokens": 64, "completion_tokens": 505, "total_tokens": 569}
		},
		"aws-bedrock": func(reply map[string]any) {
			message := reply["output"].(map[string]any)["message"].(map[string]any)
			reasoning := map[string]any{"reasoningContent": map[string]any{"reasoningText": map[string]any{"text": "Functions come first.", "signature": "opaque"}}}
			message["content"] = append([]any{reasoning}, message["content"].([]any)...)
			reply["usage"] = map[string]any{"inputTokens": 64, "outputTokens": 505, "totalTokens": 569}
		},
	} {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			f.setEditReply(edit)
			recorder := metrics.New()
			plan, err := meteredService(New(f.settings), recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan())
			if err != nil || len(plan.Items) != 1 || plan.Items[0].Explanation != "Practice recursion." {
				t.Fatalf("plan = %+v, error = %v", plan, err)
			}
			assertTokenSeries(t, scrapeMetrics(t, recorder), 64, 505)
		})
	}
}

func TestTokenCountersOverHTTP(t *testing.T) {
	for _, tracing := range []bool{false, true} {
		t.Run(fmt.Sprintf("tracing=%t", tracing), func(t *testing.T) {
			f := newProviderFixture(t, "aws-bedrock", "ok")
			f.setEditReply(func(reply map[string]any) {
				text := strings.Replace(validPlan, `{"items":[`, `{"items":[{"topic":"Polymorphism","priority":2,"prerequisite_chain":[],"explanation":"Practice.","resources":[]},`, 1)
				reply["output"] = map[string]any{"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"text": text}}}}
			})
			if tracing {
				recordProviderSpans(t)
			}
			cfg, err := config.Load(func(key string) string {
				if key == "AXIOM_AUTH_DISABLED" || key == "METRICS_ENABLED" {
					return "true"
				}
				return ""
			})
			if err != nil {
				t.Fatal(err)
			}
			cfg.Tracing.Enabled = tracing
			app := server.New(cfg, server.Dependencies{Graph: graph.NewInMemoryGraph(), Planner: New(f.settings), Logger: slog.New(slog.DiscardHandler)})
			send := func(method, path, body string) string {
				t.Helper()
				req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				resp, err := app.Test(req, fiber.TestConfig{Timeout: 10 * time.Second, FailOnTimeout: true})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				data, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != http.StatusOK {
					t.Fatalf("%s %s: status %d, error %v, body %s", method, path, resp.StatusCode, err, data)
				}
				return string(data)
			}
			assertTokenSeries(t, send(http.MethodGet, "/metrics", ""), 0, 0)
			send(http.MethodPost, "/api/v1/adaptive-plan", `{"failed_topics":["Recursion","Polymorphism"],"vark_profile":"visual"}`)
			if f.count() != 2 {
				t.Fatalf("provider received %d calls, want 2", f.count())
			}
			assertTokenSeries(t, send(http.MethodGet, "/metrics", ""), 200, 100)
		})
	}
}

func TestNoCollectorWithoutMetricsAndTracing(t *testing.T) {
	f := newProviderFixture(t, "aws-bedrock", "ok")
	ledger := &collectorLedger{createErr: errCollector}
	calls, options := 0, 0
	planner := newBAML(f.settings, func(ctx context.Context, g []types.GraphTuple, topic string, p []string, v string, opts ...baml.CallOptionFunc) (string, error) {
		calls++
		options = len(opts)
		return baml.GenerateTopicReply(ctx, g, topic, p, v, opts...)
	}, func(name string) (runtime.Collector, error) {
		t.Error("collector requested without metrics or tracing")
		return ledger.open(name)
	})
	if _, err := meteredService(planner, nil, 10*time.Second).GeneratePlan(t.Context(), recursionPlan()); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || options != 2 {
		t.Errorf("native calls = %d with %d options, want one with the registry and the environment", calls, options)
	}
}

func TestTracingWithoutMetricsKeepsSpanUsage(t *testing.T) {
	f := newProviderFixture(t, "aws-bedrock", "ok")
	spans, ledger := recordProviderSpans(t), &collectorLedger{}
	if _, err := meteredService(newBAML(f.settings, baml.GenerateTopicReply, ledger.open), nil, 10*time.Second).GeneratePlan(t.Context(), recursionPlan()); err != nil {
		t.Fatal(err)
	}
	ledger.assert(t, 1, 1)
	if input, output, count := spanTokens(spans); input != 100 || output != 50 || count != 1 {
		t.Errorf("span usage = (%d, %d) on %d spans, want (100, 50) on one", input, output, count)
	}
}

func TestCollectorFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ledger  *collectorLedger
		tracing bool
		created int
		wantErr error
	}{
		{name: "creation, metrics only", ledger: &collectorLedger{createErr: errCollector}},
		{name: "creation, tracing", ledger: &collectorLedger{createErr: errCollector}, tracing: true, wantErr: errCollector},
		{name: "usage, metrics only", ledger: &collectorLedger{usageErr: errCollector}, created: 1},
		{name: "usage, tracing", ledger: &collectorLedger{usageErr: errCollector}, tracing: true, created: 1},
		{name: "token counts, metrics only", ledger: &collectorLedger{tokenErr: errCollector}, created: 1},
		{name: "token counts, tracing", ledger: &collectorLedger{tokenErr: errCollector}, tracing: true, created: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProviderFixture(t, "aws-bedrock", "ok")
			spans := tracetest.NewSpanRecorder()
			if tc.tracing {
				spans = recordProviderSpans(t)
			}
			recorder := metrics.New()
			plan, err := meteredService(newBAML(f.settings, baml.GenerateTopicReply, tc.ledger.open), recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan())
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && len(plan.Items) != 1) {
				t.Fatalf("plan = %+v, error = %v, want error %v", plan, err, tc.wantErr)
			}
			tc.ledger.assert(t, tc.created, int64(tc.created))
			assertTokenSeries(t, scrapeMetrics(t, recorder), 0, 0)
			if _, _, count := spanTokens(spans); count != 0 {
				t.Errorf("%d spans carry usage that could not be read", count)
			}
		})
	}
}

func TestCollectorIsClearedAfterPanic(t *testing.T) {
	for _, tracing := range []bool{false, true} {
		f := newProviderFixture(t, "aws-bedrock", "ok")
		if tracing {
			recordProviderSpans(t)
		}
		ledger, recorder := &collectorLedger{}, metrics.New()
		planner := newBAML(f.settings, func(ctx context.Context, g []types.GraphTuple, topic string, p []string, v string, opts ...baml.CallOptionFunc) (string, error) {
			if _, err := baml.GenerateTopicReply(ctx, g, topic, p, v, opts...); err != nil {
				t.Error(err)
			}
			panic("planner failure")
		}, ledger.open)
		if _, err := meteredService(planner, recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan()); !errors.Is(err, service.ErrPlannerPanic) {
			t.Fatalf("tracing=%t: plan error = %v, want planner panic", tracing, err)
		}
		ledger.assert(t, 1, 1)
		assertTokenSeries(t, scrapeMetrics(t, recorder), 100, 50)
	}
}

// The call context ends while the adapter opens its collector.
func TestCollectorIsClearedWhenCanceledBeforeDispatch(t *testing.T) {
	for _, tracing := range []bool{false, true} {
		f := newProviderFixture(t, "aws-bedrock", "ok")
		if tracing {
			recordProviderSpans(t)
		}
		ctx, cancel := context.WithCancel(t.Context())
		ledger, recorder := &collectorLedger{}, metrics.New()
		planner := newBAML(f.settings, baml.GenerateTopicReply, func(name string) (runtime.Collector, error) {
			cancel()
			return ledger.open(name)
		})
		done := make(chan struct{})
		tracked := plannerFunc(func(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			defer close(done)
			return planner.GenerateTopic(ctx, req)
		})
		if _, err := meteredService(tracked, recorder, 10*time.Second).GeneratePlan(ctx, recursionPlan()); !errors.Is(err, context.Canceled) {
			t.Fatalf("tracing=%t: plan error = %v, want cancellation", tracing, err)
		}
		<-done
		if f.count() != 0 {
			t.Errorf("tracing=%t: provider received %d calls after cancellation", tracing, f.count())
		}
		ledger.assert(t, 1, 0)
		assertTokenSeries(t, scrapeMetrics(t, recorder), 0, 0)
	}
}

type plannerFunc func(context.Context, service.TopicRequest) ([]domain.PlanItem, error)

func (f plannerFunc) GenerateTopic(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
	return f(ctx, req)
}

func TestCollectorIsClearedWhenCanceledDuringCall(t *testing.T) {
	for _, provider := range nativeProviders {
		for _, tracing := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/tracing=%t", provider, tracing), func(t *testing.T) {
				f := newProviderFixture(t, provider, "hang")
				if tracing {
					recordProviderSpans(t)
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				ledger, recorder := &collectorLedger{}, metrics.New()
				planner, collectors := ledgerPlanner(f.settings, ledger)
				done := make(chan struct{})
				tracked := plannerFunc(func(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
					defer close(done)
					return planner.GenerateTopic(ctx, req)
				})
				go func() {
					<-f.started
					cancel()
				}()
				if _, err := meteredService(tracked, recorder, 30*time.Second).GeneratePlan(ctx, recursionPlan()); !errors.Is(err, context.Canceled) {
					t.Fatalf("plan error = %v, want cancellation", err)
				}
				<-done
				ledger.assert(t, collectors, int64(collectors))
				assertTokenSeries(t, scrapeMetrics(t, recorder), 0, 0)
			})
		}
	}
}

func TestLateReplyIsCountedAfterCallerLeaves(t *testing.T) {
	for _, tracing := range []bool{false, true} {
		f := newProviderFixture(t, "aws-bedrock", "ok")
		var spans *tracetest.SpanRecorder
		if tracing {
			spans = recordProviderSpans(t)
		}
		started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		ledger, recorder := &collectorLedger{}, metrics.New()
		planner := newBAML(f.settings, func(ctx context.Context, g []types.GraphTuple, topic string, p []string, v string, opts ...baml.CallOptionFunc) (string, error) {
			close(started)
			<-release
			// The reply arrives although the caller has left.
			return baml.GenerateTopicReply(context.WithoutCancel(ctx), g, topic, p, v, opts...)
		}, ledger.open)
		tracked := plannerFunc(func(ctx context.Context, req service.TopicRequest) ([]domain.PlanItem, error) {
			defer close(done)
			return planner.GenerateTopic(ctx, req)
		})
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-started
			cancel()
		}()
		if _, err := meteredService(tracked, recorder, 10*time.Second).GeneratePlan(ctx, recursionPlan()); !errors.Is(err, context.Canceled) {
			t.Fatalf("tracing=%t: plan error = %v, want cancellation", tracing, err)
		}
		assertTokenSeries(t, scrapeMetrics(t, recorder), 0, 0)
		close(release)
		<-done
		ledger.assert(t, 1, 1)
		assertTokenSeries(t, scrapeMetrics(t, recorder), 100, 50)
		if tracing {
			if input, output, count := spanTokens(spans); input != 100 || output != 50 || count != 1 {
				t.Errorf("span usage = (%d, %d) on %d spans, want (100, 50) on one", input, output, count)
			}
		}
	}
}

func TestConcurrentTokenUsage(t *testing.T) {
	for provider, reported := range map[string][2]int64{"aws-bedrock": {100, 50}, "openai": {17, 23}} {
		t.Run(provider, func(t *testing.T) {
			const plans = 24
			f := newProviderFixture(t, provider, "ok")
			ledger, recorder := &collectorLedger{}, metrics.New()
			planner, collectors := ledgerPlanner(f.settings, ledger)
			svc := meteredService(planner, recorder, 30*time.Second)
			var calls sync.WaitGroup
			for range plans {
				calls.Go(func() {
					if _, err := svc.GeneratePlan(t.Context(), recursionPlan()); err != nil {
						t.Error(err)
					}
				})
			}
			calls.Wait()
			ledger.assert(t, plans*collectors, int64(plans*collectors))
			assertTokenSeries(t, scrapeMetrics(t, recorder), reported[0]*plans, reported[1]*plans)
		})
	}
}

func TestUnsampledTraceStillCountsTokens(t *testing.T) {
	for provider, reported := range map[string][2]int64{"aws-bedrock": {100, 50}, "openai": {17, 23}} {
		t.Run(provider, func(t *testing.T) {
			f := newProviderFixture(t, provider, "ok")
			tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample()))
			previous := otel.GetTracerProvider()
			otel.SetTracerProvider(tp)
			defer otel.SetTracerProvider(previous)
			defer func() { _ = tp.Shutdown(context.WithoutCancel(t.Context())) }()
			ledger, recorder := &collectorLedger{}, metrics.New()
			planner, collectors := ledgerPlanner(f.settings, ledger)
			if _, err := meteredService(planner, recorder, 10*time.Second).GeneratePlan(t.Context(), recursionPlan()); err != nil {
				t.Fatal(err)
			}
			ledger.assert(t, collectors, int64(collectors))
			assertTokenSeries(t, scrapeMetrics(t, recorder), reported[0], reported[1])
		})
	}
}
