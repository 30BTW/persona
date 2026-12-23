package reviewshares

import (
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"io/fs"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/publicshare"
)

// SummaryWire maps a persisted review snapshot row into the assistant wire summary shape.
func SummaryWire(s db.ReviewSnapshot, now time.Time) assistantwire.ReviewShareSummary {
	deref := func(t *time.Time) time.Time {
		if t == nil {
			return time.Time{}
		}
		return *t
	}
	return assistantwire.ReviewShareSummary{
		ID:                   assistantwire.ReviewShareID(s.ID),
		TokenPreview:         s.TokenPreview,
		Title:                s.Title,
		Status:               publicshare.Status(s, now),
		Locked:               s.Locked,
		HasPasscode:          s.HasPasscode,
		SourceMachine:        s.SourceMachine,
		SourceSession:        s.SourceSession,
		SourceItemID:         assistantwire.ReviewShareSourceItemID(s.SourceItemID),
		SupersedesSnapshotID: assistantwire.ReviewShareID(s.SupersedesSnapshotID),
		CommentCount:         s.CommentCount,
		UnreadCommentCount:   s.UnreadCommentCount,
		OpenCommentCount:     s.OpenCommentCount,
		ResolvedCommentCount: s.ResolvedCommentCount,
		AssetCount:           s.AssetCount,
		ExpiresAt:            deref(s.ExpiresAt),
		RevokedAt:            deref(s.RevokedAt),
		CreatedAt:            s.CreatedAt,
		UpdatedAt:            s.UpdatedAt,
	}
}

// OwnerDeps binds the owner API to the hub's store, host and digest book. Store returns the review store, or nil when
// the hub database does not implement it. Caller authenticates the request and returns the owner credential id; it
// reports false for anything but a full owner credential.
type OwnerDeps = ownerDeps

type ownerDeps struct {
	Store    func() Store
	Host     Host
	Digests  *Digests
	Caller   func(*http.Request) (credentialID string, ok bool)
	Disabled func() bool
}

// RegisterOwnerRoutes mounts the authenticated owner management API on the app API mux. The route patterns and the
// request timeout stay next to the handlers.
func RegisterOwnerRoutes(api *http.ServeMux, deps OwnerDeps) {
	wrap := func(fn func(Owner, http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if deps.Disabled != nil && deps.Disabled() {
				apierr.WriteCode(w, http.StatusNotFound, "not_found", errors.New("external review module is disabled"))
				return
			}
			credentialID, ok := deps.Caller(r)
			if !ok {
				apierr.WriteCode(w, http.StatusForbidden, "permission_denied", errors.New("full owner credentials required"))
				return
			}
			store := deps.Store()
			if store == nil {
				apierr.WriteCode(w, http.StatusServiceUnavailable, "unavailable", errors.New("review store unavailable"))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			owner := NewOwner(store, deps.Host, deps.Digests, credentialID)
			fn(owner, w, r.WithContext(ctx))
		}
	}

	api.HandleFunc("POST /api/v1/review-shares", wrap(Owner.Create))
	api.HandleFunc("GET /api/v1/review-shares", wrap(Owner.List))
	api.HandleFunc("GET /api/v1/review-shares/{id}", wrap(Owner.Get))
	api.HandleFunc("GET /api/v1/review-shares/{id}/assets/{asset_id}", wrap(Owner.Asset))
	api.HandleFunc("PATCH /api/v1/review-shares/{id}", wrap(Owner.Update))
	api.HandleFunc("DELETE /api/v1/review-shares/{id}", wrap(Owner.Revoke))
	api.HandleFunc("POST /api/v1/review-shares/{id}/invites", wrap(Owner.CreateInvite))
	api.HandleFunc("GET /api/v1/review-shares/{id}/invites", wrap(Owner.ListInvites))
	api.HandleFunc("DELETE /api/v1/review-shares/{id}/invites/{invite_id}", wrap(Owner.RevokeInvite))
	api.HandleFunc("POST /api/v1/review-shares/{id}/digest", wrap(Owner.FlushDigest))
	api.HandleFunc("POST /api/v1/review-shares/{id}/seen", wrap(Owner.MarkSeen))
	api.HandleFunc("POST /api/v1/review-shares/{id}/comments", wrap(Owner.Comment))
	api.HandleFunc("PATCH /api/v1/review-shares/{id}/comments/{comment_id}/resolution", wrap(Owner.Resolve))
}

// DeriveInviteKey derives a persistent 32-byte HMAC key for per-reviewer signed invite links.
func DeriveInviteKey(derive func(string, int) ([]byte, error), fallbackToken string) []byte {
	if derive != nil {
		if k, err := derive("persona review invite v1", 32); err == nil && len(k) == 32 {
			return k
		}
	}
	var seed []byte
	if fallbackToken != "" {
		seed = []byte(fallbackToken)
	} else {
		seed = make([]byte, 32)
		_, _ = rand.Read(seed)
	}
	if k, err := hkdf.Key(sha256.New, seed, nil, "persona review invite v1", 32); err == nil && len(k) == 32 {
		return k
	}
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	return k
}

// ServePublicAPI serves public review API requests while enabled, or answers 404 when external-review is off.
func ServePublicAPI(disabled bool, access *publicshare.Access, w http.ResponseWriter, r *http.Request, store publicshare.Store, host publicshare.Gateway) {
	if disabled {
		publicshare.Headers(w)
		publicshare.NotFound(w)
		return
	}
	access.Serve(w, r, store, host)
}

// ServePublicSite serves public review site assets while enabled, or answers 404 when external-review is off.
func ServePublicSite(disabled bool, w http.ResponseWriter, r *http.Request, dir string, dist fs.FS, dedicated func() bool) {
	if disabled {
		publicshare.Headers(w)
		http.NotFound(w, r)
		return
	}
	publicshare.ServeSite(w, r, dir, dist, dedicated)
}

// RegisterPageRoutes mounts the public review pages. Unknown /r and /public-review paths keep the frozen not-found
// response; /r/ and /review-assets/ hand each request to site, which serves the built public-review assets.
func RegisterPageRoutes(mux *http.ServeMux, site http.HandlerFunc) {
	mux.HandleFunc("/r", func(w http.ResponseWriter, r *http.Request) {
		publicshare.Headers(w)
		http.NotFound(w, r)
	})
	mux.HandleFunc("/r/", site)
	mux.HandleFunc("/review-assets/", site)
	mux.HandleFunc("/public-review/", func(w http.ResponseWriter, r *http.Request) {
		publicshare.Headers(w)
		http.NotFound(w, r)
	})
}
