// Command third-party-licenses prints the license texts of the code that is compiled into a service binary.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
)

const (
	nativeModule  = "github.com/boundaryml/baml"
	swaggerModule = "github.com/swaggo/files/v2"
	// The files in swagger-ui belong to this version. Another one can embed another Swagger UI.
	swaggerModuleVersion = "v2.0.2"
	swaggerUIVersion     = "5.18.2"
)

//go:embed native-library.txt
var nativeLibraryNote string

// swaggo/files embeds Swagger UI without its license files.
//
//go:embed swagger-ui
var swaggerUI embed.FS

var (
	licenseName  = regexp.MustCompile(`(?i)^(un)?licen[cs]e([._-].*)?$|^copying([._-].*)?$`)
	noticeName   = regexp.MustCompile(`(?i)^notices?(\.(txt|md))?$`)
	commentBlock = regexp.MustCompile(`(?:(?m:^)[ \t]*//.*\n?)+|(?s:/\*.*?\*/)`)
	commentMark  = regexp.MustCompile(`(?m)^[ \t]*(?://|/\*+|\*+/|\*) ?|[ \t]*\*/$`)
	// Each phrase identifies a license that asks for nothing but its text and notices.
	knownLicenses = []struct{ name, phrase string }{
		{"Apache-2.0", "Apache License Version 2.0"},
		{"BSD", "Redistribution and use in source and binary forms, with or without modification, are permitted"},
		{"ISC", "Permission to use, copy, modify, and/or distribute this software for any purpose with or without fee"},
		{"ISC", "Permission to use, copy, modify, and distribute this software for any purpose with or without fee"},
		{"MIT", "Permission is hereby granted, free of charge, to any person obtaining a copy of this software"},
		{"CC-BY-4.0 for documentation", "Creative Commons Attribution 4.0 International (CC-BY-4.0) Documentation in this project (excluding specifications) is licensed under CC-BY-4.0."},
	}
	// These terms ask for more than the text, also in a file that contains one of the licenses above.
	otherTerms = regexp.MustCompile(`(?i)mozilla public|general public license|affero|eclipse public|common development and distribution|creative commons|commons clause|server side public|business source license|all advertising materials|good, not evil`)
)

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
}

type goPackage struct {
	Dir, ImportPath string
	Standard        bool
	Module          *module

	GoFiles, CgoFiles, CFiles, HFiles, SFiles []string
}

// component is a module or the standard library, with the directories that can hold its license files.
type component struct {
	name, version, root string
	dirs                []string
	sources             []string
}

type document struct {
	name string
	text []byte
}

func goCommand(ctx context.Context, dir string, env []string, arguments ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, "go", arguments...) //nolint:gosec // The arguments come from the binary's own build information.
	command.Dir = dir
	command.Env = append(append(os.Environ(), "GOPROXY=off"), env...)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	output, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", arguments[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return output, nil
}

// compiledPackages lists the packages of the binary, with the platform and tags it was built for.
func compiledPackages(ctx context.Context, source string, info *debug.BuildInfo) (packages []goPackage, goroot string, err error) {
	var env []string
	arguments := []string{"list", "-deps", "-json=Dir,ImportPath,Standard,Module,GoFiles,CgoFiles,CFiles,HFiles,SFiles"}
	for _, setting := range info.Settings {
		switch setting.Key {
		case "GOOS", "GOARCH", "CGO_ENABLED":
			env = append(env, setting.Key+"="+setting.Value)
		case "-tags":
			arguments = append(arguments, "-tags="+setting.Value)
		}
	}
	toolchain, err := goCommand(ctx, source, env, "env", "GOVERSION", "GOROOT")
	if err != nil {
		return nil, "", err
	}
	version, goroot, _ := strings.Cut(strings.TrimSpace(string(toolchain)), "\n")
	if version != info.GoVersion {
		return nil, "", fmt.Errorf("the binary was built with %s, but the installed toolchain is %s", info.GoVersion, version)
	}
	output, err := goCommand(ctx, source, env, append(arguments, info.Path)...)
	if err != nil {
		return nil, "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(output))
	for {
		var pkg goPackage
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			return packages, goroot, nil
		} else if err != nil {
			return nil, "", err
		}
		packages = append(packages, pkg)
	}
}

// components matches the modules recorded in the binary with their source directories.
// The standard library comes first, then the modules in the order of the binary.
func components(info *debug.BuildInfo, packages []goPackage, goroot string) ([]component, error) {
	standard := component{name: "Go standard library", version: info.GoVersion, root: goroot, dirs: []string{goroot}}
	modules := make(map[string]*component)
	vendored := filepath.Join(goroot, "src", "vendor")
	for _, pkg := range packages {
		switch {
		case pkg.ImportPath == "crypto/internal/boring/syso":
			return nil, errors.New("the binary contains BoringCrypto, whose license texts are not collected")
		case pkg.Standard:
			// Outside the vendored modules, one license covers the whole standard library.
			standard.addParents(vendored, pkg.Dir)
			standard.addSources(pkg)
		case pkg.Module != nil && !pkg.Module.Main:
			source := pkg.Module
			if source.Replace != nil {
				source = source.Replace
			}
			key := source.Path + "@" + source.Version
			if modules[key] == nil {
				modules[key] = &component{name: source.Path, version: source.Version, root: source.Dir}
			}
			modules[key].addParents(source.Dir, pkg.Dir)
			modules[key].addSources(pkg)
		}
	}
	result := []component{standard}
	for _, dependency := range info.Deps {
		if dependency.Replace != nil {
			dependency = dependency.Replace
		}
		key := dependency.Path + "@" + dependency.Version
		found := modules[key]
		if found == nil || found.root == "" {
			return nil, fmt.Errorf("the binary contains %s %s, but the source tree does not", dependency.Path, dependency.Version)
		}
		delete(modules, key)
		result = append(result, *found)
	}
	for key := range modules {
		return nil, fmt.Errorf("the source tree needs %s, but the binary does not contain it", key)
	}
	return result, nil
}

// checkSources compares the files of each module with the hash that the binary has
// of it. A build does not check the extracted files of the module cache again.
func checkSources(dependencies []*debug.Module, modules []component) error {
	for i, found := range modules {
		dependency := dependencies[i]
		if dependency.Replace != nil {
			dependency = dependency.Replace
		}
		sum, err := hashModule(found.root, found.name+"@"+found.version)
		if err != nil {
			return err
		}
		if sum != dependency.Sum {
			return fmt.Errorf("%s %s: the source files are not the ones that the binary was built from", found.name, found.version)
		}
	}
	return nil
}

// hashModule returns the hash that go.sum has for a module: the SHA-256 of a list,
// sorted by name, with the SHA-256 and the name of each file.
func hashModule(root, prefix string) (string, error) {
	var names []string
	files := os.DirFS(root)
	err := fs.WalkDir(files, ".", func(name string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			names = append(names, name)
		}
		return err
	})
	if err != nil {
		return "", err
	}
	slices.Sort(names)
	list := sha256.New()
	for _, name := range names {
		text, err := fs.ReadFile(files, name)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(list, "%x  %s/%s\n", sha256.Sum256(text), prefix, name)
	}
	return "h1:" + base64.StdEncoding.EncodeToString(list.Sum(nil)), nil
}

// addParents records dir and every directory above it up to root.
func (c *component) addParents(root, dir string) {
	relative, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(relative) {
		return
	}
	for {
		if !slices.Contains(c.dirs, dir) {
			c.dirs = append(c.dirs, dir)
		}
		if dir == root {
			return
		}
		dir = filepath.Dir(dir)
	}
}

func (c *component) addSources(pkg goPackage) {
	for _, name := range slices.Concat(pkg.GoFiles, pkg.CgoFiles, pkg.CFiles, pkg.HFiles, pkg.SFiles) {
		c.sources = append(c.sources, filepath.Join(pkg.Dir, name))
	}
}

// commentLicenses returns the licenses that are only in comments of the compiled source files.
func (c *component) commentLicenses(known []document) ([]document, error) {
	var seen []string
	for _, d := range known {
		seen = append(seen, normalize(d.text))
	}
	var found []document
	slices.Sort(c.sources)
	for _, path := range c.sources {
		source, err := os.ReadFile(path) //nolint:gosec // The path is a compiled source file.
		if err != nil {
			return nil, err
		}
		if !bytes.Contains(source, []byte("Permission ")) && !bytes.Contains(source, []byte("Redistribution ")) {
			continue
		}
		for _, comment := range commentBlock.FindAll(source, -1) {
			text := bytes.TrimSpace(commentMark.ReplaceAll(comment, nil))
			normalized := normalize(text)
			if len(recognize(text)) == 0 || slices.ContainsFunc(seen, func(s string) bool { return strings.Contains(s, normalized) }) {
				continue
			}
			seen = append(seen, normalized)
			name, err := filepath.Rel(c.root, path)
			if err != nil {
				return nil, err
			}
			found = append(found, document{"comment in " + filepath.ToSlash(name), text})
		}
	}
	return found, nil
}

func normalize(text []byte) string { return strings.Join(strings.Fields(string(text)), " ") }

// documents returns the names of the licenses of a component and its license and notice files.
func (c component) documents() (licenses []string, documents []document, err error) {
	atRoot := false
	slices.Sort(c.dirs)
	for _, dir := range c.dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, nil, err
		}
		for _, entry := range entries {
			isLicense := licenseName.MatchString(entry.Name()) && filepath.Ext(entry.Name()) != ".go"
			if entry.IsDir() || !isLicense && !noticeName.MatchString(entry.Name()) {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			text, err := os.ReadFile(path) //nolint:gosec // The path is a license file in the module cache.
			if err != nil {
				return nil, nil, err
			}
			name, err := filepath.Rel(c.root, path)
			if err != nil {
				return nil, nil, err
			}
			if isLicense {
				names := recognize(text)
				if len(names) == 0 {
					return nil, nil, fmt.Errorf("%s %s: the license in %s is not recognized", c.name, c.version, name)
				}
				licenses = append(licenses, names...)
				atRoot = atRoot || dir == c.root
			}
			documents = append(documents, document{filepath.ToSlash(name), text})
		}
	}
	if !atRoot {
		return nil, nil, fmt.Errorf("%s %s has no license file", c.name, c.version)
	}
	comments, err := c.commentLicenses(documents)
	if err != nil {
		return nil, nil, err
	}
	for _, d := range comments {
		licenses = append(licenses, recognize(d.text)...)
	}
	documents = append(documents, comments...)
	slices.Sort(licenses)
	return slices.Compact(licenses), documents, nil
}

func recognize(text []byte) []string {
	normalized := normalize(text)
	var names []string
	for _, known := range knownLicenses {
		if strings.Contains(normalized, known.phrase) {
			names = append(names, known.name)
			normalized = strings.ReplaceAll(normalized, known.phrase, "")
		}
	}
	if otherTerms.MatchString(normalized) {
		return nil
	}
	return names
}

func write(output io.Writer, list []component) error {
	var body bytes.Buffer
	body.WriteString("Third-party licenses\n\n" +
		"AxiomEngine contains the following software of other authors. Each entry gives\n" +
		"the name, the version, the licenses and the license and notice files.\n\n" +
		"The texts are the files that each module ships. Software that a module includes\n" +
		"without a license file of its own is not listed separately, except Swagger UI.\n")
	heading := func(text string) {
		fmt.Fprintf(&body, "\n%s\n%s\n", strings.Repeat("=", 80), text)
	}
	nativeVersion := ""
	for _, c := range list {
		licenses, documents, err := c.documents()
		if err != nil {
			return err
		}
		if c.name == nativeModule {
			nativeVersion = strings.TrimPrefix(c.version, "v")
		}
		heading(c.name + " " + c.version)
		fmt.Fprintf(&body, "Licenses: %s\n", strings.Join(licenses, ", "))
		for _, d := range documents {
			fmt.Fprintf(&body, "\n--- %s ---\n\n%s\n", d.name, bytes.TrimRight(d.text, "\r\n"))
		}
		if c.name == swaggerModule {
			if c.version != swaggerModuleVersion {
				return fmt.Errorf("%s %s: check which Swagger UI it embeds and update its license files", c.name, c.version)
			}
			heading("Swagger UI " + swaggerUIVersion + ", embedded by " + swaggerModule)
			body.WriteString("Licenses: Apache-2.0\n")
			for _, name := range []string{"LICENSE", "NOTICE"} {
				text, err := swaggerUI.ReadFile("swagger-ui/" + name)
				if err != nil {
					return err
				}
				fmt.Fprintf(&body, "\n--- %s ---\n\n%s\n", name, bytes.TrimRight(text, "\r\n"))
			}
		}
	}
	if nativeVersion == "" {
		return fmt.Errorf("the binary does not contain %s, which loads the native library", nativeModule)
	}
	heading("Native library libbaml_cffi " + nativeVersion)
	body.WriteString("\n" + strings.ReplaceAll(nativeLibraryNote, "{version}", nativeVersion))
	_, err := output.Write(body.Bytes())
	return err
}

func run(ctx context.Context, arguments []string, output io.Writer) error {
	flags := flag.NewFlagSet("third-party-licenses", flag.ContinueOnError)
	source := flags.String("source", "..", "directory of the module that the binary was built from")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("usage: third-party-licenses [-source DIRECTORY] BINARY")
	}
	info, err := buildinfo.ReadFile(flags.Arg(0))
	if err != nil {
		return err
	}
	packages, goroot, err := compiledPackages(ctx, *source, info)
	if err != nil {
		return err
	}
	list, err := components(info, packages, goroot)
	if err != nil {
		return err
	}
	if err := checkSources(info.Deps, list[1:]); err != nil {
		return err
	}
	return write(output, list)
}

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "third-party licenses:", err)
		os.Exit(1)
	}
}
