package docs_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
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
	mcpRouteRe       = regexp.MustCompile(`\broute = (.+)`)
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
	routes := append(probeRoutes(t), "/metrics")
	for _, route := range apiRouteRe.FindAllStringSubmatch(string(api), -1) {
		routes = append(routes, route[1])
	}
	for _, route := range routes {
		for _, status := range []int{http.StatusOK, http.StatusInternalServerError, http.StatusNotImplemented} {
			m.ObserveHTTP(route, http.MethodGet, status, time.Millisecond)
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

// probeRoutes lists the routes that answer probes, whatever state the service is
// in: the operations of the HTTP API with the tag System, and every route that
// the server of mcp-http names beside the endpoint.
func probeRoutes(t *testing.T) (routes []string) {
	t.Helper()
	raw, err := os.ReadFile("../../docs/swagger.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var api struct {
		Paths map[string]map[string]struct{ Tags []string }
	}
	if err := yaml.Unmarshal(raw, &api); err != nil {
		t.Fatal(err)
	}
	for route, operations := range api.Paths {
		for _, operation := range operations {
			if slices.Contains(operation.Tags, "System") {
				routes = append(routes, route)
			}
		}
	}
	source, err := os.ReadFile("../../internal/server/mcp_http.go")
	if err != nil {
		t.Fatal(err)
	}
	remote := mcpRouteRe.FindAllStringSubmatch(string(source), -1)
	if len(routes) == 0 || len(remote) == 0 {
		t.Fatalf("found the probe routes %v and %v, want some of the HTTP API and of mcp-http", routes, remote)
	}
	for _, route := range remote {
		if route[1] == "config.MCPEndpointPath" {
			continue
		}
		name, err := strconv.Unquote(route[1])
		if err != nil {
			t.Fatalf("mcp-http names the route %s, want its text in quotes so that this test can read it", route[1])
		}
		routes = append(routes, name)
	}
	slices.Sort(routes)
	return slices.Compact(routes)
}

// countedProbes finds the probe routes that a rule counts as traffic.
func countedProbes(expr string, probes []string) (counted []string) {
	for _, selector := range promSelectorRe.FindAllStringSubmatch(expr, -1) {
		if !strings.HasPrefix(selector[1], "http_server_request") {
			continue
		}
		for _, probe := range probes {
			if !slices.ContainsFunc(promMatcherRe.FindAllStringSubmatch(selector[2], -1), func(m []string) bool {
				matches, err := regexp.MatchString("^(?:"+m[3]+")$", probe)
				return err == nil && m[1] == "route" && matches == strings.HasPrefix(m[2], "!")
			}) {
				counted = append(counted, probe)
			}
		}
	}
	return counted
}

func TestAlertRulesLeaveOutProbes(t *testing.T) {
	_, raw := openRepoAndAlertRules(t)
	var file prometheusRuleFile
	if err := yaml.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	probes := probeRoutes(t)
	for _, rule := range file.Groups[0].Rules {
		if counted := countedProbes(rule.Expr, probes); len(counted) > 0 {
			t.Errorf("%s counts the probe routes %v as traffic", rule.Alert, counted)
		}
	}
	for expr, want := range map[string][]string{
		`rate(http_server_requests_total{route!~"/livez|metadata"}[10m])`:                                    nil,
		`rate(http_server_requests_total{route!="/livez",route!="metadata"}[10m])`:                           nil,
		`rate(http_server_requests_total{route=~"/api/.*"}[10m])`:                                            nil,
		`rate(http_server_requests_total{route!~"/livez"}[10m])`:                                             {"metadata"},
		`rate(http_server_requests_total{status=~"5.."}[10m])`:                                               {"/livez", "metadata"},
		`rate(http_server_requests_total{route!~"/livez|metadata"}[10m]) / http_server_requests_total{} > 1`: {"/livez", "metadata"},
		`axiom_circuit_breaker_state{job="axiom-engine"} > 0`:                                                nil,
	} {
		if got := countedProbes(expr, []string{"/livez", "metadata"}); !slices.Equal(got, want) {
			t.Errorf("%s: counted probes = %v, want %v", expr, got, want)
		}
	}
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
