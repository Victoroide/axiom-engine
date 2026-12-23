package service

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/graph"
)

// The work on a list ends at the first topic over the limit. Repeated topics do
// not count.
func TestValidateTopicsStopsAtTheLimit(t *testing.T) {
	g := graph.NewInMemoryGraph()
	different := make([]string, 50_000)
	for i := range different {
		different[i] = fmt.Sprintf("Topic %d", i)
	}
	allocations := testing.AllocsPerRun(1, func() {
		var validation *ValidationError
		if _, err := ValidateTopics("topics", different, 3, g); !errors.As(err, &validation) || validation.Details != "topics must contain at most 3 unique topics" {
			t.Errorf("error = %v", err)
		}
	})
	if allocations > 500 {
		t.Errorf("%.0f allocations for %d topics with a limit of 3", allocations, len(different))
	}

	repeated := []string{"Recursion", " recursion", "Functions", "", "FUNCTIONS", "Recursion", "Classes", "Classes"}
	if got, err := ValidateTopics("topics", repeated, 3, g); err != nil || !reflect.DeepEqual(got, []string{"Recursion", "Functions", "Classes"}) {
		t.Errorf("topics = %q, error = %v", got, err)
	}
}

func TestUnknownTopicDetailsAreBounded(t *testing.T) {
	g := graph.NewInMemoryGraph()
	for _, tc := range []struct{ name, topic, quoted string }{
		{"64 KiB value", strings.Repeat("x", 64*1024), `"` + strings.Repeat("x", 128) + `"…`},
		{"128 Unicode runes", strings.Repeat("界", 128), `"` + strings.Repeat("界", 128) + `"`},
		{"129 Unicode runes", strings.Repeat("界", 129), `"` + strings.Repeat("界", 128) + `"…`},
		{"control and format characters", "Unknown\t\u200b\u202e\x1bName", `"Unknown\t\u200b\u202e\x1bName"`},
		{"printable Unicode", "Recursión", `"Recursión"`},
		{"invalid UTF-8", "Unknown\xffName", `"Unknown\xffName"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ValidateTopics("failed_topics", []string{tc.topic}, 20, g)
			var validation *ValidationError
			if !errors.As(err, &validation) {
				t.Fatalf("expected unknown topic validation, got %v", err)
			}
			want := "failed_topics contains unknown topics: " + tc.quoted
			if validation.Details != want {
				t.Fatalf("details (%d bytes) = %.256q; want %q", len(validation.Details), validation.Details, want)
			}
			if !reflect.DeepEqual(validation.UnknownTopics, []string{tc.topic}) {
				t.Fatal("unknown topics lost the original value")
			}
		})
	}
	t.Run("ten displayed values", func(t *testing.T) {
		topics := make([]string, 12)
		for i := range topics {
			topics[i] = fmt.Sprintf("unknown-%02d", i)
		}
		_, err := ValidateTopics("topics", topics, 20, g)
		var validation *ValidationError
		if !errors.As(err, &validation) {
			t.Fatalf("expected unknown topic validation, got %v", err)
		}
		want := `topics contains unknown topics: "unknown-00", "unknown-01", "unknown-02", "unknown-03", "unknown-04", "unknown-05", "unknown-06", "unknown-07", "unknown-08", "unknown-09" (+2 more)`
		if validation.Details != want || !reflect.DeepEqual(validation.UnknownTopics, topics) {
			t.Fatalf("validation = %+v; want details %q and all unknown topics", validation, want)
		}
	})
}
