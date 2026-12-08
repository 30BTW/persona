package hub

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The sharing site is the independent origin public share links open at (docs/server/agent-sharing.md, "Deployment
// and transport"). hub.json's sharing.public_origin wins when it is set; otherwise the owner of a single-owner hub sets
// it from the web app in one step (#26515): it is kept in Postgres (settings sharing_site), checked against the hub's
// own addresses and other public origins exactly as hub.json's is at start, and applied at once (the dispatcher reads
// it per request, managers get it in their next hand-over), with no restart.

const sharingSiteSetting = "sharing_site"

type sharingSiteRecord struct {
	Origin string    `json:"origin"`
	SetAt  time.Time `json:"set_at"`
	// SetBy is the credential that set it, for the record; never shown to other clients.
	SetBy string `json:"set_by,omitempty"`
}

// sharingSiteState holds the web-set origin, canonical, or nil.
type sharingSiteState struct {
	origin atomic.Pointer[string]
}

// firstShareEnrollStore lets the owner of a single-owner hub share from their own device on first use.
type firstShareEnrollStore interface {
	AutoEnrollFirstShareDevice(ctx context.Context, issuer, hash, defaultLabel string) (*db.OwnerFirstShareEnrollment, error)
}

func (h *Hub) firstShareEnrollStore() firstShareEnrollStore {
	s, _ := h.store.(firstShareEnrollStore)
	return s
}

// enrollOnFirstShare binds the caller's credential to the hub's sole owner (creating the owner with a default name on
// a hub that has none) when the hub has at most one owner. Hubs with two or more owners, member hubs and credentials
// that can never share are left alone: their devices still need an administrator (Hub Admin › Devices).
func (h *Hub) enrollOnFirstShare(ctx context.Context, r *http.Request, tokenHash string) bool {
	if h.isMember() {
		return false
	}
	s := h.firstShareEnrollStore()
	if s == nil || tokenHash == "" {
		return false
	}
	label := i18n.T(h.requestLang(r), "sharing.default_owner_name")
	res, err := s.AutoEnrollFirstShareDevice(ctx, h.hubID(), tokenHash, label)
	if err != nil {
		h.logf("sharing: first-share enrollment: %v", err)
		return false
	}
	if res == nil {
		return false
	}
	if res.CreatedSubject {
		h.logf("sharing: device %s shared first on this hub; it is now the owner's (audited)", res.Binding.CredentialID)
	} else {
		h.logf("sharing: device %s joined the hub's owner on its first share (audited)", res.Binding.CredentialID)
	}
	return true
}

// loadSharingSite reads the web-set sharing site at start; one that no longer passes the checks (hub.json changed
// under it) is ignored and logged, so the hub still starts.
func (h *Hub) loadSharingSite(ctx context.Context) {
	if h.store == nil {
		return
	}
	var rec sharingSiteRecord
	ok, err := h.store.Setting(ctx, sharingSiteSetting, &rec)
	if err != nil || !ok || rec.Origin == "" {
		if err != nil {
			h.logf("sharing site: %v", err)
		}
		return
	}
	origin, code := h.checkSharingSite(rec.Origin, nil)
	if code != "" {
		h.logf("sharing site %q set in the app is not used (%s); set it again in Settings", rec.Origin, code)
		return
	}
	h.shareSite.origin.Store(&origin)
}

// configuredSharingOrigin is the raw sharing origin in force: hub.json's, else the one set in the app.
func (h *Hub) configuredSharingOrigin() (raw, source string) {
	if h.cfg != nil && h.cfg.Sharing != nil && strings.TrimSpace(h.cfg.Sharing.PublicOrigin) != "" {
		return h.cfg.Sharing.PublicOrigin, "config"
	}
	if p := h.shareSite.origin.Load(); p != nil && *p != "" {
		return *p, "settings"
	}
	return "", ""
}

// appOrigins are the origins this hub's app answers at as far as its configuration says, plus the one this request
// came through: a sharing site there would take the app's own address over.
func (h *Hub) appOrigins(r *http.Request) []string {
	var raws []string
	if h.cfg != nil {
		raws = append(raws, h.cfg.PublicURL)
		raws = append(raws, h.cfg.Public.Advertise...)
		raws = append(raws, h.cfg.Public.LinkAdvertise...)
		if host, port, ok := strings.Cut(strings.TrimSpace(h.cfg.Public.TLSListen), ":"); ok && host != "" && port != "" {
			raws = append(raws, "https://"+h.cfg.Public.TLSListen)
		}
	}
	if r != nil {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		if r.Host != "" {
			raws = append(raws, scheme+"://"+r.Host)
		}
		if o := r.Header.Get("Origin"); o != "" {
			raws = append(raws, o)
		}
	}
	var out []string
	for _, raw := range raws {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		if o := canonicalShareOrigin(u.Scheme + "://" + u.Host); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// normalizeSharingSite accepts what a person types: surrounding spaces, a missing scheme (https) and one trailing
// slash; the result is then held to canonicalShareOrigin.
func normalizeSharingSite(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	if u, err := url.Parse(raw); err == nil && u.Path == "/" && u.RawQuery == "" && u.Fragment == "" {
		raw = strings.TrimSuffix(raw, "/")
	}
	return raw
}

// checkSharingSite returns the canonical origin, or a code saying why raw can't be the sharing site: not an origin,
// one of the app's own, or refused by the checks hub.json's sharing.public_origin goes through at start (private
// network mode, published pages, previews, the sandbox origin).
func (h *Hub) checkSharingSite(raw string, r *http.Request) (string, string) {
	origin := canonicalShareOrigin(normalizeSharingSite(raw))
	if origin == "" {
		return "", "site_invalid"
	}
	for _, app := range h.appOrigins(r) {
		if app == origin {
			return "", "site_same_as_app"
		}
	}
	if h.cfg == nil {
		return origin, ""
	}
	c := *h.cfg
	c.Sharing = &SharingConfig{PublicOrigin: origin}
	if h.cfg.Sharing != nil {
		c.Sharing.IngressKey = h.cfg.Sharing.IngressKey
	}
	if c.checkPrivateNetworkOnly() != nil {
		return "", "site_private_network"
	}
	if c.checkArtifacts() != nil || c.checkPreview() != nil || c.checkSandboxOrigin() != nil {
		return "", "site_conflict"
	}
	return origin, ""
}

type sharingSiteView struct {
	// Origin is the sharing site in force, canonical; empty when none is.
	Origin string `json:"origin"`
	// Source: "config" (hub.json, changed there), "settings" (set in the app) or "".
	Source string `json:"source"`
	// Ready: links can be created (an origin is in force and the public viewer is installed; without the viewer an
	// origin is set but not ready).
	Ready bool `json:"ready"`
	// HTTP: links travel without encryption; the app shows the warning before creating one.
	HTTP bool `json:"http"`
	// CanEdit: this caller may change it now. Reason says why not when false: "config", "private_network",
	// "member_hub", "needs_admin" or "unavailable".
	CanEdit bool   `json:"can_edit"`
	Reason  string `json:"reason,omitempty"`
}

// sharingSiteEditor reports whether the caller may set the sharing site: on a primary hub with at most one owner,
// an ordinary full credential that is (or, with enroll, becomes) the owner's. Anything else is an administrator's
// job, as before.
func (h *Hub) sharingSiteEditor(ctx context.Context, r *http.Request, enroll bool) (bool, string) {
	if h.isMember() {
		return false, "member_hub"
	}
	if h.cfg != nil && h.cfg.Security.PrivateNetworkOnly {
		return false, "private_network"
	}
	if _, source := h.configuredSharingOrigin(); source == "config" {
		return false, "config"
	}
	p := principalOf(r.Context())
	if p.Role != roleFull {
		return false, "needs_admin"
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false, "needs_admin"
	}
	hash := hashToken(strings.TrimPrefix(auth, "Bearer "))
	owners := h.ownerAuthStore()
	fence := h.singleOwnerClaimStore()
	if owners == nil || fence == nil {
		return false, "unavailable"
	}
	subjects, err := owners.OwnerSubjects(ctx, h.hubID())
	if err != nil {
		return false, "unavailable"
	}
	if len(subjects) > 1 {
		return false, "needs_admin"
	}
	binding, release, err := owners.AdmitOwner(ctx, h.hubID(), hash)
	if err != nil && enroll && h.enrollOnFirstShare(ctx, r, hash) {
		binding, release, err = owners.AdmitOwner(ctx, h.hubID(), hash)
	}
	if err != nil {
		if errors.Is(err, db.ErrOwnerAdmission) && !enroll && firstShareEligible(r) {
			// Not the owner's yet, but its first share or this change makes it so (the write decides, under locks).
			return true, ""
		}
		return false, "needs_admin"
	}
	defer release()
	sole, err := fence.IsSoleOwnerSubject(ctx, h.hubID(), *binding.Subject)
	if err != nil || !sole {
		return false, "needs_admin"
	}
	return true, ""
}

// firstShareEligible is a read-only guess for a caller not yet bound on a hub with at most one owner: an ordinary
// full device credential would be enrolled by its first share.
func firstShareEligible(r *http.Request) bool {
	p := principalOf(r.Context())
	return p.ID != "" && db.OrdinaryOwnerCredential(p.Role, p.Kind)
}

func (h *Hub) sharingSiteView(ctx context.Context, r *http.Request) sharingSiteView {
	raw, source := h.configuredSharingOrigin()
	origin := h.sharingOrigin()
	v := sharingSiteView{Origin: origin, Source: source}
	if origin == "" && raw != "" {
		v.Origin = canonicalShareOrigin(raw)
	}
	v.Ready = origin != "" && h.publicShareBuildExists()
	v.HTTP = strings.HasPrefix(v.Origin, "http://")
	v.CanEdit, v.Reason = h.sharingSiteEditor(ctx, r, false)
	return v
}

func (h *Hub) sharingSiteRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/sharing/site", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		writeJSON(w, h.sharingSiteView(ctx, r))
	})
	api.HandleFunc("PUT /api/v1/sharing/site", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Origin string `json:"origin"`
		}
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		if ok, reason := h.sharingSiteEditor(ctx, r, true); !ok {
			status := http.StatusForbidden
			if reason == "unavailable" {
				status = http.StatusServiceUnavailable
			}
			writeErrCode(w, status, "site_"+reason, i18n.Err("sharing.site_"+reason))
			return
		}
		origin := ""
		if strings.TrimSpace(in.Origin) != "" {
			var code string
			if origin, code = h.checkSharingSite(in.Origin, r); code != "" {
				writeErrCode(w, http.StatusBadRequest, code, i18n.Err("sharing."+code))
				return
			}
		}
		rec := sharingSiteRecord{Origin: origin, SetAt: time.Now().UTC(), SetBy: principalOf(r.Context()).ID}
		if err := h.store.PutSetting(ctx, sharingSiteSetting, rec); err != nil {
			h.logf("sharing site: save: %v", err)
			writeErr(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if origin == "" {
			h.shareSite.origin.Store(nil)
			h.logf("sharing site cleared in the app")
		} else {
			h.shareSite.origin.Store(&origin)
			h.logf("sharing site set in the app: %s", origin)
		}
		// Managers create links with the origin they were handed: hand it over now, not at the next restart.
		h.devicesConfigChanged()
		writeJSON(w, h.sharingSiteView(ctx, r))
	})
}
