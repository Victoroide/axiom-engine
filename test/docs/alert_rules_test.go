package docs_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Victoroide/axiom-engine/internal/metrics"
)

const alertRulesPath = "examples/prometheus/axiom-engine.rules.yml"

var (
	promQLNoiseRe      = regexp.MustCompile(`\{[^}]*\}|\[[^\]]*\]|\bby\s*\([^)]*\)`)
	promQLIdentRe      = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
	expectedAlertNames = []string{
		"AxiomEngineDown", "AxiomEngineServerErrors", "AxiomEngineModelCallsFailing", "AxiomEngineBreakerNotClosed",
		"AxiomEngineModelThrottled", "AxiomEngineQueueTimeouts", "AxiomEngineCallsOutliveRequests", "AxiomEngineReloadFailed", "AxiomEngineTraceExportFailing",
	}
	allowedPromQLWords = map[string]struct{}{"sum": {}, "rate": {}, "increase": {}, "and": {}}
)

type prometheusRuleFile struct {
	Groups []struct {
		Name  string
		Rules []struct {
			Alert, Expr         string
			Labels, Annotations map[string]string
		}
	}
}

func TestAlertRules(t *testing.T) {
	root, raw := openRepoAndAlertRules(t)
	problems, err := checkAlertRules(root, raw, registeredMetricNames(t))
	if err != nil {
		t.Fatalf("check alert rules: %v", err)
	}
	for _, msg := range problems {
		t.Error(msg)
	}
}

func TestCheckAlertRulesDetectsMutations(t *testing.T) {
	root, rawBytes := openRepoAndAlertRules(t)
	raw, known := string(rawBytes), registeredMetricNames(t)

	for _, tc := range []struct {
		name, oldText, newText string
		want                   []string
	}{
		{"unknown metric", "axiom_llm_queue_timeouts_total", "axiom_llm_queue_timeout_total", []string{"AxiomEngineQueueTimeouts: unknown metric axiom_llm_queue_timeout_total"}},
		{"missing anchor", "docs/operations.md#queue-saturation", "docs/operations.md#does-not-exist", []string{"AxiomEngineQueueTimeouts: missing runbook anchor docs/operations.md#does-not-exist"}},
		{"wrong rule name", "AxiomEngineReloadFailed", "AxiomEngineGraphReloadFailed", []string{"missing expected alert AxiomEngineReloadFailed", "unexpected alert AxiomEngineGraphReloadFailed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mutated := strings.Replace(raw, tc.oldText, tc.newText, 1)
			if mutated == raw {
				t.Fatalf("%q not found in %s", tc.oldText, alertRulesPath)
			}
			problems, err := checkAlertRules(root, []byte(mutated), known)
			if err != nil {
				t.Fatalf("check alert rules: %v", err)
			}
			for _, want := range tc.want {
				if !slices.Contains(problems, want) {
					t.Errorf("problems = %v, want %q", problems, want)
				}
			}
		})
	}
}

func openRepoAndAlertRules(t *testing.T) (*os.Root, []byte) {
	t.Helper()
	root, err := os.OpenRoot(filepath.Clean(filepath.Join("..", "..")))
	if err != nil {
		t.Fatalf("open repo root: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	raw, err := root.ReadFile(alertRulesPath)
	if err != nil {
		t.Fatalf("read %s: %v", alertRulesPath, err)
	}
	return root, raw
}

func registeredMetricNames(t *testing.T) map[string]struct{} {
	t.Helper()
	m := metrics.New()
	m.RegisterGraphReload(func() (uint64, uint64) { return 0, 0 })
	m.ObserveHTTP("/api/v1/adaptive-plan", http.MethodPost, http.StatusOK, time.Millisecond)

	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want %d", rec.Code, http.StatusOK)
	}
	names := make(map[string]struct{})
	for line := range strings.SplitSeq(rec.Body.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, "# TYPE "); ok {
			name, _, _ := strings.Cut(rest, " ")
			names[name] = struct{}{}
		}
	}
	return names
}

func checkAlertRules(root *os.Root, raw []byte, knownMetrics map[string]struct{}) ([]string, error) {
	var file prometheusRuleFile
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse %s: %w", alertRulesPath, err)
	}
	var problems []string
	if len(file.Groups) != 1 || file.Groups[0].Name != "axiom-engine" {
		problems = append(problems, "expected one rule group named axiom-engine")
	}

	seen := make(map[string]struct{}, len(expectedAlertNames))
	anchorsByFile := make(map[string]map[string]struct{})
	for _, group := range file.Groups {
		for _, rule := range group.Rules {
			if rule.Alert == "" {
				problems = append(problems, "rule has empty alert name")
				continue
			}
			if _, dup := seen[rule.Alert]; dup {
				problems = append(problems, fmt.Sprintf("duplicate alert %s", rule.Alert))
			}
			seen[rule.Alert] = struct{}{}
			if !slices.Contains(expectedAlertNames, rule.Alert) {
				problems = append(problems, fmt.Sprintf("unexpected alert %s", rule.Alert))
			}
			if strings.TrimSpace(rule.Labels["severity"]) == "" {
				problems = append(problems, fmt.Sprintf("%s: missing label severity", rule.Alert))
			}
			if strings.TrimSpace(rule.Annotations["summary"]) == "" {
				problems = append(problems, fmt.Sprintf("%s: missing annotation summary", rule.Alert))
			}
			if msg := checkRunbookTarget(root, anchorsByFile, rule.Alert, strings.TrimSpace(rule.Annotations["runbook"])); msg != "" {
				problems = append(problems, msg)
			}
			metricCount := 0
			for _, ident := range promQLIdentRe.FindAllString(promQLNoiseRe.ReplaceAllString(rule.Expr, " "), -1) {
				if _, ok := allowedPromQLWords[ident]; ok {
					continue
				}
				metricCount++
				if _, ok := knownMetrics[ident]; ident != "up" && !ok {
					if msg := fmt.Sprintf("%s: unknown metric %s", rule.Alert, ident); !slices.Contains(problems, msg) {
						problems = append(problems, msg)
					}
				}
			}
			if metricCount == 0 {
				problems = append(problems, fmt.Sprintf("%s: expression references no metric", rule.Alert))
			}
		}
	}
	for _, name := range expectedAlertNames {
		if _, ok := seen[name]; !ok {
			problems = append(problems, fmt.Sprintf("missing expected alert %s", name))
		}
	}
	return problems, nil
}

func checkRunbookTarget(root *os.Root, anchorsByFile map[string]map[string]struct{}, alertName, runbook string) string {
	filePart, anchor, hasAnchor := strings.Cut(runbook, "#")
	targetFile := path.Clean(filepath.ToSlash(filePart))
	if runbook == "" || schemeRe.MatchString(runbook) || filePart == "" || !hasAnchor || anchor == "" || targetFile == ".." || strings.HasPrefix(targetFile, "../") || strings.HasPrefix(targetFile, "/") {
		return fmt.Sprintf("%s: invalid runbook %q", alertName, runbook)
	}
	anchors, ok := anchorsByFile[targetFile]
	if !ok {
		data, err := root.ReadFile(targetFile)
		if err != nil {
			return fmt.Sprintf("%s: missing runbook file %s", alertName, targetFile)
		}
		anchors = collectAnchors(stripFencedCodeBlocks(string(data)))
		anchorsByFile[targetFile] = anchors
	}
	if _, exists := anchors[anchor]; !exists {
		return fmt.Sprintf("%s: missing runbook anchor %s", alertName, runbook)
	}
	return ""
}
