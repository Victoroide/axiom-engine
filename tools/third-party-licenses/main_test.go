package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
)

const (
	mitText    = "MIT License\n\nPermission is hereby granted, free of charge, to any person obtaining a copy\nof this software\n"
	bsdText    = "Redistribution and use in source and binary forms, with or without\nmodification, are permitted\n"
	apacheText = "                 Apache License\n           Version 2.0, January 2004\n"
	goVersion  = "go1.2.3"
)

// fixture is a binary with two modules and the source files it was built from.
type fixture struct {
	t        *testing.T
	root     string
	info     debug.BuildInfo
	packages []goPackage
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir(), info: debug.BuildInfo{GoVersion: goVersion}}
	f.file("go/LICENSE", bsdText)
	f.file("go/src/crypto/internal/boring/LICENSE", "uncollected standard text")
	f.file("go/src/vendor/example.org/net/LICENSE", bsdText+"vendored text\n")
	f.standard("crypto/internal/boring")
	f.standard("vendor/example.org/net/idna")
	f.module(nativeModule, "v0.3.7", "engine/client")
	f.file(nativeModule+"/LICENSE", apacheText+"native module text\n")
	f.module("example.com/library", "v1.0.0", "inner/used")
	f.file("example.com/library/license.md", mitText+"library text\n")
	f.file("example.com/library/NOTICE.txt", "library notice\n")
	f.file("example.com/library/license.go", "package library // no license text\n")
	f.file("example.com/library/inner/LICENSE", bsdText+"inner text\n")
	f.file("example.com/library/unused/LICENSE", "text of a package that is not compiled")
	return f
}

func (f *fixture) path(name string) string { return filepath.Join(f.root, filepath.FromSlash(name)) }

func (f *fixture) file(name, text string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(name)), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(name), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) directory(name string) string {
	f.t.Helper()
	if err := os.MkdirAll(f.path(name), 0o700); err != nil {
		f.t.Fatal(err)
	}
	return f.path(name)
}

func (f *fixture) standard(path string) {
	f.packages = append(f.packages, goPackage{Dir: f.directory("go/src/" + path), ImportPath: path, Standard: true})
}

func (f *fixture) module(path, version, pkg string) {
	f.info.Deps = append(f.info.Deps, &debug.Module{Path: path, Version: version})
	f.packages = append(f.packages, goPackage{
		Dir: f.directory(path + "/" + pkg), ImportPath: path + "/" + pkg,
		Module: &module{Path: path, Version: version, Dir: f.path(path)},
	})
}

func (f *fixture) write() (string, error) {
	list, err := components(&f.info, f.packages, f.path("go"))
	if err != nil {
		return "", err
	}
	var output bytes.Buffer
	err = write(&output, list)
	return output.String(), err
}

func TestThirdPartyLicenses(t *testing.T) {
	f := newFixture(t)
	f.module(swaggerModule, swaggerModuleVersion, "")
	f.file(swaggerModule+"/LICENSE", mitText)
	f.file("example.com/library/inner/used/a.go", "// Copyright Somebody\n//\n// "+strings.ReplaceAll(strings.TrimSpace(mitText), "\n", "\n// ")+"\npackage used\n")
	f.packages[3].GoFiles = []string{"a.go"}
	got, err := f.write()
	if err != nil {
		t.Fatal(err)
	}
	position := 0
	for _, want := range []string{
		"\nGo standard library " + goVersion + "\nLicenses: BSD\n", "--- LICENSE ---", bsdText,
		"--- src/vendor/example.org/net/LICENSE ---", "vendored text",
		"\n" + nativeModule + " v0.3.7\nLicenses: Apache-2.0\n", "native module text",
		"\nexample.com/library v1.0.0\nLicenses: BSD, MIT\n", "--- NOTICE.txt ---", "library notice",
		"--- license.md ---", "library text", "--- inner/LICENSE ---", "inner text",
		"--- comment in inner/used/a.go ---", "Copyright Somebody\n\nMIT License\n",
		"\n" + swaggerModule + " " + swaggerModuleVersion + "\n",
		"\nSwagger UI " + swaggerUIVersion + ",", "Apache License", "--- NOTICE ---", "SmartBear Software",
		"\nNative library libbaml_cffi 0.3.7\n", "native library of BAML\n0.3.7. ",
	} {
		index := strings.Index(got[position:], want)
		if index < 0 {
			t.Fatalf("%q is missing or in the wrong place:\n%s", want, got)
		}
		position += index
	}
	for _, unwanted := range []string{"uncollected", "not compiled", "no license text\n", "{version}"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("output contains %q", unwanted)
		}
	}
	if again, err := f.write(); err != nil || again != got {
		t.Errorf("the second output differs (err=%v)", err)
	}
}

func TestCheckSourcesFindsChangedFiles(t *testing.T) {
	f := newFixture(t)
	list, err := components(&f.info, f.packages, f.path("go"))
	if err != nil {
		t.Fatal(err)
	}
	for i, found := range list[1:] {
		if f.info.Deps[i].Sum, err = hashModule(found.root, found.name+"@"+found.version); err != nil {
			t.Fatal(err)
		}
	}
	if err := checkSources(f.info.Deps, list[1:]); err != nil {
		t.Fatal(err)
	}
	f.file("example.com/library/NOTICE.txt", "another notice\n")
	if err := checkSources(f.info.Deps, list[1:]); err == nil || !strings.HasPrefix(err.Error(), "example.com/library v1.0.0: the source files are not") {
		t.Errorf("error for a changed file = %v", err)
	}
}

func TestThirdPartyLicensesRejectsIncompleteInput(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*fixture)
	}{
		{"module without a license", "example.com/bare v2.0.0 has no license file",
			func(f *fixture) { f.module("example.com/bare", "v2.0.0", "pkg") }},
		{"license only below the module root", "example.com/bare v2.0.0 has no license file",
			func(f *fixture) {
				f.module("example.com/bare", "v2.0.0", "pkg")
				f.file("example.com/bare/pkg/LICENSE", mitText)
			}},
		{"unknown license", "example.com/other v3.0.0: the license in COPYING is not recognized",
			func(f *fixture) {
				f.module("example.com/other", "v3.0.0", "pkg")
				f.file("example.com/other/COPYING", "Some Public License\n")
			}},
		{"known license with other terms", "example.com/other v3.0.0: the license in LICENSE is not recognized",
			func(f *fixture) {
				f.module("example.com/other", "v3.0.0", "pkg")
				f.file("example.com/other/LICENSE", mitText+"\nMozilla Public License Version 2.0\n")
			}},
		{"Swagger UI of another version", swaggerModule + " v9.0.0: check which Swagger UI it embeds",
			func(f *fixture) {
				f.module(swaggerModule, "v9.0.0", "")
				f.file(swaggerModule+"/LICENSE", mitText)
			}},
		{"unknown license of a compiled package", "example.com/library v1.0.0: the license in inner/LICENSE is not recognized",
			func(f *fixture) { f.file("example.com/library/inner/LICENSE", "Some Public License\n") }},
		{"module only in the binary", "the binary contains example.com/library v1.0.1, but the source tree does not",
			func(f *fixture) { f.info.Deps[1].Version = "v1.0.1" }},
		{"module only in the source", "the source tree needs example.com/library@v1.0.0, but the binary does not contain it",
			func(f *fixture) { f.info.Deps = f.info.Deps[:1] }},
		{"BoringCrypto", "the binary contains BoringCrypto",
			func(f *fixture) { f.standard("crypto/internal/boring/syso") }},
		{"no native module", "the binary does not contain " + nativeModule,
			func(f *fixture) {
				f.info.Deps = f.info.Deps[1:]
				f.packages = append(f.packages[:2:2], f.packages[3:]...)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.change(f)
			if output, err := f.write(); err == nil || !strings.Contains(err.Error(), tc.want) || output != "" {
				t.Errorf("error = %v, want %q; output %d bytes", err, tc.want, len(output))
			}
		})
	}
}
