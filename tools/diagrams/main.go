// Package main maintains the documentation images.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

func generate(root string, check bool) (err error) {
	rootFS, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rootFS.Close()) }()
	f, err := loadFonts()
	if err != nil {
		return err
	}
	ds, err := buildDiagrams(root, f)
	if err != nil {
		return err
	}
	for theme, p := range palettes {
		if err := validatePalette(p); err != nil {
			return fmt.Errorf("%s: %w", theme, err)
		}
	}
	outputs := map[string][]byte{}
	total := 0
	for _, d := range ds {
		if err := validate(d, f); err != nil {
			return err
		}
		for _, theme := range []string{"light", "dark"} {
			b, err := render(d, theme, f)
			if err != nil {
				return err
			}
			if len(b) > 250000 {
				return fmt.Errorf("%s %s exceeds 250 KB", d.Name, theme)
			}
			outputs[filepath.Join("docs", "assets", "diagrams", d.Name+"-"+theme+".svg")] = b
			total += len(b)
		}
	}
	if total >= 600000 {
		return fmt.Errorf("combined SVGs exceed 600 KB: %d", total)
	}
	for path, b := range outputs {
		if check {
			old, err := rootFS.ReadFile(path)
			if err != nil {
				return err
			}
			if !bytes.Equal(old, b) {
				return fmt.Errorf("stale diagram %s; use make diagrams", path)
			}
		} else {
			if err := rootFS.WriteFile(path, b, 0o600); err != nil {
				return err
			}
		}
	}
	return nil
}

func run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("diagrams", flag.ContinueOnError)
	flags.SetOutput(stderr)
	check := flags.Bool("check", false, "Check reproducible output without writing files")
	root := flags.String("root", "../..", "Repository root")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		return 0
	} else if err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return 2
	}
	if err := generate(*root, *check); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}
