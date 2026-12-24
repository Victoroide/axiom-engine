package domain

import (
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxItemResources is the largest number of resources in a study item.
	MaxItemResources = 3
	// MaxResourceTitleRunes limits the length of a resource title.
	MaxResourceTitleRunes = 200
	// MaxExplanationRunes limits the length of an explanation.
	MaxExplanationRunes = 1000
)

// CleanResourceURL returns the percent-encoded form of an absolute HTTP(S) URL
// and whether a study plan may contain it.
func CleanResourceURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if utf8.RuneCountInString(raw) > 2048 || strings.ContainsFunc(raw, urlControl) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	validScheme := strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")
	if !validScheme || u.User != nil || !validResourceHost(u.Hostname()) {
		return "", false
	}
	// If a path or fragment also has a character to encode, String would decode the
	// rest, so %2F would become / and the address another one.
	if strings.Contains(u.RawPath, "%") {
		u.RawPath = escapeURLPart(u.RawPath)
	}
	if strings.Contains(u.RawFragment, "%") {
		u.RawFragment = escapeURLPart(u.RawFragment)
	}
	u.RawQuery = escapeURLPart(u.RawQuery)
	cleaned := strings.ReplaceAll(u.String(), "'", "%27")
	return cleaned, utf8.RuneCountInString(cleaned) <= 2048
}

func escapeURLPart(query string) string {
	var out strings.Builder
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(query); i++ {
		c := query[i]
		if c == '%' && i+2 < len(query) &&
			strings.ContainsRune("0123456789abcdefABCDEF", rune(query[i+1])) &&
			strings.ContainsRune("0123456789abcdefABCDEF", rune(query[i+2])) {
			out.WriteString(query[i : i+3])
			i += 2
			continue
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("-._~!$&'()*+,;=:@/?", rune(c)) {
			out.WriteByte(c)
			continue
		}
		out.WriteByte('%')
		out.WriteByte(hex[c>>4])
		out.WriteByte(hex[c&15])
	}
	return out.String()
}

func validResourceHost(host string) bool {
	if net.ParseIP(host) != nil {
		return true
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
			digit := r >= '0' && r <= '9'
			if !letter && !digit && r != '-' {
				return false
			}
		}
	}
	return true
}

// ResourceTypes returns the resource types of a learning style, nil for an unknown style.
func ResourceTypes(profile string) []string {
	switch profile {
	case "visual":
		return []string{"video", "diagram", "infographic"}
	case "auditory":
		return []string{"podcast", "lecture", "audio-course"}
	case "read_write":
		return []string{"article", "textbook", "documentation"}
	case "kinesthetic":
		return []string{"exercise", "lab", "coding-challenge"}
	default:
		return nil
	}
}

// KnownResourceType reports whether a resource type belongs to any learning style.
func KnownResourceType(kind string) bool {
	return slices.ContainsFunc([]string{"visual", "auditory", "read_write", "kinesthetic"}, func(profile string) bool {
		return ResourceTypeFits(profile, kind)
	})
}

// ResourceTypeFits reports whether a resource type belongs to a learning style.
func ResourceTypeFits(profile, kind string) bool {
	return slices.Contains(ResourceTypes(profile), kind)
}

func urlControl(r rune) bool { return unicode.In(r, unicode.Cc, unicode.Cf) }
