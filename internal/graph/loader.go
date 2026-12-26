package graph

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Victoroide/axiom-engine/internal/domain"
)

// MaxNameRunes limits the length of a topic name.
const MaxNameRunes = 128

const (
	maxGraphBytes  = 8 * 1024 * 1024
	maxGraphTuples = 50_000
	maxGraphNodes  = 20_000
	jsonWhitespace = " \t\r\n"
)

var errGraphBytes = fmt.Errorf("graph exceeds %d bytes", maxGraphBytes)

//go:embed seed.json
var seed []byte

// Load reads a graph file, or uses the embedded curriculum when path is empty.
func Load(path string) (*InMemoryGraph, error) {
	if path == "" {
		return NewInMemoryGraph(), nil
	}
	f, err := os.Open(filepath.Clean(path)) //nolint:gosec // GRAPH_FILE is an operator-selected startup file.
	if err != nil {
		return nil, fmt.Errorf("open graph: %w", err)
	}
	defer func() { _ = f.Close() }()
	return Decode(f)
}

// Decode validates a JSON array of tuples and approved links within the
// curriculum limits and constructs an immutable graph.
func Decode(r io.Reader) (*InMemoryGraph, error) {
	return decode(r, nil)
}

func decode(r io.Reader, checkCanceled func() error) (*InMemoryGraph, error) {
	input := &graphReader{
		LimitedReader:     io.LimitedReader{R: r, N: maxGraphBytes},
		leadingWhitespace: true,
		checkCanceled:     checkCanceled,
	}
	var read bytes.Buffer // At most the byte limit; the keys and the line of a tuple come from it.
	dec := json.NewDecoder(io.TeeReader(input, &read))
	start, err := dec.Token()
	if err != nil {
		if startsWithByteOrderMark(&read, input) {
			return nil, fmt.Errorf("graph starts with a byte order mark; save the file as UTF-8 without BOM")
		}
		return nil, fmt.Errorf("decode graph: %w", stableJSONError(err, read.Bytes(), input.err))
	}
	if start != json.Delim('[') {
		return nil, fmt.Errorf("graph must contain exactly one JSON array")
	}
	g := &InMemoryGraph{
		forward:   make(map[string][]domain.GraphTuple),
		reverse:   make(map[string][]domain.GraphTuple),
		nodes:     make(map[string]bool),
		canonical: make(map[string]string),
		loose:     make(map[string][]string),
	}
	seen := make(map[domain.GraphTuple]bool)
	var tuple domain.GraphTuple
	var keys jsontext.Decoder
	var entries []topicEntry
	for i := 0; dec.More(); i++ {
		if checkCanceled != nil {
			if err := checkCanceled(); err != nil {
				return nil, err
			}
		}
		tuple = domain.GraphTuple{}
		offset := dec.InputOffset()
		err := dec.Decode(&tuple)
		start := tupleStart(read.Bytes(), offset, i)
		// After a syntax error the offset has not moved. After a wrong type it has,
		// and a wrong key is the better reason.
		var object []byte
		if end := dec.InputOffset(); end > int64(start) {
			object = read.Bytes()[start:end]
		}
		keysErr := checkTupleKeys(&keys, object)
		if errors.Is(keysErr, errTopicEntry) {
			entry, err := decodeTopicEntry(object)
			if err != nil {
				return nil, fmt.Errorf("entry %d at line %d %w", i, lineAt(read.Bytes(), start), err)
			}
			entry.index, entry.start = i, start
			entries = append(entries, entry)
			continue
		}
		if i-len(entries) == maxGraphTuples {
			return nil, fmt.Errorf("graph exceeds %d input tuples", maxGraphTuples)
		}
		if keysErr != nil {
			return nil, fmt.Errorf("tuple %d at line %d %w", i, lineAt(read.Bytes(), start), keysErr)
		}
		if err != nil {
			return nil, fmt.Errorf("decode graph tuple %d at line %d: %w", i, lineAt(read.Bytes(), start), stableJSONError(err, read.Bytes(), input.err))
		}
		tuple.Subject = strings.TrimSpace(tuple.Subject)
		tuple.Relation = strings.TrimSpace(tuple.Relation)
		tuple.Object = strings.TrimSpace(tuple.Object)
		if seen[tuple] {
			continue
		}
		err = g.validateTuple(tuple)
		if err == nil {
			err = g.add(tuple)
		}
		if err != nil {
			return nil, fmt.Errorf("tuple %d at line %d %w", i, lineAt(read.Bytes(), start), err)
		}
		seen[tuple] = true
	}
	end, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("decode graph: %w", stableJSONError(err, read.Bytes(), input.err))
	}
	if end != json.Delim(']') {
		return nil, fmt.Errorf("graph must contain exactly one JSON array")
	}
	if err := checkGraphEnd(io.MultiReader(dec.Buffered(), input)); err != nil {
		return nil, err
	}
	if len(g.all) == 0 {
		return nil, fmt.Errorf("graph must contain at least one tuple")
	}
	cycle, err := g.prerequisiteCycle(checkCanceled)
	if err != nil {
		return nil, err
	}
	if len(cycle) > 0 {
		return nil, fmt.Errorf("graph contains a prerequisite cycle: %s", cycleSummary(cycle))
	}
	if err := g.setApproved(entries, read.Bytes()); err != nil {
		return nil, err
	}
	return g, nil
}

// errTopicEntry marks an object whose first key is one of a topicEntry.
var errTopicEntry = errors.New("is an entry for a topic")

// checkTupleKeys refuses an object with a key other than the three of a tuple,
// or with one of them twice. encoding/json ignores the case of a key and keeps
// the last of two values, which would silently drop a prerequisite. The first
// key decides whether the object is a tuple; errTopicEntry says that it is not.
func checkTupleKeys(dec *jsontext.Decoder, object []byte) error {
	if len(object) == 0 {
		return nil
	}
	dec.Reset(bytes.NewReader(object), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if start, err := dec.ReadToken(); err != nil || start.Kind() != '{' {
		return err
	}
	seen := make([]string, 0, 3)
	for {
		token, err := dec.ReadToken()
		if err != nil || token.Kind() == '}' {
			return err
		}
		key := token.String()
		if len(seen) == 0 && (key == "topic" || key == "resources" || key == "explanation") {
			return errTopicEntry
		}
		if key != "subject" && key != "relation" && key != "object" {
			return fmt.Errorf("has an unknown key %.64q", key)
		}
		if slices.Contains(seen, key) {
			return fmt.Errorf("has a repeated key %q", key)
		}
		seen = append(seen, key)
		if err := dec.SkipValue(); err != nil {
			return err
		}
	}
}

// tupleStart returns where tuple i starts, or the first bad byte before it. It
// skips whitespace and, after the first tuple, one separating comma, so it
// stops at a byte the decoder has already read. It does not use
// json.SyntaxError.Offset, which depends on how the input was read.
func tupleStart(read []byte, offset int64, i int) int {
	rest := bytes.TrimLeft(read[offset:], jsonWhitespace)
	if i > 0 {
		rest = bytes.TrimLeft(bytes.TrimPrefix(rest, []byte{','}), jsonWhitespace)
	}
	return len(read) - len(rest)
}

func lineAt(read []byte, position int) int {
	return bytes.Count(read[:position], []byte{'\n'}) + 1
}

// byteOrderMark is what some editors write before UTF-8 text. JSON does not allow it.
const byteOrderMark = "\xef\xbb\xbf"

// startsWithByteOrderMark reads up to the length of the mark, because the
// decoder can stop at its first byte.
func startsWithByteOrderMark(read *bytes.Buffer, rest io.Reader) bool {
	if missing := len(byteOrderMark) - read.Len(); missing > 0 && bytes.HasPrefix([]byte(byteOrderMark), read.Bytes()) {
		_, _ = io.CopyN(read, rest, int64(missing))
	}
	return bytes.HasPrefix(read.Bytes(), []byte(byteOrderMark))
}

// graphSyntaxError replaces the text of a decoder error, which quotes the file.
type graphSyntaxError struct {
	cause error
	line  int
	ends  bool // The text is correct up to its end.
}

func (e graphSyntaxError) Error() string {
	if e.ends {
		return fmt.Sprintf("the file ends too early, in line %d", e.line)
	}
	return fmt.Sprintf("invalid JSON syntax in line %d", e.line)
}

func (e graphSyntaxError) Unwrap() error { return e.cause }

// stableJSONError names the line of the mistake for a syntax error and for a
// file that ends too early. readErr is the last error of the input: any other
// than io.EOF is the reason itself.
func stableJSONError(err error, read []byte, readErr error) error {
	_, syntax := errors.AsType[*json.SyntaxError](err)
	atEnd := errors.Is(readErr, io.EOF)
	if !syntax && (!atEnd || !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF)) {
		return err
	}
	// The quoted character and offset of err can vary when a read ends inside an
	// invalid rune. Keep the original error available to callers.
	position, ends := mistakeAt(read)
	return graphSyntaxError{cause: err, line: lineAt(read, position), ends: ends && atEnd}
}

// mistakeAt returns the position of the first syntax error in read. If the text
// is correct up to its end, as for a cut file or the first letter of a word that
// could become null, it returns the end of the text without trailing blanks and
// true. For a comma too many the position is the comma. For a missing comma it
// is the end of the value before it, because the next character can be lines
// below. The result does not depend on how the input was read.
func mistakeAt(read []byte) (position int, ends bool) {
	dec := jsontext.NewDecoder(bytes.NewReader(read), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	syntactic, ok := errors.AsType[*jsontext.SyntacticError](dec.SkipValue())
	if !ok || errors.Is(syntactic, io.ErrUnexpectedEOF) {
		return len(bytes.TrimRight(read, jsonWhitespace)), true
	}
	position = int(syntactic.ByteOffset)
	before := bytes.TrimRight(read[:position], jsonWhitespace)
	if len(before) > 0 && !bytes.ContainsRune([]byte(",:{["), rune(before[len(before)-1])) && bytes.ContainsRune([]byte(`"{[`), rune(read[position])) {
		return len(before), false
	}
	return position, false
}

// graphReader exposes at most the byte limit and reads one extra byte to
// distinguish exact-length input from overlong input. It retains terminal
// errors because Decoder.More may read ahead without returning the read error.
type graphReader struct {
	io.LimitedReader
	leadingWhitespace bool
	checkCanceled     func() error
	err               error
}

func (r *graphReader) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.checkCanceled != nil {
		if err := r.checkCanceled(); err != nil {
			r.err = err
			return 0, err
		}
	}
	if r.N > 0 {
		// Only the prefix before the first non-whitespace byte is a known gap.
		// Later reads may continue a token where whitespace changes its validity.
		n := 0
		for n < len(p) && r.N > 0 && r.err == nil {
			read, err := r.LimitedReader.Read(p[n:])
			r.err = err
			chunk := p[n : n+read]
			n += read
			if !r.leadingWhitespace || len(bytes.TrimLeft(chunk, jsonWhitespace)) != 0 {
				r.leadingWhitespace = false
				break
			}
		}
		return n, r.err
	}
	var extra [1]byte
	_, r.err = io.ReadFull(r.R, extra[:])
	if r.err == nil {
		r.err = errGraphBytes
	}
	return 0, r.err
}

// checkGraphEnd skips JSON whitespace without buffering or decoding any trailing value.
func checkGraphEnd(r io.Reader) error {
	var block [4096]byte
	for {
		n, err := r.Read(block[:])
		if len(bytes.TrimLeft(block[:n], jsonWhitespace)) != 0 {
			return fmt.Errorf("graph must contain exactly one JSON array")
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("decode graph: %w", err)
		}
	}
}

func (g *InMemoryGraph) validateTuple(t domain.GraphTuple) error {
	for _, f := range []struct{ name, value string }{{"subject", t.Subject}, {"relation", t.Relation}, {"object", t.Object}} {
		if f.value == "" {
			return fmt.Errorf("has an empty %s", f.name)
		}
	}
	if !prerequisiteRelation(t.Relation) {
		return fmt.Errorf("has unsupported relation %q, use depends_on or is_a", t.Relation)
	}
	if !g.nodes[t.Subject] {
		if err := validNodeName(t.Subject); err != nil {
			return fmt.Errorf("subject %.64q %w", t.Subject, err)
		}
	}
	if !g.nodes[t.Object] {
		if err := validNodeName(t.Object); err != nil {
			return fmt.Errorf("object %.64q %w", t.Object, err)
		}
	}
	if t.Subject == t.Object {
		return fmt.Errorf("is a self loop")
	}
	return nil
}

func validNodeName(name string) error {
	if utf8.RuneCountInString(name) > MaxNameRunes {
		return fmt.Errorf("exceeds %d runes", MaxNameRunes)
	}
	runes := []rune(name)
	for i, r := range runes {
		if r == ',' {
			return fmt.Errorf("contains a comma")
		}
		if joinerFits(runes, i) {
			continue
		}
		if err := checkRune(runes, i); err != nil {
			return err
		}
	}
	return nil
}

// joinerFits reports whether the character at i is U+200C or U+200D between letters
// or marks, where Persian and Indic scripts need them. U+200D after a mark can also
// end a word, as in older Malayalam text.
func joinerFits(name []rune, i int) bool {
	if r := name[i]; r != '\u200c' && r != '\u200d' || i == 0 {
		return false
	}
	joined := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsMark(r) }
	if i+1 < len(name) && joined(name[i+1]) {
		return joined(name[i-1])
	}
	return name[i] == '\u200d' && unicode.IsMark(name[i-1])
}

// selectorFits reports whether Unicode has a variation selector for the character before
// it: emoji and symbols, digits as in keycaps, Chinese characters, full-width punctuation,
// and the scripts that have variants. Anywhere else, and after another selector, it
// changes nothing that a reader could see.
func selectorFits(before rune) bool {
	// The selectors of Mongolian belong to its script, like the letters.
	if unicode.In(before, unicode.Variation_Selector, unicode.Cf) {
		return false
	}
	return unicode.In(before, unicode.Han, unicode.S, unicode.Mongolian, unicode.Myanmar, unicode.Phags_Pa, unicode.Manichaean, unicode.Egyptian_Hieroglyphs) ||
		before >= '0' && before <= '9' || before >= '𝒜' && before <= '𝓏' ||
		strings.ContainsRune("#*‼⁉〰〽ℹ‘’“”、。！，．：；？０ℬℰℱℋℐℒℳℛ", before)
}

// Invisible reports whether a text looks the same without the character r, which follows
// before, or -1 at the start. It says nothing about control and format characters, which
// have rules of their own.
func Invisible(before, r rune) bool {
	return unicode.Is(unicode.Variation_Selector, r) && !selectorFits(before) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r)
}

// checkRune refuses the character at i if a reader cannot see it, and those of invalid
// UTF-8. Its error can name the character, but never repeats the text.
func checkRune(text []rune, i int) error {
	r, before := text[i], rune(-1)
	if head := text[:i]; len(head) > 0 {
		before = head[len(head)-1]
	}
	switch {
	case r == '\u2028', r == '\u2029': // Browsers and editors start a new line here.
		return fmt.Errorf("contains a line or paragraph separator")
	case Invisible(before, r):
		return fmt.Errorf("contains the invisible character U+%04X as character %d, which must be deleted", r, i+1)
	case unicode.Is(unicode.Cc, r):
		return fmt.Errorf("contains a control character")
	case unicode.Is(unicode.Prepended_Concatenation_Mark, r):
		return fmt.Errorf("contains a format character") // These few are visible.
	case unicode.Is(unicode.Cf, r):
		return fmt.Errorf("contains a format character, which is invisible and can be deleted")
	case r == utf8.RuneError:
		return fmt.Errorf("contains a replacement character")
	}
	return nil
}

func (g *InMemoryGraph) prerequisiteCycle(checkCanceled func() error) ([]string, error) {
	walk := prerequisiteWalk{state: make(map[string]visitState, len(g.nodes))}
	for _, node := range slices.Sorted(maps.Keys(g.nodes)) {
		if cycle, err := walk.visitWithCancel(g, node, nil, checkCanceled); cycle != nil || err != nil {
			return cycle, err
		}
	}
	return nil, nil
}

func cycleSummary(cycle []string) string {
	const maxNodes = 16
	shown := cycle
	if len(cycle)-1 > maxNodes {
		shown = cycle[:maxNodes]
	}
	names := make([]string, len(shown))
	for i, node := range shown {
		names[i] = fmt.Sprintf("%.64s", node)
		if len(names[i]) < len(node) {
			names[i] += "…"
		}
	}
	summary := strings.Join(names, " -> ")
	if len(cycle)-1 > maxNodes {
		summary += fmt.Sprintf(" -> … (%d nodes)", len(cycle)-1)
	}
	return summary
}
