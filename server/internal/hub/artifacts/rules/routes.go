package artifactrules

import (
	"net/http"
	"strings"
)

// PlatformPath reports whether rel, the path after a page's /s/<token>/ or /p/<token>/, is one of the
// hub's own routes rather than a file of the page. The root's cleanArtifactRelPath refuses these names in uploads.
func PlatformPath(rel string) bool {
	return strings.HasPrefix(rel, "__state/") || strings.HasPrefix(rel, "__persona/")
}

// PublishingMethodAllowed is the publishing origin's method rule: GET and HEAD everywhere, PUT, POST and DELETE
// only for a page's __state routes and the owner's sign-out.
func PublishingMethodAllowed(method, rel string, isPreview bool) bool {
	switch method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPut, http.MethodPost, http.MethodDelete:
		return strings.HasPrefix(rel, "__state/") || (!isPreview && rel == "__persona/logout")
	}
	return false
}

// PublishingWriteRoute is the dispatcher's first look at a PUT, POST or DELETE on the publishing origin: a page's
// __state route or sign-out (PublishingMethodAllowed decides exactly once the token is parsed).
func PublishingWriteRoute(r *http.Request) bool {
	for _, mount := range []string{"/s/", "/p/"} {
		if rest, ok := strings.CutPrefix(r.URL.Path, mount); ok {
			_, rel, _ := strings.Cut(rest, "/")
			return PublishingMethodAllowed(r.Method, rel, mount == "/p/")
		}
	}
	return false
}

// IsPublicRoute reports whether path is the center's rewritten public artifact mount.
func IsPublicRoute(path string) bool {
	return strings.HasPrefix(path, PublicSitePrefix) || strings.HasPrefix(path, PublicPreviewPrefix)
}

// IsAPIRoute reports whether path belongs to the owner-facing artifact API.
func IsAPIRoute(path string) bool {
	return path == "/api/v1/artifacts" ||
		strings.HasPrefix(path, "/api/v1/artifacts/") ||
		path == "/api/v1/artifact-drafts" ||
		strings.HasPrefix(path, "/api/v1/artifact-drafts/")
}

// CapabilityPathPrefix returns the public mount prefix for a capability-bearing
// artifact path, including /s/<token>/ and /p/<token>/ URLs. App deep links with a
// non-token first segment are not artifact capability paths.
func CapabilityPathPrefix(path string) (string, bool) {
	if strings.HasPrefix(path, PublicSitePrefix) {
		return PublicSitePrefix, true
	}
	if strings.HasPrefix(path, PublicPreviewPrefix) {
		return PublicPreviewPrefix, true
	}
	for _, prefix := range []string{"/s/", "/p/"} {
		if rest, ok := strings.CutPrefix(path, prefix); ok {
			token, _, _ := strings.Cut(rest, "/")
			if WellFormedToken(token) {
				return prefix, true
			}
		}
	}
	return "", false
}

// IsCapabilityPath reports whether path carries an artifact capability token.
func IsCapabilityPath(path string) bool {
	_, ok := CapabilityPathPrefix(path)
	return ok
}
