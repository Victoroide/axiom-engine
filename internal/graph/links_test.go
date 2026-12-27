package graph

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

const goodLink = `{"title":"T","url":"https://example.com/a","resource_type":"video"}`

func link(title, url, kind string) string {
	data, err := json.Marshal(domain.Resource{Title: title, URL: url, ResourceType: kind})
	if err != nil {
		panic(err)
	}
	return string(data)
}

func entry(topic string, links ...string) string {
	return fmt.Sprintf(`{"topic":%q,"resources":[%s]}`, topic, strings.Join(links, ","))
}

// linkFile puts the objects behind one tuple, so the first has index 1 and starts at line 3.
func linkFile(objects ...string) string {
	return "[\n" + `{"subject":"Merge Sort","relation":"depends_on","object":"Recursion"},` + "\n" + strings.Join(objects, ",\n") + "\n]"
}

func TestLinkEntryErrors(t *testing.T) {
	const badURL = "entry 1 at line 3 resource 0 url must be an absolute http or https URL without a user name, with a host of ASCII letters, digits and hyphens, valid percent-encoding and at most 2048 characters after encoding"
	const allowed = "; allowed: video, diagram, infographic (visual); podcast, lecture, audio-course (auditory); article, textbook, documentation (read_write); exercise, lab, coding-challenge (kinesthetic)"
	four := func(kinds ...string) (links []string) {
		for i, kind := range kinds {
			links = append(links, link("T", fmt.Sprintf("https://example.com/%d", i), kind))
		}
		return links
	}
	for name, tc := range map[string]struct {
		file, want string
	}{
		"unknown topic":           {linkFile(entry("Recursoin", goodLink)), `entry 1 at line 3 names the topic "Recursoin", which no tuple has`},
		"second entry":            {linkFile(entry("Recursion", goodLink), entry(" RECURSION ", goodLink)), `entry 2 at line 4 is a second entry for the topic "Recursion", put its explanation and its resources into one`},
		"blank topic":             {linkFile(entry(" ", goodLink)), "entry 1 at line 3 has an empty topic"},
		"topic is null":           {linkFile(`{"topic":null,"resources":[` + goodLink + `]}`), "entry 1 at line 3 has an empty topic"},
		"no topic":                {linkFile(`{"resources":[` + goodLink + `]}`), "entry 1 at line 3 has an empty topic"},
		"empty list":              {linkFile(entry("Recursion")), "entry 1 at line 3 has no resources"},
		"no list":                 {linkFile(`{"topic":"Recursion"}`), "entry 1 at line 3 has no resources"},
		"list is null":            {linkFile(`{"topic":"Recursion","resources":null}`), "entry 1 at line 3 has no resources"},
		"unknown key":             {linkFile(`{"topic":"Recursion","resource":[]}`), `entry 1 at line 3 has an unknown key "resource"`},
		"key in another case":     {linkFile(`{"topic":"Recursion","Resources":[]}`), `entry 1 at line 3 has an unknown key "Resources"`},
		"key of a tuple":          {linkFile(`{"topic":"Recursion","subject":5}`), `entry 1 at line 3 has an unknown key "subject"`},
		"unknown key in a link":   {linkFile(entry("Recursion", `{"title":"T","type":"video"}`)), `entry 1 at line 3 has an unknown key "type"`},
		"long unknown key":        {linkFile(`{"topic":"Recursion","` + strings.Repeat("k", 65) + `":1}`), `entry 1 at line 3 has an unknown key "` + strings.Repeat("k", 64) + `"`},
		"repeated key":            {linkFile(`{"topic":"Recursion","resources":[],"resources":[]}`), `entry 1 at line 3 has a repeated key "resources"`},
		"repeated key in a link":  {linkFile(entry("Recursion", `{"title":"T","ti\u0074le":"U"}`)), `entry 1 at line 3 has a repeated key "title"`},
		"list is an object":       {linkFile(`{"topic":"Recursion","resources":` + goodLink + `}`), "entry 1 at line 3 has a wrong type at /resources"},
		"link is a string":        {linkFile(entry("Recursion", `"https://example.com"`)), "entry 1 at line 3 has a wrong type at /resources/0"},
		"title is a number":       {linkFile(entry("Recursion", goodLink, `{"title":5}`)), "entry 1 at line 3 has a wrong type at /resources/1/title"},
		"blank title":             {linkFile(entry("Recursion", link(" ", "https://example.com", "video"))), "entry 1 at line 3 resource 0 has an empty title"},
		"long title":              {linkFile(entry("Recursion", link(strings.Repeat("界", 201), "https://example.com", "video"))), "entry 1 at line 3 resource 0 title exceeds 200 runes"},
		"control in title":        {linkFile(entry("Recursion", link("a\tb", "https://example.com", "video"))), "entry 1 at line 3 resource 0 title contains a control character"},
		"joiner in title":         {linkFile(entry("Recursion", link("می\u200cخواهم", "https://example.com", "video"))), "entry 1 at line 3 resource 0 title contains a format character, which is invisible and can be deleted"},
		"bad UTF-8 in title":      {linkFile(entry("Recursion", strings.Replace(goodLink, "T", "T\xff", 1))), "entry 1 at line 3 resource 0 title contains a replacement character"},
		"half surrogate in title": {linkFile(entry("Recursion", strings.Replace(goodLink, "T", `\ud800`, 1))), "entry 1 at line 3 resource 0 title contains a replacement character"},
		"no url":                  {linkFile(entry("Recursion", `{"title":"T","resource_type":"video"}`)), badURL},
		"relative url":            {linkFile(entry("Recursion", link("T", "/a", "video"))), badURL},
		"another scheme":          {linkFile(entry("Recursion", link("T", "ftp://example.com/a", "video"))), badURL},
		"user name in url":        {linkFile(entry("Recursion", link("T", "https://user@example.com/", "video"))), badURL},
		"international host":      {linkFile(entry("Recursion", link("T", "https://ñandú.example/", "video"))), badURL},
		"url too long encoded":    {linkFile(entry("Recursion", link("T", "https://example.com/"+strings.Repeat("ñ", 400), "video"))), badURL},
		"control in url":          {linkFile(entry("Recursion", link("T", "https://example.com/a\nb", "video"))), "entry 1 at line 3 resource 0 url contains a control character"},
		"format in url":           {linkFile(entry("Recursion", link("T", "https://example.com/a\u200bb", "video"))), "entry 1 at line 3 resource 0 url contains a format character, which is invisible and can be deleted"},
		"bad UTF-8 in url":        {linkFile(entry("Recursion", strings.Replace(goodLink, "/a", "/a\xff", 1))), "entry 1 at line 3 resource 0 url contains a replacement character"},
		"no type":                 {linkFile(entry("Recursion", `{"title":"T","url":"https://example.com"}`)), `entry 1 at line 3 resource 0 has an unknown resource_type ""` + allowed},
		"type in another case":    {linkFile(entry("Recursion", link("T", "https://example.com", "Video"))), `entry 1 at line 3 resource 0 has an unknown resource_type "Video"` + allowed},
		"url as topic":            {linkFile(entry("https://example.com/hunter2", goodLink)), "entry 1 at line 3 names the topic (a URL), which no tuple has"},
		"url as type":             {linkFile(entry("Recursion", link("T", "https://example.com", "https://example.com/hunter2"))), "entry 1 at line 3 resource 0 has an unknown resource_type (a URL)" + allowed},
		"url as key":              {linkFile(`{"topic":"Recursion","https:\/\/example.com/hunter2":[]}`), "entry 1 at line 3 has an unknown key (a URL)"},
		"url as repeated key":     {linkFile(entry("Recursion", `{"https://example.com/hunter2":1,"https://example.com/hunter2":2}`)), "entry 1 at line 3 has an unknown key (a URL)"},
		"same url":                {linkFile(entry("Recursion", link("T", "https://example.com/a b", "video"), link("U", "https://example.com/a%20b", "article"))), "entry 1 at line 3 resource 1 repeats the url of another resource of this topic"},
		// The list ends at the fourth, so the broken fifth is not the reason.
		"four of a style": {linkFile(entry("Recursion", append(four("video", "diagram", "article", "video", "infographic"), "{}")...)), "entry 1 at line 3 has more than 3 resources for the learning style visual"},
		"only links":      {"[" + entry("Recursion", goodLink) + "]", "graph must contain at least one tuple"},
		"broken JSON":     {linkFile(`{"topic":"Recursion","resources":[}`), "decode graph tuple 1 at line 3: invalid JSON syntax in line 3"},
		// The first key decides, so these stay errors about a tuple.
		"capital first key": {linkFile(`{"Topic":"Recursion","resources":[]}`), `tuple 1 at line 3 has an unknown key "Topic"`},
		"tuple with topic":  {linkFile(`{"subject":"A","relation":"is_a","object":"B","topic":"A"}`), `tuple 1 at line 3 has an unknown key "topic"`},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := Decode(strings.NewReader(tc.file))
			if g != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("error = %v\n want %s", err, tc.want)
			}
		})
	}
}

// Errors go to the log, and an address can hold a password or a key.
func TestLinkErrorsHideTheURL(t *testing.T) {
	for _, url := range []string{
		"https://user:hunter2@example.com/", "ftp://example.com/?key=hunter2", "https://exa mple.com/hunter2",
		"https://example.com/hunter2\n", "https://example.com/hunter2\x01", "https://example.com/hunter2\u200b",
		"https://example.com/hunter2?" + strings.Repeat("x", 2048), "hunter2", "://hunter2", "https://example.com:hunter2/",
	} {
		for _, links := range [][]string{{link("T", url, "video")}, {link("T", url, "unknown")}, {link("T", url, "video"), link("T", url, "video")}} {
			if _, err := Decode(strings.NewReader(linkFile(entry("Recursion", links...)))); err != nil && strings.Contains(err.Error(), "hunter2") {
				t.Errorf("the error repeats the address: %v", err)
			}
		}
	}
}

func TestLinkEntries(t *testing.T) {
	good := []domain.Resource{{Title: "T", URL: "https://example.com/a", ResourceType: "video"}}
	const tuple = `{"subject":"Merge Sort","relation":"depends_on","object":"Recursion"}`
	kinds := []string{"video", "diagram", "infographic", "podcast", "lecture", "audio-course", "article", "textbook", "documentation", "exercise", "lab", "coding-challenge"}
	twelve := make([]domain.Resource, len(kinds))
	for i, kind := range kinds {
		twelve[i] = domain.Resource{Title: kind, URL: "https://example.com/" + kind, ResourceType: kind}
	}
	all, err := json.Marshal(twelve)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		file string
		want []domain.Resource
	}{
		"behind the tuple":        {linkFile(entry("Recursion", goodLink)), good},
		"before the tuple":        {"[" + entry("Recursion", goodLink) + "," + tuple + "]", good},
		"another spelling":        {linkFile(entry("  recursion ", goodLink)), good},
		"resources first":         {linkFile(`{"resources":[` + goodLink + `],"topic":"Recursion"}`), good},
		"escaped key":             {linkFile(strings.Replace(entry("Recursion", goodLink), "topic", `t\u006fpic`, 1)), good},
		"spaces around the texts": {linkFile(entry("Recursion", link(" T\n", " https://example.com/a\n", "video"))), good},
		"percent-encoded": {
			linkFile(entry("Recursion", link("Recursión: a  <b>", "https://example.com/Recursión?q=a b%20c&d='e'", "article"))),
			[]domain.Resource{{Title: "Recursión: a  <b>", URL: "https://example.com/Recursi%C3%B3n?q=a%20b%20c&d=%27e%27", ResourceType: "article"}},
		},
		"longest title": {
			linkFile(entry("Recursion", link(strings.Repeat("ó", 200), "https://example.com/a", "video"))),
			[]domain.Resource{{Title: strings.Repeat("ó", 200), URL: "https://example.com/a", ResourceType: "video"}},
		},
		"encoded separators stay": {
			linkFile(entry("Recursion", link("T", "https://example.com/AC%2FDC ó#a%2Cb ó", "article"))),
			[]domain.Resource{{Title: "T", URL: "https://example.com/AC%2FDC%20%C3%B3#a%2Cb%20%C3%B3", ResourceType: "article"}},
		},
		"school network": {
			linkFile(entry("Recursion", link("T", "http://10.0.0.7:8443/r", "lab"))),
			[]domain.Resource{{Title: "T", URL: "http://10.0.0.7:8443/r", ResourceType: "lab"}},
		},
		"every type, in the order of the file": {linkFile(`{"topic":"Recursion","resources":` + string(all) + `}`), twelve},
		"same url for two topics":              {linkFile(entry("Recursion", goodLink), entry("Merge Sort", goodLink)), good},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := Decode(strings.NewReader(tc.file))
			if err != nil {
				t.Fatal(err)
			}
			got := g.ApprovedLinks("Recursion")
			if !slices.Equal(got, tc.want) {
				t.Fatalf("links = %+v\n want %+v", got, tc.want)
			}
			got[0].URL = "changed"
			if !slices.Equal(g.ApprovedLinks("Recursion"), tc.want) {
				t.Fatal("a caller changed the links of the curriculum")
			}
			if len(g.All()) != 1 || g.ApprovedLinks("Unknown") != nil {
				t.Fatalf("tuples = %v, links of an unknown topic = %v", g.All(), g.ApprovedLinks("Unknown"))
			}
		})
	}
}

// A damaged file must not take the memory of a running service.
func TestLinkListIsBounded(t *testing.T) {
	var links linkList
	if err := jsonv2.Unmarshal([]byte("["+strings.Repeat("{},", 999)+"{}]"), &links); err != nil || len(links) != 13 {
		t.Fatalf("links = %d, error = %v, want 13: one more than a topic can have", len(links), err)
	}
}

// Links do not change the curriculum they stand in.
func TestLinksLeaveTheGraphAlone(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "examples", "graphs", "computer-science.json"))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := Decode(strings.NewReader(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	var entries []string
	for i, topic := range plain.Topics("") {
		if i == 0 {
			continue // One topic stays without links.
		}
		base := fmt.Sprintf("https://example.com/%d/", i)
		entries = append(entries, entry(topic.Name, link("V", base+"v", "video"), link("A", base+"a", "article"), link("E", base+"e", "exercise")))
	}
	linked, err := Decode(strings.NewReader("[" + strings.Join(entries, ",") + "," + strings.TrimSpace(string(data))[1:]))
	if err != nil {
		t.Fatal(err)
	}
	if len(linked.All()) != 173 || !slices.Equal(linked.All(), plain.All()) || !reflect.DeepEqual(linked.Topics(""), plain.Topics("")) {
		t.Fatal("the links changed the tuples or topics")
	}
	got, want := linked.Summary(), plain.Summary()
	if want.ApprovedLinks != nil || plain.ApprovedLinkCount() != 0 {
		t.Fatalf("a file without links reports %+v", want.ApprovedLinks)
	}
	if links := (LinkSummary{Topics: 129, Links: 387, TopicsWithout: []string{plain.Topics("")[0].Name}}); !reflect.DeepEqual(got.ApprovedLinks, &links) || linked.ApprovedLinkCount() != 387 {
		t.Fatalf("approved links = %+v, count %d, want %+v", got.ApprovedLinks, linked.ApprovedLinkCount(), links)
	}
	got.ApprovedLinks = nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("summary = %+v, want %+v", got, want)
	}
}

func TestLinkEntriesDoNotCountAsTuples(t *testing.T) {
	tuples := strings.Repeat(validTupleJSON+",", curriculumTupleLimit)
	links := entry("A", goodLink)
	if g, err := Decode(strings.NewReader("[" + links + "," + tuples + entry("B", goodLink) + "]")); err != nil || g.ApprovedLinkCount() != 2 {
		t.Fatalf("tuples at the limit between two entries: %v", err)
	}
	for name, last := range map[string]string{"tuple": validTupleJSON, "broken tuple": "{"} {
		if _, err := Decode(strings.NewReader("[" + links + "," + tuples + last + "]")); err == nil || err.Error() != "graph exceeds 50000 input tuples" {
			t.Errorf("%s over the limit: %v", name, err)
		}
	}
}
