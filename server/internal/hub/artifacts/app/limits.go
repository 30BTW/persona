package artifactapp

type limits struct {
	MaxSiteBytes             int64 `json:"max_site_bytes,omitempty"`
	MaxFileBytes             int64 `json:"max_file_bytes,omitempty"`
	MaxFilesPerSite          int   `json:"max_files_per_site,omitempty"`
	MaxTotalHubBytes         int64 `json:"max_total_hub_bytes,omitempty"`
	MaxActivePerOwner        int   `json:"max_active_per_owner,omitempty"`
	MaxPendingDraftsPerOwner int   `json:"max_pending_drafts_per_owner,omitempty"`
	MaxVersionsPerSite       int   `json:"max_versions_per_site,omitempty"`
	RateLimitIPPerMin        int   `json:"rate_limit_ip_per_min,omitempty"`
	RateLimitTokenPerMin     int   `json:"rate_limit_token_per_min,omitempty"`

	// Page storage quotas (#26565, docs/server/web-publishing.md, "Keys and defaults").
	MaxStateValueBytes    int   `json:"max_state_value_bytes,omitempty"`
	MaxStateBytesPerPage  int64 `json:"max_state_bytes_per_page,omitempty"`
	MaxStateKeysPerPage   int   `json:"max_state_keys_per_page,omitempty"`
	MaxStateBytesPerOwner int64 `json:"max_state_bytes_per_owner,omitempty"`
	MaxStateTotalHubBytes int64 `json:"max_state_total_hub_bytes,omitempty"`
	MaxPreviewStateBytes  int64 `json:"max_preview_state_bytes,omitempty"`
	MaxPreviewStateKeys   int   `json:"max_preview_state_keys,omitempty"`
}

// DefaultLimits are the effective owner publishing quotas when the config omits a value.
func DefaultLimits() Limits {
	return limits{
		MaxSiteBytes:             50 << 20, // 50 MiB
		MaxFileBytes:             10 << 20, // 10 MiB
		MaxFilesPerSite:          1000,
		MaxTotalHubBytes:         5 << 30, // 5 GiB
		MaxActivePerOwner:        100,
		MaxPendingDraftsPerOwner: 20,
		MaxVersionsPerSite:       20,
		RateLimitIPPerMin:        120,
		RateLimitTokenPerMin:     240,
		MaxStateValueBytes:       256 << 10, // 256 KiB
		MaxStateBytesPerPage:     10 << 20,  // 10 MiB
		MaxStateKeysPerPage:      5000,
		MaxStateBytesPerOwner:    100 << 20, // 100 MiB
		MaxStateTotalHubBytes:    1 << 30,   // 1 GiB
		MaxPreviewStateBytes:     1 << 20,   // 1 MiB
		MaxPreviewStateKeys:      200,
	}
}

// EffectiveLimits fills every zero or negative configured value with its default.
func EffectiveLimits(c Limits) Limits {
	d := DefaultLimits()
	if c.MaxSiteBytes > 0 {
		d.MaxSiteBytes = c.MaxSiteBytes
	}
	if c.MaxFileBytes > 0 {
		d.MaxFileBytes = c.MaxFileBytes
	}
	if c.MaxFilesPerSite > 0 {
		d.MaxFilesPerSite = c.MaxFilesPerSite
	}
	if c.MaxTotalHubBytes > 0 {
		d.MaxTotalHubBytes = c.MaxTotalHubBytes
	}
	if c.MaxActivePerOwner > 0 {
		d.MaxActivePerOwner = c.MaxActivePerOwner
	}
	if c.MaxPendingDraftsPerOwner > 0 {
		d.MaxPendingDraftsPerOwner = c.MaxPendingDraftsPerOwner
	}
	if c.MaxVersionsPerSite > 0 {
		d.MaxVersionsPerSite = c.MaxVersionsPerSite
	}
	if c.RateLimitIPPerMin > 0 {
		d.RateLimitIPPerMin = c.RateLimitIPPerMin
	}
	if c.RateLimitTokenPerMin > 0 {
		d.RateLimitTokenPerMin = c.RateLimitTokenPerMin
	}
	if c.MaxStateValueBytes > 0 {
		d.MaxStateValueBytes = c.MaxStateValueBytes
	}
	if c.MaxStateBytesPerPage > 0 {
		d.MaxStateBytesPerPage = c.MaxStateBytesPerPage
	}
	if c.MaxStateKeysPerPage > 0 {
		d.MaxStateKeysPerPage = c.MaxStateKeysPerPage
	}
	if c.MaxStateBytesPerOwner > 0 {
		d.MaxStateBytesPerOwner = c.MaxStateBytesPerOwner
	}
	if c.MaxStateTotalHubBytes > 0 {
		d.MaxStateTotalHubBytes = c.MaxStateTotalHubBytes
	}
	if c.MaxPreviewStateBytes > 0 {
		d.MaxPreviewStateBytes = c.MaxPreviewStateBytes
	}
	if c.MaxPreviewStateKeys > 0 {
		d.MaxPreviewStateKeys = c.MaxPreviewStateKeys
	}
	return d
}
