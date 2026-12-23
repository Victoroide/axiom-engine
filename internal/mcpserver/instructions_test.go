package mcpserver

import (
	"regexp"
	"slices"
	"testing"
	"unicode/utf8"
)

func TestInstructionsNameOnlyRealTools(t *testing.T) {
	cs := session(t, successfulPlanner)
	text := cs.InitializeResult().Instructions
	if text != instructions || text == "" {
		t.Fatalf("instructions = %q, want %q", text, instructions)
	}
	if n := utf8.RuneCountInString(text); n > 800 {
		t.Errorf("the instructions have %d characters, want at most 800", n)
	}
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := make([]string, len(listed.Tools))
	for i, tool := range listed.Tools {
		tools[i] = tool.Name
	}
	// Every name in the text with an underscore has to be a tool.
	named := regexp.MustCompile(`\w+_\w+`).FindAllString(text, -1)
	if len(named) == 0 {
		t.Error("the instructions name no tool")
	}
	for _, name := range named {
		if !slices.Contains(tools, name) {
			t.Errorf("the instructions name %s, which is not a tool: %v", name, tools)
		}
	}
}
