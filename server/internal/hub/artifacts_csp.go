package hub

import "strings"

// buildArtifactCSP builds the exact per-page Content-Security-Policy header for
// published static sites (/s/<token>/) and pre-publish previews (/p/<preview_token>/).
//
// Invariant:
//   - Always enforces CSP sandbox WITHOUT allow-same-origin and WITHOUT allow-top-navigation.
//   - Every site directive is scoped to the exact sitePrefix (<public_origin>/s/<token>/
//     or <public_origin>/p/<preview_token>/) so sibling published pages cannot read each
//     other's resources even in path mode.
//   - At network level "standard", connect-src and form-action remain strictly inside sitePrefix.
//   - Pre-publish previews (isPreview=true) omit allow-popups, allow-popups-to-escape-sandbox,
//     and allow-downloads, and set frame-ancestors strictly to the configured App origins.
func buildArtifactCSP(sitePrefix, networkLevel string, allowDownloads bool, cdnHosts []string, frameAncestors string, isPreview bool) string {
	if frameAncestors == "" {
		frameAncestors = "'none'"
	}

	sandboxTokens := []string{"allow-scripts", "allow-forms"}
	if !isPreview {
		sandboxTokens = append(sandboxTokens, "allow-popups", "allow-popups-to-escape-sandbox")
	}
	sandboxTokens = append(sandboxTokens, "allow-modals")
	if !isPreview && allowDownloads {
		sandboxTokens = append(sandboxTokens, "allow-downloads")
	}
	sandboxDirective := "sandbox " + strings.Join(sandboxTokens, " ")

	switch networkLevel {
	case artifactNetOffline:
		return strings.Join([]string{
			"default-src 'none'",
			"script-src " + sitePrefix + " 'unsafe-inline'",
			"style-src " + sitePrefix + " 'unsafe-inline'",
			"img-src " + sitePrefix + " data: blob:",
			"font-src " + sitePrefix + " data:",
			"media-src " + sitePrefix + " data: blob:",
			"connect-src " + sitePrefix,
			"form-action " + sitePrefix,
			"frame-src 'none'",
			"object-src 'none'",
			"base-uri " + sitePrefix,
			"frame-ancestors " + frameAncestors,
			sandboxDirective,
		}, "; ")
	case artifactNetOpen:
		return strings.Join([]string{
			"default-src " + sitePrefix + " https: data: blob:",
			"script-src " + sitePrefix + " 'unsafe-inline' 'unsafe-eval' https: data: blob:",
			"style-src " + sitePrefix + " 'unsafe-inline' https: data:",
			"img-src " + sitePrefix + " https: data: blob:",
			"font-src " + sitePrefix + " https: data:",
			"media-src " + sitePrefix + " https: data: blob:",
			"connect-src " + sitePrefix + " https: wss:",
			"form-action " + sitePrefix + " https:",
			"frame-src https:",
			"object-src 'none'",
			"base-uri " + sitePrefix,
			"frame-ancestors " + frameAncestors,
			sandboxDirective,
		}, "; ")
	default: // artifactNetStandard
		cdnPart := ""
		if len(cdnHosts) > 0 {
			cdnPart = " " + strings.Join(cdnHosts, " ")
		}
		return strings.Join([]string{
			"default-src 'none'",
			"script-src " + sitePrefix + " 'unsafe-inline'" + cdnPart,
			"style-src " + sitePrefix + " 'unsafe-inline' https://fonts.googleapis.com" + cdnPart,
			"img-src " + sitePrefix + " data: blob: https:",
			"font-src " + sitePrefix + " data: https://fonts.gstatic.com" + cdnPart,
			"media-src " + sitePrefix + " data: blob: https:",
			"connect-src " + sitePrefix,
			"form-action " + sitePrefix,
			"frame-src 'none'",
			"object-src 'none'",
			"base-uri " + sitePrefix,
			"frame-ancestors " + frameAncestors,
			sandboxDirective,
		}, "; ")
	}
}
