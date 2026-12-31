package artifactrules

import (
	"net/url"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

// NormalizeOriginHost returns the lowercase host a configured origin or
// host:port names, ignoring a trailing dot. Invalid raw values yield "". The
// hub's startup artifact checks and the sharing-site candidate check share
// this normalization so a candidate cannot slip past the published-origin
// separation rule.
func NormalizeOriginHost(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if o := previeworigin.CanonicalOrigin(s, true); o != "" {
			if u, err := url.Parse(o); err == nil {
				return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
			}
		}
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
		}
		return ""
	}
	return previeworigin.RequestHost(s)
}

// HostsConflict reports whether pubHost and otherHost violate the separate-origin rule:
// - same host (ignoring case, trailing dot, and port): refused
// - parent or child domain: refused (except RFC 6761 single-label "localhost" vs "<name>.localhost" for local dev)
// - sibling subdomains (e.g. pages.example.com vs app.example.com): allowed
func HostsConflict(pubHost, otherHost string) bool {
	a := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(pubHost), "."))
	b := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(otherHost), "."))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	// RFC 6761: "localhost" is a single-label loopback TLD (cookies cannot set Domain=localhost),
	// so local dev hubs using http://localhost:<port> may configure http://pages.localhost:<port>.
	if (a == "localhost" && strings.HasSuffix(b, ".localhost") && strings.Count(b, ".") == 1) ||
		(b == "localhost" && strings.HasSuffix(a, ".localhost") && strings.Count(a, ".") == 1) {
		return false
	}
	return strings.HasSuffix(a, "."+b) || strings.HasSuffix(b, "."+a)
}
