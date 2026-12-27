package bookmarks

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// Normalize only the scheme, host, default port and empty path for matching.
// Keep path case, escaping, query order, an explicit empty query and anchors.
// The saved address retains the original decoded spelling.
func linkKey(raw string) (key, host string, ok bool) {
	if raw == "" || !safeLabel(raw, kernel.MaxText) || strings.Contains(raw, "\\") || strings.IndexFunc(raw, unicode.IsSpace) >= 0 {
		return "", "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") || u.Scheme != "http" && u.Scheme != "https" {
		return "", "", false
	}
	host = strings.ToLower(u.Hostname())
	if len(host) > 253 || strings.Contains(host, "%") {
		return "", "", false
	}
	origin := host
	if strings.Contains(host, ":") {
		origin = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return "", "", false
		}
		if !(u.Scheme == "http" && number == 80 || u.Scheme == "https" && number == 443) {
			origin += ":" + port
		}
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	key = u.Scheme + "://" + origin + path
	if u.RawQuery != "" || u.ForceQuery {
		key += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		key += "#" + u.EscapedFragment()
	}
	return key, host, true
}

func publicLabel(s, alternative string) string {
	if strings.Contains(s, "://") || strings.ContainsAny(s, "?#") || strings.HasPrefix(s, "//") {
		return alternative
	}
	return s
}
