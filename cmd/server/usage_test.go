package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

var commandNames = []string{"check-model", "healthcheck", "mcp", "mcp-http", "validate-graph", "version", "help"}

// runEntryPoint starts the real entry point without any AXIOM_ setting, so a
// command that read the settings first would fail on the missing token.
func runEntryPoint(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "AXIOM_") {
			env = append(env, entry)
		}
	}
	cmd := serverCommand(t.Context(), append(env, "BAML_LOG=off"), args...)
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		t.Fatal(err)
	}
	return out.String(), errOut.String(), code
}

func requireCommandTable(t *testing.T, text string) {
	t.Helper()
	for _, name := range commandNames {
		if !strings.Contains(text, "  "+name+" ") {
			t.Errorf("usage text does not name %q:\n%s", name, text)
		}
	}
}

func TestHelpNamesEveryCommandOnStdout(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		t.Run(arg, func(t *testing.T) {
			stdout, stderr, code := runEntryPoint(t, arg)
			if code != 0 || stderr != "" {
				t.Fatalf("exit code %d, stderr %q", code, stderr)
			}
			requireCommandTable(t, stdout)
		})
	}
}

func TestUnknownCommandNamesEveryCommandOnStderr(t *testing.T) {
	for _, arg := range []string{"versions", "version extra", "--version extra", "mcp-httpp", "healthcheck extra"} {
		t.Run(arg, func(t *testing.T) {
			stdout, stderr, code := runEntryPoint(t, strings.Fields(arg)...)
			if code != 1 || stdout != "" {
				t.Fatalf("exit code %d, stdout %q", code, stdout)
			}
			requireCommandTable(t, stderr)
		})
	}
}
