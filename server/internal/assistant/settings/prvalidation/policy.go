// Package prvalidation keeps the settings for PR validation during task reports and delivery review.
//
//persona:layer library
package prvalidation

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out.
type stored = struct {
	// RequireDeliveryPR is on unless set to false: completion contracts that require a delivery PR
	// enforce having one before acceptance.
	RequireDeliveryPR *bool `json:"require_delivery_pr,omitempty"`
	// PRURLPrefixes lists additional HTTP(S) URL prefixes allowed for kind "pr" artifacts and delivery_pr
	// links beyond github.com pull requests (for example, self-hosted GitLab or internal code hosts).
	PRURLPrefixes *[]string `json:"pr_url_prefixes,omitempty"`
}

const (
	// Member names inside the flat assistant profile.
	RequireDeliveryPRKey = "require_delivery_pr"
	PRURLPrefixesKey     = "pr_url_prefixes"

	// Catalog keys exposed via persona_settings.
	CatalogRequireDeliveryPRKey = "assistant." + RequireDeliveryPRKey
	CatalogPRURLPrefixesKey     = "assistant." + PRURLPrefixesKey

	maxPRURLPrefixes = 32
	maxPrefixLength  = 512
)

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// RequireDeliveryPR reports whether delivery review requires a PR for PR-backed completion contracts (default true).
func (s Settings) RequireDeliveryPR() bool {
	if s.v.RequireDeliveryPR != nil {
		return *s.v.RequireDeliveryPR
	}
	return true
}

// SetRequireDeliveryPR updates the saved require_delivery_pr toggle.
func (s *Settings) SetRequireDeliveryPR(on bool) { s.v.RequireDeliveryPR = &on }

// RequireDeliveryPRImage returns the raw stored value for reversible undo comparison.
func (s Settings) RequireDeliveryPRImage() json.RawMessage {
	return settingshape.Image(s.v.RequireDeliveryPR)
}

// Prefixes returns the normalized list of custom PR/MR URL prefixes (nil when none are configured).
func (s Settings) Prefixes() []string {
	if s.v.PRURLPrefixes == nil || len(*s.v.PRURLPrefixes) == 0 {
		return nil
	}
	normalized, err := ValidatePrefixes(*s.v.PRURLPrefixes)
	if err != nil {
		return slices.Clone(*s.v.PRURLPrefixes)
	}
	return normalized
}

// SetPrefixes validates, normalizes, and stores the custom PR/MR URL prefixes.
func (s *Settings) SetPrefixes(raw []string) error {
	normalized, err := ValidatePrefixes(raw)
	if err != nil {
		return err
	}
	if normalized == nil {
		normalized = []string{}
	}
	s.v.PRURLPrefixes = &normalized
	return nil
}

// PrefixesImage returns the raw stored value for reversible undo comparison.
func (s Settings) PrefixesImage() json.RawMessage {
	return settingshape.Image(s.v.PRURLPrefixes)
}

// Check validates any explicitly provided fields in a settings patch.
func (s Settings) Check() error {
	if s.v.PRURLPrefixes != nil {
		if _, err := ValidatePrefixes(*s.v.PRURLPrefixes); err != nil {
			return err
		}
	}
	return nil
}

// Apply merges explicitly set fields from patch into s.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.RequireDeliveryPR, patch.v.RequireDeliveryPR)
	if patch.v.PRURLPrefixes != nil {
		normalized, err := ValidatePrefixes(*patch.v.PRURLPrefixes)
		if err == nil {
			if normalized == nil {
				normalized = []string{}
			}
			s.v.PRURLPrefixes = &normalized
		}
	}
}

// ValidatePrefixes checks and normalizes a list of HTTP(S) PR/MR URL prefixes.
// Each prefix is normalized with lowercase scheme/host and a trailing slash so matching
// always respects host and path-segment boundaries.
func ValidatePrefixes(raw []string) ([]string, error) {
	if len(raw) > maxPRURLPrefixes {
		return nil, fmt.Errorf("pr_url_prefixes accepts at most %d prefixes", maxPRURLPrefixes)
	}
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		norm, err := normalizePrefix(entry)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, norm) {
			out = append(out, norm)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func normalizePrefix(raw string) (string, error) {
	if hasControlChar(raw) {
		return "", fmt.Errorf("pr_url_prefixes entry %q contains control characters", raw)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("pr_url_prefixes entries must be non-empty http:// or https:// URL prefixes")
	}
	if len(trimmed) > maxPrefixLength {
		return "", fmt.Errorf("pr_url_prefixes entry %q is too long", trimmed)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return "", fmt.Errorf("pr_url_prefixes entry %q must be a valid http:// or https:// URL without credentials", trimmed)
	}
	if u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" {
		return "", fmt.Errorf("pr_url_prefixes entry %q must not include query parameters, fragments, or encoded path escapes", trimmed)
	}
	if hasDotSegment(u.Path) {
		return "", fmt.Errorf("pr_url_prefixes entry %q must not contain . or .. path segments", trimmed)
	}
	path := strings.TrimRight(u.EscapedPath(), "/") + "/"
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + path, nil
}

// MatchesPRURL reports whether raw is a safe HTTP(S) URL whose host and path fall under one of the
// configured custom PR/MR URL prefixes.
func (s Settings) MatchesPRURL(raw string) bool {
	prefixes := s.Prefixes()
	if len(prefixes) == 0 {
		return false
	}
	return MatchesAnyPrefix(raw, prefixes)
}

// MatchesAnyPrefix reports whether raw is a safe HTTP(S) URL matching at least one prefix in prefixes.
func MatchesAnyPrefix(raw string, prefixes []string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 2048 || len(prefixes) == 0 || hasControlChar(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || hasDotSegment(u.Path) {
		return false
	}
	// Require a non-root path so a bare host URL like "https://code.example.com/" is not accepted as a PR URL.
	if strings.Trim(u.EscapedPath(), "/") == "" {
		return false
	}
	candidate := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host) + u.EscapedPath()
	for _, p := range prefixes {
		norm, err := normalizePrefix(p)
		if err != nil {
			continue
		}
		// Match strictly at path-segment boundary: candidate must either equal prefix without trailing slash
		// (when prefix already has a non-root path) or start with the slash-terminated prefix.
		if strings.HasPrefix(candidate, norm) {
			return true
		}
		if base := strings.TrimRight(norm, "/"); candidate == base {
			return true
		}
	}
	return false
}

// FormatPrefixes renders a human-readable summary of configured prefixes.
func FormatPrefixes(prefixes []string) string {
	if len(prefixes) == 0 {
		return "none"
	}
	return strings.Join(prefixes, ", ")
}

func hasDotSegment(path string) bool {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

func hasControlChar(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
