package docs_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.yaml.in/yaml/v3"

	"github.com/Victoroide/axiom-engine/internal/metrics"
	"github.com/Victoroide/axiom-engine/internal/telemetry"
)

var (
	apiRouteRe       = regexp.MustCompile(`(?m)^  (/\S*):$`)
	seriesRe         = regexp.MustCompile(`(?m)^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})? \S+$`)
	promMatcherRe    = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)\s*(=~|!~|!=|=)\s*"([^"]*)"`)
	promSelectorRe   = regexp.MustCompile(`([a-zA-Z_:][a-zA-Z0-9_:]*)\s*\{((?:[^{}"]|"[^"]*")*)\}`)
	promGroupingRe   = regexp.MustCompile(`\bby\s*\(([^()]*)\)`)
	promRangeCallRe  = regexp.MustCompile(`\b(?:rate|increase)\s*\(([^()]*)\)`)
	promRangeRe      = regexp.MustCompile(`\[([0-9]+(ms|[smhdwy]))+\]\s*$`)
	promDurationRe   = regexp.MustCompile(`^([0-9]+(ms|[smhdwy]))+$`)
	promAlwaysTrueRe = regexp.MustCompile(`>=\s*0(\s|\)|$)`)
	promQuotedRe     = regexp.MustCompile(`"[^"]*"`)
	promPairRe       = regexp.MustCompile(`\([^][(){}]*\)|\[[^][(){}]*\]|\{[^][(){}]*\}`)
)

// metricLabels reads the labels from /metrics, and adds "up" and the jobs from docs/deployment.md.
func metricLabels(t *testing.T) map[string]map[string][]string {
	t.Helper()
	failed, ok := telemetry.FailedExportSpansCollector().(*prometheus.CounterVec)
	if !ok {
		t.Fatal("the counter of failed trace exports has another type")
	}
	failed.WithLabelValues("otlp")
	m := metrics.New()
	m.RegisterGraphReload(func() (published, failed uint64) { return 0, 0 })
	api, err := os.ReadFile("../../docs/swagger.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range append(apiRouteRe.FindAllStringSubmatch(string(api), -1), []string{"", "/metrics"}) {
		for _, status := range []int{http.StatusOK, http.StatusInternalServerError, http.StatusNotImplemented} {
			m.ObserveHTTP(route[1], http.MethodGet, status, time.Millisecond)
		}
	}
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	found := map[string]map[string][]string{}
	for _, series := range seriesRe.FindAllStringSubmatch(rec.Body.String()+"up 1", -1) {
		if found[series[1]] == nil {
			found[series[1]] = map[string][]string{"job": {"axiom-engine", "axiom-engine-mcp"}, "instance": {"server:8080"}}
		}
		for _, label := range promMatcherRe.FindAllStringSubmatch(series[2], -1) {
			found[series[1]][label[1]] = append(found[series[1]][label[1]], label[3])
		}
	}
	return found
}

// alertExprProblems finds wrong brackets and ranges, and labels or values that
// /metrics does not have. It does not evaluate the rule, so a wrong limit passes.
func alertExprProblems(expr string, known map[string]map[string][]string) (problems []string) {
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	rest := promQuotedRe.ReplaceAllString(expr, "")
	for _, call := range promRangeCallRe.FindAllStringSubmatch(rest, -1) {
		if !promRangeRe.MatchString(call[1]) {
			report("%q does not end with a range such as [10m]", call[1])
		}
	}
	for promPairRe.MatchString(rest) {
		rest = promPairRe.ReplaceAllString(rest, "")
	}
	if at := strings.IndexAny(rest, `"()[]{}`); at >= 0 {
		report("%q has no partner", rest[at:at+1])
	}
	if promAlwaysTrueRe.MatchString(expr) {
		report("a comparison with >= 0 always holds")
	}
	for _, selector := range promSelectorRe.FindAllStringSubmatch(expr, -1) {
		if rest := strings.Trim(promMatcherRe.ReplaceAllString(selector[2], ""), ", "); rest != "" {
			report("cannot read %q in the braces of %s", rest, selector[1])
		}
		for _, m := range promMatcherRe.FindAllStringSubmatch(selector[2], -1) {
			alternatives := strings.Split(m[3], "|")
			if !strings.HasSuffix(m[2], "~") {
				alternatives = []string{regexp.QuoteMeta(m[3])}
			} else if strings.Contains(m[3], "(") {
				alternatives = []string{m[3]}
			}
			for _, alternative := range alternatives {
				pattern, err := regexp.Compile("^(?:" + alternative + ")$")
				if err != nil || !slices.ContainsFunc(known[selector[1]][m[1]], pattern.MatchString) {
					report("/metrics has no %s with %s=%q", selector[1], m[1], alternative)
				}
			}
		}
	}
	names := promQLIdentRe.FindAllString(promQLNoiseRe.ReplaceAllString(expr, " "), -1)
	for _, grouping := range promGroupingRe.FindAllStringSubmatch(expr, -1) {
		for label := range strings.SplitSeq(strings.ReplaceAll(grouping[1], " ", ""), ",") {
			if !slices.ContainsFunc(names, func(name string) bool { return known[name][label] != nil }) {
				report("no metric of the rule has the label %q", label)
			}
		}
	}
	return problems
}

func TestAlertRulesMatchTheMetrics(t *testing.T) {
	_, raw := openRepoAndAlertRules(t)
	var file prometheusRuleFile
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	decoder.KnownFields(true) // Prometheus refuses a misspelled field too.
	if err := decoder.Decode(&file); err != nil {
		t.Fatalf("%v; add a field that Prometheus knows to prometheusRuleFile", err)
	}
	known := metricLabels(t)
	for _, rule := range file.Groups[0].Rules {
		if rule.For != "" && !promDurationRe.MatchString(rule.For) {
			t.Errorf("%s: for: %q is not a duration such as 10m", rule.Alert, rule.For)
		}
		for _, problem := range alertExprProblems(rule.Expr, known) {
			t.Errorf("%s: %s", rule.Alert, problem)
		}
	}
	for expr, want := range map[string]string{
		`sum by (job) (rate(axiom_llm_calls_total{outcome!~"ok|canceled"}[10m])) > 0`:                                             "",
		`histogram_quantile(0.9, sum by (le) (rate(http_server_request_duration_seconds_bucket{route=~"/api/.{2}/.*"}[1d]))) > 1`: "",
		`axiom_llm_calls_total{outcome="throttle"} > 0`:                                                                           `/metrics has no axiom_llm_calls_total with outcome="throttle"`,
		`axiom_llm_calls_total{outcome!~"ok|cancel"} > 0`:                                                                         `/metrics has no axiom_llm_calls_total with outcome="cancel"`,
		`axiom_llm_calls_total{result="ok"} > 0`:                                                                                  `/metrics has no axiom_llm_calls_total with result="ok"`,
		`axiom_llm_calls_total{outcome=ok} > 0`:                                                                                   `cannot read "outcome=ok" in the braces of axiom_llm_calls_total`,
		`sum by (target) (axiom_llm_calls_total) > 0`:                                                                             `no metric of the rule has the label "target"`,
		`sum by (job) (increase(axiom_llm_calls_total[10m]) > 0`:                                                                  `"(" has no partner`,
		`increase(axiom_llm_calls_total[10 minutes]) > 0`:                                                                         `"axiom_llm_calls_total[10 minutes]" does not end with a range such as [10m]`,
		`axiom_circuit_breaker_state >= 0`:                                                                                        `a comparison with >= 0 always holds`,
	} {
		if got := strings.Join(alertExprProblems(expr, known), "; "); got != want {
			t.Errorf("%s: problems = %q, want %q", expr, got, want)
		}
	}
}
