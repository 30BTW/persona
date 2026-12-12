package hub

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/publicpage"
	"github.com/nwverse/persona/server/internal/shareproof"
)

const (
	publicReviewPrefix      = "/api/public/reviews/"
	reviewPagePrefix        = "/r/"
	reviewAssetsPrefix      = "/review-assets/"
	reviewCookieName        = "persona_review_anon"
	reviewMaxBodyBytes      = 24 << 20
	reviewMaxMarkdown       = 4 << 20
	reviewMaxAssets         = 32
	reviewMaxAssetBytes     = 8 << 20
	reviewMaxTotalAssets    = 16 << 20
	reviewMaxCommentLen     = 4000
	reviewMaxNameLen        = 40
	reviewMaxTitleLen       = 200
	reviewMaxPasscodeLen    = 128
	reviewMinPasscodeLen    = 4
	reviewMaxQuoteLen       = 1000
	reviewMaxQuoteAffixLen  = 256
	reviewDigestQuietWindow = 15 * time.Second
	reviewDigestSafetyTick  = 2 * time.Minute
	reviewDigestBatchLimit  = 32
)

var reviewCSP = "default-src 'none'; script-src 'self'; style-src 'self' " + publicpage.UnavailableStyleHash() + "; connect-src 'self'; img-src 'self'; font-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; worker-src 'none'"

var (
	reviewTokenPattern      = lazyre.New(`^[A-Za-z0-9_-]{22,128}$`)
	reviewAssetIDPattern    = lazyre.New(`^[A-Za-z0-9_-]{8,64}$`)
	reviewSectionKeyPattern = lazyre.New(`^[A-Za-z0-9._:-]{1,128}$`)
	reviewInviteIDPattern   = lazyre.New(`^[A-Za-z0-9_-]{1,64}$`)
)

type reviewShareStore interface {
	CreateReviewSnapshot(ctx context.Context, snap db.ReviewSnapshot, assets []db.ReviewSnapshotAsset) (db.ReviewSnapshot, error)
	ListReviewSnapshots(ctx context.Context, sourceMachine, sourceSession string) ([]db.ReviewSnapshot, error)
	ListReviewSnapshotsScoped(ctx context.Context, sourceMachine, sourceSession string, scope db.ReviewSnapshotListScope) ([]db.ReviewSnapshot, error)
	ReviewSnapshotByID(ctx context.Context, id string) (*db.ReviewSnapshot, []db.ReviewSnapshotAsset, []db.ReviewComment, error)
	ReviewSnapshotByTokenHash(ctx context.Context, tokenHash string) (*db.ReviewSnapshot, error)
	UpdateReviewSnapshot(ctx context.Context, id string, upd db.ReviewSnapshotUpdate) (*db.ReviewSnapshot, error)
	RevokeReviewSnapshot(ctx context.Context, id string) (*db.ReviewSnapshot, error)
	ReviewSnapshotAssetsMeta(ctx context.Context, snapshotID string) ([]db.ReviewSnapshotAsset, error)
	ReviewSnapshotAsset(ctx context.Context, snapshotID, assetID string) (*db.ReviewSnapshotAsset, error)
	ReviewReviewerByCookieHash(ctx context.Context, cookieHash string) (*db.ReviewReviewerIdentity, error)
	CreateReviewReviewer(ctx context.Context, id, cookieHash string) (*db.ReviewReviewerIdentity, error)
	UpdateReviewReviewerName(ctx context.Context, snapshotID, reviewerID, displayName string) (*db.ReviewReviewerIdentity, error)
	IsReviewUnlocked(ctx context.Context, snapshotID, reviewerID string, passcodeVersion int) (bool, error)
	RecordReviewUnlock(ctx context.Context, snapshotID, reviewerID string, passcodeVersion int, inviteID string) error
	ReviewComments(ctx context.Context, snapshotID, viewerReviewerID string) ([]db.ReviewComment, error)
	CreateReviewComment(ctx context.Context, c db.ReviewComment) (db.ReviewComment, error)
	CreateReviewInvite(ctx context.Context, inv db.ReviewSnapshotInvite) (db.ReviewSnapshotInvite, error)
	ListReviewInvites(ctx context.Context, snapshotID string) ([]db.ReviewSnapshotInvite, error)
	ReviewInviteByID(ctx context.Context, snapshotID, inviteID string) (*db.ReviewSnapshotInvite, error)
	RevokeReviewInvite(ctx context.Context, snapshotID, inviteID string) (*db.ReviewSnapshotInvite, error)
	MarkReviewInviteUsed(ctx context.Context, inviteID string, at time.Time) error
	PendingReviewCommentDigests(ctx context.Context, createdBefore time.Time, limit int) ([]db.ReviewCommentDigestBatch, error)
	MarkReviewCommentsDigested(ctx context.Context, commentIDs []string, at time.Time) error
	MarkReviewSnapshotSeen(ctx context.Context, id string, at time.Time) (*db.ReviewSnapshot, error)
	UpdateReviewCommentResolution(ctx context.Context, snapshotID, commentID string, upd db.ReviewCommentResolutionUpdate) (*db.ReviewComment, *db.ReviewCommentEvent, error)
	ReviewCommentEvents(ctx context.Context, snapshotID string) ([]db.ReviewCommentEvent, error)
}

var _ reviewShareStore = (*db.DB)(nil)

func (h *Hub) reviewStore() reviewShareStore {
	s, _ := h.store.(reviewShareStore)
	return s
}

type reviewBucket struct {
	credit   float64
	at, seen time.Time
}

type reviewLimiter struct {
	mu      sync.Mutex
	buckets map[string]reviewBucket
}

func (l *reviewLimiter) allow(key string, rate, burst float64, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = map[string]reviewBucket{}
	}
	for k, b := range l.buckets {
		if now.Sub(b.seen) > 10*time.Minute {
			delete(l.buckets, k)
		}
	}
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= 4096 {
			oldest, at := "", now
			for k, v := range l.buckets {
				if !v.seen.After(at) {
					oldest, at = k, v.seen
				}
			}
			delete(l.buckets, oldest)
		}
		b = reviewBucket{credit: burst, at: now}
	}
	b.credit = min(burst, b.credit+now.Sub(b.at).Seconds()*rate)
	b.at, b.seen = now, now
	if b.credit < 1 {
		l.buckets[key] = b
		return false
	}
	b.credit--
	l.buckets[key] = b
	return true
}

type reviewRuntimeState struct {
	ingress       shareIngress
	unlockLimit   reviewLimiter
	writeLimit    reviewLimiter
	saltOnce      sync.Once
	salt          string
	inviteKeyOnce sync.Once
	inviteKey     []byte
	digestOnce    sync.Once
	digestWake    chan struct{}
	digestMu      sync.Mutex
}

func (r *reviewRuntimeState) digestWakeup() chan struct{} {
	r.digestOnce.Do(func() {
		r.digestWake = make(chan struct{}, 1)
	})
	return r.digestWake
}

func (h *Hub) wakeReviewDigest() {
	select {
	case h.review.digestWakeup() <- struct{}{}:
	default:
	}
}

// reviewInviteKey derives a persistent 32-byte HMAC key for per-reviewer signed invite links.
func (h *Hub) reviewInviteKey() []byte {
	h.review.inviteKeyOnce.Do(func() {
		if h.cfg != nil && h.cfg.dir != "" {
			if k, err := h.secretBox().Derive("persona review invite v1", 32); err == nil && len(k) == 32 {
				h.review.inviteKey = k
				return
			}
		}
		var seed []byte
		if h.cfg != nil && h.cfg.Token != "" {
			seed = []byte(h.cfg.Token)
		} else {
			seed = make([]byte, 32)
			_, _ = rand.Read(seed)
		}
		if k, err := hkdf.Key(sha256.New, seed, nil, "persona review invite v1", 32); err == nil && len(k) == 32 {
			h.review.inviteKey = k
			return
		}
		k := make([]byte, 32)
		_, _ = rand.Read(k)
		h.review.inviteKey = k
	})
	return h.review.inviteKey
}

func reviewInviteMAC(key []byte, snapshotID, inviteID, reviewerLabel string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("persona-review-invite/v1\n"))
	mac.Write([]byte(snapshotID))
	mac.Write([]byte("\n"))
	mac.Write([]byte(inviteID))
	mac.Write([]byte("\n"))
	mac.Write([]byte(reviewerLabel))
	return mac.Sum(nil)
}

func signReviewInviteToken(key []byte, snapshotID, inviteID, reviewerLabel string) string {
	sig := base64.RawURLEncoding.EncodeToString(reviewInviteMAC(key, snapshotID, inviteID, reviewerLabel))
	return inviteID + "." + sig
}

func (h *Hub) reviewIPSalt() string {
	h.review.saltOnce.Do(func() {
		if id := h.hubID(); id != "" {
			h.review.salt = id
			return
		}
		var b [16]byte
		_, _ = rand.Read(b[:])
		h.review.salt = hex.EncodeToString(b[:])
	})
	return h.review.salt
}

func (h *Hub) reviewIPHash(r *http.Request, now time.Time) (sourceKey, ipHash string, authenticated bool) {
	peer, auth := h.sharingPeer(r, now)
	sourceKey = shareSourceKey(peer)
	sum := sha256.Sum256([]byte("persona-review-ip/v1:" + h.reviewIPSalt() + ":" + sourceKey))
	return sourceKey, hex.EncodeToString(sum[:]), auth
}

func reviewHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, noarchive, nofollow")
	w.Header().Set("Content-Security-Policy", reviewCSP)
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	w.Header().Set("X-Frame-Options", "DENY")
}

func reviewJSONError(w http.ResponseWriter, status int, code, msg string) {
	reviewHeaders(w)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": code, "error": msg})
}

func reviewNotFound(w http.ResponseWriter) {
	reviewJSONError(w, http.StatusNotFound, "not_found", "Review snapshot not found")
}

func isReviewPath(p string) bool {
	return p == "/r" || strings.HasPrefix(p, reviewPagePrefix) ||
		strings.HasPrefix(p, reviewAssetsPrefix) ||
		strings.HasPrefix(p, "/public-review/") ||
		strings.HasPrefix(p, publicReviewPrefix)
}

func exactReviewPageToken(p, rawPath string) (string, bool) {
	if rawPath != "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(p, reviewPagePrefix)
	if !ok || !reviewTokenPattern.MatchString(rest) {
		return "", false
	}
	return rest, true
}

func redactReviewPath(p string) string {
	if strings.HasPrefix(p, reviewPagePrefix) {
		return reviewPagePrefix + "<capability>"
	}
	if rest, ok := strings.CutPrefix(p, publicReviewPrefix); ok {
		tok, tail, hasTail := strings.Cut(rest, "/")
		if tok == "" {
			return publicReviewPrefix
		}
		if hasTail {
			if strings.HasPrefix(tail, "assets/") {
				return publicReviewPrefix + "<capability>/assets/<asset>"
			}
			return publicReviewPrefix + "<capability>/" + tail
		}
		return publicReviewPrefix + "<capability>"
	}
	return p
}

func newReviewCapabilityToken() (raw, hash, preview string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", "", err
	}
	raw = base64.RawURLEncoding.EncodeToString(b[:])
	sum := sha256.Sum256([]byte(raw))
	hash = hex.EncodeToString(sum[:])
	preview = raw[:4] + "…" + raw[len(raw)-4:]
	return raw, hash, preview, nil
}

func reviewTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func reviewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func reviewSnapshotStatus(s db.ReviewSnapshot, now time.Time) string {
	if s.RevokedAt != nil {
		return "revoked"
	}
	if s.ExpiresAt != nil && !now.Before(*s.ExpiresAt) {
		return "expired"
	}
	if s.Locked {
		return "locked"
	}
	return "active"
}

func (h *Hub) reviewPublicURL(rawToken string) string {
	if origin := h.sharingOrigin(); origin != "" {
		return origin + reviewPagePrefix + rawToken
	}
	if h.cfg != nil && strings.TrimSpace(h.cfg.PublicURL) != "" {
		return strings.TrimRight(strings.TrimSpace(h.cfg.PublicURL), "/") + reviewPagePrefix + rawToken
	}
	return reviewPagePrefix + rawToken
}

func (h *Hub) reviewPageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/r", func(w http.ResponseWriter, r *http.Request) {
		reviewHeaders(w)
		http.NotFound(w, r)
	})
	mux.HandleFunc("/r/", h.serveReviewSite)
	mux.HandleFunc("/review-assets/", h.serveReviewSite)
	mux.HandleFunc("/public-review/", func(w http.ResponseWriter, r *http.Request) {
		reviewHeaders(w)
		http.NotFound(w, r)
	})
}

func (h *Hub) reviewNotFoundPage(w http.ResponseWriter, r *http.Request) {
	if publicpage.WantsJSON(r, false) {
		reviewNotFound(w)
		return
	}
	if so, dedicated := h.sharingDispatchTarget(); dedicated && so != "" {
		if matchesShareOriginHost(r, so) {
			publicpage.WriteUnavailableHTML(w, r, http.StatusNotFound)
			return
		}
	}
	publicpage.WriteAppOriginUnavailableHTML(w, r, http.StatusNotFound)
}

func (h *Hub) serveReviewSite(w http.ResponseWriter, r *http.Request) {
	reviewHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		reviewNotFound(w)
		return
	}
	name := ""
	if _, ok := exactReviewPageToken(r.URL.Path, r.URL.RawPath); ok {
		name = "index.html"
	} else if strings.HasPrefix(r.URL.Path, reviewAssetsPrefix) && r.URL.RawPath == "" && path.Clean(r.URL.Path) == r.URL.Path {
		name = strings.TrimPrefix(r.URL.Path, "/")
	}
	if name == "" || strings.Contains(name, "..") {
		h.reviewNotFoundPage(w, r)
		return
	}
	var site fs.FS
	if h.cfg != nil && h.cfg.dir != "" {
		dir := filepath.Join(h.cfg.dir, "web", "public-review")
		if st, err := os.Stat(filepath.Join(dir, "index.html")); err == nil && st.Mode().IsRegular() {
			site = os.DirFS(dir)
		}
	}
	if site == nil {
		embedded, err := fs.Sub(webDist, "webdist/public-review")
		if err == nil {
			if st, err := fs.Stat(embedded, "index.html"); err == nil && st.Mode().IsRegular() {
				site = embedded
			}
		}
	}
	if site == nil {
		h.reviewNotFoundPage(w, r)
		return
	}
	f, err := site.Open(name)
	if err != nil {
		h.reviewNotFoundPage(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Size() > 2<<20 {
		h.reviewNotFoundPage(w, r)
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, (2<<20)+1))
	if err != nil || len(b) > 2<<20 {
		h.reviewNotFoundPage(w, r)
		return
	}
	if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if r.Method == http.MethodGet {
		_, _ = w.Write(b)
	}
}

func (h *Hub) reviewOwnerRoutes(api *http.ServeMux) {
	wrap := func(fn func(http.ResponseWriter, *http.Request, reviewShareStore, principal)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			p := principalOf(r.Context())
			if p.Role != roleFull || p.PairHash != "" || p.Extension != "" {
				writeErrCode(w, http.StatusForbidden, "permission_denied", errors.New("full owner credentials required"))
				return
			}
			store := h.reviewStore()
			if store == nil {
				writeErrCode(w, http.StatusServiceUnavailable, "unavailable", errors.New("review store unavailable"))
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
			defer cancel()
			fn(w, r.WithContext(ctx), store, p)
		}
	}

	api.HandleFunc("POST /api/v1/review-shares", wrap(h.createReviewShare))
	api.HandleFunc("GET /api/v1/review-shares", wrap(h.listReviewShares))
	api.HandleFunc("GET /api/v1/review-shares/{id}", wrap(h.getReviewShare))
	api.HandleFunc("GET /api/v1/review-shares/{id}/assets/{asset_id}", wrap(h.ownerReviewAsset))
	api.HandleFunc("PATCH /api/v1/review-shares/{id}", wrap(h.patchReviewShare))
	api.HandleFunc("DELETE /api/v1/review-shares/{id}", wrap(h.revokeReviewShare))
	api.HandleFunc("POST /api/v1/review-shares/{id}/invites", wrap(h.createReviewInvite))
	api.HandleFunc("GET /api/v1/review-shares/{id}/invites", wrap(h.listReviewInvites))
	api.HandleFunc("DELETE /api/v1/review-shares/{id}/invites/{invite_id}", wrap(h.revokeReviewInvite))
	api.HandleFunc("POST /api/v1/review-shares/{id}/digest", wrap(h.flushReviewShareDigest))
	api.HandleFunc("POST /api/v1/review-shares/{id}/seen", wrap(h.markReviewShareSeen))
	api.HandleFunc("POST /api/v1/review-shares/{id}/comments", wrap(h.createOwnerReviewComment))
	api.HandleFunc("PATCH /api/v1/review-shares/{id}/comments/{comment_id}/resolution", wrap(h.updateReviewCommentResolution))
}

type createReviewAssetInput struct {
	OriginalRef string `json:"original_ref"`
	Filename    string `json:"filename"`
	MimeType    string `json:"mime_type"`
	DataBase64  string `json:"data_base64"`
}

type createReviewShareRequest struct {
	Title                string                   `json:"title"`
	Markdown             string                   `json:"markdown"`
	SourceMachine        string                   `json:"source_machine"`
	SourceSession        string                   `json:"source_session"`
	SourceItemID         string                   `json:"source_item_id"`
	SupersedesSnapshotID string                   `json:"supersedes_snapshot_id"`
	Passcode             string                   `json:"passcode"`
	ExpiresInHours       *int                     `json:"expires_in_hours"`
	ExpiresAt            *time.Time               `json:"expires_at"`
	Confirmed            bool                     `json:"confirmed"`
	Assets               []createReviewAssetInput `json:"assets"`
}

func (h *Hub) createReviewShare(w http.ResponseWriter, r *http.Request, store reviewShareStore, p principal) {
	var req createReviewShareRequest
	if err := decodeJSONBody(w, r, &req, reviewMaxBodyBytes); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	if !req.Confirmed {
		writeErrCode(w, http.StatusBadRequest, "confirmation_required", errors.New("explicit confirmation is required before publishing"))
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" || utf8.RuneCountInString(title) > reviewMaxTitleLen {
		writeErrCode(w, http.StatusBadRequest, "invalid_title", errors.New("title must be 1..200 characters"))
		return
	}
	if strings.TrimSpace(req.Markdown) == "" || len(req.Markdown) > reviewMaxMarkdown || !utf8.ValidString(req.Markdown) {
		writeErrCode(w, http.StatusBadRequest, "invalid_markdown", errors.New("markdown must be valid UTF-8 up to 4 MiB"))
		return
	}
	if len(req.Assets) > reviewMaxAssets {
		writeErrCode(w, http.StatusBadRequest, "asset_limit", errors.New("too many assets"))
		return
	}
	var passcodeHash string
	passcodeVersion := 0
	if req.Passcode != "" {
		if err := validateReviewPasscode(req.Passcode); err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_passcode", err)
			return
		}
		var err error
		passcodeHash, err = hashAdminPassword(req.Passcode)
		if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to hash passcode"))
			return
		}
		passcodeVersion = 1
	}
	var expiresAt *time.Time
	now := time.Now().UTC()
	if req.ExpiresAt != nil {
		t := req.ExpiresAt.UTC()
		if !t.After(now) || t.After(now.Add(365*24*time.Hour)) {
			writeErrCode(w, http.StatusBadRequest, "invalid_expiry", errors.New("expiry must be between now and 365 days"))
			return
		}
		expiresAt = &t
	} else if req.ExpiresInHours != nil && *req.ExpiresInHours != 0 {
		if *req.ExpiresInHours < 1 || *req.ExpiresInHours > 365*24 {
			writeErrCode(w, http.StatusBadRequest, "invalid_expiry", errors.New("expires_in_hours must be between 1 and 8760"))
			return
		}
		t := now.Add(time.Duration(*req.ExpiresInHours) * time.Hour)
		expiresAt = &t
	}

	assets := make([]db.ReviewSnapshotAsset, 0, len(req.Assets))
	totalAssetBytes := 0
	for _, in := range req.Assets {
		ref := strings.TrimSpace(in.OriginalRef)
		if ref == "" || len(ref) > 1024 {
			writeErrCode(w, http.StatusBadRequest, "invalid_asset", errors.New("asset original_ref is required"))
			return
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.DataBase64))
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_asset", errors.New("invalid base64 asset data"))
			return
		}
		if len(decoded) == 0 || len(decoded) > reviewMaxAssetBytes {
			writeErrCode(w, http.StatusBadRequest, "invalid_asset", errors.New("asset size out of bounds"))
			return
		}
		mimeType, cleanData, err := validateAndSanitizeReviewAsset(in.MimeType, decoded)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_asset", err)
			return
		}
		totalAssetBytes += len(cleanData)
		if totalAssetBytes > reviewMaxTotalAssets {
			writeErrCode(w, http.StatusBadRequest, "asset_limit", errors.New("total asset size exceeds 16 MiB"))
			return
		}
		aid, err := reviewID()
		if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal", err)
			return
		}
		sum := sha256.Sum256(cleanData)
		assets = append(assets, db.ReviewSnapshotAsset{
			ID:          aid,
			OriginalRef: ref,
			Filename:    sanitizeAssetFilename(in.Filename, ref),
			MimeType:    mimeType,
			SizeBytes:   len(cleanData),
			SHA256:      hex.EncodeToString(sum[:]),
			Data:        cleanData,
		})
	}

	snapID, err := reviewID()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", err)
		return
	}
	rawTok, tokHash, tokPreview, err := newReviewCapabilityToken()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", err)
		return
	}
	ownerCred := p.ID
	if ownerCred == "" {
		ownerCred = "master"
	}
	supersedesID := strings.TrimSpace(req.SupersedesSnapshotID)
	if supersedesID != "" {
		if _, _, _, err := store.ReviewSnapshotByID(r.Context(), supersedesID); errors.Is(err, db.ErrReviewNotFound) {
			writeErrCode(w, http.StatusBadRequest, "invalid_supersedes", errors.New("superseded snapshot not found"))
			return
		} else if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to verify superseded snapshot"))
			return
		}
	}
	created, err := store.CreateReviewSnapshot(r.Context(), db.ReviewSnapshot{
		ID:                   snapID,
		TokenHash:            tokHash,
		TokenPreview:         tokPreview,
		Title:                title,
		Markdown:             req.Markdown,
		SourceMachine:        strings.TrimSpace(req.SourceMachine),
		SourceSession:        strings.TrimSpace(req.SourceSession),
		SourceItemID:         strings.TrimSpace(req.SourceItemID),
		SupersedesSnapshotID: supersedesID,
		OwnerCredentialID:    ownerCred,
		PasscodeHash:         passcodeHash,
		PasscodeVersion:      passcodeVersion,
		Locked:               false,
		ExpiresAt:            expiresAt,
	}, assets)
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to save review snapshot"))
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, reviewCreateResponse{
		Review:    reviewOwnerSummary(created, now),
		PublicURL: h.reviewPublicURL(rawTok),
	})
}

type reviewOwnerSummaryPayload struct {
	ID                   string     `json:"id"`
	TokenPreview         string     `json:"token_preview"`
	Title                string     `json:"title"`
	Markdown             *string    `json:"markdown,omitempty"`
	SourceMachine        string     `json:"source_machine"`
	SourceSession        string     `json:"source_session"`
	SourceItemID         string     `json:"source_item_id"`
	SupersedesSnapshotID string     `json:"supersedes_snapshot_id"`
	HasPasscode          bool       `json:"has_passcode"`
	Locked               bool       `json:"locked"`
	Status               string     `json:"status"`
	ExpiresAt            *time.Time `json:"expires_at"`
	RevokedAt            *time.Time `json:"revoked_at"`
	OwnerSeenAt          *time.Time `json:"owner_seen_at"`
	CreatedAt            time.Time  `json:"created_at"`
	UpdatedAt            time.Time  `json:"updated_at"`
	CommentCount         int        `json:"comment_count"`
	UnreadCommentCount   int        `json:"unread_comment_count"`
	OpenCommentCount     int        `json:"open_comment_count"`
	ResolvedCommentCount int        `json:"resolved_comment_count"`
	AssetCount           int        `json:"asset_count"`
}

type reviewCreateResponse struct {
	Review    reviewOwnerSummaryPayload `json:"review"`
	PublicURL string                    `json:"public_url"`
}

type reviewListResponse struct {
	Reviews []reviewOwnerSummaryPayload `json:"reviews"`
}

type reviewGetResponse struct {
	Review        reviewOwnerSummaryPayload    `json:"review"`
	Assets        []db.ReviewSnapshotAsset     `json:"assets"`
	Comments      []db.ReviewComment           `json:"comments"`
	Events        []db.ReviewCommentEvent      `json:"events"`
	Invites       []reviewInviteSummaryPayload `json:"invites"`
	SectionTitles map[string]string            `json:"section_titles"`
}

type reviewMutationResponse struct {
	Review reviewOwnerSummaryPayload `json:"review"`
}

type reviewCommentCreateResponse struct {
	Comment db.ReviewComment `json:"comment"`
}

type reviewCommentUpdateResponse struct {
	Comment db.ReviewComment      `json:"comment"`
	Event   db.ReviewCommentEvent `json:"event"`
}

type reviewInviteSummaryPayload struct {
	ID             string     `json:"id"`
	SnapshotID     string     `json:"snapshot_id"`
	ReviewerLabel  string     `json:"reviewer_label"`
	BypassPasscode bool       `json:"bypass_passcode"`
	Status         string     `json:"status"`
	SignedToken    string     `json:"signed_token"`
	ExpiresAt      *time.Time `json:"expires_at"`
	RevokedAt      *time.Time `json:"revoked_at"`
	LastUsedAt     *time.Time `json:"last_used_at"`
	CreatedAt      time.Time  `json:"created_at"`
}

type reviewInviteResponse struct {
	Invite reviewInviteSummaryPayload `json:"invite"`
}

type reviewInvitesResponse struct {
	Invites []reviewInviteSummaryPayload `json:"invites"`
}

type reviewDigestResponse struct {
	DigestedCount int    `json:"digested_count"`
	TotalComments int    `json:"total_comments"`
	Summary       string `json:"summary"`
	Notified      bool   `json:"notified"`
}

func reviewOwnerSummary(s db.ReviewSnapshot, now time.Time) reviewOwnerSummaryPayload {
	return reviewOwnerSummaryPayload{
		ID:                   s.ID,
		TokenPreview:         s.TokenPreview,
		Title:                s.Title,
		SourceMachine:        s.SourceMachine,
		SourceSession:        s.SourceSession,
		SourceItemID:         s.SourceItemID,
		SupersedesSnapshotID: s.SupersedesSnapshotID,
		HasPasscode:          s.HasPasscode,
		Locked:               s.Locked,
		Status:               reviewSnapshotStatus(s, now),
		ExpiresAt:            s.ExpiresAt,
		RevokedAt:            s.RevokedAt,
		OwnerSeenAt:          s.OwnerSeenAt,
		CreatedAt:            s.CreatedAt,
		UpdatedAt:            s.UpdatedAt,
		CommentCount:         s.CommentCount,
		UnreadCommentCount:   s.UnreadCommentCount,
		OpenCommentCount:     s.OpenCommentCount,
		ResolvedCommentCount: s.ResolvedCommentCount,
		AssetCount:           s.AssetCount,
	}
}

func (h *Hub) listReviewShares(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	q := r.URL.Query()
	list, err := store.ListReviewSnapshots(r.Context(), strings.TrimSpace(q.Get("source_machine")), strings.TrimSpace(q.Get("source_session")))
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to list review snapshots"))
		return
	}
	now := time.Now().UTC()
	out := make([]reviewOwnerSummaryPayload, 0, len(list))
	for _, s := range list {
		out = append(out, reviewOwnerSummary(s, now))
	}
	writeJSON(w, reviewListResponse{Reviews: out})
}

func (h *Hub) getReviewShare(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	snap, assets, comments, err := store.ReviewSnapshotByID(r.Context(), id)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review snapshot"))
		return
	}
	invites, err := store.ListReviewInvites(r.Context(), id)
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review invites"))
		return
	}
	events, err := store.ReviewCommentEvents(r.Context(), id)
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review comment events"))
		return
	}
	now := time.Now().UTC()
	detail := reviewOwnerSummary(*snap, now)
	md := snap.Markdown
	detail.Markdown = &md
	writeJSON(w, reviewGetResponse{
		Review:        detail,
		Assets:        assets,
		Comments:      enrichCommentsSectionLabels(comments, snap.Markdown),
		Events:        events,
		Invites:       h.reviewInviteSummaries(invites, now),
		SectionTitles: reviewSectionLabels(snap.Markdown),
	})
}

func (h *Hub) ownerReviewAsset(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	assetID := r.PathValue("asset_id")
	if !reviewAssetIDPattern.MatchString(assetID) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review asset not found"))
		return
	}
	asset, err := store.ReviewSnapshotAsset(r.Context(), id, assetID)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review asset not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review asset"))
		return
	}
	if !serveReviewAssetBytes(w, r, asset) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review asset not found"))
	}
}

type createOwnerReviewCommentRequest struct {
	ParentID   *string `json:"parent_id"`
	SectionKey string  `json:"section_key"`
	Body       string  `json:"body"`
	AuthorName string  `json:"author_name"`
	Visibility string  `json:"visibility"`
}

func (h *Hub) createOwnerReviewComment(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	snap, _, existingComments, err := store.ReviewSnapshotByID(r.Context(), id)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review snapshot"))
		return
	}
	if snap.RevokedAt != nil {
		writeErrCode(w, http.StatusGone, "revoked", errors.New("review snapshot has been revoked"))
		return
	}
	var req createOwnerReviewCommentRequest
	if err := decodeJSONBody(w, r, &req, 16<<10); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" || utf8.RuneCountInString(body) > reviewMaxCommentLen || !utf8.ValidString(body) {
		writeErrCode(w, http.StatusBadRequest, "invalid_comment", errors.New("comment must be 1..4000 characters"))
		return
	}
	visibility := strings.TrimSpace(req.Visibility)
	if visibility == "" {
		visibility = "public"
	}
	if visibility != "public" && visibility != "internal" {
		writeErrCode(w, http.StatusBadRequest, "invalid_visibility", errors.New("visibility must be public or internal"))
		return
	}
	authorName := strings.TrimSpace(req.AuthorName)
	if authorName == "" {
		authorName = "Author"
	} else {
		validName, err := validateDisplayName(authorName)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_display_name", err)
			return
		}
		authorName = validName
	}

	sectionKey := strings.TrimSpace(req.SectionKey)
	sectionLabel := ""
	var parentID *string
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		pid := strings.TrimSpace(*req.ParentID)
		var parent *db.ReviewComment
		for i := range existingComments {
			if existingComments[i].ID == pid {
				parent = &existingComments[i]
				break
			}
		}
		if parent == nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_parent", errors.New("parent comment not found"))
			return
		}
		parentID = &pid
		if sectionKey == "" {
			sectionKey = parent.SectionKey
		}
		blocks := parseReviewMarkdownBlocks(snap.Markdown)
		labels := reviewSectionLabels(snap.Markdown)
		sectionLabel = resolveCommentSectionLabelFromBlocks(parent.SectionKey, parent.SectionLabel, parent.QuoteText, blocks, labels)
	} else {
		if !reviewSectionKeyPattern.MatchString(sectionKey) {
			writeErrCode(w, http.StatusBadRequest, "invalid_section", errors.New("invalid section anchor"))
			return
		}
		blocks := parseReviewMarkdownBlocks(snap.Markdown)
		labels := reviewSectionLabels(snap.Markdown)
		sectionLabel = resolveCommentSectionLabelFromBlocks(sectionKey, "", "", blocks, labels)
	}

	cid, err := reviewID()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to allocate comment id"))
		return
	}
	evID := ""
	if parentID != nil {
		evID, _ = reviewID()
	}
	created, err := store.CreateReviewComment(r.Context(), db.ReviewComment{
		ID:           cid,
		SnapshotID:   snap.ID,
		ParentID:     parentID,
		SectionKey:   sectionKey,
		SectionLabel: sectionLabel,
		AuthorName:   authorName,
		AuthorRole:   "owner",
		Visibility:   visibility,
		Body:         body,
		EventID:      evID,
	})
	if errors.Is(err, db.ErrReviewCommentParent) {
		writeErrCode(w, http.StatusBadRequest, "invalid_parent", errors.New("parent comment not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to save owner comment"))
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, reviewCommentCreateResponse{Comment: created})
}

type patchReviewCommentResolutionRequest struct {
	ResolutionStatus     *string `json:"resolution_status"`
	ResolutionNote       *string `json:"resolution_note"`
	ResolvedBy           string  `json:"resolved_by"`
	ResolvedInSnapshotID *string `json:"resolved_in_snapshot_id"`
	HandoffSessionID     *string `json:"handoff_session_id"`
	ActorName            string  `json:"actor_name"`
}

func (h *Hub) updateReviewCommentResolution(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	snapshotID := r.PathValue("id")
	commentID := r.PathValue("comment_id")
	var req patchReviewCommentResolutionRequest
	if err := decodeJSONBody(w, r, &req, 16<<10); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	var upd db.ReviewCommentResolutionUpdate
	if req.ResolutionStatus != nil {
		st := strings.TrimSpace(*req.ResolutionStatus)
		switch st {
		case "open", "in_progress", "resolved", "wontfix":
		default:
			writeErrCode(w, http.StatusBadRequest, "invalid_status", errors.New("resolution_status must be open, in_progress, resolved, or wontfix"))
			return
		}
		upd.ResolutionStatus = &st
	}
	if req.ResolutionNote != nil {
		note := strings.TrimSpace(*req.ResolutionNote)
		if !utf8.ValidString(note) || utf8.RuneCountInString(note) > reviewMaxCommentLen {
			writeErrCode(w, http.StatusBadRequest, "invalid_note", errors.New("resolution_note must be valid UTF-8 up to 4000 characters"))
			return
		}
		upd.ResolutionNote = &note
	}
	if req.ResolvedInSnapshotID != nil {
		ref := strings.TrimSpace(*req.ResolvedInSnapshotID)
		if ref != "" {
			if _, _, _, err := store.ReviewSnapshotByID(r.Context(), ref); errors.Is(err, db.ErrReviewNotFound) {
				writeErrCode(w, http.StatusBadRequest, "invalid_ref_snapshot", errors.New("resolved_in_snapshot_id not found"))
				return
			} else if err != nil {
				writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to verify resolved_in_snapshot_id"))
				return
			}
		}
		upd.ResolvedInSnapshotID = &ref
	}
	if req.HandoffSessionID != nil {
		sid := strings.TrimSpace(*req.HandoffSessionID)
		upd.HandoffSessionID = &sid
	}
	if upd.ResolutionStatus == nil && upd.ResolutionNote == nil && upd.ResolvedInSnapshotID == nil && upd.HandoffSessionID == nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_request", errors.New("at least one resolution field is required"))
		return
	}
	actorName := strings.TrimSpace(req.ActorName)
	if actorName == "" {
		actorName = strings.TrimSpace(req.ResolvedBy)
	}
	if actorName == "" {
		actorName = "Author"
	}
	evID, err := reviewID()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to allocate event id"))
		return
	}
	upd.EventID = evID
	upd.ActorRole = "owner"
	upd.ActorName = actorName
	upd.ResolvedBy = actorName
	upd.Now = time.Now().UTC()

	comment, ev, err := store.UpdateReviewCommentResolution(r.Context(), snapshotID, commentID, upd)
	if errors.Is(err, db.ErrReviewCommentNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review comment not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to update comment resolution"))
		return
	}
	writeJSON(w, reviewCommentUpdateResponse{
		Comment: *comment,
		Event:   *ev,
	})
}

func (h *Hub) markReviewShareSeen(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	now := time.Now().UTC()
	updated, err := store.MarkReviewSnapshotSeen(r.Context(), id, now)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to mark review seen"))
		return
	}
	writeJSON(w, reviewMutationResponse{Review: reviewOwnerSummary(*updated, now)})
}

type patchReviewShareRequest struct {
	Title          *string    `json:"title"`
	Locked         *bool      `json:"locked"`
	Passcode       *string    `json:"passcode"`
	ClearPasscode  bool       `json:"clear_passcode"`
	ExpiresInHours *int       `json:"expires_in_hours"`
	ExpiresAt      *time.Time `json:"expires_at"`
	ClearExpiry    bool       `json:"clear_expiry"`
}

func (h *Hub) patchReviewShare(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	var req patchReviewShareRequest
	if err := decodeJSONBody(w, r, &req, 32<<10); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	var upd db.ReviewSnapshotUpdate
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		if t == "" || utf8.RuneCountInString(t) > reviewMaxTitleLen {
			writeErrCode(w, http.StatusBadRequest, "invalid_title", errors.New("title must be 1..200 characters"))
			return
		}
		upd.Title = &t
	}
	upd.Locked = req.Locked
	if req.ClearPasscode {
		empty := ""
		upd.PasscodeHash = &empty
		upd.BumpPasscode = true
	} else if req.Passcode != nil && *req.Passcode != "" {
		if err := validateReviewPasscode(*req.Passcode); err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_passcode", err)
			return
		}
		hVal, err := hashAdminPassword(*req.Passcode)
		if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to hash passcode"))
			return
		}
		upd.PasscodeHash = &hVal
		upd.BumpPasscode = true
	}
	now := time.Now().UTC()
	if req.ClearExpiry {
		upd.ClearExpiry = true
	} else if req.ExpiresAt != nil {
		t := req.ExpiresAt.UTC()
		if !t.After(now) || t.After(now.Add(365*24*time.Hour)) {
			writeErrCode(w, http.StatusBadRequest, "invalid_expiry", errors.New("expiry must be between now and 365 days"))
			return
		}
		upd.ExpiresAt = &t
	} else if req.ExpiresInHours != nil {
		if *req.ExpiresInHours < 1 || *req.ExpiresInHours > 365*24 {
			writeErrCode(w, http.StatusBadRequest, "invalid_expiry", errors.New("expires_in_hours must be between 1 and 8760"))
			return
		}
		t := now.Add(time.Duration(*req.ExpiresInHours) * time.Hour)
		upd.ExpiresAt = &t
	}

	updated, err := store.UpdateReviewSnapshot(r.Context(), id, upd)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to update review snapshot"))
		return
	}
	writeJSON(w, reviewMutationResponse{Review: reviewOwnerSummary(*updated, now)})
}

func (h *Hub) revokeReviewShare(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	revoked, err := store.RevokeReviewSnapshot(r.Context(), id)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to revoke review snapshot"))
		return
	}
	writeJSON(w, reviewMutationResponse{Review: reviewOwnerSummary(*revoked, time.Now().UTC())})
}

func reviewInviteStatus(inv db.ReviewSnapshotInvite, now time.Time) string {
	if inv.RevokedAt != nil {
		return "revoked"
	}
	if inv.ExpiresAt != nil && !now.Before(*inv.ExpiresAt) {
		return "expired"
	}
	return "active"
}

func (h *Hub) reviewInviteSummary(inv db.ReviewSnapshotInvite, now time.Time) reviewInviteSummaryPayload {
	return reviewInviteSummaryPayload{
		ID:             inv.ID,
		SnapshotID:     inv.SnapshotID,
		ReviewerLabel:  inv.ReviewerLabel,
		BypassPasscode: inv.BypassPasscode,
		Status:         reviewInviteStatus(inv, now),
		SignedToken:    signReviewInviteToken(h.reviewInviteKey(), inv.SnapshotID, inv.ID, inv.ReviewerLabel),
		ExpiresAt:      inv.ExpiresAt,
		RevokedAt:      inv.RevokedAt,
		LastUsedAt:     inv.LastUsedAt,
		CreatedAt:      inv.CreatedAt,
	}
}

func (h *Hub) reviewInviteSummaries(invites []db.ReviewSnapshotInvite, now time.Time) []reviewInviteSummaryPayload {
	out := make([]reviewInviteSummaryPayload, 0, len(invites))
	for _, inv := range invites {
		out = append(out, h.reviewInviteSummary(inv, now))
	}
	return out
}

type createReviewInviteRequest struct {
	ReviewerLabel  string `json:"reviewer_label"`
	BypassPasscode *bool  `json:"bypass_passcode"`
	ExpiresInHours *int   `json:"expires_in_hours"`
}

func (h *Hub) createReviewInvite(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	var req createReviewInviteRequest
	if err := decodeJSONBody(w, r, &req, 16<<10); err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_request", err)
		return
	}
	label, err := validateDisplayName(req.ReviewerLabel)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "invalid_reviewer_label", err)
		return
	}
	bypassPasscode := true
	if req.BypassPasscode != nil {
		bypassPasscode = *req.BypassPasscode
	}
	now := time.Now().UTC()
	var expiresAt *time.Time
	if req.ExpiresInHours != nil && *req.ExpiresInHours != 0 {
		if *req.ExpiresInHours < 1 || *req.ExpiresInHours > 365*24 {
			writeErrCode(w, http.StatusBadRequest, "invalid_expiry", errors.New("expires_in_hours must be between 1 and 8760"))
			return
		}
		t := now.Add(time.Duration(*req.ExpiresInHours) * time.Hour)
		expiresAt = &t
	}
	invID, err := reviewID()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", err)
		return
	}
	created, err := store.CreateReviewInvite(r.Context(), db.ReviewSnapshotInvite{
		ID:             invID,
		SnapshotID:     id,
		ReviewerLabel:  label,
		BypassPasscode: bypassPasscode,
		ExpiresAt:      expiresAt,
	})
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to create review invite"))
		return
	}
	w.WriteHeader(http.StatusCreated)
	writeJSON(w, reviewInviteResponse{Invite: h.reviewInviteSummary(created, now)})
}

func (h *Hub) listReviewInvites(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	if _, _, _, err := store.ReviewSnapshotByID(r.Context(), id); errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	} else if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review snapshot"))
		return
	}
	invites, err := store.ListReviewInvites(r.Context(), id)
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to list review invites"))
		return
	}
	writeJSON(w, reviewInvitesResponse{Invites: h.reviewInviteSummaries(invites, time.Now().UTC())})
}

func (h *Hub) revokeReviewInvite(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	inviteID := r.PathValue("invite_id")
	revoked, err := store.RevokeReviewInvite(r.Context(), id, inviteID)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review invite not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to revoke review invite"))
		return
	}
	writeJSON(w, reviewInviteResponse{Invite: h.reviewInviteSummary(*revoked, time.Now().UTC())})
}

func (h *Hub) flushReviewShareDigest(w http.ResponseWriter, r *http.Request, store reviewShareStore, _ principal) {
	id := r.PathValue("id")
	h.review.digestMu.Lock()
	defer h.review.digestMu.Unlock()
	snap, _, comments, err := store.ReviewSnapshotByID(r.Context(), id)
	if errors.Is(err, db.ErrReviewNotFound) {
		writeErrCode(w, http.StatusNotFound, "not_found", errors.New("review snapshot not found"))
		return
	}
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load review snapshot"))
		return
	}
	now := time.Now().UTC()
	if snap.RevokedAt != nil || (snap.ExpiresAt != nil && !now.Before(*snap.ExpiresAt)) {
		writeJSON(w, reviewDigestResponse{
			TotalComments: len(comments),
		})
		return
	}
	batches, err := store.PendingReviewCommentDigests(r.Context(), now, 500)
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to load pending review comments"))
		return
	}
	for _, batch := range batches {
		if batch.Snapshot.ID != id || len(batch.Comments) == 0 {
			continue
		}
		summary, notified, err := h.deliverAndMarkReviewDigest(r.Context(), store, batch, now)
		if err != nil {
			writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to flush review comment digest"))
			return
		}
		writeJSON(w, reviewDigestResponse{
			DigestedCount: len(batch.Comments),
			TotalComments: len(comments),
			Summary:       summary,
			Notified:      notified,
		})
		return
	}
	writeJSON(w, reviewDigestResponse{
		TotalComments: len(comments),
	})
}

func (h *Hub) handlePublicReviewAPI(w http.ResponseWriter, r *http.Request) {
	reviewHeaders(w)
	if r.URL.RawPath != "" {
		reviewNotFound(w)
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, publicReviewPrefix)
	if !ok || rest == "" {
		reviewNotFound(w)
		return
	}
	token, tail, hasTail := strings.Cut(rest, "/")
	wellFormed := reviewTokenPattern.MatchString(token)
	tokenHash := ""
	if wellFormed {
		tokenHash = reviewTokenHash(token)
	}
	now := time.Now().UTC()
	sourceKey, ipHash, authenticated := h.reviewIPHash(r, now)
	if authenticated {
		w.Header().Set(shareproof.Acknowledgement, shareproof.Accepted)
	}
	release, admitted := h.review.ingress.enter(sourceKey, tokenHash, now)
	if !admitted {
		w.Header().Set("Retry-After", "15")
		reviewJSONError(w, http.StatusTooManyRequests, "rate_limited", "Too many requests; please retry shortly")
		return
	}
	defer release()

	if !wellFormed {
		reviewNotFound(w)
		return
	}
	store := h.reviewStore()
	if store == nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Review service is temporarily unavailable")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	r = r.WithContext(ctx)

	snap, err := store.ReviewSnapshotByTokenHash(ctx, tokenHash)
	if errors.Is(err, db.ErrReviewNotFound) {
		reviewNotFound(w)
		return
	}
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Review service is temporarily unavailable")
		return
	}
	if snap.RevokedAt != nil {
		reviewJSONError(w, http.StatusGone, "revoked", "This review link has been revoked")
		return
	}
	if snap.ExpiresAt != nil && !now.Before(*snap.ExpiresAt) {
		reviewJSONError(w, http.StatusGone, "expired", "This review link has expired")
		return
	}

	var inv *db.ReviewSnapshotInvite
	if rawInv := extractReviewInviteParam(r); rawInv != "" {
		verified, errCode, errMsg, status := h.verifyReviewInvite(ctx, store, snap.ID, rawInv, now)
		if errCode != "" {
			reviewJSONError(w, status, errCode, errMsg)
			return
		}
		inv = verified
		_ = store.MarkReviewInviteUsed(ctx, inv.ID, now)
	}

	if !hasTail {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			reviewNotFound(w)
			return
		}
		h.publicReviewGet(w, r, store, snap, inv, now)
		return
	}
	if assetID, ok := strings.CutPrefix(tail, "assets/"); ok && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		if !reviewAssetIDPattern.MatchString(assetID) {
			reviewNotFound(w)
			return
		}
		h.publicReviewAsset(w, r, store, snap, inv, assetID)
		return
	}
	switch {
	case tail == "unlock" && r.Method == http.MethodPost:
		h.publicReviewUnlock(w, r, store, snap, ipHash, now)
	case tail == "profile" && r.Method == http.MethodPost:
		h.publicReviewProfile(w, r, store, snap, inv)
	case tail == "comments" && r.Method == http.MethodPost:
		h.publicReviewCreateComment(w, r, store, snap, inv, ipHash, now)
	default:
		reviewNotFound(w)
	}
}

func extractReviewInviteParam(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Review-Invite")); v != "" {
		return v
	}
	return strings.TrimSpace(r.URL.Query().Get("inv"))
}

func (h *Hub) verifyReviewInvite(ctx context.Context, store reviewShareStore, snapshotID, rawInv string, now time.Time) (*db.ReviewSnapshotInvite, string, string, int) {
	if len(rawInv) > 256 {
		return nil, "invalid_invite", "Invalid review invite", http.StatusForbidden
	}
	inviteID, sigB64, ok := strings.Cut(rawInv, ".")
	if !ok || !reviewInviteIDPattern.MatchString(inviteID) || sigB64 == "" || strings.Contains(sigB64, ".") {
		return nil, "invalid_invite", "Invalid review invite", http.StatusForbidden
	}
	gotSig, err := base64.RawURLEncoding.DecodeString(sigB64)
	if err != nil || len(gotSig) != sha256.Size {
		return nil, "invalid_invite", "Invalid review invite", http.StatusForbidden
	}
	inv, err := store.ReviewInviteByID(ctx, snapshotID, inviteID)
	if errors.Is(err, db.ErrReviewNotFound) {
		return nil, "invalid_invite", "Invalid review invite", http.StatusForbidden
	}
	if err != nil {
		return nil, "unavailable", "Review service is temporarily unavailable", http.StatusServiceUnavailable
	}
	wantSig := reviewInviteMAC(h.reviewInviteKey(), snapshotID, inv.ID, inv.ReviewerLabel)
	if !hmac.Equal(gotSig, wantSig) {
		return nil, "invalid_invite", "Invalid review invite", http.StatusForbidden
	}
	if inv.RevokedAt != nil {
		return nil, "invite_revoked", "This review invite has been revoked", http.StatusForbidden
	}
	if inv.ExpiresAt != nil && !now.Before(*inv.ExpiresAt) {
		return nil, "invite_expired", "This review invite has expired", http.StatusForbidden
	}
	return inv, "", "", 0
}

func (h *Hub) ensureReviewerIdentity(w http.ResponseWriter, r *http.Request, store reviewShareStore) (*db.ReviewReviewerIdentity, error) {
	if c, err := r.Cookie(reviewCookieName); err == nil && reviewTokenPattern.MatchString(c.Value) {
		sum := sha256.Sum256([]byte(c.Value))
		if existing, err := store.ReviewReviewerByCookieHash(r.Context(), hex.EncodeToString(sum[:])); err != nil {
			return nil, err
		} else if existing != nil {
			return existing, nil
		}
	}
	var rawBytes [32]byte
	if _, err := rand.Read(rawBytes[:]); err != nil {
		return nil, err
	}
	rawCookie := base64.RawURLEncoding.EncodeToString(rawBytes[:])
	sum := sha256.Sum256([]byte(rawCookie))
	cookieHash := hex.EncodeToString(sum[:])
	id, err := reviewID()
	if err != nil {
		return nil, err
	}
	reviewer, err := store.CreateReviewReviewer(r.Context(), id, cookieHash)
	if err != nil {
		return nil, err
	}
	secure := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     reviewCookieName,
		Value:    rawCookie,
		Path:     publicReviewPrefix,
		MaxAge:   90 * 24 * 3600,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	})
	return reviewer, nil
}

func (h *Hub) existingReviewerIdentity(r *http.Request, store reviewShareStore) (*db.ReviewReviewerIdentity, error) {
	c, err := r.Cookie(reviewCookieName)
	if err != nil || !reviewTokenPattern.MatchString(c.Value) {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(c.Value))
	return store.ReviewReviewerByCookieHash(r.Context(), hex.EncodeToString(sum[:]))
}

func reviewViewerPayload(displayName string, inv *db.ReviewSnapshotInvite) map[string]any {
	viewer := map[string]any{
		"display_name": displayName,
		"has_name":     displayName != "",
	}
	if inv != nil {
		viewer["invited_as"] = inv.ReviewerLabel
	}
	return viewer
}

func (h *Hub) ensureReviewUnlockedForViewer(ctx context.Context, store reviewShareStore, snap *db.ReviewSnapshot, reviewerID string, inv *db.ReviewSnapshotInvite, recordBypass bool) (bool, error) {
	if !snap.HasPasscode {
		return true, nil
	}
	unlocked, err := store.IsReviewUnlocked(ctx, snap.ID, reviewerID, snap.PasscodeVersion)
	if err != nil {
		return false, err
	}
	if !unlocked && inv != nil && inv.BypassPasscode {
		if recordBypass {
			if err := store.RecordReviewUnlock(ctx, snap.ID, reviewerID, snap.PasscodeVersion, inv.ID); err != nil {
				return false, err
			}
		}
		return true, nil
	}
	return unlocked, nil
}

func (h *Hub) publicReviewGet(w http.ResponseWriter, r *http.Request, store reviewShareStore, snap *db.ReviewSnapshot, inv *db.ReviewSnapshotInvite, now time.Time) {
	reviewer, err := h.ensureReviewerIdentity(w, r, store)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to initialize reviewer session")
		return
	}
	unlocked, err := h.ensureReviewUnlockedForViewer(r.Context(), store, snap, reviewer.ID, inv, true)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to check review unlock status")
		return
	}
	viewer := reviewViewerPayload(reviewer.DisplayName, inv)
	w.Header().Set("Content-Type", "application/json")
	if !unlocked {
		if r.Method == http.MethodHead {
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status":            "passcode_required",
			"requires_passcode": true,
			"unlocked":          false,
			"viewer":            viewer,
		})
		return
	}
	assets, err := store.ReviewSnapshotAssetsMeta(r.Context(), snap.ID)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to load review assets")
		return
	}
	comments, err := store.ReviewComments(r.Context(), snap.ID, reviewer.ID)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to load review comments")
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status":            reviewSnapshotStatus(*snap, now),
		"requires_passcode": snap.HasPasscode,
		"unlocked":          true,
		"locked":            snap.Locked,
		"review": map[string]any{
			"id":         snap.ID,
			"title":      snap.Title,
			"markdown":   snap.Markdown,
			"locked":     snap.Locked,
			"expires_at": snap.ExpiresAt,
			"created_at": snap.CreatedAt,
			"assets":     assets,
		},
		"comments": comments,
		"viewer":   viewer,
	})
}

func (h *Hub) publicReviewAsset(w http.ResponseWriter, r *http.Request, store reviewShareStore, snap *db.ReviewSnapshot, inv *db.ReviewSnapshotInvite, assetID string) {
	if snap.HasPasscode {
		bypass := inv != nil && inv.BypassPasscode
		reviewer, err := h.existingReviewerIdentity(r, store)
		if err != nil {
			reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to verify reviewer session")
			return
		}
		if reviewer == nil {
			if !bypass {
				reviewJSONError(w, http.StatusForbidden, "passcode_required", "Passcode unlock required")
				return
			}
		} else {
			unlocked, err := store.IsReviewUnlocked(r.Context(), snap.ID, reviewer.ID, snap.PasscodeVersion)
			if err != nil {
				reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to verify review unlock")
				return
			}
			if !unlocked && !bypass {
				reviewJSONError(w, http.StatusForbidden, "passcode_required", "Passcode unlock required")
				return
			}
		}
	}
	asset, err := store.ReviewSnapshotAsset(r.Context(), snap.ID, assetID)
	if errors.Is(err, db.ErrReviewNotFound) {
		reviewNotFound(w)
		return
	}
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to load review asset")
		return
	}
	if !serveReviewAssetBytes(w, r, asset) {
		reviewNotFound(w)
	}
}

func serveReviewAssetBytes(w http.ResponseWriter, r *http.Request, asset *db.ReviewSnapshotAsset) bool {
	data := asset.Data
	if asset.MimeType == "image/svg+xml" {
		cleaned, err := sanitizeSVGBytes(asset.Data)
		if err != nil {
			return false
		}
		data = cleaned
	}
	reviewHeaders(w)
	// Isolate standalone asset tabs via sandbox CSP while still allowing <img> rendering.
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Content-Type", asset.MimeType)
	w.Header().Set("Content-Disposition", contentDisposition("inline", asset.Filename))
	if r.Method == http.MethodGet {
		_, _ = w.Write(data)
	}
	return true
}

func decodePublicJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) bool {
	if !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		reviewJSONError(w, http.StatusBadRequest, "invalid_request", "JSON content-type required")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		reviewJSONError(w, http.StatusBadRequest, "invalid_request", "Invalid request JSON")
		return false
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		reviewJSONError(w, http.StatusBadRequest, "invalid_request", "Invalid request JSON")
		return false
	}
	return true
}

func (h *Hub) publicReviewUnlock(w http.ResponseWriter, r *http.Request, store reviewShareStore, snap *db.ReviewSnapshot, ipHash string, now time.Time) {
	reviewer, err := h.ensureReviewerIdentity(w, r, store)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to initialize reviewer session")
		return
	}
	var req struct {
		Passcode string `json:"passcode"`
	}
	if !decodePublicJSON(w, r, &req, 4<<10) {
		return
	}
	if !snap.HasPasscode {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"unlocked": true})
		return
	}
	// Strict brute-force limit per (ip_hash, snapshot_id) and per ip_hash.
	if !h.review.unlockLimit.allow("unlock:"+ipHash+":"+snap.ID, 1.0/30.0, 5, now) ||
		!h.review.unlockLimit.allow("unlock-ip:"+ipHash, 1.0/10.0, 15, now) {
		w.Header().Set("Retry-After", "30")
		reviewJSONError(w, http.StatusTooManyRequests, "rate_limited", "Too many unlock attempts; please wait before retrying")
		return
	}
	if !checkAdminPassword(snap.PasscodeHash, req.Passcode) {
		reviewJSONError(w, http.StatusForbidden, "invalid_passcode", "Incorrect passcode")
		return
	}
	if err := store.RecordReviewUnlock(r.Context(), snap.ID, reviewer.ID, snap.PasscodeVersion, ""); err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to save unlock state")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"unlocked": true})
}

func (h *Hub) publicReviewProfile(w http.ResponseWriter, r *http.Request, store reviewShareStore, snap *db.ReviewSnapshot, inv *db.ReviewSnapshotInvite) {
	reviewer, err := h.ensureReviewerIdentity(w, r, store)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to initialize reviewer session")
		return
	}
	unlocked, err := h.ensureReviewUnlockedForViewer(r.Context(), store, snap, reviewer.ID, inv, false)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to verify review unlock")
		return
	}
	if !unlocked {
		reviewJSONError(w, http.StatusForbidden, "passcode_required", "Passcode unlock required")
		return
	}
	var req struct {
		DisplayName string `json:"display_name"`
	}
	if !decodePublicJSON(w, r, &req, 4<<10) {
		return
	}
	name, err := validateDisplayName(req.DisplayName)
	if err != nil {
		reviewJSONError(w, http.StatusBadRequest, "invalid_display_name", err.Error())
		return
	}
	updated, err := store.UpdateReviewReviewerName(r.Context(), snap.ID, reviewer.ID, name)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to update display name")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"viewer": reviewViewerPayload(updated.DisplayName, inv),
	})
}

func (h *Hub) publicReviewCreateComment(w http.ResponseWriter, r *http.Request, store reviewShareStore, snap *db.ReviewSnapshot, inv *db.ReviewSnapshotInvite, ipHash string, now time.Time) {
	reviewer, err := h.ensureReviewerIdentity(w, r, store)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to initialize reviewer session")
		return
	}
	unlocked, err := h.ensureReviewUnlockedForViewer(r.Context(), store, snap, reviewer.ID, inv, false)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to verify review unlock")
		return
	}
	if !unlocked {
		reviewJSONError(w, http.StatusForbidden, "passcode_required", "Passcode unlock required")
		return
	}
	if snap.Locked {
		reviewJSONError(w, http.StatusLocked, "locked", "Comments are locked for this review")
		return
	}
	var req struct {
		SectionKey  string  `json:"section_key"`
		ParentID    *string `json:"parent_id"`
		Body        string  `json:"body"`
		DisplayName string  `json:"display_name"`
		QuoteText   string  `json:"quote_text"`
		QuotePrefix string  `json:"quote_prefix"`
		QuoteSuffix string  `json:"quote_suffix"`
		QuoteStart  *int    `json:"quote_start"`
		QuoteEnd    *int    `json:"quote_end"`
	}
	if !decodePublicJSON(w, r, &req, 16<<10) {
		return
	}
	sectionKey := strings.TrimSpace(req.SectionKey)
	if !reviewSectionKeyPattern.MatchString(sectionKey) {
		reviewJSONError(w, http.StatusBadRequest, "invalid_section", "Invalid section anchor")
		return
	}
	body := strings.TrimSpace(req.Body)
	if body == "" || utf8.RuneCountInString(body) > reviewMaxCommentLen || !utf8.ValidString(body) {
		reviewJSONError(w, http.StatusBadRequest, "invalid_comment", "Comment must be 1..4000 characters")
		return
	}
	quoteText := strings.TrimSpace(req.QuoteText)
	if !utf8.ValidString(quoteText) || utf8.RuneCountInString(quoteText) > reviewMaxQuoteLen {
		reviewJSONError(w, http.StatusBadRequest, "invalid_quote", "Quoted text must be valid UTF-8 up to 1000 characters")
		return
	}
	if !utf8.ValidString(req.QuotePrefix) || utf8.RuneCountInString(req.QuotePrefix) > reviewMaxQuoteAffixLen ||
		!utf8.ValidString(req.QuoteSuffix) || utf8.RuneCountInString(req.QuoteSuffix) > reviewMaxQuoteAffixLen {
		reviewJSONError(w, http.StatusBadRequest, "invalid_quote", "Quote context must be valid UTF-8 up to 256 characters")
		return
	}
	var quoteStart, quoteEnd *int
	if req.QuoteStart != nil || req.QuoteEnd != nil {
		if req.QuoteStart == nil || req.QuoteEnd == nil || *req.QuoteStart < 0 || *req.QuoteEnd <= *req.QuoteStart || *req.QuoteEnd > math.MaxInt32 {
			reviewJSONError(w, http.StatusBadRequest, "invalid_quote", "quote_start and quote_end must be non-negative 32-bit integers with quote_end > quote_start")
			return
		}
		qs, qe := *req.QuoteStart, *req.QuoteEnd
		quoteStart, quoteEnd = &qs, &qe
	}
	authorName := reviewer.DisplayName
	desiredName := req.DisplayName
	if strings.TrimSpace(desiredName) == "" && authorName == "" && inv != nil {
		desiredName = inv.ReviewerLabel
	}
	if strings.TrimSpace(desiredName) != "" {
		name, err := validateDisplayName(desiredName)
		if err != nil {
			reviewJSONError(w, http.StatusBadRequest, "invalid_display_name", err.Error())
			return
		}
		if name != reviewer.DisplayName {
			updated, err := store.UpdateReviewReviewerName(r.Context(), snap.ID, reviewer.ID, name)
			if err != nil {
				reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to save display name")
				return
			}
			reviewer = updated
		}
		authorName = reviewer.DisplayName
	}
	if authorName == "" {
		reviewJSONError(w, http.StatusBadRequest, "display_name_required", "Please enter a display name before commenting")
		return
	}
	if !h.review.writeLimit.allow("comment-ip:"+ipHash, 1.0/3.0, 10, now) ||
		!h.review.writeLimit.allow("comment-rev:"+reviewer.ID+":"+snap.ID, 1.0/2.0, 8, now) {
		w.Header().Set("Retry-After", "5")
		reviewJSONError(w, http.StatusTooManyRequests, "rate_limited", "Commenting too fast; please wait a moment")
		return
	}
	var parentID *string
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		p := strings.TrimSpace(*req.ParentID)
		parentID = &p
	}
	cid, err := reviewID()
	if err != nil {
		reviewJSONError(w, http.StatusInternalServerError, "internal", "Failed to allocate comment ID")
		return
	}
	var inviteID, inviteLabel string
	if inv != nil {
		inviteID = inv.ID
		inviteLabel = inv.ReviewerLabel
	}
	blocks := parseReviewMarkdownBlocks(snap.Markdown)
	labels := reviewSectionLabels(snap.Markdown)
	sectionLabel := resolveCommentSectionLabelFromBlocks(sectionKey, "", quoteText, blocks, labels)
	created, err := store.CreateReviewComment(r.Context(), db.ReviewComment{
		ID:           cid,
		SnapshotID:   snap.ID,
		ReviewerID:   reviewer.ID,
		ParentID:     parentID,
		SectionKey:   sectionKey,
		SectionLabel: sectionLabel,
		AuthorName:   authorName,
		AuthorRole:   "reviewer",
		Visibility:   "public",
		QuoteText:    quoteText,
		QuotePrefix:  req.QuotePrefix,
		QuoteSuffix:  req.QuoteSuffix,
		QuoteStart:   quoteStart,
		QuoteEnd:     quoteEnd,
		InviteID:     inviteID,
		InviteLabel:  inviteLabel,
		Body:         body,
		IPHash:       ipHash,
	})
	if errors.Is(err, db.ErrReviewCommentParent) {
		reviewJSONError(w, http.StatusBadRequest, "invalid_parent", "Parent comment not found")
		return
	}
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to save comment")
		return
	}
	h.wakeReviewDigest()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"comment": created,
		"viewer":  reviewViewerPayload(authorName, inv),
	})
}

func (h *Hub) reviewDigestLoop(ctx context.Context) {
	wake := h.review.digestWakeup()
	debounce := time.NewTimer(0)
	if !debounce.Stop() {
		select {
		case <-debounce.C:
		default:
		}
	}
	defer debounce.Stop()
	safety := time.NewTicker(reviewDigestSafetyTick)
	defer safety.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			debounce.Reset(reviewDigestQuietWindow)
		case <-debounce.C:
			if _, err := h.flushReviewDigests(ctx, reviewDigestQuietWindow); err != nil && ctx.Err() == nil {
				h.logf("review digest flush: %v", err)
			}
		case <-safety.C:
			if _, err := h.flushReviewDigests(ctx, reviewDigestQuietWindow); err != nil && ctx.Err() == nil {
				h.logf("review digest safety flush: %v", err)
			}
		}
	}
}

func (h *Hub) flushReviewDigests(ctx context.Context, quietWindow time.Duration) (int, error) {
	store := h.reviewStore()
	if store == nil {
		return 0, nil
	}
	h.review.digestMu.Lock()
	defer h.review.digestMu.Unlock()
	if !quiesceHeld(ctx) {
		if !h.quiesce.begin() {
			return 0, nil
		}
		defer h.quiesce.end()
	}
	now := time.Now().UTC()
	batches, err := store.PendingReviewCommentDigests(ctx, now.Add(-quietWindow), reviewDigestBatchLimit)
	if err != nil {
		return 0, err
	}
	digested := 0
	var firstErr error
	for _, batch := range batches {
		if len(batch.Comments) == 0 {
			continue
		}
		if _, _, err := h.deliverAndMarkReviewDigest(ctx, store, batch, now); err != nil {
			h.logf("review digest batch %s failed: %v", batch.Snapshot.ID, err)
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		digested += len(batch.Comments)
	}
	return digested, firstErr
}

func (h *Hub) deliverAndMarkReviewDigest(ctx context.Context, store reviewShareStore, batch db.ReviewCommentDigestBatch, now time.Time) (string, bool, error) {
	blocks := parseReviewMarkdownBlocks(batch.Snapshot.Markdown)
	sectionLabels := make(map[string]string, len(blocks))
	for _, b := range blocks {
		sectionLabels[b.key] = b.label
	}
	resolvedByComment := make(map[string]string, len(batch.Comments))
	for _, c := range batch.Comments {
		resolvedByComment[c.ID] = resolveCommentSectionLabelFromBlocks(c.SectionKey, c.SectionLabel, c.QuoteText, blocks, sectionLabels)
	}
	title, body := formatReviewDigestWithResolved(batch, resolvedByComment)
	notifyID := "review-digest-" + batch.Snapshot.ID
	if len(notifyID) > notifyIDMost {
		sum := sha256.Sum256([]byte(batch.Snapshot.ID))
		notifyID = "review-digest-" + hex.EncodeToString(sum[:16])
	}
	reviewLink := "/review-center/" + batch.Snapshot.ID
	notifyReq := notifyRequest{
		Title:     title,
		Body:      body,
		ID:        extwire.NotifyCollapseID(notifyID),
		Level:     levelActive,
		PushLevel: assistantwire.LevelP1,
		Link:      reviewLink,
	}
	notifyReq.Body = fitBody(notifyReq, "")
	res, err := h.deliverNotify(notifyReq, "", "", "")
	if err != nil {
		return "", false, err
	}
	h.echoReviewDigest(ctx, batch, resolvedByComment, reviewLink)
	commentIDs := make([]string, len(batch.Comments))
	for i, c := range batch.Comments {
		commentIDs[i] = c.ID
	}
	if err := store.MarkReviewCommentsDigested(ctx, commentIDs, now); err != nil {
		return "", false, err
	}
	return notifyReq.Body, res.Sent, nil
}

func resolveDigestSectionForComment(c db.ReviewComment, byComment map[string]string) string {
	if lbl := strings.TrimSpace(byComment[c.ID]); lbl != "" {
		return lbl
	}
	if lbl := strings.TrimSpace(c.SectionLabel); lbl != "" {
		return lbl
	}
	return c.SectionKey
}

func reviewDigestExcerpts(batch db.ReviewCommentDigestBatch, byComment map[string]string, limit int) string {
	start := 0
	if len(batch.Comments) > limit {
		start = len(batch.Comments) - limit
	}
	lines := make([]string, 0, len(batch.Comments)-start+1)
	for _, c := range batch.Comments[start:] {
		sec := resolveDigestSectionForComment(c, byComment)
		msg := strings.Join(strings.Fields(c.Body), " ")
		msg = truncateRunes(msg, 120)
		author := strings.TrimSpace(c.AuthorName)
		if author == "" {
			author = "Reviewer"
		}
		if q := strings.TrimSpace(strings.Join(strings.Fields(c.QuoteText), " ")); q != "" {
			lines = append(lines, fmt.Sprintf("- %s (%s · quote %q): %s", author, sec, truncateRunes(q, 50), msg))
		} else {
			lines = append(lines, fmt.Sprintf("- %s (%s): %s", author, sec, msg))
		}
	}
	return strings.Join(lines, "\n")
}

func formatReviewDigest(batch db.ReviewCommentDigestBatch) (title, body string) {
	blocks := parseReviewMarkdownBlocks(batch.Snapshot.Markdown)
	labels := make(map[string]string, len(blocks))
	for _, b := range blocks {
		labels[b.key] = b.label
	}
	byComment := make(map[string]string, len(batch.Comments))
	for _, c := range batch.Comments {
		byComment[c.ID] = resolveCommentSectionLabelFromBlocks(c.SectionKey, c.SectionLabel, c.QuoteText, blocks, labels)
	}
	return formatReviewDigestWithResolved(batch, byComment)
}

func formatReviewDigestWithResolved(batch db.ReviewCommentDigestBatch, byComment map[string]string) (title, body string) {
	n := len(batch.Comments)
	title = truncateRunes("Review: "+batch.Snapshot.Title, notifyTitleMost)

	authors := uniqueOrderedLabels(batch.Comments, func(c db.ReviewComment) string { return c.AuthorName }, 3)
	sections := uniqueOrderedLabels(batch.Comments, func(c db.ReviewComment) string {
		return resolveDigestSectionForComment(c, byComment)
	}, 3)

	countLabel := fmt.Sprintf("%d new comments", n)
	if n == 1 {
		countLabel = "1 new comment"
	}
	var parts []string
	parts = append(parts, countLabel)
	if authors != "" {
		parts = append(parts, "from "+authors)
	}
	if sections != "" {
		parts = append(parts, "on "+sections)
	}
	summaryLine := strings.Join(parts, " ")
	excerpts := reviewDigestExcerpts(batch, byComment, 3)
	if excerpts != "" {
		body = truncateRunes(summaryLine+"\n"+excerpts, notifyBodyMost)
	} else {
		body = truncateRunes(summaryLine, notifyBodyMost)
	}
	return title, body
}

// echoReviewDigest persists an external review comment summary into the Assistant Inbox
// and (best-effort) as a quiet non-waking bookkeeping note in an originating assistant conversation.
func (h *Hub) echoReviewDigest(ctx context.Context, batch db.ReviewCommentDigestBatch, byComment map[string]string, reviewLink string) {
	if len(batch.Comments) == 0 {
		return
	}
	targetMgr := h.defaultOwner(ctx)
	if batch.Snapshot.SourceMachine != "" && batch.Snapshot.SourceSession != "" {
		if owned := h.sessionOwner(batch.Snapshot.SourceMachine, batch.Snapshot.SourceSession); owned != "" {
			targetMgr = owned
		}
	}
	if targetMgr == "" || h.busConnOf(targetMgr) == nil {
		return
	}
	latest := batch.Comments[len(batch.Comments)-1]
	authors := uniqueOrderedLabels(batch.Comments, func(c db.ReviewComment) string { return c.AuthorName }, 3)
	excerpts := reviewDigestExcerpts(batch, byComment, 5)
	previewLine := fmt.Sprintf("%s (%s): %s",
		strings.TrimSpace(latest.AuthorName),
		resolveDigestSectionForComment(latest, byComment),
		truncateRunes(strings.Join(strings.Fields(latest.Body), " "), 120),
	)
	contextLines := []string{
		fmt.Sprintf("Snapshot: %s (%d new comment(s))", batch.Snapshot.Title, len(batch.Comments)),
		fmt.Sprintf("Manage & reply: %s", reviewLink),
	}
	if excerpts != "" {
		contextLines = append(contextLines, "", excerpts)
	}
	echoCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	round := assistantwire.InboxRound{
		Round:  assistantwire.RoundPoll,
		Replay: true,
		Sources: []assistantwire.InboxSource{{
			ID:   "review",
			Name: "External Review",
			Things: []connectorwire.InboxThing{{
				Thread:  "review:" + batch.Snapshot.ID,
				Kind:    "review_comment",
				Label:   "External Review",
				Title:   batch.Snapshot.Title,
				Sender:  authors,
				Preview: previewLine,
				Context: strings.Join(contextLines, "\n"),
				At:      latest.CreatedAt,
				Last:    latest.ID,
				URL:     reviewLink,
				Tier:    connectorwire.TierAction,
				Why:     "External reviewers posted new feedback on your shared snapshot.",
			}},
		}},
	}
	if _, err := callAssistant(echoCtx, h.asstOf(targetMgr), assistantwire.InboxCollectedMethod, round); err != nil {
		h.logf("review digest inbox echo (%s): %v", targetMgr, err)
	}

	if batch.Snapshot.SourceSession != "" {
		noteText := fmt.Sprintf("External review comments on **%s**:\n%s\n\n[Manage snapshot](%s)", batch.Snapshot.Title, excerpts, reviewLink)
		payload, err := json.Marshal(assistantwire.QuietMessageRequest{
			Text:           noteText,
			FromTitle:      "External Review",
			IdempotencyKey: "review-digest-" + batch.Snapshot.ID + "-" + latest.ID,
		})
		if err == nil {
			_, _ = callAssistant(echoCtx, h.asstOf(targetMgr), assistantwire.HTTPMethod, assistantwire.HTTPRequest{
				Method: http.MethodPost,
				Path:   "/api/v1/assistant/conversations/" + url.PathEscape(batch.Snapshot.SourceSession) + "/quiet-messages",
				Header: map[string][]string{
					"Content-Type":           {"application/json"},
					assistantwire.RoleHeader: {roleFull},
				},
				Body: payload,
			})
		}
	}
}

func uniqueOrderedLabels(comments []db.ReviewComment, pick func(db.ReviewComment) string, limit int) string {
	seen := make(map[string]bool, len(comments))
	var kept []string
	extra := 0
	for _, c := range comments {
		v := strings.TrimSpace(pick(c))
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		if len(kept) < limit {
			kept = append(kept, v)
		} else {
			extra++
		}
	}
	if len(kept) == 0 {
		return ""
	}
	out := strings.Join(kept, ", ")
	if extra > 0 {
		out += fmt.Sprintf(" (+%d more)", extra)
	}
	return out
}

func validateDisplayName(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("display name cannot contain control characters")
		}
	}
	n := utf8.RuneCountInString(trimmed)
	if n < 1 || n > reviewMaxNameLen {
		return "", errors.New("display name must be 1..40 characters")
	}
	return trimmed, nil
}

func validateReviewPasscode(raw string) error {
	if len(raw) < reviewMinPasscodeLen || len(raw) > reviewMaxPasscodeLen {
		return fmt.Errorf("passcode must be %d..%d bytes", reviewMinPasscodeLen, reviewMaxPasscodeLen)
	}
	if strings.TrimSpace(raw) == "" {
		return errors.New("passcode cannot be blank")
	}
	return nil
}

func sanitizeAssetFilename(name, ref string) string {
	base := strings.TrimSpace(name)
	if base == "" {
		base = path.Base(strings.ReplaceAll(ref, "\\", "/"))
	}
	base = filepath.Base(base)
	base = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '"' {
			return -1
		}
		return r
	}, base)
	if base == "" || base == "." || base == ".." {
		return "asset"
	}
	if len(base) > 120 {
		base = base[:120]
	}
	return base
}

func validateAndSanitizeReviewAsset(declaredMime string, data []byte) (string, []byte, error) {
	mt, _, err := mime.ParseMediaType(declaredMime)
	if err != nil {
		mt = ""
	}
	switch mt {
	case "image/png":
		if !bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
			return "", nil, errors.New("PNG header mismatch")
		}
		return mt, data, nil
	case "image/jpeg":
		if !bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
			return "", nil, errors.New("JPEG header mismatch")
		}
		return mt, data, nil
	case "image/gif":
		if !bytes.HasPrefix(data, []byte("GIF87a")) && !bytes.HasPrefix(data, []byte("GIF89a")) {
			return "", nil, errors.New("GIF header mismatch")
		}
		return mt, data, nil
	case "image/webp":
		if len(data) < 12 || !bytes.Equal(data[:4], []byte("RIFF")) || !bytes.Equal(data[8:12], []byte("WEBP")) {
			return "", nil, errors.New("WEBP header mismatch")
		}
		return mt, data, nil
	case "image/svg+xml":
		clean, err := sanitizeSVGBytes(data)
		if err != nil {
			return "", nil, err
		}
		return mt, clean, nil
	default:
		return "", nil, errors.New("unsupported asset mime type")
	}
}

var allowedSVGElements = map[string]bool{
	"svg": true, "g": true, "path": true, "rect": true, "circle": true, "ellipse": true,
	"line": true, "polyline": true, "polygon": true, "text": true, "tspan": true,
	"defs": true, "lineargradient": true, "radialgradient": true, "stop": true,
	"clippath": true, "mask": true, "pattern": true, "marker": true, "title": true,
	"desc": true, "symbol": true, "use": true,
}

const (
	svgXMLNamespace   = "http://www.w3.org/2000/svg"
	xlinkXMLNamespace = "http://www.w3.org/1999/xlink"
)

var allowedSVGAttrs = map[string]bool{
	"viewbox": true, "width": true, "height": true,
	"x": true, "y": true, "x1": true, "y1": true, "x2": true, "y2": true,
	"cx": true, "cy": true, "r": true, "rx": true, "ry": true,
	"d": true, "points": true, "transform": true, "fill": true, "fill-opacity": true,
	"fill-rule": true, "stroke": true, "stroke-width": true, "stroke-opacity": true,
	"stroke-linecap": true, "stroke-linejoin": true, "stroke-dasharray": true,
	"opacity": true, "id": true, "class": true, "preserveaspectratio": true,
	"offset": true, "stop-color": true, "stop-opacity": true,
	"gradientunits": true, "gradienttransform": true, "patternunits": true,
	"clip-path": true, "mask": true, "marker-start": true, "marker-mid": true, "marker-end": true,
	"markerwidth": true, "markerheight": true, "refx": true, "refy": true, "orient": true,
	"font-family": true, "font-size": true, "font-weight": true, "text-anchor": true,
	"dominant-baseline": true, "dx": true, "dy": true, "textlength": true,
	"href": true, "xlink:href": true, "role": true, "aria-label": true,
}

var cssPresentationSVGAttrs = map[string]bool{
	"fill": true, "stroke": true, "stop-color": true, "clip-path": true,
	"mask": true, "marker-start": true, "marker-mid": true, "marker-end": true,
	"transform": true, "gradienttransform": true, "font-family": true,
}

func isSafeSVGFragmentRef(val string) bool {
	if len(val) < 2 || val[0] != '#' {
		return false
	}
	for _, r := range val[1:] {
		if r <= 0x20 || r == 0x7f {
			return false
		}
		switch r {
		case '#', '/', '\\', ':', '?', '&', '"', '\'', '(', ')', '<', '>', ';':
			return false
		}
	}
	return true
}

func allSVGURLsAreLocalFragments(val string) bool {
	lower := strings.ToLower(val)
	pos := 0
	for {
		rel := strings.Index(lower[pos:], "url(")
		if rel < 0 {
			return true
		}
		start := pos + rel + len("url(")
		endRel := strings.IndexByte(lower[start:], ')')
		if endRel < 0 {
			return false
		}
		inner := strings.TrimSpace(lower[start : start+endRel])
		if len(inner) >= 2 && ((inner[0] == '"' && inner[len(inner)-1] == '"') || (inner[0] == '\'' && inner[len(inner)-1] == '\'')) {
			inner = strings.TrimSpace(inner[1 : len(inner)-1])
		}
		if !isSafeSVGFragmentRef(inner) {
			return false
		}
		pos = start + endRel + 1
	}
}

func stripASCIIControlsAndSpace(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] <= 0x20 || s[i] == 0x7f {
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// sanitizeSVGBytes parses an SVG XML stream and strips active/scriptable elements
// (<script>, <foreignObject>, etc.), foreign namespaces, event handlers (on*), external URLs, and unsafe attributes.
func sanitizeSVGBytes(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("SVG must be valid UTF-8")
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var out bytes.Buffer
	enc := xml.NewEncoder(&out)
	hasRootSVG := false
	rootClosed := false
	rootHasXLinkNS := false
	depth := 0
	skipDepth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, errors.New("invalid SVG XML")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if rootClosed {
				return nil, errors.New("SVG must have a single root element")
			}
			allowedNS := t.Name.Space == "" || t.Name.Space == svgXMLNamespace
			name := strings.ToLower(t.Name.Local)
			if !hasRootSVG {
				if skipDepth > 0 || name != "svg" || !allowedNS {
					return nil, errors.New("SVG root element must be <svg>")
				}
				hasRootSVG = true
			} else if skipDepth > 0 || !allowedNS || !allowedSVGElements[name] {
				skipDepth++
				continue
			}
			cleanAttrs := make([]xml.Attr, 0, len(t.Attr)+2)
			seenAttrs := make(map[string]bool, len(t.Attr)+2)
			if depth == 0 {
				cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: "xmlns"}, Value: svgXMLNamespace})
				seenAttrs["xmlns"] = true
				for _, a := range t.Attr {
					if strings.EqualFold(a.Name.Space, "xmlns") && strings.EqualFold(a.Name.Local, "xlink") && a.Value == xlinkXMLNamespace {
						cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: "xmlns:xlink"}, Value: xlinkXMLNamespace})
						seenAttrs["xmlns:xlink"] = true
						rootHasXLinkNS = true
						break
					}
				}
			}
			for _, a := range t.Attr {
				if (a.Name.Space == "" && strings.EqualFold(a.Name.Local, "xmlns")) || strings.EqualFold(a.Name.Space, "xmlns") {
					continue
				}
				attrLocal := strings.ToLower(a.Name.Local)
				attrName := attrLocal
				emitLocal := a.Name.Local
				isXLink := false
				if a.Name.Space != "" {
					if a.Name.Space == xlinkXMLNamespace || strings.EqualFold(a.Name.Space, "xlink") {
						attrName = "xlink:" + attrLocal
						emitLocal = "xlink:" + a.Name.Local
						isXLink = true
					} else {
						continue
					}
				}
				if strings.HasPrefix(attrName, "on") || !allowedSVGAttrs[attrName] || seenAttrs[attrName] {
					continue
				}
				val := strings.TrimSpace(a.Value)
				if attrName == "href" || attrName == "xlink:href" {
					// Only internal fragment references (#id) are permitted in frozen SVGs.
					if !isSafeSVGFragmentRef(val) {
						continue
					}
				}
				compactLower := strings.ToLower(stripASCIIControlsAndSpace(val))
				if strings.Contains(compactLower, "javascript:") || strings.Contains(compactLower, "vbscript:") || strings.Contains(compactLower, "data:") {
					continue
				}
				if cssPresentationSVGAttrs[attrName] && strings.ContainsRune(val, '\\') {
					continue
				}
				if strings.Contains(strings.ToLower(val), "url(") && !allSVGURLsAreLocalFragments(val) {
					continue
				}
				if isXLink && !rootHasXLinkNS && !seenAttrs["xmlns:xlink"] {
					cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: "xmlns:xlink"}, Value: xlinkXMLNamespace})
					seenAttrs["xmlns:xlink"] = true
				}
				seenAttrs[attrName] = true
				cleanAttrs = append(cleanAttrs, xml.Attr{Name: xml.Name{Local: emitLocal}, Value: a.Value})
			}
			outStart := xml.StartElement{Name: xml.Name{Local: t.Name.Local}, Attr: cleanAttrs}
			if err := enc.EncodeToken(outStart); err != nil {
				return nil, err
			}
			depth++
		case xml.EndElement:
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if err := enc.EncodeToken(xml.EndElement{Name: xml.Name{Local: t.Name.Local}}); err != nil {
				return nil, err
			}
			depth--
			if depth == 0 && hasRootSVG {
				rootClosed = true
			}
		case xml.CharData:
			if skipDepth > 0 {
				continue
			}
			if !hasRootSVG || rootClosed {
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, errors.New("invalid SVG XML")
				}
				continue
			}
			if err := enc.EncodeToken(t); err != nil {
				return nil, err
			}
		case xml.Comment, xml.Directive, xml.ProcInst:
			// Strip comments, DOCTYPE directives, and processing instructions.
			continue
		}
	}
	if !hasRootSVG {
		return nil, errors.New("missing <svg> root element")
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
