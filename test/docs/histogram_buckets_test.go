package docs_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Victoroide/axiom-engine/internal/metrics"
)

var (
	guideBucketsRe = regexp.MustCompile("(?m)^- `([a-z_]+)(?:\\{[a-z]+\\})?`: Histogram .*Buckets are `([0-9., ]+)` seconds")
	bucketRe       = regexp.MustCompile(`(?m)^((?:axiom|http_server)_[a-z_]+)_bucket\{(.*,)?le="([0-9.]+)"\} `)
)

// TestHistogramBucketsMatchTheGuide compares the bucket lists in the guide with /metrics.
func TestHistogramBucketsMatchTheGuide(t *testing.T) {
	m := metrics.New()
	m.ObserveHTTP("/livez", http.MethodGet, http.StatusOK, time.Millisecond)
	m.ObserveLLM("ok", time.Millisecond)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	served := map[string][]string{}
	series := map[string]string{}
	for _, bucket := range bucketRe.FindAllStringSubmatch(rec.Body.String(), -1) {
		// The label values repeat the list. One series of each histogram is enough.
		if first, found := series[bucket[1]]; found && first != bucket[2] {
			continue
		}
		series[bucket[1]] = bucket[2]
		served[bucket[1]] = append(served[bucket[1]], bucket[3])
	}
	guide, err := os.ReadFile("../../docs/architecture.md")
	if err != nil {
		t.Fatal(err)
	}
	described := map[string]string{}
	for _, histogram := range guideBucketsRe.FindAllStringSubmatch(string(guide), -1) {
		described[histogram[1]] = histogram[2]
	}
	for name, bounds := range served {
		if got, want := described[name], strings.Join(bounds, ", "); got != want {
			t.Errorf("docs/architecture.md gives %s the buckets %q, /metrics has %q", name, got, want)
		}
	}
	if len(served) < 3 {
		t.Errorf("/metrics has the histograms %v, want at least the three for requests, calls and the queue", served)
	}
}
