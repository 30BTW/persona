package hub

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/publicpage"
)

// Page storage and owner sign-in on the publishing origin (#26565; docs/server/web-publishing.md "Page storage").
//
// Under every published page's base path the hub answers a few platform routes the page runtime calls:
//
//	GET  /s/<token>/__persona/login?return_to=   302 to the owner's Persona web app (/artifacts/sign-in)
//	GET  /s/<token>/__persona/claim?c=<code>     consumes a one-time code, sets the owner cookie, 303 back
//	POST /s/<token>/__persona/logout             ends this browser's owner session
//	     /s/<token>/__state/...                  the page's stored data (also under /p/<preview_token>/)
//
// The owner cookie is host-only and HttpOnly; the HTML is the same for the owner and for visitors, and the page asks
// __state/_session who it is talking to. Every __state request and the logout carry X-Persona-State: 1, and every
// write's Origin must be the publishing origin, so another site cannot send a request with the owner's cookie.

const (
	artifactOwnerCookie       = "__Host-persona_owner" // HTTPS publishing origins
	artifactOwnerDevCookie    = "persona_owner_dev"    // plain-HTTP loopback publishing origins in development
	artifactOwnerSessionTTL   = 30 * 24 * time.Hour
	artifactOwnerRenewAfter   = time.Hour
	artifactOwnerClaimTTL     = 60 * time.Second
	artifactStateHeader       = "X-Persona-State"
	hdrArtifactServedOrigin   = "X-Persona-Artifact-Origin"     // the publishing origin an entry hub received a request on
	hdrArtifactAppOrigin      = "X-Persona-Artifact-App-Origin" // the entry hub's web app origin, for the sign-in redirect
	artifactStateMaxBody      = 300 << 10
	artifactStateBatchMax     = 50
	artifactStateListDefault  = 100
	artifactStateListMax      = 200
	artifactStateValuesMax    = 50
	artifactStateValuesBytes  = 512 << 10
	artifactStateMaxActive    = 64
	artifactStateBucketsLimit = 8192

	// The guest-append scope's own caps (#27556; docs/server/web-publishing.md "Guest entries"): an entry's compacted
	// JSON, an append's request body, and a page's entries and their bytes. Guest bytes also count toward the owner's
	// and the hub's totals (artifacts.limits.max_state_bytes_per_owner, max_state_total_hub_bytes).
	artifactGuestAppendMaxValue = 4 << 10
	artifactGuestAppendMaxBody  = 16 << 10
	artifactGuestAppendMaxKeys  = 1000
	artifactGuestAppendMaxBytes = 1 << 20
)

// isArtifactPlatformPath reports whether rel, the path after a page's /s/<token>/ or /p/<token>/, is one of the
// hub's own routes rather than a file of the page. cleanArtifactRelPath refuses these names in uploads.
func isArtifactPlatformPath(rel string) bool {
	return strings.HasPrefix(rel, "__state/") || strings.HasPrefix(rel, "__persona/")
}

// artifactPublishingMethodAllowed is the publishing origin's method rule: GET and HEAD everywhere, PUT, POST and DELETE
// only for a page's __state routes and the owner's sign-out.
func artifactPublishingMethodAllowed(method, rel string, isPreview bool) bool {
	switch method {
	case http.MethodGet, http.MethodHead:
		return true
	case http.MethodPut, http.MethodPost, http.MethodDelete:
		return strings.HasPrefix(rel, "__state/") || (!isPreview && rel == "__persona/logout")
	}
	return false
}

// artifactPublishingWriteRoute is the dispatcher's first look at a PUT, POST or DELETE on the publishing origin: a page's
// __state route or sign-out (artifactPublishingMethodAllowed decides exactly once the token is parsed).
func artifactPublishingWriteRoute(r *http.Request) bool {
	for _, mount := range []string{"/s/", "/p/"} {
		if rest, ok := strings.CutPrefix(r.URL.Path, mount); ok {
			_, rel, _ := strings.Cut(rest, "/")
			return artifactPublishingMethodAllowed(r.Method, rel, mount == "/p/")
		}
	}
	return false
}

func artifactOwnerCookieName(origin string) string {
	if strings.HasPrefix(origin, "http://") {
		return artifactOwnerDevCookie
	}
	return artifactOwnerCookie
}

// onlyArtifactOwnerCookie keeps exactly the owner cookie for the publishing origin and drops every other cookie, so a
// page's own cookies never reach the hub.
func onlyArtifactOwnerCookie(hdr http.Header, origin string) {
	name := artifactOwnerCookieName(origin)
	r := &http.Request{Header: http.Header{"Cookie": hdr.Values("Cookie")}}
	var kept []string
	for _, c := range r.CookiesNamed(name) {
		kept = append(kept, (&http.Cookie{Name: c.Name, Value: c.Value}).String())
	}
	hdr.Del("Cookie")
	if len(kept) > 0 {
		hdr.Set("Cookie", strings.Join(kept, "; "))
	}
}

// --- Rate limits ---------------------------------------------------------------------------------------------------

type artifactRate struct{ perMin, burst float64 }

// The page storage limits (docs/server/web-publishing.md "Rate limits"), separate from page opens (artifactIngress).
var (
	artifactRateAnonIP   = artifactRate{perMin: 60, burst: 30}
	artifactRateAnonPage = artifactRate{perMin: 300, burst: 100}
	artifactRateOwner    = artifactRate{perMin: 120, burst: 40}
	artifactRateAuthIP   = artifactRate{perMin: 20, burst: 10}
	artifactRatePreview  = artifactRate{perMin: 60, burst: 20}
	// artifactRateGuestAppend bounds appends per client address (IPv6 per /64) per page, on top of the limits above.
	artifactRateGuestAppend = artifactRate{perMin: 10, burst: 5}
)

type artifactRateKey struct {
	key  string
	rate artifactRate
}

// artifactStateLimiter is the token-bucket limiter of the publishing origin's platform routes.
type artifactStateLimiter struct {
	mu      sync.Mutex
	buckets map[string]artifactBucket
	active  int
}

// enter bounds concurrent platform requests; release when done.
func (l *artifactStateLimiter) enter() (func(), bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active >= artifactStateMaxActive {
		return nil, false
	}
	l.active++
	return func() {
		l.mu.Lock()
		l.active--
		l.mu.Unlock()
	}, true
}

// take spends one request from every bucket, or from none: it returns how long to wait when one is empty.
func (l *artifactStateLimiter) take(now time.Time, keys ...artifactRateKey) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]artifactBucket{}
	}
	if len(l.buckets) >= artifactStateBucketsLimit {
		for k, b := range l.buckets {
			if now.Sub(b.timeSeen) > 5*time.Minute {
				delete(l.buckets, k)
			}
		}
	}
	next := make([]artifactBucket, len(keys))
	for i, k := range keys {
		rate := k.rate.perMin / 60
		b, ok := l.buckets[k.key]
		if !ok {
			b = artifactBucket{credit: k.rate.burst, at: now}
		}
		b.credit = min(k.rate.burst, b.credit+now.Sub(b.at).Seconds()*rate)
		b.at, b.timeSeen = now, now
		if b.credit < 1 {
			l.buckets[k.key] = b
			return time.Duration(math.Ceil((1-b.credit)/rate)) * time.Second, false
		}
		b.credit--
		next[i] = b
	}
	if len(l.buckets)+len(keys) > artifactStateBucketsLimit {
		for k := range l.buckets { // still full of live buckets: start over rather than grow without bound
			delete(l.buckets, k)
			if len(l.buckets)+len(keys) <= artifactStateBucketsLimit {
				break
			}
		}
	}
	for i, k := range keys {
		l.buckets[k.key] = next[i]
	}
	return 0, true
}

// --- Responses ------------------------------------------------------------------------------------------------------

func artifactStateHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("X-Robots-Tag", "noindex, noarchive, nofollow")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("Content-Type", "application/json; charset=utf-8")
}

func writeArtifactStateJSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	artifactStateHeaders(w)
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// The page storage error codes (docs/server/web-publishing.md "Page storage"). Their words never name a hub.
var artifactStateErrKeys = map[string]string{
	"OWNER_REQUIRED":  "artifacts.state_owner_required",
	"STATE_LOCKED":    "artifacts.state_locked",
	"CONFLICT":        "artifacts.state_conflict",
	"QUOTA_EXCEEDED":  "artifacts.state_quota_exceeded",
	"VALUE_TOO_LARGE": "artifacts.state_value_too_large",
	"INVALID_KEY":     "artifacts.state_invalid_key",
	"INVALID_VALUE":   "artifacts.state_invalid_value",
	"RATE_LIMITED":    "artifacts.state_rate_limited",
	"NOT_FOUND":       "artifacts.state_not_found",
	"UNAVAILABLE":     "artifacts.state_unavailable",
	"FORBIDDEN":       "artifacts.state_forbidden",
	// The guest-append scope (#27556): a set or edit of an entry, and an append to a page that does not take them.
	"APPEND_ONLY":           "artifacts.state_append_only",
	"GUEST_APPEND_DISABLED": "artifacts.state_guest_append_disabled",
}

func (h *Hub) artifactStateErr(w http.ResponseWriter, r *http.Request, status int, code string, extra map[string]any) {
	body := map[string]any{"code": code, "error": i18n.T(h.requestLang(r), artifactStateErrKeys[code])}
	for k, v := range extra {
		body[k] = v
	}
	writeArtifactStateJSON(w, r, status, body)
}

func (h *Hub) artifactStateRateLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	secs := max(1, int(wait.Round(time.Second)/time.Second))
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	h.artifactStateErr(w, r, http.StatusTooManyRequests, "RATE_LIMITED", map[string]any{"retry_after": secs})
}

// artifactStateUnavailable is the answer when the page's storage cannot be reached right now (also on an entry hub
// that cannot reach the center): 503, so the page retries instead of treating the page as gone.
func (h *Hub) artifactStateUnavailable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Retry-After", "5")
	h.artifactStateErr(w, r, http.StatusServiceUnavailable, "UNAVAILABLE", nil)
}

func (h *Hub) writeArtifactStateErr(w http.ResponseWriter, r *http.Request, err error, page bool) {
	var conflict *db.ArtifactStateConflictError
	switch {
	case errors.As(err, &conflict):
		var cur any
		if conflict.Current != nil {
			cur = artifactStateItemOf(*conflict.Current, !page)
		}
		h.artifactStateErr(w, r, http.StatusConflict, "CONFLICT", map[string]any{"current": cur})
	case errors.Is(err, db.ErrArtifactNotFound):
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
	case errors.Is(err, db.ErrArtifactStateLocked):
		h.artifactStateErr(w, r, http.StatusForbidden, "STATE_LOCKED", nil)
	case errors.Is(err, db.ErrArtifactStateQuotaExceeded):
		h.artifactStateErr(w, r, http.StatusConflict, "QUOTA_EXCEEDED", nil)
	case errors.Is(err, db.ErrArtifactStateValueTooLarge):
		h.artifactStateErr(w, r, http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE", nil)
	case errors.Is(err, db.ErrArtifactStateInvalidKey), errors.Is(err, db.ErrArtifactStateInvalidScope):
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
	case errors.Is(err, db.ErrArtifactStateInvalidValue):
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
	case errors.Is(err, db.ErrArtifactStateAppendOnly):
		h.artifactStateErr(w, r, http.StatusForbidden, "APPEND_ONLY", nil)
	case errors.Is(err, db.ErrArtifactGuestAppendDisabled):
		h.artifactStateErr(w, r, http.StatusForbidden, "GUEST_APPEND_DISABLED", nil)
	default:
		h.artifactStateUnavailable(w, r)
	}
}

// artifactStateItemDTO is one stored value as the page and the owner's apps see it; updated_by only for the owner.
// A guest-append entry also says who added it (by: "owner" or "guest"), which a page cannot forge.
type artifactStateItemDTO struct {
	Key       string          `json:"key"`
	Scope     string          `json:"scope"`
	Value     json.RawMessage `json:"value,omitempty"`
	Rev       int64           `json:"rev"`
	Bytes     int             `json:"bytes"`
	UpdatedAt time.Time       `json:"updated_at"`
	UpdatedBy string          `json:"updated_by,omitempty"`
	By        string          `json:"by,omitempty"`
}

func artifactStateItemOf(it db.ArtifactStateItem, withWriter bool) artifactStateItemDTO {
	dto := artifactStateItemDTO{Key: it.Key, Scope: it.Scope, Value: it.Value, Rev: it.Revision, Bytes: it.Bytes, UpdatedAt: it.UpdatedAt.UTC()}
	if withWriter {
		dto.UpdatedBy = it.UpdatedBy
	}
	if it.Scope == db.ArtifactStateGuestAppend {
		dto.By = "owner"
		if it.UpdatedBy == db.ArtifactStateByGuest {
			dto.By = "guest"
		}
	}
	return dto
}

type artifactStateListDTO struct {
	Items      []artifactStateItemDTO `json:"items"`
	NextCursor *string                `json:"next_cursor"`
}

func artifactStateListOf(page db.ArtifactStateListPage, withWriter bool) artifactStateListDTO {
	out := artifactStateListDTO{Items: make([]artifactStateItemDTO, 0, len(page.Items))}
	for _, it := range page.Items {
		out.Items = append(out.Items, artifactStateItemOf(it, withWriter))
	}
	if page.NextCursor != "" {
		c := base64.RawURLEncoding.EncodeToString([]byte(page.NextCursor))
		out.NextCursor = &c
	}
	return out
}

// parseArtifactStateList reads prefix, limit, cursor and include_values: 100 items by default and at most 200, or at
// most 50 items and 512 KiB of values when values are included.
func parseArtifactStateList(q url.Values) (db.ArtifactStateListOptions, bool) {
	opts := db.ArtifactStateListOptions{Prefix: q.Get("prefix"), Limit: artifactStateListDefault}
	switch q.Get("include_values") {
	case "", "0", "false":
	case "1", "true":
		opts.IncludeValues = true
	default:
		return opts, false
	}
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			return opts, false
		}
		opts.Limit = n
	}
	opts.Limit = min(opts.Limit, artifactStateListMax)
	if opts.IncludeValues {
		opts.Limit = min(opts.Limit, artifactStateValuesMax)
		opts.MaxValueBytes = artifactStateValuesBytes
	}
	if raw := q.Get("cursor"); raw != "" {
		key, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || !db.ValidArtifactStateKey(string(key)) {
			return opts, false
		}
		opts.Cursor = string(key)
	}
	return opts, db.ValidArtifactStatePrefix(opts.Prefix)
}

// parseArtifactIfMatch reads an optional If-Match: "<rev>" (or a bare number); 0 means "only if absent".
func parseArtifactIfMatch(r *http.Request) (*int64, bool) {
	raw := strings.TrimSpace(r.Header.Get("If-Match"))
	if raw == "" {
		return nil, true
	}
	raw = strings.TrimPrefix(raw, "W/")
	raw = strings.TrimSuffix(strings.TrimPrefix(raw, `"`), `"`)
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return nil, false
	}
	return &n, true
}

func artifactStateKeyParam(r *http.Request) (string, bool) {
	vals := r.URL.Query()["key"]
	if len(vals) != 1 || !db.ValidArtifactStateKey(vals[0]) {
		return "", false
	}
	return vals[0], true
}

// --- Who is asking ----------------------------------------------------------------------------------------------------

const (
	artifactModeOwner   = "owner"
	artifactModeVisitor = "visitor"
	artifactModePreview = "preview"
)

// artifactStateCaller is who a platform request speaks for: the page's owner (a live owner session for the page's
// owner), a visitor, or the owner previewing a draft (only the preview's temporary data).
type artifactStateCaller struct {
	mode        string
	art         db.PublishedArtifact // published pages
	previewHash string               // previews
}

func (c artifactStateCaller) canWriteMine() bool {
	return c.mode == artifactModePreview || (c.mode == artifactModeOwner && !c.art.OwnerStateLocked)
}

func (c artifactStateCaller) canWritePublic() bool { return c.canWriteMine() }

// canAppend is whether the caller may add a guest-append entry: anyone on a published page whose owner turned the
// scope on and did not make its data read-only, and the owner in a preview (its temporary data).
func (c artifactStateCaller) canAppend() bool {
	return c.mode == artifactModePreview || (c.art.GuestAppendEnabled && !c.art.OwnerStateLocked)
}

func (c artifactStateCaller) canRead(scope string) bool {
	return scope != db.ArtifactStateMine || c.mode != artifactModeVisitor
}

// artifactServedOrigin is the publishing origin the request arrived on: the one this hub matched, or the one the
// entry hub that passed the request on received it on.
func (h *Hub) artifactServedOrigin(r *http.Request) string {
	if o, _ := r.Context().Value(artifactServedOriginKey{}).(string); o != "" {
		return o
	}
	if _, forwarded := forwardedOf(r); forwarded {
		if o, err := canonicalArtifactOrigin(r.Header.Get(hdrArtifactServedOrigin)); err == nil && o != "" {
			return o
		}
	}
	return h.artifactsOrigin()
}

// artifactWriteOriginOK is the CSRF check of every write: its Origin is the publishing origin the request came to,
// or this hub's publishing origin or one of its aliases. The Host is not used: an entry hub rewrites it.
func (h *Hub) artifactWriteOriginOK(r *http.Request, served string) bool {
	raw := r.Header.Get("Origin")
	if raw == "" || raw == "null" || len(r.Header.Values("Origin")) != 1 {
		return false
	}
	o, err := canonicalArtifactOrigin(raw)
	if err != nil || o == "" {
		return false
	}
	if o == served || o == h.artifactsOrigin() {
		return true
	}
	for _, alias := range h.localArtifactsAliasOrigins() {
		if o == alias {
			return true
		}
	}
	return false
}

// artifactOwnerSID is the owner cookie's session id, when the request carries exactly one well-formed one.
func artifactOwnerSID(r *http.Request, origin string) string {
	cookies := r.CookiesNamed(artifactOwnerCookieName(origin))
	if len(cookies) != 1 || !isWellFormedArtifactToken(cookies[0].Value) {
		return ""
	}
	return cookies[0].Value
}

func setArtifactOwnerCookie(w http.ResponseWriter, origin, sid string, maxAge time.Duration) {
	c := &http.Cookie{
		Name:     artifactOwnerCookieName(origin),
		Value:    sid,
		Path:     "/",
		HttpOnly: true,
		Secure:   !strings.HasPrefix(origin, "http://"),
		SameSite: http.SameSiteLaxMode,
	}
	if maxAge > 0 {
		c.MaxAge = int(maxAge / time.Second)
		c.Expires = time.Now().Add(maxAge).UTC()
	} else {
		c.MaxAge = -1
		c.Value = ""
	}
	http.SetCookie(w, c)
}

func (h *Hub) artifactAnonymousKeys(r *http.Request, tokenHash string) []artifactRateKey {
	return []artifactRateKey{
		{key: "anon:ip:" + shareSourceKey(r.RemoteAddr), rate: artifactRateAnonIP},
		{key: "anon:page:" + tokenHash, rate: artifactRateAnonPage},
	}
}

// resolveArtifactStateCaller finds the page (an online published page, or a live preview) and who is asking, spending
// the matching rate limits. It writes the response and returns false when the request goes no further.
func (h *Hub) resolveArtifactStateCaller(w http.ResponseWriter, r *http.Request, s *db.DB, isPreview bool, tokenHash string, now time.Time) (artifactStateCaller, bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	if isPreview {
		if wait, ok := h.artifacts.state.take(now, artifactRateKey{key: "preview:" + tokenHash, rate: artifactRatePreview}); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactStateCaller{}, false
		}
		_, _, _, _, found, err := s.ResolveArtifactPreview(ctx, tokenHash, now)
		if err != nil {
			h.artifactStateUnavailable(w, r)
			return artifactStateCaller{}, false
		}
		if !found {
			h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
			return artifactStateCaller{}, false
		}
		return artifactStateCaller{mode: artifactModePreview, previewHash: tokenHash}, true
	}

	origin := h.artifactServedOrigin(r)
	sid := artifactOwnerSID(r, origin)
	charged := false
	if sid != "" {
		if wait, ok := h.artifacts.state.take(now, artifactRateKey{key: "owner:" + hashToken(sid), rate: artifactRateOwner}); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactStateCaller{}, false
		}
	} else {
		if wait, ok := h.artifacts.state.take(now, h.artifactAnonymousKeys(r, tokenHash)...); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactStateCaller{}, false
		}
		charged = true
	}
	art, err := s.GetArtifactByTokenHash(ctx, tokenHash)
	if errors.Is(err, db.ErrArtifactNotFound) || (err == nil && !artifactOnline(art, now)) {
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
		return artifactStateCaller{}, false
	}
	if err != nil {
		h.artifactStateUnavailable(w, r)
		return artifactStateCaller{}, false
	}
	caller := artifactStateCaller{mode: artifactModeVisitor, art: art}
	if sid == "" {
		return caller, true
	}
	sess, renewed, err := s.LookupArtifactOwnerSession(ctx, hashToken(sid), artifactOwnerSessionTTL, artifactOwnerRenewAfter, now)
	switch {
	case err == nil && sess.Issuer == art.Issuer && sess.OwnerSubject == art.OwnerSubject:
		caller.mode = artifactModeOwner
		if renewed {
			setArtifactOwnerCookie(w, origin, sid, artifactOwnerSessionTTL)
		}
		return caller, true
	case err == nil: // a live session, but not of this page's owner
	case errors.Is(err, db.ErrArtifactOwnerSessionInvalid):
		setArtifactOwnerCookie(w, origin, "", 0) // ended or unknown: stop sending it
	default:
		h.artifactStateUnavailable(w, r)
		return artifactStateCaller{}, false
	}
	if !charged {
		if wait, ok := h.artifacts.state.take(now, h.artifactAnonymousKeys(r, tokenHash)...); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return artifactStateCaller{}, false
		}
	}
	return caller, true
}

func artifactOnline(art db.PublishedArtifact, now time.Time) bool {
	return art.Status == "active" && (art.ExpiresAt == nil || art.ExpiresAt.After(now))
}

// --- Routes ---------------------------------------------------------------------------------------------------------

// serveArtifactPlatform answers a page's platform route on the center (rel starts with __state/ or __persona/).
func (h *Hub) serveArtifactPlatform(w http.ResponseWriter, r *http.Request, isPreview bool, token, rel string) {
	if !artifactPublishingMethodAllowed(r.Method, rel, isPreview) {
		artifactNotFound(w, r)
		return
	}
	release, ok := h.artifacts.state.enter()
	if !ok {
		w.Header().Set("Retry-After", "1")
		h.artifactStateErr(w, r, http.StatusTooManyRequests, "RATE_LIMITED", map[string]any{"retry_after": 1})
		return
	}
	defer release()
	now := time.Now().UTC()
	if action, ok := strings.CutPrefix(rel, "__persona/"); ok {
		if isPreview {
			artifactNotFound(w, r)
			return
		}
		h.serveArtifactOwnerAuth(w, r, token, action, now)
		return
	}
	h.serveArtifactState(w, r, isPreview, hashToken(token), strings.TrimPrefix(rel, "__state/"), now)
}

func (h *Hub) serveArtifactState(w http.ResponseWriter, r *http.Request, isPreview bool, tokenHash, route string, now time.Time) {
	if r.Header.Get(artifactStateHeader) != "1" {
		h.artifactStateErr(w, r, http.StatusForbidden, "FORBIDDEN", nil)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !h.artifactWriteOriginOK(r, h.artifactServedOrigin(r)) {
		h.artifactStateErr(w, r, http.StatusForbidden, "FORBIDDEN", nil)
		return
	}
	scope, op, _ := strings.Cut(route, "/")
	if route == "_session" || route == "_quota" {
		scope, op = "", route
	}
	allowed := map[string]bool{"_session": r.Method == http.MethodGet || r.Method == http.MethodHead,
		"_quota": r.Method == http.MethodGet || r.Method == http.MethodHead,
		"list":   r.Method == http.MethodGet || r.Method == http.MethodHead, "batch-get": r.Method == http.MethodPost,
		"item": r.Method != http.MethodPost, "append": r.Method == http.MethodPost && scope == db.ArtifactStateGuestAppend}
	if !allowed[op] || (scope == "") != (op == "_session" || op == "_quota") || strings.Contains(op, "/") {
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
		return
	}
	if h.artifacts.paused.Load() {
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
		return
	}
	s, ok := h.artifactStore()
	if !ok {
		h.artifactStateUnavailable(w, r)
		return
	}
	caller, ok := h.resolveArtifactStateCaller(w, r, s, isPreview, tokenHash, now)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	switch op {
	case "_session":
		writeArtifactStateJSON(w, r, http.StatusOK, map[string]any{
			"mode": caller.mode, "canWriteMine": caller.canWriteMine(), "canWritePublic": caller.canWritePublic(),
			"canAppend": caller.canAppend(),
		})
		return
	case "_quota":
		h.serveArtifactStateQuota(ctx, w, r, s, caller, now)
		return
	}
	if !db.ValidArtifactStateScope(scope) {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
		return
	}
	if scope == db.ArtifactStateGuestAppend && r.Method == http.MethodPut {
		h.artifactStateErr(w, r, http.StatusForbidden, "APPEND_ONLY", nil) // entries are added (append), never set
		return
	}
	write := r.Method == http.MethodPut || r.Method == http.MethodDelete
	if (write && caller.mode == artifactModeVisitor) || !caller.canRead(scope) {
		h.artifactStateErr(w, r, http.StatusUnauthorized, "OWNER_REQUIRED", nil)
		return
	}
	switch op {
	case "append":
		h.serveArtifactStateAppend(ctx, w, r, s, caller, now)
	case "list":
		opts, ok := parseArtifactStateList(r.URL.Query())
		if !ok {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
			return
		}
		var page db.ArtifactStateListPage
		var err error
		if caller.mode == artifactModePreview {
			page, err = s.ListArtifactPreviewState(ctx, caller.previewHash, scope, opts, now)
		} else {
			page, err = s.ListArtifactState(ctx, caller.art.Issuer, caller.art.OwnerSubject, caller.art.ArtifactID, scope, opts)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		writeArtifactStateJSON(w, r, http.StatusOK, artifactStateListOf(page, false))
	case "batch-get":
		var in struct {
			Keys []string `json:"keys"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10)).Decode(&in); err != nil || len(in.Keys) > artifactStateBatchMax {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
			return
		}
		var items map[string]db.ArtifactStateItem
		var err error
		if caller.mode == artifactModePreview {
			items, err = s.GetArtifactPreviewStateMany(ctx, caller.previewHash, scope, in.Keys, now)
		} else {
			items, err = s.GetArtifactStateMany(ctx, caller.art.Issuer, caller.art.OwnerSubject, caller.art.ArtifactID, scope, in.Keys)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		out := make(map[string]artifactStateItemDTO, len(items))
		for k, it := range items {
			out[k] = artifactStateItemOf(it, false)
		}
		writeArtifactStateJSON(w, r, http.StatusOK, map[string]any{"items": out})
	case "item":
		h.serveArtifactStateItem(ctx, w, r, s, caller, scope, now)
	}
}

func (h *Hub) serveArtifactStateQuota(ctx context.Context, w http.ResponseWriter, r *http.Request, s *db.DB, caller artifactStateCaller, now time.Time) {
	if caller.mode == artifactModeVisitor {
		h.artifactStateErr(w, r, http.StatusUnauthorized, "OWNER_REQUIRED", nil)
		return
	}
	limits := h.artifactStateLimits()
	var usage db.ArtifactStateUsage
	var err error
	if caller.mode == artifactModePreview {
		limits = h.artifactPreviewStateLimits()
		usage, err = s.ArtifactPreviewStateUsage(ctx, caller.previewHash, now)
	} else {
		usage, err = s.ArtifactStateUsageFor(ctx, caller.art.Issuer, caller.art.OwnerSubject, caller.art.ArtifactID)
	}
	if err != nil {
		h.writeArtifactStateErr(w, r, err, true)
		return
	}
	writeArtifactStateJSON(w, r, http.StatusOK, map[string]any{
		"used_bytes": usage.Bytes(), "max_bytes": limits.MaxPageBytes,
		"used_keys": usage.Keys(), "max_keys": limits.MaxPageKeys,
		"max_value_bytes": limits.MaxValueBytes,
	})
}

func (h *Hub) serveArtifactStateItem(ctx context.Context, w http.ResponseWriter, r *http.Request, s *db.DB, caller artifactStateCaller, scope string, now time.Time) {
	key, ok := artifactStateKeyParam(r)
	if !ok {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_KEY", nil)
		return
	}
	ifMatch, ok := parseArtifactIfMatch(r)
	if !ok {
		h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
		return
	}
	preview := caller.mode == artifactModePreview
	a := caller.art
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		var it db.ArtifactStateItem
		var found bool
		var err error
		if preview {
			it, found, err = s.GetArtifactPreviewState(ctx, caller.previewHash, scope, key, now)
		} else {
			it, found, err = s.GetArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, scope, key)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		if !found {
			writeArtifactStateJSON(w, r, http.StatusOK, nil) // a key that does not exist reads as null
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatInt(it.Revision, 10)+`"`)
		writeArtifactStateJSON(w, r, http.StatusOK, artifactStateItemOf(it, false))
	case http.MethodPut:
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, artifactStateMaxBody))
		if err != nil {
			var tooBig *http.MaxBytesError
			if errors.As(err, &tooBig) {
				h.artifactStateErr(w, r, http.StatusRequestEntityTooLarge, "VALUE_TOO_LARGE", nil)
				return
			}
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
			return
		}
		var in struct {
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(raw, &in); err != nil || in.Value == nil {
			h.artifactStateErr(w, r, http.StatusBadRequest, "INVALID_VALUE", nil)
			return
		}
		write := db.ArtifactStateWrite{Scope: scope, Key: key, Value: in.Value, IfMatch: ifMatch, By: db.ArtifactStateByOwnerPage, Now: now}
		var it db.ArtifactStateItem
		if preview {
			write.Limits = h.artifactPreviewStateLimits()
			it, err = s.SetArtifactPreviewState(ctx, caller.previewHash, write)
		} else {
			write.Limits = h.artifactStateLimits()
			it, err = s.SetArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, write)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		w.Header().Set("ETag", `"`+strconv.FormatInt(it.Revision, 10)+`"`)
		writeArtifactStateJSON(w, r, http.StatusOK, artifactStateItemOf(it, false))
	case http.MethodDelete:
		del := db.ArtifactStateDelete{Scope: scope, Key: key, IfMatch: ifMatch, By: db.ArtifactStateByOwnerPage, Now: now}
		var deleted bool
		var err error
		if preview {
			deleted, err = s.DeleteArtifactPreviewState(ctx, caller.previewHash, del)
		} else {
			deleted, err = s.DeleteArtifactState(ctx, a.Issuer, a.OwnerSubject, a.ArtifactID, del)
		}
		if err != nil {
			h.writeArtifactStateErr(w, r, err, true)
			return
		}
		writeArtifactStateJSON(w, r, http.StatusOK, map[string]any{"deleted": deleted})
	default:
		h.artifactStateErr(w, r, http.StatusNotFound, "NOT_FOUND", nil)
	}
}

// --- Owner sign-in on the publishing origin -------------------------------------------------------------------------

// artifactReturnTo is raw when it is a path under this page (/s/<token>/…, an optional query, nothing that leads
// back into the sign-in routes), else the page's home: sign-in only ever returns to the owner's own page.
func artifactReturnTo(raw, token string) string {
	home := "/s/" + token + "/"
	if raw == "" || len(raw) > 2048 {
		return home
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || u.RawPath != "" {
		return home
	}
	rest, ok := strings.CutPrefix(u.Path, home)
	if !ok || strings.ContainsAny(u.Path, "\\") || strings.Contains(u.Path, "//") || isArtifactPlatformPath(rest) || strings.HasPrefix(rest, "__") {
		return home
	}
	for _, seg := range strings.Split(rest, "/") {
		if seg == "." || seg == ".." {
			return home
		}
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return home
		}
	}
	out := u.EscapedPath()
	if u.RawQuery != "" {
		out += "?" + u.RawQuery
	}
	return out
}

// artifactSignInAppOrigin is the Persona web app the sign-in sends the owner to: the entry hub's own app when the
// request came through one (so the owner lands where they are already signed in), else this hub's.
func (h *Hub) artifactSignInAppOrigin(r *http.Request) string {
	if _, forwarded := forwardedOf(r); forwarded {
		if want := strings.TrimSpace(r.Header.Get(hdrArtifactAppOrigin)); want != "" {
			for _, o := range h.artifactAppOrigins() {
				if o == want {
					return o
				}
			}
		}
	}
	if own := h.localArtifactAppOrigins(); len(own) > 0 {
		return own[0]
	}
	return ""
}

func artifactAuthHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Robots-Tag", "noindex, noarchive, nofollow")
}

// artifactDocumentNavigation is a top-level navigation the user made, not a prefetch or a link preview's fetch:
// only those consume a claim code.
func artifactDocumentNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("Sec-Fetch-Dest") != "document" {
		return false
	}
	for _, hdr := range []string{"Sec-Purpose", "Purpose", "X-Purpose", "X-Moz"} {
		if strings.Contains(strings.ToLower(r.Header.Get(hdr)), "prefetch") {
			return false
		}
	}
	return true
}

func (h *Hub) serveArtifactOwnerAuth(w http.ResponseWriter, r *http.Request, token, action string, now time.Time) {
	tokenHash := hashToken(token)
	switch action {
	case "login", "claim":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			artifactNotFound(w, r)
			return
		}
		if wait, ok := h.artifacts.state.take(now, artifactRateKey{key: "auth:ip:" + shareSourceKey(r.RemoteAddr), rate: artifactRateAuthIP}); !ok {
			w.Header().Set("Retry-After", strconv.Itoa(max(1, int(wait/time.Second))))
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
	case "logout":
		if r.Method != http.MethodPost {
			artifactNotFound(w, r)
			return
		}
	default:
		artifactNotFound(w, r)
		return
	}
	if h.artifacts.paused.Load() {
		artifactNotFound(w, r)
		return
	}
	s, ok := h.artifactStore()
	if !ok {
		artifactNotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	origin := h.artifactServedOrigin(r)

	if action == "logout" {
		if r.Header.Get(artifactStateHeader) != "1" || !h.artifactWriteOriginOK(r, origin) {
			h.artifactStateErr(w, r, http.StatusForbidden, "FORBIDDEN", nil)
			return
		}
		sid := artifactOwnerSID(r, origin)
		key := artifactRateKey{key: "owner:" + hashToken(sid), rate: artifactRateOwner}
		if sid == "" {
			key = artifactRateKey{key: "anon:ip:" + shareSourceKey(r.RemoteAddr), rate: artifactRateAnonIP}
		}
		if wait, ok := h.artifacts.state.take(now, key); !ok {
			h.artifactStateRateLimited(w, r, wait)
			return
		}
		if sid != "" {
			if _, err := s.RevokeArtifactOwnerSession(ctx, hashToken(sid), now); err != nil {
				h.artifactStateUnavailable(w, r)
				return
			}
		}
		setArtifactOwnerCookie(w, origin, "", 0)
		writeArtifactStateJSON(w, r, http.StatusOK, map[string]any{"mode": artifactModeVisitor})
		return
	}

	art, err := s.GetArtifactByTokenHash(ctx, tokenHash)
	if err != nil || !artifactOnline(art, now) {
		artifactNotFound(w, r)
		return
	}
	home := "/s/" + token + "/"
	artifactAuthHeaders(w)
	if action == "login" {
		app := h.artifactSignInAppOrigin(r)
		if app == "" {
			artifactNotFound(w, r)
			return
		}
		target := app + "/artifacts/sign-in?return_to=" + url.QueryEscape(artifactReturnTo(r.URL.Query().Get("return_to"), token))
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	// claim: a code minted by POST /api/v1/artifacts/owner-session for a live owner device.
	code := r.URL.Query().Get("c")
	if !artifactDocumentNavigation(r) || !isWellFormedArtifactToken(code) {
		http.Redirect(w, r, home, http.StatusSeeOther)
		return
	}
	sid, sidHash, err := newArtifactToken()
	if err != nil {
		artifactUnavailableHeaders(w)
		publicpage.WriteUnavailableHTML(w, r, http.StatusServiceUnavailable)
		return
	}
	sess, err := s.ClaimArtifactOwnerSession(ctx, hashToken(code), sidHash, r.UserAgent(), artifactOwnerSessionTTL, now)
	if errors.Is(err, db.ErrArtifactOwnerSessionInvalid) {
		http.Redirect(w, r, home, http.StatusSeeOther) // used, expired or revoked: the page opens as a visitor
		return
	}
	if err != nil {
		artifactUnavailableHeaders(w)
		publicpage.WriteUnavailableHTML(w, r, http.StatusServiceUnavailable)
		return
	}
	setArtifactOwnerCookie(w, origin, sid, artifactOwnerSessionTTL)
	http.Redirect(w, r, sess.ReturnTo, http.StatusSeeOther)
}
