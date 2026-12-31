package artifacts

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

const (
	artifactModePath = "path"

	artifactNetOffline  = artifactrules.CSPOffline
	artifactNetStandard = artifactrules.CSPStandard
	artifactNetOpen     = artifactrules.CSPOpen
)

// ArtifactsConfig configures public static web-page publishing on a dedicated,
// separate origin (docs/server/web-publishing.md). Empty/nil disables the feature.
type ArtifactsConfig struct {
	// PublicOrigin is the canonical origin serving published pages and pre-publish previews
	// (e.g. "https://pages.example.com"). Empty disables web publishing.
	PublicOrigin string `json:"public_origin,omitempty"`
	// AliasOrigins are optional additional host origins that also dispatch to published pages
	// (e.g. during domain migration); every entry must satisfy the same isolation checks.
	AliasOrigins []string `json:"alias_origins,omitempty"`
	// Mode selects URL layout: "path" (default, https://<origin>/s/<token>/).
	// Subdomain mode is reserved for a later phase.
	Mode string `json:"mode,omitempty"`
	// DefaultNetwork sets the default network policy for new publishes:
	// "standard" (default), "offline", or "open".
	DefaultNetwork string `json:"default_network,omitempty"`
	// StandardCDNHosts overrides the default public CDN allowlist used by network="standard".
	StandardCDNHosts []string `json:"standard_cdn_hosts,omitempty"`
	// DefaultAllowDownloads sets whether downloads are allowed by default (default false).
	DefaultAllowDownloads bool `json:"default_allow_downloads,omitempty"`
	// Banner optionally injects a subtle attribution footer banner into served HTML.
	Banner bool `json:"banner,omitempty"`
	// SecretScan enables Hub-side secret-looking-content scanning (default true).
	SecretScan *bool `json:"secret_scan,omitempty"`
	// AllowIndexing allows search-engine indexing (default false: X-Robots-Tag noindex + robots.txt Disallow: /).
	AllowIndexing bool `json:"allow_indexing,omitempty"`
	// CertFile and KeyFile are an optional TLS certificate and private key for PublicOrigin
	// (and AliasOrigins), served by public.tls_listen on matching SNI.
	CertFile string `json:"cert_file,omitempty"`
	KeyFile  string `json:"key_file,omitempty"`
	// Limits configures storage, site size, version retention, and rate limits.
	Limits ArtifactsLimitsConfig `json:"limits,omitzero"`
}

// ArtifactsLimitsConfig is the shared quota record: config JSON, owner config response and route limits.
type ArtifactsLimitsConfig = artifactapp.Limits

// artifactBundleLimits projects the effective quota config onto the pure bundle-rules Limits value object. The
// bundle rules own no defaults; this keeps the same effective() defaults the moved root functions applied.
func artifactBundleLimits(c ArtifactsLimitsConfig) artifactrules.Limits {
	e := artifactapp.EffectiveLimits(c)
	return artifactrules.NewLimits(e.MaxSiteBytes, e.MaxFileBytes, e.MaxFilesPerSite)
}

func defaultArtifactCDNHosts() []string {
	return []string{
		"https://cdnjs.cloudflare.com",
		"https://cdn.jsdelivr.net",
		"https://unpkg.com",
		"https://cdn.tailwindcss.com",
		"https://code.jquery.com",
	}
}

func normalizeArtifactCDNHost(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n;'\"\\*") {
		return "", fmt.Errorf("artifacts.standard_cdn_hosts: invalid host %q", raw)
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	orig := previeworigin.CanonicalOrigin(s, false)
	if orig == "" || !strings.HasPrefix(orig, "https://") {
		return "", fmt.Errorf("artifacts.standard_cdn_hosts: %q must be an https:// origin or bare hostname", raw)
	}
	return orig, nil
}

func (a *ArtifactsConfig) effectiveCDNHosts() ([]string, error) {
	if a == nil || len(a.StandardCDNHosts) == 0 {
		return defaultArtifactCDNHosts(), nil
	}
	out := make([]string, 0, len(a.StandardCDNHosts))
	for _, raw := range a.StandardCDNHosts {
		h, err := normalizeArtifactCDNHost(raw)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out, nil
}

func (a *ArtifactsConfig) effectiveMode() string {
	if a == nil || strings.TrimSpace(a.Mode) == "" {
		return artifactModePath
	}
	return strings.ToLower(strings.TrimSpace(a.Mode))
}

func (a *ArtifactsConfig) effectiveDefaultNetwork() string {
	if a == nil || strings.TrimSpace(a.DefaultNetwork) == "" {
		return artifactNetStandard
	}
	return strings.ToLower(strings.TrimSpace(a.DefaultNetwork))
}

func (a *ArtifactsConfig) secretScanEnabled() bool {
	if a == nil || a.SecretScan == nil {
		return true
	}
	return *a.SecretScan
}

func validArtifactNetworkLevel(level string) bool {
	switch level {
	case artifactNetOffline, artifactNetStandard, artifactNetOpen:
		return true
	default:
		return false
	}
}

// canonicalArtifactOrigin validates and normalizes an http(s)://host[:port] origin
// for web publishing. Non-loopback origins must use https://. The pure rule and its
// startup error text live in artifactrules.CanonicalArtifactOrigin.
func canonicalArtifactOrigin(raw string) (string, error) {
	return artifactrules.CanonicalArtifactOrigin(raw)
}

// checkArtifacts validates hub.json's artifacts section at startup.
// Empty/nil artifacts (or empty public_origin with no other artifacts settings) disables the feature.
func ValidateConfig(a *ArtifactsConfig, view ConfigView) error {
	if a == nil {
		return nil
	}
	hasOther := len(a.AliasOrigins) > 0 || strings.TrimSpace(a.Mode) != "" ||
		strings.TrimSpace(a.DefaultNetwork) != "" || len(a.StandardCDNHosts) > 0 ||
		a.CertFile != "" || a.KeyFile != "" || a.DefaultAllowDownloads || a.Banner || a.AllowIndexing
	if strings.TrimSpace(a.PublicOrigin) == "" {
		if hasOther {
			return errors.New("artifacts.public_origin is required when other artifacts.* settings are configured")
		}
		return nil
	}
	pubOrig, err := canonicalArtifactOrigin(a.PublicOrigin)
	if err != nil {
		return err
	}
	mode := a.effectiveMode()
	if mode != artifactModePath {
		return fmt.Errorf("artifacts.mode %q: only %q mode is supported", a.Mode, artifactModePath)
	}
	netDefault := a.effectiveDefaultNetwork()
	if !validArtifactNetworkLevel(netDefault) {
		return fmt.Errorf("artifacts.default_network %q: must be offline, standard, or open", a.DefaultNetwork)
	}
	if _, err := a.effectiveCDNHosts(); err != nil {
		return err
	}
	if (a.CertFile == "") != (a.KeyFile == "") {
		return errors.New("artifacts.cert_file and artifacts.key_file must be set together")
	}
	if a.CertFile != "" && strings.TrimSpace(view.PublicTLSListen()) == "" {
		return errors.New("artifacts.cert_file requires public.tls_listen")
	}

	pubOrigins := []struct {
		label  string
		origin string
		host   string
	}{
		{label: "artifacts.public_origin", origin: pubOrig, host: artifactrules.NormalizeOriginHost(pubOrig)},
	}
	for _, rawAlias := range a.AliasOrigins {
		ao, err := canonicalArtifactOrigin(rawAlias)
		if err != nil {
			return fmt.Errorf("artifacts.alias_origins: %w", err)
		}
		pubOrigins = append(pubOrigins, struct {
			label  string
			origin string
			host   string
		}{label: "artifacts.alias_origins", origin: ao, host: artifactrules.NormalizeOriginHost(ao)})
	}

	type protectedHost struct {
		label string
		raw   string
		host  string
	}
	var protected []protectedHost
	addProtected := func(label, raw string) {
		if h := artifactrules.NormalizeOriginHost(raw); h != "" {
			protected = append(protected, protectedHost{label: label, raw: raw, host: h})
		}
	}
	addProtected("public_url", view.PublicURL())
	for _, adv := range view.PublicAdvertise() {
		addProtected("public.advertise", adv)
	}
	for _, la := range view.PublicLinkAdvertise() {
		addProtected("public.link_advertise", la)
	}
	if strings.TrimSpace(view.SharingOrigin()) != "" {
		addProtected("sharing.public_origin", view.SharingOrigin())
	}
	if strings.TrimSpace(view.PreviewDomain()) != "" {
		addProtected("preview.domain", view.PreviewDomain())
	}
	for _, anc := range view.PreviewAllowedAncestors() {
		addProtected("preview.allowed_ancestors", anc)
	}
	if strings.TrimSpace(view.SandboxOrigin()) != "" {
		addProtected("sandbox_origin", view.SandboxOrigin())
	}

	for _, pub := range pubOrigins {
		for _, other := range protected {
			if artifactrules.HostsConflict(pub.host, other.host) {
				return fmt.Errorf("%s %q conflicts with %s %q: publishing origin must not share a host or parent/child domain (sibling subdomains are allowed)",
					pub.label, pub.origin, other.label, other.raw)
			}
		}
	}
	return nil
}

// artifactsOrigin returns the canonical artifacts.public_origin when validly configured, else "".
func (h *Service) artifactsOrigin() string {
	if h.ConfigView() == nil || h.ConfigView().Artifacts() == nil || strings.TrimSpace(h.ConfigView().Artifacts().PublicOrigin) == "" {
		return ""
	}
	if ValidateConfig(h.ConfigView().Artifacts(), h.ConfigView()) != nil {
		return ""
	}
	orig, err := canonicalArtifactOrigin(h.ConfigView().Artifacts().PublicOrigin)
	if err != nil {
		return ""
	}
	return orig
}

// localArtifactsAliasOrigins returns canonical configured artifacts.alias_origins.
func (h *Service) localArtifactsAliasOrigins() []string {
	if h.ConfigView() == nil || h.ConfigView().Artifacts() == nil || len(h.ConfigView().Artifacts().AliasOrigins) == 0 {
		return nil
	}
	var out []string
	for _, alias := range h.ConfigView().Artifacts().AliasOrigins {
		if ao, err := canonicalArtifactOrigin(alias); err == nil && ao != "" && !slices.Contains(out, ao) {
			out = append(out, ao)
		}
	}
	return out
}

func protectedHosts(view ConfigView) []string {

	var hosts []string
	add := func(raw string) {
		if h := artifactrules.NormalizeOriginHost(raw); h != "" && !slices.Contains(hosts, h) {
			hosts = append(hosts, h)
		}
	}
	add(view.PublicURL())
	for _, adv := range view.PublicAdvertise() {
		add(adv)
	}
	for _, la := range view.PublicLinkAdvertise() {
		add(la)
	}
	if strings.TrimSpace(view.SharingOrigin()) != "" {
		add(view.SharingOrigin())
	}
	if strings.TrimSpace(view.PreviewDomain()) != "" {
		add(view.PreviewDomain())
	}
	for _, anc := range view.PreviewAllowedAncestors() {
		add(anc)
	}
	if strings.TrimSpace(view.SandboxOrigin()) != "" {
		add(view.SandboxOrigin())
	}
	return hosts
}

// centerArtifactsMeta returns the primary hub's advertised publishing origins for a member hub
// that has no local artifacts.public_origin configured, rejecting any origin conflicting with
// this hub's own protected App/Admin/Share/Preview hosts.
func (h *Service) centerArtifactsMeta() (primary string, aliases []string, allowIndexing bool) {
	if !h.Mesh().IsMember() || h.ConfigView() == nil || h.ConfigView().PrivateNetworkOnly() {
		return "", nil, false
	}
	centerID := h.Mesh().CenterID()
	rec := h.Mesh().RecordOf(centerID)
	if rec == nil || rec.HubID != centerID || rec.Center != centerID || strings.TrimSpace(rec.ArtifactsOrigin) == "" {
		return "", nil, false
	}
	protected := protectedHosts(h.ConfigView())
	safeOrigin := func(raw string) string {
		orig, err := canonicalArtifactOrigin(raw)
		if err != nil || orig == "" {
			return ""
		}
		host := artifactrules.NormalizeOriginHost(orig)
		for _, other := range protected {
			if artifactrules.HostsConflict(host, other) {
				return ""
			}
		}
		return orig
	}
	primary = safeOrigin(rec.ArtifactsOrigin)
	if primary == "" {
		return "", nil, false
	}
	for _, rawAlias := range rec.ArtifactsAliasOrigins {
		if ao := safeOrigin(rawAlias); ao != "" && !slices.Contains(aliases, ao) {
			aliases = append(aliases, ao)
		}
	}
	return primary, aliases, rec.ArtifactsAllowIndexing
}

func (h *Service) artifactsAllowIndexing() bool {
	if h.artifactsOrigin() != "" {
		return h.ConfigView() != nil && h.ConfigView().Artifacts() != nil && h.ConfigView().Artifacts().AllowIndexing
	}
	_, _, allow := h.centerArtifactsMeta()
	return allow
}

func (h *Service) artifactsHostMatch(rawHost string) (canonicalOrigin string, matched bool) {
	reqHost := previeworigin.RequestHost(rawHost)
	if reqHost == "" {
		return "", false
	}
	primary := h.artifactsOrigin()
	var aliases []string
	if primary != "" {
		aliases = h.localArtifactsAliasOrigins()
	} else {
		primary, aliases, _ = h.centerArtifactsMeta()
	}
	if primary == "" {
		return "", false
	}
	if reqHost == artifactrules.NormalizeOriginHost(primary) {
		return primary, true
	}
	for _, ao := range aliases {
		if reqHost == artifactrules.NormalizeOriginHost(ao) {
			return ao, true
		}
	}
	return "", false
}

func (h *Service) artifactsSNIMatch(serverName string) bool {
	_, ok := h.artifactsHostMatch(serverName)
	return ok
}

// localArtifactAppOrigins returns this hub's configured App origins (public_url and public.advertise).
func (h *Service) localArtifactAppOrigins() []string {
	if h.ConfigView() == nil {
		return nil
	}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if s == "" {
			return
		}
		o := previeworigin.CanonicalOrigin(s, true)
		if o == "" && !strings.Contains(s, "://") {
			o = previeworigin.CanonicalOrigin("https://"+s, true)
		}
		if o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	add(h.ConfigView().PublicURL())
	for _, adv := range h.ConfigView().PublicAdvertise() {
		add(adv)
	}
	return out
}

// artifactAppOrigins returns the exact configured App origins permitted to embed
// pre-publish previews in CSP frame-ancestors (this hub's public_url/public.advertise
// plus authenticated group members' App origins that do not conflict with publishing origins).
func (h *Service) artifactAppOrigins() []string {
	out := h.localArtifactAppOrigins()
	if !h.Mesh().IsCenter() {
		return out
	}
	var pubHosts []string
	if primary := h.artifactsOrigin(); primary != "" {
		pubHosts = append(pubHosts, artifactrules.NormalizeOriginHost(primary))
		for _, ao := range h.localArtifactsAliasOrigins() {
			pubHosts = append(pubHosts, artifactrules.NormalizeOriginHost(ao))
		}
	}
	conflictsPub := func(origin string) bool {
		oh := artifactrules.NormalizeOriginHost(origin)
		if oh == "" {
			return true
		}
		for _, ph := range pubHosts {
			if artifactrules.HostsConflict(oh, ph) {
				return true
			}
		}
		return false
	}
	self := h.HubID()
	var memberOrigins []string
	for _, rec := range h.Mesh().RecordsForCenter(self) {
		candidates := rec.AppOrigins
		if len(candidates) == 0 {
			candidates = rec.Endpoints
		}
		for _, raw := range candidates {
			s := strings.TrimSpace(raw)
			if s == "" {
				continue
			}
			o := previeworigin.CanonicalOrigin(s, true)
			if o == "" && !strings.Contains(s, "://") {
				o = previeworigin.CanonicalOrigin("https://"+s, true)
			}
			if o != "" && !conflictsPub(o) && !slices.Contains(memberOrigins, o) {
				memberOrigins = append(memberOrigins, o)
			}
		}
	}
	slices.Sort(memberOrigins)
	for _, o := range memberOrigins {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

func (h *Service) artifactPreviewFrameAncestors() string {
	origins := h.artifactAppOrigins()
	if len(origins) == 0 {
		return "'none'"
	}
	return strings.Join(origins, " ")
}

func (h *Service) artifactLimits() ArtifactsLimitsConfig {
	if h.ConfigView() == nil || h.ConfigView().Artifacts() == nil {
		return artifactapp.DefaultLimits()
	}
	return artifactapp.EffectiveLimits(h.ConfigView().Artifacts().Limits)
}

// artifactStateLimits are the quotas a write to a published page's stored data checks (db.SetArtifactState).
func (h *Service) artifactStateLimits() db.ArtifactStateLimits {
	l := h.artifactLimits()
	return db.ArtifactStateLimits{
		MaxValueBytes: l.MaxStateValueBytes,
		MaxPageBytes:  l.MaxStateBytesPerPage,
		MaxPageKeys:   l.MaxStateKeysPerPage,
		MaxOwnerBytes: l.MaxStateBytesPerOwner,
		MaxHubBytes:   l.MaxStateTotalHubBytes,
	}
}

// artifactPreviewStateLimits are the quotas of a pre-publish preview's temporary data (db.SetArtifactPreviewState).
func (h *Service) artifactPreviewStateLimits() db.ArtifactStateLimits {
	l := h.artifactLimits()
	return db.ArtifactStateLimits{
		MaxValueBytes: l.MaxStateValueBytes,
		MaxPageBytes:  l.MaxPreviewStateBytes,
		MaxPageKeys:   l.MaxPreviewStateKeys,
	}
}

func (h *Service) artifactCDNHosts() []string {
	if h.ConfigView() == nil || h.ConfigView().Artifacts() == nil {
		return defaultArtifactCDNHosts()
	}
	hosts, err := h.ConfigView().Artifacts().effectiveCDNHosts()
	if err != nil {
		return defaultArtifactCDNHosts()
	}
	return hosts
}
