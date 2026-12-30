package cliwire

// Profile is the non-secret summary printed by `lark-cli profile list`.
// Keep this deliberately smaller than the CLI's output: profile credentials
// and token material must never cross the manager API boundary.
type Profile struct {
	Name        string `json:"name"`
	AppID       string `json:"app_id,omitempty"`
	Brand       string `json:"brand,omitempty"`
	User        string `json:"user,omitempty"`
	TokenStatus string `json:"token_status,omitempty"`
	// Active: lark-cli's default profile (`active` in its list), the one a command without --profile uses.
	Active bool `json:"active,omitempty"`
}

// Document is the small metadata record returned by drive +inspect. The CLI
// accepts both ordinary document links and wiki links; URL is kept as the link
// the user chose while CanonicalURL is the underlying Drive document when the
// CLI supplies it.
type Document struct {
	URL          string `json:"url,omitempty"`
	CanonicalURL string `json:"canonical_url,omitempty"`
	Token        string `json:"token,omitempty"`
	Type         string `json:"type,omitempty"`
	Title        string `json:"title,omitempty"`
}
