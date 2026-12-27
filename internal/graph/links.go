package graph

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

var learningStyles = [...]string{"visual", "auditory", "read_write", "kinesthetic"}

// topicEntry is an object of the curriculum file that holds what the operator
// approved for one topic: an explanation, links or both.
type topicEntry struct {
	Topic       string    `json:"topic"`
	Explanation givenText `json:"explanation"`
	Resources   linkList  `json:"resources"`

	index, start int // Its place in the file, for errors.
}

// linkList keeps one link more than a topic can have. That is enough for an error,
// and a file with millions of links needs no memory for the others.
type linkList []domain.Resource

func (l *linkList) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	*l = linkList{} // Not nil, which stands for a missing key.
	if dec.PeekKind() != '[' {
		// null and wrong types give the result of a normal list.
		var list []domain.Resource
		return jsonv2.UnmarshalDecode(dec, &list)
	}
	if _, err := dec.ReadToken(); err != nil {
		return err
	}
	for dec.PeekKind() != ']' {
		if len(*l) > len(learningStyles)*domain.MaxItemResources {
			if err := dec.SkipValue(); err != nil {
				return err
			}
			continue
		}
		var link domain.Resource
		if err := jsonv2.UnmarshalDecode(dec, &link); err != nil {
			return err
		}
		*l = append(*l, link)
	}
	_, err := dec.ReadToken()
	return err
}

// givenText tells an empty text from a missing key.
type givenText struct {
	text  string
	given bool
}

func (t *givenText) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	t.given = true
	return jsonv2.UnmarshalDecode(dec, &t.text)
}

func decodeTopicEntry(object []byte) (topicEntry, error) {
	var entry topicEntry
	// Invalid UTF-8 becomes U+FFFD, as in the names of a tuple, and is refused below.
	if err := jsonv2.Unmarshal(object, &entry, jsonv2.RejectUnknownMembers(true), jsontext.AllowInvalidUTF8(true)); err != nil {
		return topicEntry{}, topicEntryError(err)
	}
	entry.Topic = strings.TrimSpace(entry.Topic)
	if entry.Topic == "" {
		return topicEntry{}, fmt.Errorf("has an empty topic")
	}
	if entry.Explanation.given {
		if err := cleanExplanation(&entry.Explanation.text); err != nil {
			return topicEntry{}, err
		}
	}
	// An entry with an explanation can leave the links out, but not name none.
	if len(entry.Resources) == 0 && (entry.Resources != nil || !entry.Explanation.given) {
		return topicEntry{}, fmt.Errorf("has no resources")
	}
	perStyle := make(map[string]int, len(learningStyles))
	for i := range entry.Resources {
		link := &entry.Resources[i]
		if err := cleanLink(link); err != nil {
			return topicEntry{}, fmt.Errorf("resource %d %w", i, err)
		}
		if slices.ContainsFunc(entry.Resources[:i], func(other domain.Resource) bool { return other.URL == link.URL }) {
			return topicEntry{}, fmt.Errorf("resource %d repeats the url of another resource of this topic", i)
		}
		style := learningStyle(link.ResourceType)
		if style == "" {
			return topicEntry{}, fmt.Errorf("resource %d has an unknown resource_type %s; allowed: %s", i, quoteValue(link.ResourceType), allowedTypes())
		}
		// Stopping here also bounds the search for a repeated url.
		if perStyle[style]++; perStyle[style] > domain.MaxItemResources {
			return topicEntry{}, fmt.Errorf("has more than %d resources for the learning style %s", domain.MaxItemResources, style)
		}
	}
	return entry, nil
}

// cleanExplanation checks an approved explanation, which has the form of one in a
// plan: a single paragraph of plain text. Its errors never repeat the text.
func cleanExplanation(text *string) error {
	*text = strings.TrimSpace(*text)
	if *text == "" {
		return fmt.Errorf("has an empty explanation")
	}
	if n := utf8.RuneCountInString(*text); n > domain.MaxExplanationRunes {
		return fmt.Errorf("explanation has %d characters, at most %d are allowed", n, domain.MaxExplanationRunes)
	}
	runes := []rune(*text)
	for i := 0; i < len(runes); i++ {
		switch runes[i] {
		case '\u200c', '\u200d': // Persian, Indic scripts and joined emoji need the two joiners.
			if !repeatsJoiner(runes[:i+1]) {
				continue
			}
		case '🏴':
			i += TagsOfFlag(string(runes[i+1 : min(len(runes), i+1+flagTagCount)]))
			continue
		}
		if err := checkRune(runes, i); err != nil {
			return fmt.Errorf("explanation %w", err)
		}
	}
	return nil
}

// repeatsJoiner reports whether the joiner at the end of the text follows others and does
// nothing more than they do. Only Arabic has a row of them, which keeps two letters joined
// without a ligature.
func repeatsJoiner(text []rune) bool {
	first := len(text) - 1
	for first > 0 && (text[first-1] == '\u200c' || text[first-1] == '\u200d') {
		first--
	}
	row := string(text[first:])
	return len(text)-first > 1 && row != "\u200d\u200c" && row != "\u200d\u200c\u200d"
}

// flagTags are the invisible characters that make a black flag the one of England,
// Scotland or Wales. Unicode's list of emoji has no other flags with such characters.
var flagTags = []string{
	"\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f",
	"\U000e0067\U000e0062\U000e0073\U000e0063\U000e0074\U000e007f",
	"\U000e0067\U000e0062\U000e0077\U000e006c\U000e0073\U000e007f",
}

const flagTagCount = 6

// TagsOfFlag counts the characters at the start of the text after a black flag that
// belong to the flag.
func TagsOfFlag(after string) int {
	if slices.ContainsFunc(flagTags, func(tags string) bool { return strings.HasPrefix(after, tags) }) {
		return flagTagCount
	}
	return 0
}

// cleanLink checks the title and the url of an approved link and brings them
// into the form in which answers contain them. Its errors never repeat the url,
// which can hold a password.
func cleanLink(link *domain.Resource) error {
	link.Title = strings.TrimSpace(link.Title)
	if link.Title == "" {
		return fmt.Errorf("has an empty title")
	}
	if utf8.RuneCountInString(link.Title) > domain.MaxResourceTitleRunes {
		return fmt.Errorf("title exceeds %d runes", domain.MaxResourceTitleRunes)
	}
	link.URL = strings.TrimSpace(link.URL)
	for _, field := range []struct{ name, value string }{{"title", link.Title}, {"url", link.URL}} {
		runes := []rune(field.value)
		for i := range runes {
			if err := checkRune(runes, i); err != nil {
				return fmt.Errorf("%s %w", field.name, err)
			}
		}
	}
	cleaned, ok := domain.CleanResourceURL(link.URL)
	if !ok {
		return fmt.Errorf("url must be an absolute http or https URL without a user name, with a host of ASCII letters, digits and hyphens, valid percent-encoding and at most 2048 characters after encoding")
	}
	link.URL = cleaned
	return nil
}

// learningStyle returns the learning style of a resource type, "" for an unknown type.
func learningStyle(kind string) string {
	for _, style := range learningStyles {
		if domain.ResourceTypeFits(style, kind) {
			return style
		}
	}
	return ""
}

// allowedTypes lists the resource types of each learning style for an error.
func allowedTypes() string {
	groups := make([]string, 0, len(learningStyles))
	for _, style := range learningStyles {
		groups = append(groups, fmt.Sprintf("%s (%s)", strings.Join(domain.ResourceTypes(style), ", "), style))
	}
	return strings.Join(groups, "; ")
}

// quoteValue quotes the start of a value for an error, but not a URL that stands
// in the wrong field, because it can hold a password.
func quoteValue(value string) string {
	if strings.Contains(value, "://") {
		return "(a URL)"
	}
	return fmt.Sprintf("%.64q", value)
}

func topicEntryError(err error) error {
	if semantic, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		if errors.Is(err, jsonv2.ErrUnknownName) {
			return fmt.Errorf("has an unknown key %s", quoteValue(semantic.JSONPointer.LastToken()))
		}
		return fmt.Errorf("has a wrong type at %s", semantic.JSONPointer)
	}
	if syntactic, ok := errors.AsType[*jsontext.SyntacticError](err); ok && errors.Is(err, jsontext.ErrDuplicateName) {
		return fmt.Errorf("has a repeated key %.64q", syntactic.JSONPointer.LastToken())
	}
	return fmt.Errorf("cannot be read: %w", err)
}

// setApproved assigns the entries to their topics. It runs after all tuples, so an
// entry can stand before the first tuple of its topic.
func (g *InMemoryGraph) setApproved(entries []topicEntry, read []byte) error {
	g.links = make(map[string][]domain.Resource, len(entries))
	g.explanations = make(map[string]string)
	entered := make(map[string]bool, len(entries))
	for _, entry := range entries {
		topic, ok := g.Resolve(entry.Topic)
		if !ok {
			return fmt.Errorf("entry %d at line %d names the topic %s, which no tuple has", entry.index, lineAt(read, entry.start), quoteValue(entry.Topic))
		}
		if entered[topic] {
			return fmt.Errorf("entry %d at line %d is a second entry for the topic %.64q, put its explanation and its resources into one", entry.index, lineAt(read, entry.start), topic)
		}
		entered[topic] = true
		if len(entry.Resources) > 0 {
			g.links[topic] = entry.Resources
		}
		if entry.Explanation.given {
			g.explanations[topic] = entry.Explanation.text
		}
	}
	return nil
}

// ApprovedLinks returns a copy of the approved links of a stored topic, in the
// order of the curriculum file, or nil if it has none.
func (g *InMemoryGraph) ApprovedLinks(topic string) []domain.Resource {
	return slices.Clone(g.links[topic])
}

// ApprovedExplanation returns the approved explanation of a stored topic, or "".
func (g *InMemoryGraph) ApprovedExplanation(topic string) string { return g.explanations[topic] }

// ApprovedExplanationCount returns the number of topics with an approved explanation.
func (g *InMemoryGraph) ApprovedExplanationCount() int { return len(g.explanations) }

// ApprovedLinkCount returns the number of approved links of all topics.
func (g *InMemoryGraph) ApprovedLinkCount() int {
	count := 0
	for _, links := range g.links {
		count += len(links)
	}
	return count
}

// LinkSummary describes which topics of a curriculum have approved links.
type LinkSummary struct {
	Topics        int      `json:"topics"`
	Links         int      `json:"links"`
	TopicsWithout []string `json:"topics_without"`
}

// linkSummary returns nil for a curriculum without approved links.
func (g *InMemoryGraph) linkSummary() *LinkSummary {
	if len(g.links) == 0 {
		return nil
	}
	summary := &LinkSummary{Topics: len(g.links), Links: g.ApprovedLinkCount(), TopicsWithout: []string{}}
	for _, name := range slices.Sorted(maps.Keys(g.nodes)) {
		if g.links[name] == nil {
			summary.TopicsWithout = append(summary.TopicsWithout, name)
		}
	}
	return summary
}

// ExplanationSummary describes which topics of a curriculum have an approved explanation.
type ExplanationSummary struct {
	Topics        int      `json:"topics"`
	TopicsWithout []string `json:"topics_without"`
}

// explanationSummary returns nil for a curriculum without approved explanations.
func (g *InMemoryGraph) explanationSummary() *ExplanationSummary {
	if len(g.explanations) == 0 {
		return nil
	}
	summary := &ExplanationSummary{Topics: len(g.explanations), TopicsWithout: []string{}}
	for _, name := range slices.Sorted(maps.Keys(g.nodes)) {
		if g.explanations[name] == "" {
			summary.TopicsWithout = append(summary.TopicsWithout, name)
		}
	}
	return summary
}
