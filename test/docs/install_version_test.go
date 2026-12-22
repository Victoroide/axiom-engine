package docs_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	changelogVersionRe  = regexp.MustCompile(`(?m)^## \[([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z]+(?:\.[0-9]+)*)?)\] - `)
	citationVersionRe   = regexp.MustCompile(`(?m)^version: (\S+)$`)
	imageMinorVersionRe = regexp.MustCompile(`axiom-engine:([0-9]+\.[0-9]+)(?:\.?(?:[^0-9.-]|$))`)
	installFullPatterns = []*regexp.Regexp{
		regexp.MustCompile(`axiom-engine:v?([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z]+(?:\.[0-9]+)*)?)`),
		regexp.MustCompile(`axiom-engine_([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z]+(?:\.[0-9]+)*)?)`),
		regexp.MustCompile(`gh release download v([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z]+(?:\.[0-9]+)*)?)`),
		regexp.MustCompile(`refs/tags/v([0-9]+(?:\.|\[\.\])[0-9]+(?:\.|\[\.\])[0-9]+(?:-[A-Za-z]+(?:(?:\.|\[\.\])[0-9]+)*)?)`),
		regexp.MustCompile(`(?i)examples use version ([0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z]+(?:\.[0-9]+)*)?)`),
	}
)

func TestInstallExamplesMatchLatestRelease(t *testing.T) {
	root := filepath.Clean(filepath.Join("..", ".."))
	for _, msg := range checkInstallVersions(t, root, []string{"README.md", "docs/deployment.md"}) {
		t.Error(msg)
	}
}

func TestInstallVersionCheckRules(t *testing.T) {
	dir := t.TempDir()
	writeTempFile(t, dir, "CHANGELOG.md", "## [Unreleased]\n- Mentions 0.1.0.\n\n## [0.4.0] - 2026-12-23\n- New.\n\n## [0.3.2] - 2026-12-22\n")
	writeTempFile(t, dir, "CITATION.cff", "title: AxiomEngine\nversion: 0.3.2\n")
	writeTempFile(t, dir, "README.md", "The examples use version 0.3.2.\nghcr.io/victoroide/axiom-engine:v0.3.2 ghcr.io/victoroide/axiom-engine:0.3.2 ghcr.io/victoroide/axiom-engine:0.3.\nrelease[.]yml@refs/tags/v0[.]3[.]2-rc[.]1\nReleases before 0.2.0 axiom-engine_<version>_<os>_<arch>.tar.gz axiom-engine:local axiom-engine:8080 refs/tags/v\n")
	writeTempFile(t, dir, "docs/deployment.md", "gh release download v0.3.2\naxiom-engine_0.3.2_linux_amd64.tar.gz release.yml@refs/tags/v0.3.2\n")

	want := []string{
		"CITATION.cff: version is 0.3.2, want 0.4.0",
		"README.md:1: install example names 0.3.2, want 0.4.0", "README.md:2: install example names 0.3.2, want 0.4.0",
		"README.md:2: install example names 0.3.2, want 0.4.0", "README.md:2: minor image tag names 0.3, want 0.4",
		"README.md:3: install example names 0.3.2-rc.1, want 0.4.0",
		"docs/deployment.md:1: install example names 0.3.2, want 0.4.0",
		"docs/deployment.md:2: install example names 0.3.2, want 0.4.0", "docs/deployment.md:2: install example names 0.3.2, want 0.4.0",
	}
	if got := checkInstallVersions(t, dir, []string{"README.md", "docs/deployment.md"}); !slices.Equal(got, want) {
		t.Fatalf("mismatches = %v\nwant %v", got, want)
	}
	pre := t.TempDir()
	writeTempFile(t, pre, "CHANGELOG.md", "## [1.0.0-rc.1] - 2026-12-23\n")
	writeTempFile(t, pre, "CITATION.cff", "version: 1.0.0-rc.1\n")
	writeTempFile(t, pre, "README.md", "The examples use version 1.0.0-rc.1.\naxiom-engine:v1.0.0-rc.1 axiom-engine:1.0 release[.]yml@refs/tags/v1[.]0[.]0-rc[.]1\n")
	writeTempFile(t, pre, "docs/deployment.md", "gh release download v1.0.0-rc.1\naxiom-engine_1.0.0-rc.1.sigstore.json release.yml@refs/tags/v1.0.0-rc.1\n")
	if got := checkInstallVersions(t, pre, []string{"README.md", "docs/deployment.md"}); len(got) != 0 {
		t.Fatalf("pre-release examples failed: %v", got)
	}
}

func checkInstallVersions(t *testing.T, rootDir string, files []string) []string {
	t.Helper()
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	read := func(name string) []byte {
		data, rerr := root.ReadFile(name)
		if rerr != nil {
			t.Fatal(rerr)
		}
		return data
	}
	vm := changelogVersionRe.FindSubmatch(read("CHANGELOG.md"))
	if vm == nil {
		t.Fatal("CHANGELOG.md has no released version section")
	}
	wantVersion := string(vm[1])
	major, rest, ok := strings.Cut(wantVersion, ".")
	minor, _, ok2 := strings.Cut(rest, ".")
	if !ok || !ok2 {
		t.Fatalf("invalid release version %q", wantVersion)
	}
	wantMinor := major + "." + minor

	var mismatches []string
	if cm := citationVersionRe.FindSubmatch(read("CITATION.cff")); cm == nil {
		mismatches = append(mismatches, "CITATION.cff: missing version line")
	} else if got := string(cm[1]); got != wantVersion {
		mismatches = append(mismatches, fmt.Sprintf("CITATION.cff: version is %s, want %s", got, wantVersion))
	}
	for _, file := range files {
		rel := filepath.ToSlash(file)
		matched := 0
		for i, line := range strings.Split(strings.ReplaceAll(string(read(rel)), "\r\n", "\n"), "\n") {
			for _, re := range installFullPatterns {
				for _, m := range re.FindAllStringSubmatch(line, -1) {
					matched++
					if got := strings.ReplaceAll(m[1], "[.]", "."); got != wantVersion {
						mismatches = append(mismatches, fmt.Sprintf("%s:%d: install example names %s, want %s", rel, i+1, got, wantVersion))
					}
				}
			}
			for _, m := range imageMinorVersionRe.FindAllStringSubmatch(line, -1) {
				matched++
				if m[1] != wantMinor {
					mismatches = append(mismatches, fmt.Sprintf("%s:%d: minor image tag names %s, want %s", rel, i+1, m[1], wantMinor))
				}
			}
		}
		if matched == 0 {
			mismatches = append(mismatches, fmt.Sprintf("%s: found no install version examples", rel))
		}
	}
	return mismatches
}
