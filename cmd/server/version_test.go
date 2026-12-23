package main

import (
	"runtime/debug"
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
