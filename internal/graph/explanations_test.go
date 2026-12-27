package graph

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const goodText = "A function that calls itself."

// textEntry is an entry with an explanation and maybe links. It writes the text
// as JSON, so a test can use every character.
func textEntry(topic, text string, links ...string) string {
	quoted, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	if len(links) == 0 {
		return fmt.Sprintf(`{"topic":%q,"explanation":%s}`, topic, quoted)
	}
	return fmt.Sprintf(`{"topic":%q,"explanation":%s,"resources":[%s]}`, topic, quoted, strings.Join(links, ","))
}

// Errors go to the log, so none repeats the text, which is hunter2 here.
func TestExplanationErrors(t *testing.T) {
	const at = "entry 1 at line 3 "
	for name, tc := range map[string]struct {
		file, want string
	}{
		"empty":                    {linkFile(textEntry("Recursion", "")), at + "has an empty explanation"},
		"blank":                    {linkFile(textEntry("Recursion", " \n\t\u00a0")), at + "has an empty explanation"},
		"null":                     {linkFile(`{"topic":"Recursion","explanation":null}`), at + "has an empty explanation"},
		"empty with links":         {linkFile(textEntry("Recursion", "", goodLink)), at + "has an empty explanation"},
		"null with links":          {linkFile(`{"explanation":null,"topic":"Recursion","resources":[` + goodLink + `]}`), at + "has an empty explanation"},
		"too long":                 {linkFile(textEntry("Recursion", "hunter2"+strings.Repeat("界", 994))), at + "explanation has 1001 characters, at most 1000 are allowed"},
		"line break":               {linkFile(textEntry("Recursion", "hunter2\nhunter2")), at + "explanation contains a control character"},
		"tab":                      {linkFile(textEntry("Recursion", "hunter2\thunter2")), at + "explanation contains a control character"},
		"line separator":           {linkFile(textEntry("Recursion", "hunter2\u2028hunter2")), at + "explanation contains a line or paragraph separator"},
		"paragraph separator":      {linkFile(textEntry("Recursion", "hunter2\u2029hunter2")), at + "explanation contains a line or paragraph separator"},
		"direction override":       {linkFile(textEntry("Recursion", "hunter2\u202ehunter2")), at + "explanation contains a format character, which is invisible and can be deleted"},
		"zero width space":         {linkFile(textEntry("Recursion", "hunter2\u200bhunter2")), at + "explanation contains a format character, which is invisible and can be deleted"},
		"byte order mark":          {linkFile(textEntry("Recursion", "\ufeffhunter2")), at + "explanation contains a format character, which is invisible and can be deleted"},
		"replacement character":    {linkFile(textEntry("Recursion", "hunter2\ufffd")), at + "explanation contains a replacement character"},
		"bad UTF-8":                {linkFile("{\"topic\":\"Recursion\",\"explanation\":\"hunter2\xff\"}"), at + "explanation contains a replacement character"},
		"half surrogate":           {linkFile(`{"topic":"Recursion","explanation":"hunter2\ud800"}`), at + "explanation contains a replacement character"},
		"number":                   {linkFile(`{"topic":"Recursion","explanation":5}`), at + "has a wrong type at /explanation"},
		"list":                     {linkFile(`{"topic":"Recursion","explanation":["hunter2"]}`), at + "has a wrong type at /explanation"},
		"object":                   {linkFile(`{"topic":"Recursion","explanation":{"en":"hunter2"}}`), at + "has a wrong type at /explanation"},
		"key twice":                {linkFile(`{"topic":"Recursion","explanation":"hunter2","explanation":"hunter2"}`), at + `has a repeated key "explanation"`},
		"text with an empty list":  {linkFile(`{"topic":"Recursion","explanation":"hunter2","resources":[]}`), at + "has no resources"},
		"text with a null list":    {linkFile(`{"topic":"Recursion","resources":null,"explanation":"hunter2"}`), at + "has no resources"},
		"text with a wrong list":   {linkFile(`{"topic":"Recursion","explanation":"hunter2","resources":"hunter2"}`), at + "has a wrong type at /resources"},
		"text with a wrong link":   {linkFile(textEntry("Recursion", "hunter2", link(" ", "https://example.com", "video"))), at + "resource 0 has an empty title"},
		"only a topic":             {linkFile(`{"topic":"Recursion"}`), at + "has no resources"},
		"no topic":                 {linkFile(`{"explanation":"hunter2"}`), at + "has an empty topic"},
		"unknown topic":            {linkFile(textEntry("Recursoin", "hunter2")), at + `names the topic "Recursoin", which no tuple has`},
		"second entry":             {linkFile(textEntry("Recursion", "hunter2"), textEntry(" RECURSION ", "hunter2")), `entry 2 at line 4 is a second entry for the topic "Recursion", put its explanation and its resources into one`},
		"text behind links":        {linkFile(entry("Recursion", goodLink), textEntry("recursion", "hunter2")), `entry 2 at line 4 is a second entry for the topic "Recursion", put its explanation and its resources into one`},
		"links behind text":        {linkFile(textEntry("recursion", "hunter2"), entry("Recursion", goodLink)), `entry 2 at line 4 is a second entry for the topic "Recursion", put its explanation and its resources into one`},
		"unknown key":              {linkFile(`{"topic":"Recursion","explanation":"hunter2","source":"hunter2"}`), at + `has an unknown key "source"`},
		"key in another case":      {linkFile(`{"topic":"Recursion","Explanation":"hunter2"}`), at + `has an unknown key "Explanation"`},
		"tuple with a text":        {linkFile(`{"subject":"Recursion","relation":"is_a","object":"Function","explanation":"hunter2"}`), `tuple 1 at line 3 has an unknown key "explanation"`},
		"key of a tuple after one": {linkFile(`{"explanation":"hunter2","subject":"Recursion"}`), at + `has an unknown key "subject"`},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := Decode(strings.NewReader(tc.file))
			if g != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v\n want %s", err, tc.want)
			}
		})
	}
}

func TestExplanations(t *testing.T) {
	const tuple = `{"subject":"Merge Sort","relation":"depends_on","object":"Recursion"}`
	for name, tc := range map[string]struct {
		file, want string
		links      int
	}{
		"behind the tuple":  {linkFile(textEntry("Recursion", goodText)), goodText, 0},
		"before the tuple":  {"[" + textEntry("Recursion", goodText) + "," + tuple + "]", goodText, 0},
		"another spelling":  {linkFile(textEntry("  recursion ", goodText)), goodText, 0},
		"explanation first": {linkFile(`{"explanation":"` + goodText + `","topic":"Recursion"}`), goodText, 0},
		"resources first":   {linkFile(`{"resources":[` + goodLink + `],"explanation":"` + goodText + `","topic":"Recursion"}`), goodText, 1},
		"escaped key":       {linkFile(`{"expl\u0061nation":"` + goodText + `","topic":"Recursion"}`), goodText, 0},
		"text and links":    {linkFile(textEntry("Recursion", goodText, goodLink)), goodText, 1},
		"only links":        {linkFile(entry("Recursion", goodLink)), "", 1},
		"for another topic": {linkFile(textEntry("Merge Sort", goodText)), "", 0},
		"trimmed":           {linkFile(textEntry("Recursion", " \n\u2028"+goodText+"\t\u00a0\u2029")), goodText, 0},
		"spaces inside":     {linkFile(textEntry("Recursion", "a  b\u00a0 c")), "a  b\u00a0 c", 0},
		"longest":           {linkFile(textEntry("Recursion", " "+strings.Repeat("界", 1000)+" ")), strings.Repeat("界", 1000), 0},
		"markup":            {linkFile(textEntry("Recursion", `List<String> & "f(x)" 'y' \ </script>`)), `List<String> & "f(x)" 'y' \ </script>`, 0},
		"joiners":           {linkFile(textEntry("Recursion", "می\u200cخواهم 👩\u200d💻")), "می\u200cخواهم 👩\u200d💻", 0},
		"not composed":      {linkFile(textEntry("Recursion", "o\u0301")), "o\u0301", 0},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := Decode(strings.NewReader(tc.file))
			if err != nil {
				t.Fatal(err)
			}
			if got := g.ApprovedExplanation("Recursion"); got != tc.want {
				t.Errorf("explanation = %q, want %q", got, tc.want)
			}
			if got := g.ApprovedLinks("Recursion"); len(got) != tc.links {
				t.Errorf("links = %+v, want %d", got, tc.links)
			}
		})
	}
}

// Explanations change neither the curriculum they stand in nor its links.
func TestExplanationsLeaveTheGraphAlone(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "graphs", "computer-science.json"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	topics := plain.Topics("")
	for i, topic := range topics[1:] { // One topic stays without a text.
		if i == 0 {
			entries = append(entries, textEntry(topic.Name, "About "+topic.Name, goodLink))
			continue
		}
		entries = append(entries, textEntry(topic.Name, "About "+topic.Name))
	}
	explained, err := Decode(strings.NewReader("[" + strings.Join(entries, ",") + "," + strings.TrimSpace(string(data))[1:]))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(explained.All(), plain.All()) || !reflect.DeepEqual(explained.Topics(""), topics) {
		t.Fatal("the explanations changed the tuples or topics")
	}
	for _, topic := range topics[1:] {
		if got := explained.ApprovedExplanation(topic.Name); got != "About "+topic.Name {
			t.Fatalf("%s has the explanation %q", topic.Name, got)
		}
	}
	got, want := explained.Summary(), plain.Summary()
	if want.ApprovedExplanations != nil || plain.ApprovedExplanationCount() != 0 {
		t.Fatalf("a file without explanations reports %+v", want.ApprovedExplanations)
	}
	if texts := (ExplanationSummary{Topics: 129, TopicsWithout: []string{topics[0].Name}}); !reflect.DeepEqual(got.ApprovedExplanations, &texts) || explained.ApprovedExplanationCount() != 129 {
		t.Fatalf("approved explanations = %+v, count %d, want %+v", got.ApprovedExplanations, explained.ApprovedExplanationCount(), texts)
	}
	if links := got.ApprovedLinks; links == nil || links.Topics != 1 || links.Links != 1 || len(links.TopicsWithout) != 129 {
		t.Fatalf("approved links = %+v, want one link for one topic", links)
	}
	got.ApprovedLinks, got.ApprovedExplanations = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
}
