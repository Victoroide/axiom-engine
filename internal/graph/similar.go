package graph

import (
	"cmp"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// maxSimilarWarnings bounds the list, so that a file of near-duplicates cannot flood the output.
	maxSimilarWarnings = 100
	// minSimilarLength is the number of characters from which a name is compared.
	minSimilarLength = 4
)

// Warning reports something in a valid curriculum that is probably a mistake.
type Warning struct {
	Kind  string   `json:"kind"`
	Names []string `json:"names"`
}

// cut is a name with the character at one byte position removed, kept as a hash of what is left:
// the text itself for every position of every name would need many times the memory of the file.
type cut struct {
	rest      uint64
	at, index int
}

func compareCuts(a, b cut) int {
	return cmp.Or(cmp.Compare(a.rest, b.rest), cmp.Compare(a.at, b.at), cmp.Compare(a.index, b.index))
}

// isSeriesDigit reports whether r is a decimal digit or a Chinese numeral from one to ten.
func isSeriesDigit(r rune) bool {
	return unicode.IsDigit(r) || strings.ContainsRune("一二三四五六七八九十", r)
}

// SimilarNames lists pairs of names that are one added, removed or replaced character apart,
// each pair once, ordered by name, at most maxSimilarWarnings. Names are compared in the form
// of Canonical. A pair that differs only in a digit is a series and is left out, but one with
// the same looseKey is listed at any length.
func (g *InMemoryGraph) SimilarNames() []Warning {
	warnings := []Warning{}
	names := slices.Sorted(maps.Keys(g.nodes))
	keys := make([]string, len(names)) // "" for a short name, which has no cuts
	index := make(map[string]int, len(names))
	total := 0
	for i, name := range names {
		index[name] = i
		key := Canonical(name)
		if n := utf8.RuneCountInString(key); n >= minSimilarLength {
			keys[i], total = key, total+n
		}
	}
	seed := maphash.MakeSeed()
	byKey := make(map[string]int, len(keys))
	cuts := make([]cut, 0, total)
	var rest []byte
	for i, key := range keys {
		byKey[key] = i
		for at, r := range key {
			rest = append(append(rest[:0], key[:at]...), key[at+utf8.RuneLen(r):]...)
			cuts = append(cuts, cut{maphash.Bytes(seed, rest), at, i})
		}
	}
	slices.SortFunc(cuts, compareCuts)
	for i, key := range keys {
		var partners []int
		for _, other := range g.loose[looseKey(Canonical(names[i]))] {
			if j := index[other]; j > i {
				partners = append(partners, j)
			}
		}
		// add checks the text, because two texts can have the same hash.
		add := func(j, at int, removed rune, rest string) {
			other, size := utf8.DecodeRuneInString(keys[j][at:])
			if j > i && (!isSeriesDigit(other) || !isSeriesDigit(removed)) && keys[j][:at]+keys[j][at+size:] == rest {
				partners = append(partners, j)
			}
		}
		for at, r := range key {
			rest = append(append(rest[:0], key[:at]...), key[at+utf8.RuneLen(r):]...)
			if j, ok := byKey[string(rest)]; ok && j > i && !isSeriesDigit(r) {
				partners = append(partners, j)
			}
			hash := maphash.Bytes(seed, rest)
			k, _ := slices.BinarySearchFunc(cuts, cut{hash, at, i + 1}, compareCuts)
			for ; k < len(cuts) && cuts[k].rest == hash && cuts[k].at == at; k++ {
				add(cuts[k].index, at, r, string(rest))
			}
		}
		hash := maphash.String(seed, key)
		k, _ := slices.BinarySearchFunc(cuts, cut{rest: hash}, compareCuts)
		for ; k < len(cuts) && cuts[k].rest == hash; k++ {
			add(cuts[k].index, cuts[k].at, '0', key)
		}
		slices.Sort(partners)
		for _, j := range slices.Compact(partners) {
			warnings = append(warnings, Warning{"similar_names", []string{names[i], names[j]}})
			if len(warnings) == maxSimilarWarnings {
				return warnings
			}
		}
	}
	return warnings
}
