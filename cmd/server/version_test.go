package main

import (
	"bytes"
	"errors"
	"runtime/debug"
	"strings"
	"testing"
)

func TestBuildVersionPrefersTheReleaseVersion(t *testing.T) {
	old := releaseVersion
	t.Cleanup(func() { releaseVersion = old })
	releaseVersion = "v9.9.9"
	if got := buildVersion(); got != "v9.9.9" {
		t.Fatalf("version = %q, want the release version", got)
	}
	releaseVersion = ""
	want := "dev"
	// go test -buildvcs=true stamps a version into the test program.
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		want = info.Main.Version
	}
	if got := buildVersion(); got != want {
		t.Fatalf("version without a release version = %q, want %q", got, want)
	}
}

// The command needs no setting, so it runs with none, and it answers with the
// value that the startup record and the MCP server give.
func TestVersionCommandPrintsOneLine(t *testing.T) {
	for _, arg := range []string{"version", "--version"} {
		t.Run(arg, func(t *testing.T) {
			stdout, stderr, code := runEntryPoint(t, arg)
			line, rest, _ := strings.Cut(stdout, "\n")
			if code != 0 || stderr != "" || line == "" || rest != "" {
				t.Fatalf("exit code %d, stdout %q, stderr %q", code, stdout, stderr)
			}
			if line != buildVersion() {
				t.Fatalf("version = %q, want %q", line, buildVersion())
			}
		})
	}
}

type closedOutput struct{}

func (closedOutput) Write([]byte) (int, error) { return 0, errors.New("closed") }

// A test binary has no version data, so only a release version shows that the
// command prints the version of the build and not a fixed text.
func TestVersionCommandPrintsTheReleaseVersion(t *testing.T) {
	old := releaseVersion
	t.Cleanup(func() { releaseVersion = old })
	releaseVersion = "v9.9.9"
	var out bytes.Buffer
	if err := run([]string{"version"}, &out); err != nil || out.String() != "v9.9.9\n" {
		t.Fatalf("output %q, error %v", out.String(), err)
	}
	if err := run([]string{"version"}, closedOutput{}); err == nil {
		t.Fatal("a version that could not be written must fail")
	}
}
