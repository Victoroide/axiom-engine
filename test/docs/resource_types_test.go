package docs_test

import (
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

var styleTypesRe = regexp.MustCompile("(?m)^ +- `([a-z_]+)`: `([a-z-]+(?:`, `[a-z-]+)*)`\\.$")

// TestResourceTypesMatchTheGuides compares the lists of resource types in the
// guides with the types that the service accepts.
func TestResourceTypesMatchTheGuides(t *testing.T) {
	want := map[string]string{}
	for _, style := range []string{"visual", "auditory", "read_write", "kinesthetic"} {
		want[style] = strings.Join(domain.ResourceTypes(style), "`, `")
	}
	for _, path := range []string{"knowledge-graph.md", "api.md"} {
		guide, err := fs.ReadFile(os.DirFS("../../docs"), path)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, line := range styleTypesRe.FindAllStringSubmatch(string(guide), -1) {
			if _, repeated := got[line[1]]; repeated {
				t.Errorf("%s lists the types of %s twice", path, line[1])
			}
			got[line[1]] = line[2]
		}
		for _, style := range slices.Sorted(maps.Keys(want)) {
			if got[style] != want[style] {
				t.Errorf("%s lists for %s: %q, the service accepts: %q", path, style, got[style], want[style])
			}
		}
		for style := range got {
			if _, known := want[style]; !known {
				t.Errorf("%s lists the learning style %s, which the service does not have", path, style)
			}
		}
	}
}
