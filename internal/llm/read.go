package llm

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Victoroide/axiom-engine/internal/domain"
	"github.com/Victoroide/axiom-engine/internal/service"
)

const (
	// maxLevels is far above the five levels of a plan. Deeper text ends the reply.
	maxLevels = 32
	// maxAhead is how far the reader looks before it decides what a character means.
	maxAhead = 256
)

// parsingError begins the error of a reply that cannot be read, as in the native client.
const parsingError = "Parsing error:"

var errNoPlan = errors.New("the reply has no plan")

// readPlan returns the items of the plan in a reply. A model can write text or a code
// block around the plan, or a draft before it, so the last plan with the most items
// counts. An item needs a topic, a priority and an explanation.
//
// Valid JSON is read as it is. In other text the reader repairs what models get wrong:
// brackets of the wrong kind, missing or too many, commas, quotes, comments and a
// missing end. For that it knows the fields of a plan. It never adds text.
func readPlan(reply string) ([]domain.PlanItem, error) {
	r := reader{text: reply}
	if r.read(); !r.found {
		return nil, &service.UpstreamError{Class: service.ErrInvalidOutput, Reason: service.ReasonUnreadableReply, Repeatable: strings.TrimSpace(reply) != "", Err: fmt.Errorf("%s %w", parsingError, errNoPlan)}
	}
	return append([]domain.PlanItem{}, r.best...), nil
}

// reader moves over the text once. Every look at a character goes through char, so
// steps shows that the work grows with the length of the text and not faster.
type reader struct {
	text  string
	at    int
	steps int

	plans [][]domain.PlanItem // the first one is for items without a list
	plan  int                 // the one that gets the next item
	best  []domain.PlanItem   // the last one with the most items
	found bool                // an item, or a list for items
	apart bool                // other text stands after the last value
	open  bool                // more must follow, so a text that ends here was cut
	noEnd [2]bool             // no string with this quote ends in the rest of the text
}

// part is what a value adds to an item. An object with a link adds one, and a list
// adds the texts and links in it.
type part struct {
	text   string
	isText bool
	names  []string
	links  []domain.Resource
}

func (r *reader) char(at int) byte {
	r.steps++
	if at < len(r.text) {
		return r.text[at]
	}
	return 0
}

func (r *reader) read() {
	r.newPlan()
	for r.at < len(r.text) {
		c := r.char(r.at)
		if c != '{' && c != '[' {
			r.apart = r.apart || !isSpace(c) && c != ',' && !closes(c)
			r.at++
			continue
		}
		// An object right after a list belongs to it, because the list can end too
		// early. In other text a single item is only an example.
		r.plan = len(r.plans) - 1
		example := c == '{' && r.plan > 0 && r.apart
		if c == '[' || example {
			r.newPlan()
		}
		plan := r.plan
		if r.value(1, nil); example && len(r.plans[plan]) == 1 {
			r.plans[plan] = nil
		}
		for len(r.plans) > 1 && len(r.plans[len(r.plans)-1]) == 0 {
			r.plans = r.plans[:len(r.plans)-1]
		}
	}
	for _, plan := range r.plans {
		if len(plan) >= len(r.best) {
			r.best = plan
		}
	}
}

func (r *reader) newPlan() {
	r.plan = len(r.plans)
	r.plans = append(r.plans, nil)
}

// value reads the value that begins here. In a list, that list is given: one inside it
// adds its names and links to it, so nothing is copied again for each level.
func (r *reader) value(level int, list *part) part {
	r.apart, r.open = false, true
	switch c := r.char(r.at); c {
	case '{', '[':
		if level > maxLevels {
			r.at = len(r.text)
			return part{}
		}
		r.at++
		// The first key shows an object or a list if the bracket is the wrong one.
		object := c == '{'
		if r.skip() {
			switch key := r.key(r.at); {
			case key.is == withColon:
				object = true
			case key.is == noKey && !closes(r.char(r.at)):
				object = false
			}
		}
		if object {
			return r.object(level)
		}
		if list != nil {
			r.list(level, list)
			return part{}
		}
		var l part
		r.list(level, &l)
		return l
	case '"', '\'':
		return part{text: r.quoted(list != nil), isText: true}
	default:
		return r.bare(list != nil)
	}
}

func (r *reader) list(level int, l *part) {
	for r.skip() {
		if closes(r.char(r.at)) {
			r.at++
			r.open = false
			break
		}
		var v part
		if key := r.key(r.at); key.is != withColon {
			v = r.value(level+1, l)
		} else if (key.name == "topic" || key.name == "title") && level < maxLevels {
			v = r.object(level + 1) // its opening bracket is missing
		} else {
			break // the closing bracket of the list is missing
		}
		if v.isText {
			l.names = append(l.names, v.text)
		}
		l.links = append(l.links, v.links...)
	}
}

// object keeps an object that is a whole item and returns one that is a whole link.
// Items stand in the order in which they began.
func (r *reader) object(level int) part {
	plan, plans, first := r.plan, len(r.plans), len(r.plans[r.plan])
	fields := r.fields(level)
	outer, atEnd := plan, r.at >= len(r.text)
	if level == 1 && r.plan != plan { // the list for items in this object ended too early
		plan, plans, first = r.plan, len(r.plans), len(r.plans[r.plan])
	}
	r.plan = outer
	if atEnd && r.open {
		return part{} // the text ends within this object
	}
	topic, explanation := fields["topic"].single(), fields["explanation"].single()
	if priority, ok := whole(fields["priority"].single().text); ok && topic.isText && explanation.isText {
		item := domain.PlanItem{Topic: topic.text, Priority: priority, Explanation: explanation.text, PrerequisiteChain: []string{}, Resources: []domain.Resource{}}
		chain := fields["prerequisite_chain"]
		if chain.isText {
			chain.names = []string{chain.text}
		}
		item.PrerequisiteChain = append(item.PrerequisiteChain, chain.names...)
		item.Resources = append(item.Resources, fields["resources"].links...)
		if plan > 0 && !atEnd {
			r.plans = r.plans[:plans] // a plan in a field of this item is not another one
		}
		r.steps += len(r.plans[plan]) - first
		r.plans[plan] = slices.Insert(r.plans[plan], first, item)
		r.found = true
	}
	title, url, kind := fields["title"], fields["url"], fields["resource_type"]
	if title.isText && url.isText && kind.isText {
		return part{links: []domain.Resource{{Title: title.text, URL: url.text, ResourceType: kind.text}}}
	}
	return part{}
}

// fields reads the values of an object up to its end, or up to the next object if the
// brackets between the two are missing.
func (r *reader) fields(level int) map[string]part {
	fields, begin := map[string]part{}, ""
	for r.skip() {
		c := r.char(r.at)
		if closes(c) {
			r.at++
			r.open = false
			// The next field of this object follows, so the bracket is one too many.
			next, ok := r.ahead(r.at, c == ']')
			if key := r.known(next); ok && key.is == withColon && key.name != "topic" && key.name != "title" && begin != "" {
				continue
			}
			break
		}
		key := r.key(r.at)
		if key.name != "" && (key.name == begin || key.name == "topic" && fields["topic"].isText) && len(fields) > 1 || key.name == "title" && fields["title"].isText && fields["url"].isText {
			break // the next object begins, but the brackets between the two are missing
		}
		switch {
		case c == '{' && r.beginsItem(r.at):
			return fields // the closing bracket is missing
		case c == '{' || c == '[':
			links := fields["resources"] // their list ended too early
			links.links = append(links.links, r.value(level+1, nil).links...)
			fields["resources"] = links
			continue
		case key.is >= lostQuote:
			r.at = key.end
		default:
			if !r.otherKey(c) {
				continue
			}
		}
		if !r.space() {
			break
		}
		if c := r.char(r.at); c == ',' || closes(c) || r.known(r.at).is == withColon {
			continue // the value is missing
		}
		if c := r.char(r.at); key.name == "items" && (c == '{' || c == '[') && !fields["topic"].isText {
			r.newPlan()
			r.found = true
		}
		v := r.value(level+1, nil)
		if begin == "" {
			begin = key.name
		}
		// A second value can come from a text or from another object.
		if key.name != "" && (key.name == begin || fields[key.name].isEmpty()) {
			fields[key.name] = v
		}
	}
	return fields
}

func (p part) isEmpty() bool { return !p.isText && len(p.names)+len(p.links) == 0 }

// single returns the text of a list with only one.
func (p part) single() part {
	if !p.isText && len(p.names) == 1 {
		return part{text: p.names[0], isText: true}
	}
	return p
}

// whole reads the first number in a text, as in "1", 1.0, "1st" or "Priority 1".
func whole(s string) (int, bool) {
	if n, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil && math.Abs(n) < 1<<53 {
		return int(math.Round(n)), true
	}
	noDigit := func(c rune) bool { return c < '0' || c > '9' }
	s = strings.TrimLeftFunc(s, noDigit)
	if end := strings.IndexFunc(s, noDigit); end >= 0 {
		s = s[:end]
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func closes(c byte) bool { return c == '}' || c == ']' }

func isSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isQuote(c byte) bool { return c == '"' || c == '\'' }

func isWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c >= utf8.RuneSelf
}

// skip moves over commas, space and comments and reports whether the text goes on.
func (r *reader) skip() bool {
	for r.space() {
		if r.char(r.at) != ',' {
			return true
		}
		r.at++
		r.open = true
	}
	return false
}

func (r *reader) space() bool {
	for r.at < len(r.text) {
		c := r.char(r.at)
		if !isSpace(c) && !r.comment(r.at) {
			return true
		}
		r.at++
		if c != '/' {
			continue
		}
		block := r.char(r.at) == '*'
		for r.at++; r.at < len(r.text); r.at++ {
			c := r.char(r.at)
			if !block && c == '\n' {
				break
			}
			if block && c == '*' && r.char(r.at+1) == '/' {
				r.at += 2
				break
			}
		}
	}
	return false
}

func (r *reader) comment(at int) bool {
	next := r.char(at + 1)
	return r.char(at) == '/' && (next == '/' || next == '*')
}

// ahead returns the first character at or after a position that is not white space or,
// if commas is set, a comma. It gives up after maxAhead characters.
func (r *reader) ahead(at int, commas bool) (int, bool) {
	for end := at + maxAhead; at < end; at++ {
		if c := r.char(at); !isSpace(c) && (!commas || c != ',') {
			return at, true
		}
	}
	return at, false
}

const (
	noKey        = iota
	maybeKey     // not decided within maxAhead characters
	lostQuote    // a field of the plan and a colon, but no quote between them
	withoutColon // a field of the plan in quotes, but no colon after it
	withColon
)

type key struct {
	is   int
	name string // if it is a field of the plan
	end  int    // after the colon, or where the colon is missing
}

var planFields = map[string]string{
	"items": "items", "topic": "topic", "priority": "priority", "prerequisitechain": "prerequisite_chain", "explanation": "explanation",
	"resources": "resources", "title": "title", "url": "url", "resourcetype": "resource_type",
}

// known reads a key at a position if it is a field of the plan. Models write such a
// name in their own way, or lose one of its quotes.
func (r *reader) known(at int) key {
	quote := r.char(at)
	opened := isQuote(quote)
	if opened {
		at++
	}
	var word [24]byte
	n := 0
	for end := at + len(word); at < end; at++ {
		c := r.char(at)
		if c == ' ' || c == '_' || c == '-' {
			continue
		}
		if !isWord(c) {
			break
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		word[n] = c
		n++
	}
	name := planFields[string(word[:n])]
	if name == "" {
		return key{}
	}
	closed := isQuote(r.char(at)) && (!opened || r.char(at) == quote)
	if closed {
		at++
	}
	switch next, ok := r.ahead(at, false); {
	case !ok:
		return key{is: maybeKey, name: name}
	case r.char(next) == ':' && opened && !closed:
		return key{lostQuote, name, next + 1}
	case r.char(next) == ':':
		return key{withColon, name, next + 1}
	case opened && closed:
		return key{withoutColon, name, at}
	}
	return key{}
}

// key reads any key at a position.
func (r *reader) key(at int) key {
	k := r.known(at)
	if k.is != noKey && k.is != lostQuote {
		return k
	}
	quote := r.char(at)
	if !isQuote(quote) {
		end := at
		for end < at+maxAhead && isWord(r.char(end)) {
			end++
		}
		if end > at && r.char(end) == ':' && r.char(end+1) != '/' {
			return key{is: withColon, end: end + 1}
		}
		return key{}
	}
	for i := at + 1; i < at+maxAhead; i++ {
		c := r.char(i)
		if c == '\n' {
			break // no key has a line break
		}
		if c == '\\' {
			i++
		}
		if c != quote {
			continue
		}
		next, ok := r.ahead(i+1, false)
		if !ok {
			break
		}
		if r.char(next) == ':' {
			return key{is: withColon, end: next + 1}
		}
		return k
	}
	if k.is == noKey {
		k.is = maybeKey
	}
	return k
}

// beginsItem reports whether an object at a position begins with its topic.
func (r *reader) beginsItem(at int) bool {
	next, _ := r.ahead(at+1, false)
	k := r.known(next)
	return k.name == "topic" && k.is == withColon
}

// otherKey moves over text where a key must stand and reports whether a colon follows.
func (r *reader) otherKey(c byte) bool {
	r.at++
text:
	for ; r.at < len(r.text); r.at++ {
		next := r.char(r.at)
		if !isQuote(c) {
			if next == '\n' || next == ',' || next == ':' || isQuote(next) || next == '{' || next == '[' || closes(next) {
				break
			}
			continue
		}
		switch {
		case next == '\\':
			r.at++
		case isQuote(next) && r.known(r.at).is == withColon:
			break text // the quote before this key has no other one
		case next == c, next == '\n':
			r.at++
			break text
		}
	}
	r.at = min(r.at, len(r.text))
	if !r.space() || r.char(r.at) != ':' {
		r.apart = true
		return false
	}
	r.at++
	return true
}

// quoted reads a string. A quote ends it only where JSON can go on after it, so a
// quote that the model did not escape stays in the text.
func (r *reader) quoted(inList bool) string {
	quote := r.text[r.at]
	r.at++
	kind := 0
	if quote == '\'' {
		kind = 1
	}
	for {
		end := r.at
	line:
		for ; end < len(r.text); end++ {
			switch c := r.char(end); {
			case c == '\\':
				end++
			case c == '\n' && r.noEnd[kind]:
				break line
			case c == '"', c == quote:
				// A key can begin here, and then the closing quote before it is missing.
				if k := r.known(end); k.is == withColon {
					if text, ok := r.cut(end, k.name == "topic" || k.name == "title"); ok {
						return text
					}
				}
				if c == quote && r.ends(end+1, inList) {
					r.open = false
					return r.take(end, end+1)
				}
			}
		}
		if r.noEnd[kind] {
			text, _ := r.cut(min(end, len(r.text)), true)
			return text
		}
		r.noEnd[kind] = true // then the string ends with its line
	}
}

// cut takes a string without a closing quote, up to the next key or the end of the text.
// Space, commas and brackets between two values are not part of it. There are brackets
// only after the last field of an object or before the first one. If an object begins in
// the middle of a line, it belongs to the string, and nothing is taken.
func (r *reader) cut(next int, brackets bool) (string, bool) {
	end, begins, between := next, false, next == len(r.text) || r.char(next) == '\n'
strip:
	for ; end > r.at; end-- {
		switch c := r.char(end - 1); {
		case c == ',', c == '\n', brackets && closes(c):
			between = true
		case (c == '{' || c == '[') && (brackets || !between):
			begins, brackets = true, true
		case !isSpace(c):
			break strip
		}
	}
	if begins && !between {
		return "", false
	}
	// A bracket that the string opens is closed in it.
	text := r.text[r.at:end]
	r.steps += 4 * len(text)
	open := strings.Count(text, "{") + strings.Count(text, "[") - strings.Count(text, "}") - strings.Count(text, "]")
	for ; open > 0 && end < next && closes(r.char(end)); open-- {
		end++
	}
	return r.take(end, end), true
}

// take returns the text up to end and goes on at next.
func (r *reader) take(end, next int) string {
	s := r.text[r.at:end]
	r.at = next
	return r.unescape(s)
}

// ends reports whether a string can end before a position.
func (r *reader) ends(at int, inList bool) bool {
	next, ok := r.ahead(at, false)
	if !ok || next >= len(r.text) {
		return true
	}
	switch c := r.char(next); {
	case closes(c), r.comment(next):
		return true
	case c == ',':
		_, ends := r.comma(next)
		return inList || ends
	case isQuote(c) && inList:
		return true
	case c == '{':
		return r.beginsItem(next)
	default:
		// Only the comma is missing. A word right after the quote is part of the text.
		return (isQuote(c) || next > at) && r.known(next).is >= withoutColon
	}
}

// comma reports whether a comma in an object ends a value. After it stands a key, a
// bracket or a new line, and otherwise it belongs to a text. It also returns where the
// commas and the space after it end.
func (r *reader) comma(at int) (int, bool) {
	next, ok := r.ahead(at, true)
	c := r.char(next)
	r.steps += next - at
	if !ok || !isQuote(c) && !isWord(c) || strings.IndexByte(r.text[at:next], '\n') >= 0 {
		return next, true
	}
	return next, r.key(next).is != noKey
}

// bare reads a value without quotes. In a list it ends at a comma, and in an object
// where a key follows the comma.
func (r *reader) bare(inList bool) part {
	end, level := r.at, 0
loop:
	for ; end < len(r.text); end++ {
		switch c := r.char(end); {
		case c == '\n', closes(c) && level == 0, c == ',' && inList:
			break loop
		case closes(c):
			level--
		case c == '{' || c == '[':
			level++
		case c == '/' && end > r.at && isSpace(r.char(end-1)) && r.comment(end):
			break loop
		case isQuote(c) && r.known(end).is == withColon:
			break loop
		case c == ',':
			next, ends := r.comma(end)
			if ends {
				break loop
			}
			end = next - 1
		}
	}
	word := strings.TrimSpace(r.text[r.at:end])
	r.at = max(end, r.at+1)
	r.steps += 3 * len(word)
	if n := len(word) - 1; n > 0 && isQuote(word[n]) {
		first := 0
		for ; first < n && word[first] != word[n]; first++ {
			if word[first] == '\\' {
				first++
			}
		}
		if first == n {
			word = r.unescape(strings.TrimSpace(word[:n])) // the opening quote is missing
		}
	}
	return part{text: word, isText: word != "" && word != "null" && word != "None"}
}

func (r *reader) unescape(s string) string {
	r.steps += len(s)
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		r.steps++
		if s[i] != '\\' || i+1 == len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case 'r':
			b.WriteByte('\r')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case '"', '\'', '\\', '/':
			b.WriteByte(s[i])
		case 'u':
			code, ok := hexCode(s[i+1:])
			if !ok {
				b.WriteString(`\u`)
				continue
			}
			i += 4
			if utf16.IsSurrogate(code) && strings.HasPrefix(s[i+1:], `\u`) {
				if low, ok := hexCode(s[i+3:]); ok && utf16.DecodeRune(code, low) != utf8.RuneError {
					code = utf16.DecodeRune(code, low)
					i += 6
				}
			}
			b.WriteRune(code)
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// hexCode reads the four digits of a character code.
func hexCode(s string) (rune, bool) {
	if len(s) < 4 {
		return 0, false
	}
	var code rune
	for _, digit := range s[:4] {
		switch {
		case digit >= '0' && digit <= '9':
			digit -= '0'
		case digit >= 'a' && digit <= 'f':
			digit -= 'a' - 10
		case digit >= 'A' && digit <= 'F':
			digit -= 'A' - 10
		default:
			return 0, false
		}
		code = code<<4 | digit
	}
	return code, true
}
