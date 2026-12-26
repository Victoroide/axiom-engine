package config

import (
	"fmt"
	"net/url"
	"strings"
)

// parseCORSOrigins returns the listed origins without their default ports, which
// browsers leave out of the Origin header.
func parseCORSOrigins(list string) ([]string, error) {
	if strings.TrimSpace(list) == "*" {
		return []string{"*"}, nil
	}
	var origins []string
	for i, raw := range strings.Split(list, ",") {
		raw = strings.TrimSpace(raw)
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !validOriginHost(u.Hostname()) {
			hint := ""
			if strings.Contains(raw, "*") {
				hint = "; a * is allowed only alone or as the whole first label, as in https://*.example.com"
			}
			// The value can hold a password, so the error names only its place.
			return nil, fmt.Errorf("CORS_ALLOWED_ORIGINS contains an invalid origin: entry %d%s", i+1, hint)
		}
		defaultPort := ":443"
		if u.Scheme == "http" {
			defaultPort = ":80"
		}
		origins = append(origins, u.Scheme+"://"+strings.TrimSuffix(strings.TrimSuffix(u.Host, defaultPort), ":"))
	}
	return origins, nil
}

// validOriginHost refuses a % and every * that is not the whole first label,
// because the CORS middleware panics on them.
func validOriginHost(host string) bool {
	host = strings.TrimPrefix(host, "*.")
	return host != "" && !strings.ContainsAny(host, "*%")
}
