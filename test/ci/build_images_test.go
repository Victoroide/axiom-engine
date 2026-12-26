package ci_test

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The builder and the scanner write into the published image, so the release names
// them by digest, like its actions and base images.
func TestReleaseFixesTheImagesOfTheBuild(t *testing.T) {
	var file struct {
		Env map[string]string `yaml:"env"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "workflows", "release.yml")), &file); err != nil {
		t.Fatal(err)
	}
	for name, image := range map[string]string{"BUILDKIT_IMAGE": "moby/buildkit:v", "SBOM_GENERATOR": "docker/buildkit-syft-scanner:"} {
		if value := file.Env[name]; !regexp.MustCompile(`^` + image + `\d+\.\d+\.\d+@sha256:[0-9a-f]{64}$`).MatchString(value) {
			t.Errorf("%s = %q, want a version and a digest", name, value)
		}
	}
	builders := 0
	for name, j := range loadWorkflow(t, "release.yml").Jobs {
		for _, s := range j.steps("docker/setup-buildx-action@") {
			builders++
			if got := s.with("driver-opts"); got != "image=${{ env.BUILDKIT_IMAGE }}" {
				t.Errorf("%s: driver-opts = %q", name, got)
			}
		}
		for _, s := range j.steps("docker/build-push-action@") {
			if got := s.with("sbom"); got != "generator=${{ env.SBOM_GENERATOR }}" {
				t.Errorf("%s: %s: sbom = %q", name, s.Name, got)
			}
		}
	}
	if builders == 0 {
		t.Error("the release sets up no builder")
	}
}

var fuzzTestRe = regexp.MustCompile(`(?m)^func (Fuzz\w+)\(\w+ \*testing\.F\)`)

// A fuzz test that the nightly run leaves out runs only over its examples.
func TestNightlyRunHasEveryFuzzTest(t *testing.T) {
	var file struct {
		Jobs map[string]struct {
			Strategy struct {
				Matrix struct {
					Include []struct{ Package, Target string } `yaml:"include"`
				} `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "workflows", "security-scan.yml")), &file); err != nil {
		t.Fatal(err)
	}
	nightly := make(map[string]bool)
	for _, run := range file.Jobs["fuzz"].Strategy.Matrix.Include {
		nightly[run.Package+" "+run.Target] = true
	}
	root, found := os.DirFS(filepath.Join("..", "..")), 0
	err := fs.WalkDir(root, ".", func(file string, entry fs.DirEntry, err error) error {
		// The tests of the scan itself hold a fuzz test as text.
		if err != nil || entry.IsDir() || !strings.HasSuffix(file, "_test.go") || file == "test/workflows/security_scan_test.go" {
			return err
		}
		source, err := fs.ReadFile(root, file)
		for _, name := range fuzzTestRe.FindAllStringSubmatch(string(source), -1) {
			found++
			if run := "./" + path.Dir(file) + " " + name[1]; !nightly[run] {
				t.Errorf("security-scan.yml does not run %s", run)
			}
		}
		return err
	})
	if err != nil || found != len(nightly) {
		t.Errorf("%d fuzz tests, %d in security-scan.yml, %v", found, len(nightly), err)
	}
}
