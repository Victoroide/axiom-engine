package graph

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Canonical folds case, removes format characters and collapses whitespace in NFC.
func Canonical(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	folded := cases.Fold().String(strings.Join(strings.Fields(s), " "))
	// x/text cases.Fold maps uppercase Cherokee to lowercase, while Unicode
	// CaseFolding maps lowercase Cherokee to uppercase; follow Unicode.
	folded = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cherokee, r) {
			return unicode.ToUpper(r)
		}
		return r
	}, folded)
	return norm.NFC.String(folded)
}

// looseKey returns the second key of a name from its Canonical form. Names that
// differ only in the width or another compatibility form of a character, or in the
// script of their decimal digits, have the same one. A raised, lowered or fraction
// digit beside a number stays apart from it, because 10² is not 102.
func looseKey(canonical string) string {
	key := canonical
	if !norm.NFKC.IsNormalString(key) {
		// The compatibility form can have capitals and spaces of its own.
		key = norm.NFKC.String(Canonical(norm.NFKC.String(separateNumbers(key))))
	}
	return strings.Map(asciiDigit, key)
}

// hasSecondKey reports whether a name that a caller typed is short enough for
// looseKey. One character can become 18 there, and no stored name is longer.
func hasSecondKey(typed string) bool {
	return utf8.RuneCountInString(typed) <= MaxNameRunes
}

// separateNumbers writes ^ between a decimal digit and a character beside it that
// is no plain digit but would become one, or belongs to an exponent, in NFKC.
func separateNumbers(s string) string {
	special := func(r rune) bool {
		return (unicode.Is(unicode.No, r) || r >= '\u2070' && r <= '\u209f') && !norm.NFKC.IsNormalString(string(r))
	}
	var b strings.Builder
	var last rune
	for _, r := range s {
		if unicode.IsDigit(last) && special(r) || special(last) && unicode.IsDigit(r) {
			b.WriteByte('^')
		}
		b.WriteRune(r)
		last = r
	}
	return b.String()
}

// asciiDigit returns 0 to 9 for a decimal digit of any script, and every other
// character unchanged.
func asciiDigit(r rune) rune {
	if r <= unicode.MaxASCII || !unicode.IsDigit(r) {
		return r
	}
	// Unicode encodes the digits of a script together, from zero to nine.
	value := rune(0)
	for unicode.IsDigit(r - value - 1) {
		value++
	}
	return '0' + value%10
}
