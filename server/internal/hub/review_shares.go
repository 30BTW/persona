package hub

import (
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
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
	"github.com/nwverse/persona/server/internal/hub/publicshare"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/publicpage"
	"github.com/nwverse/persona/server/internal/shareproof"
)

const (
	publicReviewPrefix      = publicshare.Prefix
	reviewPagePrefix        = "/r/"
	reviewAssetsPrefix      = "/review-assets/"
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

var reviewSectionKeyPattern = lazyre.New(`^[A-Za-z0-9._:-]{1,128}$`)

type reviewShareStore interface {
	publicshare.Store
	CreateReviewSnapshot(ctx context.Context, snap db.ReviewSnapshot, assets []db.ReviewSnapshotAsset) (db.ReviewSnapshot, error)
	ListReviewSnapshots(ctx context.Context, sourceMachine, sourceSession string) ([]db.ReviewSnapshot, error)
	ListReviewSnapshotsScoped(ctx context.Context, sourceMachine, sourceSession string, scope db.ReviewSnapshotListScope) ([]db.ReviewSnapshot, error)
	ReviewSnapshotByID(ctx context.Context, id string) (*db.ReviewSnapshot, []db.ReviewSnapshotAsset, []db.ReviewComment, error)
	UpdateReviewSnapshot(ctx context.Context, id string, upd db.ReviewSnapshotUpdate) (*db.ReviewSnapshot, error)
	RevokeReviewSnapshot(ctx context.Context, id string) (*db.ReviewSnapshot, error)
	UpdateReviewReviewerName(ctx context.Context, snapshotID, reviewerID, displayName string) (*db.ReviewReviewerIdentity, error)
	CreateReviewComment(ctx context.Context, c db.ReviewComment) (db.ReviewComment, error)
	CreateReviewInvite(ctx context.Context, inv db.ReviewSnapshotInvite) (db.ReviewSnapshotInvite, error)
	ListReviewInvites(ctx context.Context, snapshotID string) ([]db.ReviewSnapshotInvite, error)
	RevokeReviewInvite(ctx context.Context, snapshotID, inviteID string) (*db.ReviewSnapshotInvite, error)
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

func reviewHeaders(w http.ResponseWriter)  { publicshare.Headers(w) }
func reviewNotFound(w http.ResponseWriter) { publicshare.NotFound(w) }
func reviewJSONError(w http.ResponseWriter, status int, code, message string) {
	publicshare.Error(w, status, code, message)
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
	if !ok || !publicshare.ValidToken(rest) {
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

func reviewSnapshotStatus(snapshot db.ReviewSnapshot, now time.Time) string {
	return string(publicshare.Status(snapshot, now))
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
		mimeType, cleanData, err := publicshare.ValidateAsset(in.MimeType, decoded)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_asset", err)
			return
		}
		totalAssetBytes += len(cleanData)
		if totalAssetBytes > reviewMaxTotalAssets {
			writeErrCode(w, http.StatusBadRequest, "asset_limit", errors.New("total asset size exceeds 16 MiB"))
			return
		}
		aid, err := publicshare.NewID()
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

	snapID, err := publicshare.NewID()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", err)
		return
	}
	rawTok, tokHash, tokPreview, err := publicshare.NewToken()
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
	if !publicshare.ValidAssetID(assetID) {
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
	if !publicshare.WriteAsset(w, r, asset) {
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

	cid, err := publicshare.NewID()
	if err != nil {
		writeErrCode(w, http.StatusInternalServerError, "internal", errors.New("failed to allocate comment id"))
		return
	}
	evID := ""
	if parentID != nil {
		evID, _ = publicshare.NewID()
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
	evID, err := publicshare.NewID()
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
		SignedToken:    publicshare.SignInvite(h.reviewInviteKey(), inv.SnapshotID, inv.ID, inv.ReviewerLabel),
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
	invID, err := publicshare.NewID()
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

type reviewEndpoint struct {
	hub   *Hub
	store reviewShareStore
}

func (h *Hub) handlePublicReviewAPI(w http.ResponseWriter, r *http.Request) {
	store := h.reviewStore()
	publicshare.Serve(w, r, store, reviewEndpoint{h, store})
}

func (endpoint reviewEndpoint) Admit(w http.ResponseWriter, r *http.Request, tokenHash string, now time.Time) (string, func(), bool) {
	sourceKey, ipHash, authenticated := endpoint.hub.reviewIPHash(r, now)
	if authenticated {
		w.Header().Set(shareproof.Acknowledgement, shareproof.Accepted)
	}
	release, admitted := endpoint.hub.review.ingress.enter(sourceKey, tokenHash, now)
	return ipHash, release, admitted
}

func (endpoint reviewEndpoint) InviteKey() []byte { return endpoint.hub.reviewInviteKey() }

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

func (endpoint reviewEndpoint) Unlock(w http.ResponseWriter, r *http.Request, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, ipHash string, now time.Time) {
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
	if !endpoint.hub.review.unlockLimit.allow("unlock:"+ipHash+":"+snap.ID, 1.0/30.0, 5, now) ||
		!endpoint.hub.review.unlockLimit.allow("unlock-ip:"+ipHash, 1.0/10.0, 15, now) {
		w.Header().Set("Retry-After", "30")
		reviewJSONError(w, http.StatusTooManyRequests, "rate_limited", "Too many unlock attempts; please wait before retrying")
		return
	}
	if !checkAdminPassword(snap.PasscodeHash, req.Passcode) {
		reviewJSONError(w, http.StatusForbidden, "invalid_passcode", "Incorrect passcode")
		return
	}
	if err := endpoint.store.RecordReviewUnlock(r.Context(), snap.ID, reviewer.ID, snap.PasscodeVersion, ""); err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to save unlock state")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"unlocked": true})
}

func (endpoint reviewEndpoint) Profile(w http.ResponseWriter, r *http.Request, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, inv *db.ReviewSnapshotInvite) {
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
	updated, err := endpoint.store.UpdateReviewReviewerName(r.Context(), snap.ID, reviewer.ID, name)
	if err != nil {
		reviewJSONError(w, http.StatusServiceUnavailable, "unavailable", "Failed to update display name")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"viewer": publicshare.Viewer(updated.DisplayName, inv),
	})
}

func (endpoint reviewEndpoint) Comment(w http.ResponseWriter, r *http.Request, snap *db.ReviewSnapshot, reviewer *db.ReviewReviewerIdentity, inv *db.ReviewSnapshotInvite, ipHash string, now time.Time) {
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
			updated, err := endpoint.store.UpdateReviewReviewerName(r.Context(), snap.ID, reviewer.ID, name)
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
	if !endpoint.hub.review.writeLimit.allow("comment-ip:"+ipHash, 1.0/3.0, 10, now) ||
		!endpoint.hub.review.writeLimit.allow("comment-rev:"+reviewer.ID+":"+snap.ID, 1.0/2.0, 8, now) {
		w.Header().Set("Retry-After", "5")
		reviewJSONError(w, http.StatusTooManyRequests, "rate_limited", "Commenting too fast; please wait a moment")
		return
	}
	var parentID *string
	if req.ParentID != nil && strings.TrimSpace(*req.ParentID) != "" {
		p := strings.TrimSpace(*req.ParentID)
		parentID = &p
	}
	cid, err := publicshare.NewID()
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
	created, err := endpoint.store.CreateReviewComment(r.Context(), db.ReviewComment{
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
	endpoint.hub.wakeReviewDigest()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"comment": created,
		"viewer":  publicshare.Viewer(authorName, inv),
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
