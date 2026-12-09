package hub

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

type memUnlockRecord struct {
	version  int
	inviteID string
}

type memReviewStore struct {
	mu        sync.Mutex
	snapshots map[string]*db.ReviewSnapshot
	byHash    map[string]string
	assets    map[string]map[string]db.ReviewSnapshotAsset
	reviewers map[string]*db.ReviewReviewerIdentity
	byCookie  map[string]string
	unlocks   map[string]memUnlockRecord
	comments  map[string][]db.ReviewComment
	events    map[string][]db.ReviewCommentEvent
	invites   map[string][]db.ReviewSnapshotInvite
	digested  map[string]time.Time
}

func newMemReviewStore() *memReviewStore {
	return &memReviewStore{
		snapshots: map[string]*db.ReviewSnapshot{},
		byHash:    map[string]string{},
		assets:    map[string]map[string]db.ReviewSnapshotAsset{},
		reviewers: map[string]*db.ReviewReviewerIdentity{},
		byCookie:  map[string]string{},
		unlocks:   map[string]memUnlockRecord{},
		comments:  map[string][]db.ReviewComment{},
		events:    map[string][]db.ReviewCommentEvent{},
		invites:   map[string][]db.ReviewSnapshotInvite{},
		digested:  map[string]time.Time{},
	}
}

func (m *memReviewStore) CreateReviewSnapshot(_ context.Context, snap db.ReviewSnapshot, assets []db.ReviewSnapshotAsset) (db.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	snap.CreatedAt = now
	snap.UpdatedAt = now
	snap.HasPasscode = snap.PasscodeHash != ""
	snap.AssetCount = len(assets)
	cp := snap
	m.snapshots[snap.ID] = &cp
	m.byHash[snap.TokenHash] = snap.ID
	m.assets[snap.ID] = map[string]db.ReviewSnapshotAsset{}
	for _, a := range assets {
		a.SnapshotID = snap.ID
		a.CreatedAt = now
		m.assets[snap.ID][a.ID] = a
	}
	return cp, nil
}

func (m *memReviewStore) ListReviewSnapshots(ctx context.Context, sourceMachine, sourceSession string) ([]db.ReviewSnapshot, error) {
	return m.ListReviewSnapshotsScoped(ctx, sourceMachine, sourceSession, db.ReviewSnapshotListScope{})
}

func (m *memReviewStore) ListReviewSnapshotsScoped(_ context.Context, sourceMachine, sourceSession string, scope db.ReviewSnapshotListScope) ([]db.ReviewSnapshot, error) {
	if scope.RestrictToAllowed && len(scope.AllowedMachines) == 0 {
		return []db.ReviewSnapshot{}, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []db.ReviewSnapshot
	for _, s := range m.snapshots {
		if sourceMachine != "" && s.SourceMachine != sourceMachine {
			continue
		}
		if sourceSession != "" && s.SourceSession != sourceSession {
			continue
		}
		if scope.RestrictToAllowed && (s.SourceMachine == "" || !slices.Contains(scope.AllowedMachines, s.SourceMachine)) {
			continue
		}
		if len(scope.ExcludedMachines) > 0 && slices.Contains(scope.ExcludedMachines, s.SourceMachine) {
			continue
		}
		cp := *s
		m.populateCountsLocked(&cp)
		out = append(out, cp)
	}
	slices.SortFunc(out, func(a, b db.ReviewSnapshot) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if a.CreatedAt.After(b.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	if len(out) > 200 {
		out = out[:200]
	}
	return out, nil
}

func (m *memReviewStore) ReviewSnapshotByID(_ context.Context, id string) (*db.ReviewSnapshot, []db.ReviewSnapshotAsset, []db.ReviewComment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, nil, nil, db.ErrReviewNotFound
	}
	cp := *s
	var assets []db.ReviewSnapshotAsset
	for _, a := range m.assets[id] {
		a.Data = nil
		assets = append(assets, a)
	}
	comments := append([]db.ReviewComment(nil), m.comments[id]...)
	m.populateCountsLocked(&cp)
	return &cp, assets, comments, nil
}

func (m *memReviewStore) populateCountsLocked(s *db.ReviewSnapshot) {
	s.AssetCount = len(m.assets[s.ID])
	s.CommentCount = len(m.comments[s.ID])
	unread, openCnt, resolvedCnt := 0, 0, 0
	for _, c := range m.comments[s.ID] {
		role := c.AuthorRole
		if role == "" {
			role = "reviewer"
		}
		if role == "reviewer" {
			if s.OwnerSeenAt == nil || c.CreatedAt.After(*s.OwnerSeenAt) {
				unread++
			}
			if c.ParentID == nil {
				switch c.ResolutionStatus {
				case "", "open", "in_progress":
					openCnt++
				case "resolved", "wontfix":
					resolvedCnt++
				}
			}
		}
	}
	s.UnreadCommentCount = unread
	s.OpenCommentCount = openCnt
	s.ResolvedCommentCount = resolvedCnt
}

func (m *memReviewStore) unreadLocked(s *db.ReviewSnapshot) int {
	cp := *s
	m.populateCountsLocked(&cp)
	return cp.UnreadCommentCount
}

func (m *memReviewStore) ReviewSnapshotByTokenHash(_ context.Context, tokenHash string) (*db.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byHash[tokenHash]
	if !ok {
		return nil, db.ErrReviewNotFound
	}
	cp := *m.snapshots[id]
	return &cp, nil
}

func (m *memReviewStore) UpdateReviewSnapshot(_ context.Context, id string, upd db.ReviewSnapshotUpdate) (*db.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, db.ErrReviewNotFound
	}
	if upd.Title != nil {
		s.Title = *upd.Title
	}
	if upd.Locked != nil {
		s.Locked = *upd.Locked
	}
	if upd.PasscodeHash != nil {
		s.PasscodeHash = *upd.PasscodeHash
		s.HasPasscode = s.PasscodeHash != ""
	}
	if upd.BumpPasscode {
		s.PasscodeVersion++
	}
	if upd.ClearExpiry {
		s.ExpiresAt = nil
	} else if upd.ExpiresAt != nil {
		t := *upd.ExpiresAt
		s.ExpiresAt = &t
	}
	s.UpdatedAt = time.Now().UTC()
	cp := *s
	cp.CommentCount = len(m.comments[id])
	cp.AssetCount = len(m.assets[id])
	return &cp, nil
}

func (m *memReviewStore) RevokeReviewSnapshot(_ context.Context, id string) (*db.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, db.ErrReviewNotFound
	}
	if s.RevokedAt == nil {
		now := time.Now().UTC()
		s.RevokedAt = &now
	}
	s.UpdatedAt = time.Now().UTC()
	cp := *s
	cp.CommentCount = len(m.comments[id])
	cp.AssetCount = len(m.assets[id])
	return &cp, nil
}

func (m *memReviewStore) ReviewSnapshotAssetsMeta(_ context.Context, snapshotID string) ([]db.ReviewSnapshotAsset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []db.ReviewSnapshotAsset{}
	for _, a := range m.assets[snapshotID] {
		a.Data = nil
		out = append(out, a)
	}
	return out, nil
}

func (m *memReviewStore) ReviewSnapshotAsset(_ context.Context, snapshotID, assetID string) (*db.ReviewSnapshotAsset, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	a, ok := m.assets[snapshotID][assetID]
	if !ok {
		return nil, db.ErrReviewNotFound
	}
	return &a, nil
}

func (m *memReviewStore) ReviewReviewerByCookieHash(_ context.Context, cookieHash string) (*db.ReviewReviewerIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.byCookie[cookieHash]
	if !ok {
		return nil, nil
	}
	r := m.reviewers[id]
	r.LastSeenAt = time.Now().UTC()
	cp := *r
	return &cp, nil
}

func (m *memReviewStore) CreateReviewReviewer(_ context.Context, id, cookieHash string) (*db.ReviewReviewerIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	r := &db.ReviewReviewerIdentity{
		ID: id, CookieHash: cookieHash, CreatedAt: now, UpdatedAt: now, LastSeenAt: now,
	}
	m.reviewers[id] = r
	m.byCookie[cookieHash] = id
	cp := *r
	return &cp, nil
}

func (m *memReviewStore) UpdateReviewReviewerName(_ context.Context, snapshotID, reviewerID, displayName string) (*db.ReviewReviewerIdentity, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.reviewers[reviewerID]
	if !ok {
		return nil, errors.New("reviewer missing")
	}
	r.DisplayName = displayName
	r.UpdatedAt = time.Now().UTC()
	if snapshotID != "" {
		cs := m.comments[snapshotID]
		for i := range cs {
			if cs[i].ReviewerID == reviewerID {
				cs[i].AuthorName = displayName
			}
		}
	}
	cp := *r
	return &cp, nil
}

func (m *memReviewStore) IsReviewUnlocked(_ context.Context, snapshotID, reviewerID string, passcodeVersion int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec, ok := m.unlocks[snapshotID+":"+reviewerID]
	if !ok || rec.version != passcodeVersion {
		return false, nil
	}
	if rec.inviteID == "" {
		return true, nil
	}
	now := time.Now().UTC()
	for _, inv := range m.invites[snapshotID] {
		if inv.ID == rec.inviteID {
			return inv.BypassPasscode && inv.RevokedAt == nil && (inv.ExpiresAt == nil || now.Before(*inv.ExpiresAt)), nil
		}
	}
	return false, nil
}

func (m *memReviewStore) RecordReviewUnlock(_ context.Context, snapshotID, reviewerID string, passcodeVersion int, inviteID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := snapshotID + ":" + reviewerID
	if prev, ok := m.unlocks[key]; ok && inviteID != "" && prev.version == passcodeVersion && prev.inviteID == "" {
		return nil
	}
	m.unlocks[key] = memUnlockRecord{version: passcodeVersion, inviteID: inviteID}
	return nil
}

func (m *memReviewStore) ReviewComments(_ context.Context, snapshotID, viewerReviewerID string) ([]db.ReviewComment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]db.ReviewComment, 0, len(m.comments[snapshotID]))
	for _, c := range m.comments[snapshotID] {
		if c.Visibility == "internal" {
			continue
		}
		c.IsMine = viewerReviewerID != "" && c.ReviewerID != "" && c.ReviewerID == viewerReviewerID
		out = append(out, c)
	}
	return out, nil
}

func (m *memReviewStore) CreateReviewComment(_ context.Context, c db.ReviewComment) (db.ReviewComment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c.ParentID != nil && *c.ParentID != "" {
		found := false
		for _, existing := range m.comments[c.SnapshotID] {
			if existing.ID == *c.ParentID {
				found = true
				break
			}
		}
		if !found {
			return db.ReviewComment{}, db.ErrReviewCommentParent
		}
	}
	if c.AuthorRole == "" {
		c.AuthorRole = "reviewer"
	}
	if c.Visibility == "" {
		c.Visibility = "public"
	}
	if c.ResolutionStatus == "" {
		c.ResolutionStatus = "open"
	}
	now := time.Now().UTC()
	c.CreatedAt = now
	c.UpdatedAt = now
	c.IsMine = c.ReviewerID != ""
	m.comments[c.SnapshotID] = append(m.comments[c.SnapshotID], c)
	if c.ParentID != nil && *c.ParentID != "" && c.EventID != "" {
		m.events[c.SnapshotID] = append(m.events[c.SnapshotID], db.ReviewCommentEvent{
			ID:         c.EventID,
			SnapshotID: c.SnapshotID,
			CommentID:  *c.ParentID,
			ActorRole:  c.AuthorRole,
			ActorName:  c.AuthorName,
			EventKind:  "reply",
			Note:       c.Body,
			CreatedAt:  now,
		})
	}
	if c.AuthorRole == "owner" {
		m.digested[c.ID] = now
	}
	return c, nil
}

func (m *memReviewStore) UpdateReviewCommentResolution(_ context.Context, snapshotID, commentID string, upd db.ReviewCommentResolutionUpdate) (*db.ReviewComment, *db.ReviewCommentEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cs := m.comments[snapshotID]
	for i := range cs {
		if cs[i].ID != commentID {
			continue
		}
		prev := cs[i].ResolutionStatus
		if prev == "" {
			prev = "open"
		}
		next := prev
		if upd.ResolutionStatus != nil && *upd.ResolutionStatus != "" {
			next = *upd.ResolutionStatus
		}
		note := cs[i].ResolutionNote
		if upd.ResolutionNote != nil {
			note = *upd.ResolutionNote
		}
		refSnap := cs[i].ResolvedInSnapshotID
		if upd.ResolvedInSnapshotID != nil {
			refSnap = *upd.ResolvedInSnapshotID
		}
		now := upd.Now
		if now.IsZero() {
			now = time.Now().UTC()
		}
		cs[i].ResolutionStatus = next
		cs[i].ResolutionNote = note
		cs[i].ResolvedInSnapshotID = refSnap
		cs[i].UpdatedAt = now
		if next == "resolved" || next == "wontfix" {
			cs[i].ResolvedBy = upd.ResolvedBy
			t := now
			cs[i].ResolvedAt = &t
		} else {
			cs[i].ResolvedAt = nil
		}
		kind := "resolution_note"
		refSession := ""
		evNote := note
		if upd.HandoffSessionID != nil && *upd.HandoffSessionID != "" {
			kind = "handoff_session"
			refSession = *upd.HandoffSessionID
			if upd.ResolutionNote == nil {
				evNote = refSession
			}
		} else if upd.ResolvedInSnapshotID != nil && refSnap != "" {
			kind = "linked_snapshot"
		} else if upd.ResolutionStatus != nil && next != prev {
			kind = "status_change"
		}
		ev := db.ReviewCommentEvent{
			ID:            upd.EventID,
			SnapshotID:    snapshotID,
			CommentID:     commentID,
			ActorRole:     upd.ActorRole,
			ActorName:     upd.ActorName,
			EventKind:     kind,
			FromStatus:    prev,
			ToStatus:      next,
			Note:          evNote,
			RefSnapshotID: refSnap,
			RefSessionID:  refSession,
			CreatedAt:     now,
		}
		m.events[snapshotID] = append(m.events[snapshotID], ev)
		cp := cs[i]
		evCp := ev
		return &cp, &evCp, nil
	}
	return nil, nil, db.ErrReviewCommentNotFound
}

func (m *memReviewStore) ReviewCommentEvents(_ context.Context, snapshotID string) ([]db.ReviewCommentEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]db.ReviewCommentEvent(nil), m.events[snapshotID]...), nil
}

func (m *memReviewStore) CreateReviewInvite(_ context.Context, inv db.ReviewSnapshotInvite) (db.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.snapshots[inv.SnapshotID]; !ok {
		return db.ReviewSnapshotInvite{}, db.ErrReviewNotFound
	}
	inv.CreatedAt = time.Now().UTC()
	m.invites[inv.SnapshotID] = append(m.invites[inv.SnapshotID], inv)
	return inv, nil
}

func (m *memReviewStore) ListReviewInvites(_ context.Context, snapshotID string) ([]db.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.invites[snapshotID]
	out := make([]db.ReviewSnapshotInvite, 0, len(src))
	for i := len(src) - 1; i >= 0; i-- {
		out = append(out, src[i])
	}
	return out, nil
}

func (m *memReviewStore) ReviewInviteByID(_ context.Context, snapshotID, inviteID string) (*db.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, inv := range m.invites[snapshotID] {
		if inv.ID == inviteID {
			cp := inv
			return &cp, nil
		}
	}
	return nil, db.ErrReviewNotFound
}

func (m *memReviewStore) RevokeReviewInvite(_ context.Context, snapshotID, inviteID string) (*db.ReviewSnapshotInvite, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := m.invites[snapshotID]
	for i := range list {
		if list[i].ID == inviteID {
			if list[i].RevokedAt == nil {
				now := time.Now().UTC()
				list[i].RevokedAt = &now
			}
			for key, rec := range m.unlocks {
				if strings.HasPrefix(key, snapshotID+":") && rec.inviteID == inviteID {
					delete(m.unlocks, key)
				}
			}
			cp := list[i]
			return &cp, nil
		}
	}
	return nil, db.ErrReviewNotFound
}

func (m *memReviewStore) MarkReviewInviteUsed(_ context.Context, inviteID string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	for snapID := range m.invites {
		for i := range m.invites[snapID] {
			if m.invites[snapID][i].ID == inviteID {
				t := at.UTC()
				m.invites[snapID][i].LastUsedAt = &t
				return nil
			}
		}
	}
	return nil
}

func (m *memReviewStore) PendingReviewCommentDigests(_ context.Context, createdBefore time.Time, limit int) ([]db.ReviewCommentDigestBatch, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if createdBefore.IsZero() {
		createdBefore = time.Now().UTC()
	}
	if limit <= 0 {
		limit = 100
	}
	now := time.Now().UTC()
	type row struct {
		snap    db.ReviewSnapshot
		comment db.ReviewComment
	}
	var rows []row
	for snapID, cs := range m.comments {
		snap, ok := m.snapshots[snapID]
		if !ok || snap.RevokedAt != nil || (snap.ExpiresAt != nil && !now.Before(*snap.ExpiresAt)) {
			continue
		}
		for _, c := range cs {
			if c.AuthorRole == "owner" {
				continue
			}
			if _, ok := m.digested[c.ID]; ok {
				continue
			}
			if c.CreatedAt.After(createdBefore) {
				continue
			}
			rows = append(rows, row{snap: *snap, comment: c})
		}
	}
	slices.SortFunc(rows, func(a, b row) int {
		if !a.comment.CreatedAt.Equal(b.comment.CreatedAt) {
			if a.comment.CreatedAt.Before(b.comment.CreatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.comment.ID, b.comment.ID)
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	var batches []db.ReviewCommentDigestBatch
	bySnap := map[string]int{}
	for _, r := range rows {
		idx, ok := bySnap[r.snap.ID]
		if !ok {
			idx = len(batches)
			bySnap[r.snap.ID] = idx
			batches = append(batches, db.ReviewCommentDigestBatch{Snapshot: r.snap})
		}
		batches[idx].Comments = append(batches[idx].Comments, r.comment)
	}
	return batches, nil
}

func (m *memReviewStore) MarkReviewCommentsDigested(_ context.Context, commentIDs []string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if at.IsZero() {
		at = time.Now().UTC()
	}
	for _, id := range commentIDs {
		if _, exists := m.digested[id]; !exists {
			m.digested[id] = at.UTC()
		}
	}
	return nil
}

func (m *memReviewStore) MarkReviewSnapshotSeen(_ context.Context, id string, at time.Time) (*db.ReviewSnapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snapshots[id]
	if !ok {
		return nil, db.ErrReviewNotFound
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	u := at.UTC()
	if s.OwnerSeenAt == nil || u.After(*s.OwnerSeenAt) {
		s.OwnerSeenAt = &u
	}
	cp := *s
	m.populateCountsLocked(&cp)
	return &cp, nil
}

type fakeReviewHubStore struct {
	Store
	*memReviewStore
}

func newTestReviewHub(t *testing.T) (*Hub, *memReviewStore, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	reviewDir := filepath.Join(dir, "web", "public-review")
	if err := os.MkdirAll(filepath.Join(reviewDir, "review-assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reviewDir, "index.html"), []byte("<!doctype html><html><body>review-app</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(reviewDir, "review-assets", "app.js"), []byte("console.log('review');"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Put a distinct main web app index.html to assert /r/ never falls back to it.
	if err := os.WriteFile(filepath.Join(dir, "web", "index.html"), []byte("<!doctype html><html><body>main-app</body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	mem := newMemReviewStore()
	cfg := &Config{
		dir:       dir,
		PublicURL: "https://hub.example.test",
		Token:     "master-secret-token",
	}
	h := &Hub{
		cfg:    cfg,
		store:  &fakeReviewHubStore{memReviewStore: mem},
		logger: log.New(io.Discard, "", 0),
	}
	return h, mem, h.routes()
}

func assertReviewHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if got := w.Header().Get("X-Robots-Tag"); got != "noindex, noarchive, nofollow" {
		t.Fatalf("X-Robots-Tag = %q", got)
	}
	if got := w.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
	if got := w.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
		t.Fatalf("Cross-Origin-Resource-Policy = %q", got)
	}
	if got := w.Header().Get("Content-Security-Policy"); got == "" {
		t.Fatal("missing Content-Security-Policy")
	}
}

func TestReviewRedactionInLogsAndRoutes(t *testing.T) {
	tok := "abcdefghijklmnopqrstuvwxyz0123456789ABCD"
	for _, p := range []string{
		"/r/" + tok,
		"/api/public/reviews/" + tok,
		"/api/public/reviews/" + tok + "/comments",
		"/api/public/reviews/" + tok + "/assets/asset12345",
	} {
		if got := loggedPath(p); strings.Contains(got, tok) || strings.Contains(got, "asset12345") {
			t.Fatalf("loggedPath(%q) leaked secret/id: %q", p, got)
		}
		if got := routeOf(httptest.NewRequest(http.MethodGet, p, nil)); strings.Contains(got, tok) {
			t.Fatalf("routeOf(%q) leaked secret: %q", p, got)
		}
	}

	h, _, _ := newTestReviewHub(t)
	var logBuf bytes.Buffer
	h.logger = log.New(&logBuf, "", 0)
	panicking := recoverPanics(h, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("sensitive-panic-token-" + tok)
	}))
	w := httptest.NewRecorder()
	panicking.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/public/reviews/"+tok, nil))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d", w.Code)
	}
	assertReviewHeaders(t, w)
	if strings.Contains(w.Body.String(), tok) || strings.Contains(logBuf.String(), tok) {
		t.Fatal("panic response or log leaked token")
	}
}

func TestReviewLifecyclePasscodeLockRevokeAndIdentityIsolation(t *testing.T) {
	h, mem, handler := newTestReviewHub(t)

	// 1. Create requires confirmed: true
	unconfirmedBody := `{"title":"Arch","markdown":"# Hi","confirmed":false}`
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares", strings.NewReader(unconfirmedBody))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "confirmation_required") {
		t.Fatalf("expected confirmation_required, got %d %s", w.Code, w.Body.String())
	}

	// 2. SVG asset sanitization strips scripts/events/foreignObject/javascript URLs
	dirtySVG := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" onload="alert(1)"><script>alert(2)</script><foreignObject><div>x</div></foreignObject><a href="javascript:alert(3)"><rect width="10" height="10"/></a><circle cx="5" cy="5" r="4" onclick="alert(4)"/></svg>`
	createPayload := map[string]any{
		"title":          "Design Spec",
		"markdown":       "# Overview\n\n![diagram](./arch.svg)",
		"source_machine": "mac",
		"source_session": "sess1",
		"passcode":       "secret-pass",
		"confirmed":      true,
		"assets": []map[string]any{
			{
				"original_ref": "./arch.svg",
				"filename":     "arch.svg",
				"mime_type":    "image/svg+xml",
				"data_base64":  base64.StdEncoding.EncodeToString([]byte(dirtySVG)),
			},
		},
	}
	cb, _ := json.Marshal(createPayload)
	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares", bytes.NewReader(cb))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", w.Code, w.Body.String())
	}
	var createResp struct {
		Review struct {
			ID          string `json:"id"`
			HasPasscode bool   `json:"has_passcode"`
			AssetCount  int    `json:"asset_count"`
		} `json:"review"`
		PublicURL string `json:"public_url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &createResp); err != nil {
		t.Fatal(err)
	}
	if !createResp.Review.HasPasscode || createResp.Review.AssetCount != 1 {
		t.Fatalf("unexpected createResp: %+v", createResp)
	}
	rawToken := strings.TrimPrefix(createResp.PublicURL, "https://hub.example.test/r/")
	if len(rawToken) < 40 {
		t.Fatalf("token too short: %q", rawToken)
	}
	if _, stored := mem.snapshots[createResp.Review.ID]; !stored {
		t.Fatal("snapshot missing from store")
	}
	if mem.snapshots[createResp.Review.ID].TokenHash == rawToken {
		t.Fatal("raw token stored instead of hash")
	}

	// 3. /r/<token> works directly on Hub AND never falls back to main app on invalid /r paths
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://hub.example.test/r/"+rawToken, nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "review-app") {
		t.Fatalf("review page failed: %d %s", w.Code, w.Body.String())
	}
	assertReviewHeaders(t, w)

	for _, bad := range []string{"/r", "/r/", "/r/short", "/public-review/index.html"} {
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://hub.example.test"+bad, nil))
		if w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "main-app") {
			t.Fatalf("%s fell through or returned %d: %s", bad, w.Code, w.Body.String())
		}
		assertReviewHeaders(t, w)
	}

	// 4. First GET /api/public/reviews/<token> issues HttpOnly SameSite=Lax scoped cookie and enforces passcode gate
	w = httptest.NewRecorder()
	r1 := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken, nil)
	r1.RemoteAddr = "198.51.100.10:1234"
	handler.ServeHTTP(w, r1)
	if w.Code != http.StatusOK {
		t.Fatalf("public GET failed: %d %s", w.Code, w.Body.String())
	}
	assertReviewHeaders(t, w)
	if strings.Contains(w.Body.String(), "Design Spec") || strings.Contains(w.Body.String(), "# Overview") {
		t.Fatal("passcode-protected snapshot leaked title or markdown before unlock")
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != reviewCookieName || !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode || cookies[0].Path != publicReviewPrefix {
		t.Fatalf("unexpected cookie attributes: %+v", cookies)
	}
	reviewer1Cookie := cookies[0]

	// 5. Wrong passcode fails and eventually rate-limits; correct passcode unlocks
	for i := 0; i < 5; i++ {
		req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/unlock", strings.NewReader(`{"passcode":"wrong"}`))
		req.RemoteAddr = "198.51.100.10:1234"
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(reviewer1Cookie)
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("attempt %d: expected 403, got %d", i, w.Code)
		}
	}
	// 6th attempt from same IP hits rate limit
	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/unlock", strings.NewReader(`{"passcode":"secret-pass"}`))
	req.RemoteAddr = "198.51.100.10:1234"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("expected 429 rate_limited, got %d", w.Code)
	}

	// Reviewer 1 moves to a different Wi-Fi IP with same cookie -> unlocks cleanly & keeps identity
	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/unlock", strings.NewReader(`{"passcode":"secret-pass"}`))
	req.RemoteAddr = "203.0.113.55:4444"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("unlock on new IP failed: %d %s", w.Code, w.Body.String())
	}

	// Fetch unlocked review + asset
	req = httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken, nil)
	req.RemoteAddr = "203.0.113.55:4444"
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Design Spec") {
		t.Fatalf("unlocked GET failed: %d %s", w.Code, w.Body.String())
	}
	var pubGet struct {
		Review struct {
			Assets []struct {
				ID string `json:"id"`
			} `json:"assets"`
		} `json:"review"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &pubGet)
	assetID := pubGet.Review.Assets[0].ID

	// Asset endpoint rejects without unlocked cookie, serves sanitized SVG with unlocked cookie
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken+"/assets/"+assetID, nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for locked asset without cookie, got %d", w.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken+"/assets/"+assetID, nil)
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "image/svg+xml" || w.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("asset fetch failed: %d ct=%q csp=%q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Content-Security-Policy"))
	}
	svgOut := w.Body.String()
	for _, bad := range []string{"<script", "<foreignObject", "onload", "onclick", "javascript:"} {
		if strings.Contains(strings.ToLower(svgOut), strings.ToLower(bad)) {
			t.Fatalf("sanitized SVG still contained %q: %s", bad, svgOut)
		}
	}

	// 6. Reviewer 1 comments, then Reviewer 2 behind same NAT IP unlocks and comments with distinct identity
	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", strings.NewReader(`{"section_key":"sec-1","body":"First thought","display_name":"Alice"}`))
	req.RemoteAddr = "203.0.113.55:4444"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("comment 1 failed: %d %s", w.Code, w.Body.String())
	}
	var c1Resp struct {
		Comment struct {
			ID     string `json:"id"`
			IsMine bool   `json:"is_mine"`
		} `json:"comment"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &c1Resp)

	// Reviewer 2 from exact same IP 203.0.113.55 without cookie
	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/unlock", strings.NewReader(`{"passcode":"secret-pass"}`))
	req.RemoteAddr = "203.0.113.55:5555"
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("reviewer 2 unlock failed: %d", w.Code)
	}
	reviewer2Cookie := w.Result().Cookies()[0]
	if reviewer2Cookie.Value == reviewer1Cookie.Value {
		t.Fatal("same NAT IP merged two distinct reviewers")
	}

	replyBody, _ := json.Marshal(map[string]any{
		"section_key":  "sec-1",
		"parent_id":    c1Resp.Comment.ID,
		"body":         "Reply from Bob",
		"display_name": "Bob",
	})
	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", bytes.NewReader(replyBody))
	req.RemoteAddr = "203.0.113.55:5555"
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(reviewer2Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("reply failed: %d %s", w.Code, w.Body.String())
	}

	// Reviewer 1 checks GET: sees Alice's comment as is_mine=true and Bob's reply as is_mine=false
	req = httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken, nil)
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	var r1View struct {
		Comments []struct {
			AuthorName string `json:"author_name"`
			IsMine     bool   `json:"is_mine"`
		} `json:"comments"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &r1View)
	if len(r1View.Comments) != 2 || !r1View.Comments[0].IsMine || r1View.Comments[1].IsMine || r1View.Comments[1].AuthorName != "Bob" {
		t.Fatalf("unexpected identity isolation in comments: %+v", r1View.Comments)
	}

	// 7. Lock stops new comments while remaining readable
	req = httptest.NewRequest(http.MethodPatch, "https://hub.example.test/api/v1/review-shares/"+createResp.Review.ID, strings.NewReader(`{"locked":true}`))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("lock patch failed: %d %s", w.Code, w.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", strings.NewReader(`{"section_key":"sec-1","body":"Blocked"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(reviewer1Cookie)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusLocked {
		t.Fatalf("expected 423 locked, got %d", w.Code)
	}

	// 8. Revoke immediately blocks reading, assets, unlocking, and commenting
	req = httptest.NewRequest(http.MethodDelete, "https://hub.example.test/api/v1/review-shares/"+createResp.Review.ID, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d", w.Code)
	}
	for _, tc := range []struct {
		method, path string
	}{
		{http.MethodGet, "/api/public/reviews/" + rawToken},
		{http.MethodGet, "/api/public/reviews/" + rawToken + "/assets/" + assetID},
		{http.MethodPost, "/api/public/reviews/" + rawToken + "/unlock"},
		{http.MethodPost, "/api/public/reviews/" + rawToken + "/comments"},
	} {
		req := httptest.NewRequest(tc.method, "https://hub.example.test"+tc.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(reviewer1Cookie)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusGone {
			t.Fatalf("%s %s after revoke = %d, want 410", tc.method, tc.path, w.Code)
		}
	}
}

func TestReviewExpirationSharingOriginAndAuthIsolation(t *testing.T) {
	h, mem, _ := newTestReviewHub(t)
	h.cfg.Sharing = &SharingConfig{PublicOrigin: "https://share.example.test"}
	handler := h.routes()

	// Create snapshot
	cb, _ := json.Marshal(map[string]any{
		"title":     "Expiry & Origin Test",
		"markdown":  "# Hello",
		"confirmed": true,
	})
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares", bytes.NewReader(cb))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", w.Code, w.Body.String())
	}
	var createResp struct {
		Review struct {
			ID string `json:"id"`
		} `json:"review"`
		PublicURL string `json:"public_url"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &createResp)
	rawToken := strings.TrimPrefix(createResp.PublicURL, "https://share.example.test/r/")
	if rawToken == createResp.PublicURL {
		t.Fatalf("expected sharingOrigin in public_url, got %q", createResp.PublicURL)
	}

	// Works on BOTH Hub origin and sharingOrigin
	for _, host := range []string{"https://hub.example.test", "https://share.example.test"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, host+"/r/"+rawToken, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "review-app") {
			t.Fatalf("%s /r/ failed: %d", host, w.Code)
		}
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, host+"/api/public/reviews/"+rawToken, nil))
		var resp struct {
			Review struct {
				Title string `json:"title"`
			} `json:"review"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Review.Title != "Expiry & Origin Test" {
			t.Fatalf("%s /api/public/reviews/ failed: %d %s", host, w.Code, w.Body.String())
		}
	}

	// Non-full role cannot call owner endpoints
	ownerMux := http.NewServeMux()
	h.reviewOwnerRoutes(ownerMux)
	roReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares", nil)
	roReq = roReq.WithContext(context.WithValue(roReq.Context(), principalKey{}, principal{ID: "dev1", Role: roleReadOnly}))
	roW := httptest.NewRecorder()
	ownerMux.ServeHTTP(roW, roReq)
	if roW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for roleReadOnly, got %d", roW.Code)
	}

	// Force expiration and verify 410 expired
	past := time.Now().UTC().Add(-time.Minute)
	mem.mu.Lock()
	mem.snapshots[createResp.Review.ID].ExpiresAt = &past
	mem.mu.Unlock()

	w = httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken, nil))
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "expired") {
		t.Fatalf("expected 410 expired, got %d %s", w.Code, w.Body.String())
	}
}

func createTestReviewSnapshot(t *testing.T, h *Hub, handler http.Handler, payload map[string]any) (id, rawToken string) {
	t.Helper()
	cb, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares", bytes.NewReader(cb))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Review struct {
			ID string `json:"id"`
		} `json:"review"`
		PublicURL string `json:"public_url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	tok := strings.TrimPrefix(resp.PublicURL, "https://hub.example.test/r/")
	return resp.Review.ID, tok
}

func TestReviewQuoteAnchors(t *testing.T) {
	h, _, handler := newTestReviewHub(t)
	snapID, rawToken := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "Quote Anchor Doc",
		"markdown":  "# Intro\n\nSome carefully worded specification text.",
		"confirmed": true,
	})

	start, end := 12, 27
	body, _ := json.Marshal(map[string]any{
		"section_key":  "intro",
		"display_name": "Alice",
		"body":         "Clarify this phrase",
		"quote_text":   "  carefully worded  ",
		"quote_prefix": "Some ",
		"quote_suffix": " specification",
		"quote_start":  start,
		"quote_end":    end,
	})
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", bytes.NewReader(body))
	req.RemoteAddr = "198.51.100.20:1234"
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("quote comment failed: %d %s", w.Code, w.Body.String())
	}
	var cResp struct {
		Comment db.ReviewComment `json:"comment"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &cResp); err != nil {
		t.Fatal(err)
	}
	if cResp.Comment.QuoteText != "carefully worded" || cResp.Comment.QuotePrefix != "Some " || cResp.Comment.QuoteSuffix != " specification" ||
		cResp.Comment.QuoteStart == nil || *cResp.Comment.QuoteStart != 12 || cResp.Comment.QuoteEnd == nil || *cResp.Comment.QuoteEnd != 27 {
		t.Fatalf("unexpected quote anchor persisted: %+v", cResp.Comment)
	}

	// Verify quote anchor appears in owner GET /api/v1/review-shares/{id}
	ownerReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+snapID, nil)
	ownerReq.RemoteAddr = "127.0.0.1:1234"
	ownerReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	ow := httptest.NewRecorder()
	handler.ServeHTTP(ow, ownerReq)
	if ow.Code != http.StatusOK {
		t.Fatalf("owner get failed: %d", ow.Code)
	}
	var detail struct {
		Comments []db.ReviewComment `json:"comments"`
	}
	_ = json.Unmarshal(ow.Body.Bytes(), &detail)
	if len(detail.Comments) != 1 || detail.Comments[0].QuoteText != "carefully worded" {
		t.Fatalf("owner comments missing quote anchor: %+v", detail.Comments)
	}

	// Validation errors
	tooLongQuote := strings.Repeat("a", 1001)
	tooLongAffix := strings.Repeat("b", 257)
	neg := -1
	badCases := []struct {
		name string
		body map[string]any
	}{
		{"quote_text too long", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": tooLongQuote}},
		{"quote_prefix too long", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_prefix": tooLongAffix}},
		{"quote_suffix too long", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_suffix": tooLongAffix}},
		{"quote_start without quote_end", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_start": 1}},
		{"quote_end without quote_start", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_end": 5}},
		{"negative quote_start", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_start": neg, "quote_end": 5}},
		{"quote_end equal quote_start", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_start": 5, "quote_end": 5}},
		{"quote_end less than quote_start", map[string]any{"section_key": "intro", "display_name": "Alice", "body": "x", "quote_text": "ok", "quote_start": 8, "quote_end": 5}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			b, _ := json.Marshal(tc.body)
			r := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", bytes.NewReader(b))
			r.RemoteAddr = "198.51.100.21:1234"
			r.Header.Set("Content-Type", "application/json")
			rw := httptest.NewRecorder()
			handler.ServeHTTP(rw, r)
			if rw.Code != http.StatusBadRequest || !strings.Contains(rw.Body.String(), "invalid_quote") {
				t.Fatalf("%s: got %d %s, want 400 invalid_quote", tc.name, rw.Code, rw.Body.String())
			}
		})
	}
}

func TestReviewSignedInvitesLifecycleAndVerification(t *testing.T) {
	h, mem, handler := newTestReviewHub(t)
	pngData := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	snapID, rawToken := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "Invite Gate Spec",
		"markdown":  "# Spec\n\n![img](./pic.png)",
		"passcode":  "hunter2",
		"confirmed": true,
		"assets": []map[string]any{
			{
				"original_ref": "./pic.png",
				"filename":     "pic.png",
				"mime_type":    "image/png",
				"data_base64":  base64.StdEncoding.EncodeToString(pngData),
			},
		},
	})

	// 1. Create invite for Alice (default bypass_passcode = true) and Bob (bypass_passcode = false)
	createInvite := func(payload map[string]any) (int, map[string]any) {
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares/"+snapID+"/invites", bytes.NewReader(b))
		req.RemoteAddr = "127.0.0.1:1234"
		req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, aliceResp := createInvite(map[string]any{"reviewer_label": "Alice"})
	if code != http.StatusCreated {
		t.Fatalf("create Alice invite failed: %d %v", code, aliceResp)
	}
	aliceInv := aliceResp["invite"].(map[string]any)
	aliceID := aliceInv["id"].(string)
	aliceTok := aliceInv["signed_token"].(string)
	if aliceInv["bypass_passcode"] != true || aliceInv["status"] != "active" || !strings.HasPrefix(aliceTok, aliceID+".") {
		t.Fatalf("unexpected Alice invite: %+v", aliceInv)
	}

	// Deterministic HMAC across Hub restart using same cfg.dir secret.key
	hRestarted := &Hub{
		cfg:    &Config{dir: h.cfg.dir, Token: "different-fallback"},
		logger: log.New(io.Discard, "", 0),
	}
	if got := signReviewInviteToken(hRestarted.reviewInviteKey(), snapID, aliceID, "Alice"); got != aliceTok {
		t.Fatalf("invite key did not persist via secretBox: %q != %q", got, aliceTok)
	}

	bypassFalse := false
	code, bobResp := createInvite(map[string]any{"reviewer_label": "Bob", "bypass_passcode": bypassFalse, "expires_in_hours": 24})
	if code != http.StatusCreated {
		t.Fatalf("create Bob invite failed: %d %v", code, bobResp)
	}
	bobInv := bobResp["invite"].(map[string]any)
	bobTok := bobInv["signed_token"].(string)
	if bobInv["bypass_passcode"] != false || bobInv["status"] != "active" {
		t.Fatalf("unexpected Bob invite: %+v", bobInv)
	}

	// 2. Owner GET /invites and GET /review-shares/{id} include deterministic signed_token
	req := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+snapID+"/invites", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list invites failed: %d %s", w.Code, w.Body.String())
	}
	var listResp struct {
		Invites []map[string]any `json:"invites"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &listResp)
	if len(listResp.Invites) != 2 {
		t.Fatalf("expected 2 invites, got %d", len(listResp.Invites))
	}

	req = httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+snapID, nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	var detailResp struct {
		Invites []map[string]any `json:"invites"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &detailResp)
	if len(detailResp.Invites) != 2 {
		t.Fatalf("getReviewShare expected 2 invites, got %d", len(detailResp.Invites))
	}

	// 3. Alice GET with ?inv= bypasses passcode, records unlock cookie, sets viewer.invited_as, and enables asset fetch via cookie
	req = httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken+"?inv="+aliceTok, nil)
	req.RemoteAddr = "198.51.100.30:1234"
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("Alice GET with invite failed: %d %s", w.Code, w.Body.String())
	}
	var aliceGet struct {
		Unlocked bool `json:"unlocked"`
		Review   struct {
			Title  string                   `json:"title"`
			Assets []db.ReviewSnapshotAsset `json:"assets"`
		} `json:"review"`
		Viewer struct {
			InvitedAs string `json:"invited_as"`
		} `json:"viewer"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &aliceGet)
	if !aliceGet.Unlocked || aliceGet.Review.Title != "Invite Gate Spec" || aliceGet.Viewer.InvitedAs != "Alice" {
		t.Fatalf("unexpected Alice GET response: %+v", aliceGet)
	}
	aliceCookie := w.Result().Cookies()[0]

	// Check last_used_at recorded
	invRow, err := mem.ReviewInviteByID(context.Background(), snapID, aliceID)
	if err != nil || invRow.LastUsedAt == nil {
		t.Fatalf("expected LastUsedAt updated, got inv=%+v err=%v", invRow, err)
	}

	// Asset fetch using Alice's cookie WITHOUT ?inv= works because RecordReviewUnlock was called on first GET
	assetReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken+"/assets/"+aliceGet.Review.Assets[0].ID, nil)
	assetReq.AddCookie(aliceCookie)
	aw := httptest.NewRecorder()
	handler.ServeHTTP(aw, assetReq)
	if aw.Code != http.StatusOK || !bytes.Equal(aw.Body.Bytes(), pngData) {
		t.Fatalf("asset fetch via bypass cookie failed: %d", aw.Code)
	}

	// 4. Alice posts comment with X-Review-Invite and blank display_name -> auto-uses "Alice" and sets invite_id/invite_label
	cReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", strings.NewReader(`{"section_key":"spec","body":"Looks great"}`))
	cReq.RemoteAddr = "198.51.100.30:1234"
	cReq.Header.Set("Content-Type", "application/json")
	cReq.Header.Set("X-Review-Invite", aliceTok)
	cReq.AddCookie(aliceCookie)
	cw := httptest.NewRecorder()
	handler.ServeHTTP(cw, cReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("Alice invite comment failed: %d %s", cw.Code, cw.Body.String())
	}
	var cResp struct {
		Comment db.ReviewComment `json:"comment"`
		Viewer  struct {
			DisplayName string `json:"display_name"`
			InvitedAs   string `json:"invited_as"`
		} `json:"viewer"`
	}
	_ = json.Unmarshal(cw.Body.Bytes(), &cResp)
	if cResp.Comment.AuthorName != "Alice" || cResp.Comment.InviteID != aliceID || cResp.Comment.InviteLabel != "Alice" || cResp.Viewer.InvitedAs != "Alice" {
		t.Fatalf("unexpected invite comment response: %+v", cResp)
	}

	// 5. Bob invite with bypass_passcode=false still requires passcode
	bReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken, nil)
	bReq.RemoteAddr = "198.51.100.31:1234"
	bReq.Header.Set("X-Review-Invite", bobTok)
	bw := httptest.NewRecorder()
	handler.ServeHTTP(bw, bReq)
	if bw.Code != http.StatusOK {
		t.Fatalf("Bob GET failed: %d %s", bw.Code, bw.Body.String())
	}
	var bobGet struct {
		Unlocked         bool `json:"unlocked"`
		RequiresPasscode bool `json:"requires_passcode"`
		Viewer           struct {
			InvitedAs string `json:"invited_as"`
		} `json:"viewer"`
	}
	_ = json.Unmarshal(bw.Body.Bytes(), &bobGet)
	if bobGet.Unlocked || !bobGet.RequiresPasscode || bobGet.Viewer.InvitedAs != "Bob" {
		t.Fatalf("expected Bob passcode gate, got %+v", bobGet)
	}

	// Expire Bob's invite and verify 403 invite_expired + list status=expired
	bobID := bobInv["id"].(string)
	past := time.Now().UTC().Add(-time.Minute)
	mem.mu.Lock()
	for i := range mem.invites[snapID] {
		if mem.invites[snapID][i].ID == bobID {
			mem.invites[snapID][i].ExpiresAt = &past
		}
	}
	mem.mu.Unlock()
	expReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken+"?inv="+bobTok, nil)
	expW := httptest.NewRecorder()
	handler.ServeHTTP(expW, expReq)
	if expW.Code != http.StatusForbidden || !strings.Contains(expW.Body.String(), "invite_expired") {
		t.Fatalf("expired invite got %d %s, want 403 invite_expired", expW.Code, expW.Body.String())
	}
	listExpReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+snapID+"/invites", nil)
	listExpReq.RemoteAddr = "127.0.0.1:1234"
	listExpReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	listExpW := httptest.NewRecorder()
	handler.ServeHTTP(listExpW, listExpReq)
	if !strings.Contains(listExpW.Body.String(), `"status":"expired"`) {
		t.Fatalf("expected expired status in invite list: %s", listExpW.Body.String())
	}

	// 6. Forged/tampered invites rejected with 403 invalid_invite
	for _, badInv := range []string{"badformat", aliceID + ".tamperedsig", "unknownid." + strings.SplitN(aliceTok, ".", 2)[1]} {
		r := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken+"?inv="+badInv, nil)
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, r)
		if rw.Code != http.StatusForbidden || !strings.Contains(rw.Body.String(), "invalid_invite") {
			t.Fatalf("bad invite %q got %d %s, want 403 invalid_invite", badInv, rw.Code, rw.Body.String())
		}
	}

	// 7. Revoke Alice invite -> all endpoints reject with 403 invite_revoked
	delReq := httptest.NewRequest(http.MethodDelete, "https://hub.example.test/api/v1/review-shares/"+snapID+"/invites/"+aliceID, nil)
	delReq.RemoteAddr = "127.0.0.1:1234"
	delReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	dw := httptest.NewRecorder()
	handler.ServeHTTP(dw, delReq)
	if dw.Code != http.StatusOK || !strings.Contains(dw.Body.String(), `"status":"revoked"`) {
		t.Fatalf("revoke invite failed: %d %s", dw.Code, dw.Body.String())
	}

	for _, tc := range []struct {
		method, url, body string
	}{
		{http.MethodGet, "https://hub.example.test/api/public/reviews/" + rawToken + "?inv=" + aliceTok, ""},
		{http.MethodGet, "https://hub.example.test/api/public/reviews/" + rawToken + "/assets/" + aliceGet.Review.Assets[0].ID + "?inv=" + aliceTok, ""},
		{http.MethodPost, "https://hub.example.test/api/public/reviews/" + rawToken + "/profile?inv=" + aliceTok, `{"display_name":"Alice2"}`},
		{http.MethodPost, "https://hub.example.test/api/public/reviews/" + rawToken + "/comments?inv=" + aliceTok, `{"section_key":"spec","body":"after revoke"}`},
	} {
		r := httptest.NewRequest(tc.method, tc.url, strings.NewReader(tc.body))
		if tc.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.AddCookie(aliceCookie)
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, r)
		if rw.Code != http.StatusForbidden || !strings.Contains(rw.Body.String(), "invite_revoked") {
			t.Fatalf("%s after invite revoke got %d %s, want 403 invite_revoked", tc.method, rw.Code, rw.Body.String())
		}
	}
	// Bare requests (without ?inv=) using Alice's cookie must ALSO lose access once the bypass invite is revoked.
	for _, bare := range []struct{ method, url, body string }{
		{http.MethodGet, "https://hub.example.test/api/public/reviews/" + rawToken + "/assets/" + aliceGet.Review.Assets[0].ID, ""},
		{http.MethodPost, "https://hub.example.test/api/public/reviews/" + rawToken + "/profile", `{"display_name":"Alice2"}`},
		{http.MethodPost, "https://hub.example.test/api/public/reviews/" + rawToken + "/comments", `{"section_key":"spec","body":"after revoke"}`},
	} {
		r := httptest.NewRequest(bare.method, bare.url, strings.NewReader(bare.body))
		if bare.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		r.AddCookie(aliceCookie)
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, r)
		if rw.Code != http.StatusForbidden || !strings.Contains(rw.Body.String(), "passcode_required") {
			t.Fatalf("bare %s after invite revoke got %d %s, want 403 passcode_required", bare.method, rw.Code, rw.Body.String())
		}
	}
	bareGet := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/public/reviews/"+rawToken, nil)
	bareGet.AddCookie(aliceCookie)
	bareGetW := httptest.NewRecorder()
	handler.ServeHTTP(bareGetW, bareGet)
	if !strings.Contains(bareGetW.Body.String(), `"unlocked":false`) || !strings.Contains(bareGetW.Body.String(), `"requires_passcode":true`) {
		t.Fatalf("bare GET after invite revoke should require passcode, got %s", bareGetW.Body.String())
	}

	// 8. Non-full role cannot manage invites or flush digest
	ownerMux := http.NewServeMux()
	h.reviewOwnerRoutes(ownerMux)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/review-shares/" + snapID + "/invites"},
		{http.MethodGet, "/api/v1/review-shares/" + snapID + "/invites"},
		{http.MethodDelete, "/api/v1/review-shares/" + snapID + "/invites/" + aliceID},
		{http.MethodPost, "/api/v1/review-shares/" + snapID + "/digest"},
	} {
		r := httptest.NewRequest(tc.method, "https://hub.example.test"+tc.path, nil)
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{ID: "dev1", Role: roleReadOnly}))
		rw := httptest.NewRecorder()
		ownerMux.ServeHTTP(rw, r)
		if rw.Code != http.StatusForbidden {
			t.Fatalf("%s %s with read-only role = %d, want 403", tc.method, tc.path, rw.Code)
		}
	}
}

func TestReviewDigestBatchingCoalescingAndManualFlush(t *testing.T) {
	h, mem, handler := newTestReviewHub(t)
	wsClient := &client{device: "phone", out: make(chan []byte, 8), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	h.clients = map[*client]struct{}{wsClient: {}}
	h.push = newPusher(t.TempDir(), nil, t.Logf)
	disablePushGradingForTest(t, h.push)

	snapID, rawToken := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "Digest Spec",
		"markdown":  "# Intro\n\nBody",
		"confirmed": true,
	})

	postComment := func(author, section, body string) {
		b, _ := json.Marshal(map[string]any{
			"section_key":  section,
			"display_name": author,
			"body":         body,
		})
		r := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", bytes.NewReader(b))
		r.RemoteAddr = "198.51.100.40:1234"
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusCreated {
			t.Fatalf("comment failed: %d %s", w.Code, w.Body.String())
		}
	}

	postComment("Alice", "intro", "First note")
	postComment("Bob", "api", "Second note")

	// Wakeup channel is buffered size 1 and coalesced
	wake := h.review.digestWakeup()
	if len(wake) != 1 {
		t.Fatalf("expected 1 coalesced digest wake signal, got %d", len(wake))
	}
	<-wake

	// Quiet window prevents premature flush of fresh comments
	n, err := h.flushReviewDigests(context.Background(), 15*time.Second)
	if err != nil || n != 0 {
		t.Fatalf("expected 0 flushed inside quiet window, got %d, %v", n, err)
	}

	// Backdate comments past quiet window and flush coalesced batch
	mem.mu.Lock()
	for i := range mem.comments[snapID] {
		mem.comments[snapID][i].CreatedAt = time.Now().UTC().Add(-30 * time.Second)
	}
	mem.mu.Unlock()

	n, err = h.flushReviewDigests(context.Background(), 15*time.Second)
	if err != nil || n != 2 {
		t.Fatalf("expected 2 flushed, got %d, %v", n, err)
	}

	select {
	case raw := <-wsClient.out:
		var msg map[string]any
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		if msg["id"] != "review-digest-"+snapID || !strings.Contains(msg["title"].(string), "Digest Spec") || !strings.Contains(msg["body"].(string), "2 new comments") {
			t.Fatalf("unexpected digest notification payload: %v", msg)
		}
	default:
		t.Fatal("expected ws_notify digest notification")
	}

	// Idempotent: second flush delivers nothing
	if n2, err := h.flushReviewDigests(context.Background(), 0); err != nil || n2 != 0 {
		t.Fatalf("expected 0 on second flush, got %d, %v", n2, err)
	}

	// Post 3rd comment and flush via POST /api/v1/review-shares/{id}/digest
	postComment("Carol", "rollout", "Third note")
	req := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares/"+snapID+"/digest", nil)
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("manual digest flush failed: %d %s", w.Code, w.Body.String())
	}
	var flushResp struct {
		DigestedCount int    `json:"digested_count"`
		TotalComments int    `json:"total_comments"`
		Summary       string `json:"summary"`
		Notified      bool   `json:"notified"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &flushResp)
	if flushResp.DigestedCount != 1 || flushResp.TotalComments != 3 || !flushResp.Notified || !strings.Contains(flushResp.Summary, "Carol") {
		t.Fatalf("unexpected manual digest response: %+v", flushResp)
	}
	select {
	case <-wsClient.out:
	default:
		t.Fatal("expected ws_notify notification on manual digest flush")
	}
}

func TestAssistantAppReviewsBridge(t *testing.T) {
	h, mem, handler := newTestReviewHub(t)
	h.cfg.Machines = []MachineConfig{{ID: "m-a"}, {ID: "m-b"}}
	h.devices.assign = map[string]string{"m-a": assistantwire.AssistantID, "m-b": "mgr-b"}

	s1, tok1 := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":          "Owned Active",
		"markdown":       "# Sec1\n\n# Sec2",
		"source_machine": "m-a",
		"source_session": "sess-1",
		"confirmed":      true,
	})
	s2, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":          "Other Manager Doc",
		"markdown":       "# Secret",
		"source_machine": "m-b",
		"source_session": "sess-2",
		"confirmed":      true,
	})
	s3, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":          "Owned Revoked",
		"markdown":       "# Old",
		"source_machine": "m-a",
		"source_session": "sess-1",
		"confirmed":      true,
	})
	if _, err := mem.RevokeReviewSnapshot(context.Background(), s3); err != nil {
		t.Fatal(err)
	}

	// Create invite and add comments with quote anchor on s1
	inv, err := mem.CreateReviewInvite(context.Background(), db.ReviewSnapshotInvite{
		ID: "inv12345", SnapshotID: s1, ReviewerLabel: "Reviewer A", BypassPasscode: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	invTok := signReviewInviteToken(h.reviewInviteKey(), s1, inv.ID, inv.ReviewerLabel)
	qs, qe := 2, 6
	for _, c := range []map[string]any{
		{"section_key": "sec-1", "body": "Comment 1", "quote_text": "Sec1", "quote_start": qs, "quote_end": qe},
		{"section_key": "sec-2", "display_name": "Dana", "body": "Comment 2"},
	} {
		b, _ := json.Marshal(c)
		r := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+tok1+"/comments?inv="+invTok, bytes.NewReader(b))
		r.RemoteAddr = "198.51.100.50:1234"
		r.Header.Set("Content-Type", "application/json")
		rw := httptest.NewRecorder()
		handler.ServeHTTP(rw, r)
		if rw.Code != http.StatusCreated {
			t.Fatalf("create comment failed: %d %s", rw.Code, rw.Body.String())
		}
	}

	callReviews := func(from, method string, params any) (json.RawMessage, error) {
		rawP, _ := json.Marshal(params)
		out, handled, err := h.assistantAppCall(context.Background(), from, assistantwire.AppCall{
			AppID:  assistantwire.AppReviews,
			Method: method,
			Params: rawP,
		})
		if !handled {
			t.Fatalf("method %s not handled", method)
		}
		return out, err
	}

	// 1. reviews.list omits other manager's snapshots and revoked snapshots by default
	rawList, err := callReviews(assistantwire.AssistantID, assistantwire.ReviewsList, assistantwire.ReviewsListParams{})
	if err != nil {
		t.Fatalf("reviews.list failed: %v", err)
	}
	var listRes assistantwire.ReviewsListResult
	if err := json.Unmarshal(rawList, &listRes); err != nil {
		t.Fatal(err)
	}
	if len(listRes.Reviews) != 1 || listRes.Reviews[0].ID != assistantwire.ReviewShareID(s1) || listRes.Reviews[0].CommentCount != 2 {
		t.Fatalf("unexpected reviews.list result: %+v", listRes.Reviews)
	}
	if strings.Contains(string(rawList), tok1) || strings.Contains(string(rawList), mem.snapshots[s1].TokenHash) {
		t.Fatal("reviews.list leaked token or token hash")
	}

	// IncludeRevoked=true returns s1 and s3, still omitting s2
	rawListRev, err := callReviews(assistantwire.AssistantID, assistantwire.ReviewsList, assistantwire.ReviewsListParams{IncludeRevoked: true})
	if err != nil {
		t.Fatal(err)
	}
	var listRev assistantwire.ReviewsListResult
	_ = json.Unmarshal(rawListRev, &listRev)
	if len(listRev.Reviews) != 2 {
		t.Fatalf("expected 2 reviews with IncludeRevoked, got %+v", listRev.Reviews)
	}

	// Filtering by another manager's SourceMachine is denied
	if _, err := callReviews(assistantwire.AssistantID, assistantwire.ReviewsList, assistantwire.ReviewsListParams{SourceMachine: "m-b"}); err == nil {
		t.Fatal("expected error listing another manager's machine")
	} else {
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != assistantwire.CodeNoDevice {
			t.Fatalf("expected CodeNoDevice, got %v", err)
		}
	}

	// 2. reviews.get enforces owner scoping
	if _, err := callReviews(assistantwire.AssistantID, assistantwire.ReviewsGet, assistantwire.ReviewsGetParams{ID: assistantwire.ReviewShareID(s2)}); !errors.Is(err, db.ErrReviewNotFound) {
		t.Fatalf("expected ErrReviewNotFound for other manager's snapshot, got %v", err)
	}

	// reviews.get without IncludeComments returns empty comments
	rawGetNoComments, err := callReviews(assistantwire.AssistantID, assistantwire.ReviewsGet, assistantwire.ReviewsGetParams{ID: assistantwire.ReviewShareID(s1)})
	if err != nil {
		t.Fatal(err)
	}
	var getNoComments assistantwire.ReviewsGetResult
	_ = json.Unmarshal(rawGetNoComments, &getNoComments)
	if getNoComments.Review.ID != assistantwire.ReviewShareID(s1) || len(getNoComments.Comments) != 0 {
		t.Fatalf("unexpected reviews.get without comments: %+v", getNoComments)
	}

	// reviews.get with IncludeComments and SectionKey filters and redacts sensitive fields
	rawGetSec, err := callReviews(assistantwire.AssistantID, assistantwire.ReviewsGet, assistantwire.ReviewsGetParams{
		ID:              assistantwire.ReviewShareID(s1),
		IncludeComments: true,
		SectionKey:      "sec-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var getSec assistantwire.ReviewsGetResult
	_ = json.Unmarshal(rawGetSec, &getSec)
	if len(getSec.Comments) != 1 || getSec.Comments[0].QuoteText != "Sec1" || getSec.Comments[0].InviteLabel != "Reviewer A" {
		t.Fatalf("unexpected filtered reviews.get comments: %+v", getSec.Comments)
	}
	for _, forbidden := range []string{tok1, mem.snapshots[s1].TokenHash, "ip_hash", "invite_id", "reviewer_id"} {
		if strings.Contains(string(rawGetSec), forbidden) {
			t.Fatalf("reviews.get leaked %q in JSON: %s", forbidden, string(rawGetSec))
		}
	}
}

func TestReviewSectionLabelsSeenAndPersistentEcho(t *testing.T) {
	md := strings.Join([]string{
		"# Title Header",
		"",
		"Only approved **Core ETF** & `Public Fund` assets allowed here.",
		"",
		"- Outer bullet",
		"  - Inner bullet",
		"",
		"| Range | Rule |",
		"| --- | --- |",
		"| a | b |",
	}, "\n")

	labels := reviewSectionLabels(md)
	if labels["sec-1"] != "Title Header" {
		t.Fatalf("sec-1 = %q, want Title Header", labels["sec-1"])
	}
	if strings.Contains(labels["sec-2"], "**") || strings.Contains(labels["sec-2"], "`") || !strings.Contains(labels["sec-2"], "Core ETF") {
		t.Fatalf("sec-2 label leaked markdown or missed text: %q", labels["sec-2"])
	}
	if labels["sec-3"] != "Outer bullet" {
		t.Fatalf("sec-3 = %q, want Outer bullet", labels["sec-3"])
	}
	if labels["sec-4"] != "Range | Rule" {
		t.Fatalf("sec-4 = %q, want Range | Rule", labels["sec-4"])
	}

	h, mem, handler := newTestReviewHub(t)
	h.store = &fakeReviewHubStore{Store: newPairStore(), memReviewStore: mem}
	h.push = newPusher(t.TempDir(), nil, t.Logf)
	disablePushGradingForTest(t, h.push)
	wsClient := &client{device: "phone", out: make(chan []byte, 8), meta: clientMeta{features: map[string]bool{"ws_notify": true}}}
	h.clients = map[*client]struct{}{wsClient: {}}

	mgr, _ := connectInboxManager(t, h)
	var gotQuiet assistantwire.HTTPRequest
	mgr.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		gotQuiet = r
		return assistantwire.HTTPResponse{Status: http.StatusAccepted, Body: json.RawMessage(`{"kept":true}`)}, nil
	}

	snapID, rawToken := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":          "Blueprint v3.1",
		"markdown":       md,
		"source_machine": "m-1",
		"source_session": "conv-blueprint",
		"confirmed":      true,
	})
	h.devices.assign = map[string]string{"m-1": assistantwire.AssistantID}

	commentReqBody, _ := json.Marshal(map[string]any{
		"section_key":  "sec-2",
		"display_name": "zyc",
		"quote_text":   "Core ETF",
		"body":         "Layout needs work",
	})
	cr := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/public/reviews/"+rawToken+"/comments", bytes.NewReader(commentReqBody))
	cr.RemoteAddr = "198.51.100.41:1234"
	cr.Header.Set("Content-Type", "application/json")
	cw := httptest.NewRecorder()
	handler.ServeHTTP(cw, cr)
	if cw.Code != http.StatusCreated {
		t.Fatalf("comment failed: %d %s", cw.Code, cw.Body.String())
	}

	// Unread count should reflect 1 unseen comment
	listReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares", nil)
	listReq.RemoteAddr = "127.0.0.1:1234"
	listReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	lw := httptest.NewRecorder()
	handler.ServeHTTP(lw, listReq)
	var listResp struct {
		Reviews []struct {
			ID                 string `json:"id"`
			UnreadCommentCount int    `json:"unread_comment_count"`
		} `json:"reviews"`
	}
	_ = json.Unmarshal(lw.Body.Bytes(), &listResp)
	if len(listResp.Reviews) != 1 || listResp.Reviews[0].UnreadCommentCount != 1 {
		t.Fatalf("expected unread_comment_count=1, got %+v", listResp.Reviews)
	}

	// Owner detail returns section_titles map
	detailReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+snapID, nil)
	detailReq.RemoteAddr = "127.0.0.1:1234"
	detailReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	dw := httptest.NewRecorder()
	handler.ServeHTTP(dw, detailReq)
	var detailResp struct {
		SectionTitles map[string]string `json:"section_titles"`
	}
	_ = json.Unmarshal(dw.Body.Bytes(), &detailResp)
	if !strings.Contains(detailResp.SectionTitles["sec-2"], "Core ETF") {
		t.Fatalf("missing section_titles[sec-2]: %+v", detailResp.SectionTitles)
	}

	// Digest flush carries link, mapped section label (not raw sec-2), Inbox echo & quiet message
	mem.mu.Lock()
	mem.comments[snapID][0].CreatedAt = time.Now().UTC().Add(-time.Minute)
	mem.mu.Unlock()
	if n, err := h.flushReviewDigests(context.Background(), 15*time.Second); err != nil || n != 1 {
		t.Fatalf("expected 1 digested, got %d, %v", n, err)
	}

	select {
	case raw := <-wsClient.out:
		var msg map[string]any
		_ = json.Unmarshal(raw, &msg)
		if msg["link"] != "/review-center/"+snapID {
			t.Fatalf("expected ws_notify link=/review-center/%s, got %v", snapID, msg["link"])
		}
		if bodyStr, _ := msg["body"].(string); !strings.Contains(bodyStr, "Core ETF") || strings.Contains(bodyStr, "sec-2") {
			t.Fatalf("expected readable section label in digest body, got %q", bodyStr)
		}
	default:
		t.Fatal("expected ws_notify message")
	}

	mgr.mu.Lock()
	var gotInbox assistantwire.InboxRound
	if len(mgr.rounds) == 1 {
		gotInbox = mgr.rounds[0]
	}
	mgr.mu.Unlock()
	if !gotInbox.Replay || len(gotInbox.Sources) != 1 || gotInbox.Sources[0].ID != "review" || len(gotInbox.Sources[0].Things) != 1 {
		t.Fatalf("expected replay InboxCollected for review, got %+v", gotInbox)
	}
	thing := gotInbox.Sources[0].Things[0]
	if thing.URL != "/review-center/"+snapID || !strings.Contains(thing.Context, "Layout needs work") || !strings.Contains(thing.Context, "Core ETF") {
		t.Fatalf("unexpected inbox thing: %+v", thing)
	}
	if gotQuiet.Method != http.MethodPost || !strings.Contains(gotQuiet.Path, "/api/v1/assistant/conversations/conv-blueprint/quiet-messages") {
		t.Fatalf("expected quiet-messages post to originating session, got %+v", gotQuiet)
	}

	// Mark seen resets unread_comment_count to 0
	seenReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares/"+snapID+"/seen", nil)
	seenReq.RemoteAddr = "127.0.0.1:1234"
	seenReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	sw := httptest.NewRecorder()
	handler.ServeHTTP(sw, seenReq)
	if sw.Code != http.StatusOK {
		t.Fatalf("mark seen failed: %d %s", sw.Code, sw.Body.String())
	}
	var seenResp struct {
		Review struct {
			UnreadCommentCount int `json:"unread_comment_count"`
		} `json:"review"`
	}
	_ = json.Unmarshal(sw.Body.Bytes(), &seenResp)
	if seenResp.Review.UnreadCommentCount != 0 {
		t.Fatalf("expected unread_comment_count=0 after seen, got %+v", seenResp.Review)
	}
}

func TestReviewCenterOwnerReplyResolutionAndAnchorRecovery(t *testing.T) {
	h, store, handler := newTestReviewHub(t)

	md := "# Platform Blueprint\n\n## Rule Locks\n\nWait for confirm before adding position.\n\n## Unrelated Table\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n"
	createBody, _ := json.Marshal(map[string]any{
		"title":          "Blueprint v1",
		"markdown":       md,
		"source_machine": "m1",
		"source_session": "conv-1",
		"source_item_id": "/docs/blueprint.md",
		"confirmed":      true,
	})
	cw := httptest.NewRecorder()
	cReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares", bytes.NewReader(createBody))
	cReq.RemoteAddr = "127.0.0.1:1234"
	cReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	cReq.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(cw, cReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", cw.Code, cw.Body.String())
	}
	var cResp struct {
		Review struct {
			ID string `json:"id"`
		} `json:"review"`
		PublicURL string `json:"public_url"`
	}
	_ = json.Unmarshal(cw.Body.Bytes(), &cResp)
	snapID := cResp.Review.ID
	pubTok := cResp.PublicURL[strings.LastIndex(cResp.PublicURL, "/")+1:]

	// Insert a historical reviewer comment whose sec-key points to Unrelated Table (sec-5),
	// but whose quote_text lives under Rule Locks paragraph (sec-4).
	_, err := store.CreateReviewComment(context.Background(), db.ReviewComment{
		ID:         "cmt_hist",
		SnapshotID: snapID,
		ReviewerID: "rev_anon",
		SectionKey: "sec-5",
		AuthorName: "Reviewer",
		QuoteText:  "Wait for confirm",
		Body:       "Needs clearer wording",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Owner posts a public reply and an internal note.
	for _, item := range []map[string]any{
		{"parent_id": "cmt_hist", "body": "Public owner answer", "visibility": "public"},
		{"parent_id": "cmt_hist", "body": "Internal TODO check with team", "visibility": "internal"},
	} {
		raw, _ := json.Marshal(item)
		rw := httptest.NewRecorder()
		rReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares/"+snapID+"/comments", bytes.NewReader(raw))
		rReq.RemoteAddr = "127.0.0.1:1234"
		rReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		rReq.Header.Set("Content-Type", "application/json")
		handler.ServeHTTP(rw, rReq)
		if rw.Code != http.StatusCreated {
			t.Fatalf("owner comment failed: %d %s", rw.Code, rw.Body.String())
		}
	}

	// Owner updates resolution status and fix note.
	resBody, _ := json.Marshal(map[string]any{
		"resolution_status": "resolved",
		"resolution_note":   "Rewrote rule locks section cleanly",
	})
	resW := httptest.NewRecorder()
	resReq := httptest.NewRequest(http.MethodPatch, "https://hub.example.test/api/v1/review-shares/"+snapID+"/comments/cmt_hist/resolution", bytes.NewReader(resBody))
	resReq.RemoteAddr = "127.0.0.1:1234"
	resReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	resReq.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(resW, resReq)
	if resW.Code != http.StatusOK {
		t.Fatalf("resolution update failed: %d %s", resW.Code, resW.Body.String())
	}

	// Public GET excludes internal notes, keeps public owner reply with author_role=owner & resolution_status=resolved.
	pubW := httptest.NewRecorder()
	pubReq := httptest.NewRequest(http.MethodGet, "https://persona.g-developer.top/api/public/reviews/"+pubTok, nil)
	handler.ServeHTTP(pubW, pubReq)
	if pubW.Code != http.StatusOK {
		t.Fatalf("public GET failed: %d %s", pubW.Code, pubW.Body.String())
	}
	var pubOut struct {
		Comments []db.ReviewComment `json:"comments"`
	}
	_ = json.Unmarshal(pubW.Body.Bytes(), &pubOut)
	if len(pubOut.Comments) != 2 {
		t.Fatalf("expected 2 public comments (excluding internal), got %d: %+v", len(pubOut.Comments), pubOut.Comments)
	}
	if pubOut.Comments[0].ResolutionStatus != "resolved" || pubOut.Comments[1].AuthorRole != "owner" {
		t.Fatalf("unexpected public comments: %+v", pubOut.Comments)
	}

	// Owner detail returns recovered section_label for cmt_hist and activity events.
	detW := httptest.NewRecorder()
	detReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+snapID, nil)
	detReq.RemoteAddr = "127.0.0.1:1234"
	detReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	handler.ServeHTTP(detW, detReq)
	var detOut struct {
		Review   map[string]any          `json:"review"`
		Comments []db.ReviewComment      `json:"comments"`
		Events   []db.ReviewCommentEvent `json:"events"`
	}
	_ = json.Unmarshal(detW.Body.Bytes(), &detOut)
	if len(detOut.Comments) != 3 {
		t.Fatalf("expected all 3 comments on owner detail, got %d", len(detOut.Comments))
	}
	if !strings.Contains(detOut.Comments[0].SectionLabel, "Wait for confirm") {
		t.Fatalf("expected quote-recovered section_label, got %q", detOut.Comments[0].SectionLabel)
	}
	if len(detOut.Events) != 3 {
		t.Fatalf("expected 3 ledger events (2 replies + 1 resolution), got %d", len(detOut.Events))
	}
}

func TestOwnerReviewAssetEndpoint(t *testing.T) {
	h, _, handler := newTestReviewHub(t)
	svgRaw := `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script><rect width="10" height="10"/></svg>`
	createBody, _ := json.Marshal(map[string]any{
		"title":     "Asset Preview",
		"markdown":  "# Asset Preview\n\n![diagram](diagrams/arch.svg)\n",
		"confirmed": true,
		"assets": []map[string]any{{
			"original_ref": "diagrams/arch.svg",
			"filename":     "arch.svg",
			"mime_type":    "image/svg+xml",
			"data_base64":  base64.StdEncoding.EncodeToString([]byte(svgRaw)),
		}},
	})
	cw := httptest.NewRecorder()
	cReq := httptest.NewRequest(http.MethodPost, "https://hub.example.test/api/v1/review-shares", bytes.NewReader(createBody))
	cReq.RemoteAddr = "127.0.0.1:1234"
	cReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	cReq.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(cw, cReq)
	if cw.Code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", cw.Code, cw.Body.String())
	}
	var cResp struct {
		Review struct {
			ID string `json:"id"`
		} `json:"review"`
	}
	_ = json.Unmarshal(cw.Body.Bytes(), &cResp)

	detReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+cResp.Review.ID, nil)
	detReq.RemoteAddr = "127.0.0.1:1234"
	detReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	detW := httptest.NewRecorder()
	handler.ServeHTTP(detW, detReq)
	var detResp struct {
		Assets []db.ReviewSnapshotAsset `json:"assets"`
	}
	_ = json.Unmarshal(detW.Body.Bytes(), &detResp)
	if len(detResp.Assets) != 1 {
		t.Fatalf("expected 1 asset, got %d", len(detResp.Assets))
	}

	req := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+cResp.Review.ID+"/assets/"+detResp.Assets[0].ID+"?token="+url.QueryEscape(h.cfg.Token), nil)
	req.RemoteAddr = "127.0.0.1:1234"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("owner asset GET = %d: %s", w.Code, w.Body.String())
	}
	if csp := w.Header().Get("Content-Security-Policy"); csp != "sandbox" {
		t.Fatalf("expected sandbox CSP, got %q", csp)
	}
	if body := w.Body.String(); strings.Contains(body, "<script") || !strings.Contains(body, "<rect") {
		t.Fatalf("expected sanitized SVG without script, got %q", body)
	}

	missReq := httptest.NewRequest(http.MethodGet, "https://hub.example.test/api/v1/review-shares/"+cResp.Review.ID+"/assets/missing_asset", nil)
	missReq.RemoteAddr = "127.0.0.1:1234"
	missReq.Header.Set("Authorization", "Bearer "+h.cfg.Token)
	missW := httptest.NewRecorder()
	handler.ServeHTTP(missW, missReq)
	if missW.Code != http.StatusNotFound {
		t.Fatalf("missing asset = %d, want 404", missW.Code)
	}
}

func TestReviewDigestFitsByteBudgetAndDoesNotBlockNextBatch(t *testing.T) {
	h, mem, handler := newTestReviewHub(t)

	// Long multibyte CJK comments + title that would exceed notifyPayloadMost if only clipped by runes.
	s1, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     strings.Repeat("架构评审文档", 30),
		"markdown":  "# " + strings.Repeat("重要章节标题内容", 20),
		"confirmed": true,
	})
	s2, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "Second Snapshot",
		"markdown":  "# Intro",
		"confirmed": true,
	})
	past := time.Now().UTC().Add(-2 * time.Minute)
	for i := 0; i < 4; i++ {
		if _, err := mem.CreateReviewComment(context.Background(), db.ReviewComment{
			ID:           fmt.Sprintf("big-c-%d", i),
			SnapshotID:   s1,
			SectionKey:   "sec-1",
			SectionLabel: strings.Repeat("核心架构章节", 8),
			AuthorName:   "评审者",
			AuthorRole:   "reviewer",
			Visibility:   "public",
			QuoteText:    strings.Repeat("关键条款<&>", 10),
			Body:         strings.Repeat("中文多字节意见<>\"", 40),
			IPHash:       strings.Repeat("a", 64),
			CreatedAt:    past.Add(time.Duration(i) * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mem.CreateReviewComment(context.Background(), db.ReviewComment{
		ID:         "ok-c-1",
		SnapshotID: s2,
		SectionKey: "sec-1",
		AuthorName: "Bob",
		AuthorRole: "reviewer",
		Visibility: "public",
		Body:       "Looks good",
		IPHash:     strings.Repeat("b", 64),
		CreatedAt:  past.Add(10 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	mem.mu.Lock()
	for _, snapID := range []string{s1, s2} {
		for i := range mem.comments[snapID] {
			mem.comments[snapID][i].CreatedAt = past.Add(time.Duration(i) * time.Second)
		}
	}
	mem.mu.Unlock()

	digested, err := h.flushReviewDigests(context.Background(), time.Minute)
	if err != nil {
		t.Fatalf("flushReviewDigests failed: %v", err)
	}
	if digested != 5 {
		t.Fatalf("expected all 5 comments digested without payload overflow, got %d", digested)
	}

	// Verify a failing batch (e.g. >notifyPayloadMost snapshot link) does not starve subsequent batches.
	sBad, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "bad",
		"markdown":  "# Intro",
		"confirmed": true,
	})
	longBadID := strings.Repeat("x", 3600)
	mem.mu.Lock()
	snapBad := mem.snapshots[sBad]
	delete(mem.snapshots, sBad)
	snapBad.ID = longBadID
	mem.snapshots[longBadID] = snapBad
	mem.mu.Unlock()
	sGood, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "Good Followup",
		"markdown":  "# Intro",
		"confirmed": true,
	})
	if _, err := mem.CreateReviewComment(context.Background(), db.ReviewComment{
		ID:         "bad-c",
		SnapshotID: longBadID,
		SectionKey: "sec-1",
		AuthorName: "Bad",
		AuthorRole: "reviewer",
		Visibility: "public",
		Body:       "Blocked batch",
		IPHash:     strings.Repeat("c", 64),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.CreateReviewComment(context.Background(), db.ReviewComment{
		ID:         "good-c",
		SnapshotID: sGood,
		SectionKey: "sec-1",
		AuthorName: "Good",
		AuthorRole: "reviewer",
		Visibility: "public",
		Body:       "Should still deliver",
		IPHash:     strings.Repeat("d", 64),
	}); err != nil {
		t.Fatal(err)
	}
	mem.mu.Lock()
	mem.comments[longBadID][0].CreatedAt = past
	mem.comments[sGood][0].CreatedAt = past.Add(time.Second)
	mem.mu.Unlock()

	digested2, err2 := h.flushReviewDigests(context.Background(), time.Minute)
	if err2 == nil {
		t.Fatal("expected error for oversized bad batch")
	}
	if digested2 != 1 {
		t.Fatalf("expected sGood batch (1 comment) to digest despite bad batch failure, got %d", digested2)
	}
	mem.mu.Lock()
	_, goodDigested := mem.digested["good-c"]
	_, badDigested := mem.digested["bad-c"]
	mem.mu.Unlock()
	if !goodDigested || badDigested {
		t.Fatalf("expected good-c digested=%v bad-c digested=%v", goodDigested, badDigested)
	}
}

func TestAssistantAppReviewsSecondaryManagerIsolationAndPreLimitScope(t *testing.T) {
	h, mem, handler := newTestReviewHub(t)
	h.cfg.Machines = []MachineConfig{{ID: "m-a"}, {ID: "m-b"}}
	h.devices.assign = map[string]string{"m-a": assistantwire.AssistantID, "m-b": "mgr-b"}

	sUnattached, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":     "Unattached Primary Doc",
		"markdown":  "# Secret Primary",
		"confirmed": true,
	})
	sB, _ := createTestReviewSnapshot(t, h, handler, map[string]any{
		"title":          "Secondary Manager Older Doc",
		"markdown":       "# B",
		"source_machine": "m-b",
		"confirmed":      true,
	})
	// Backdate sB and create 205 newer m-a snapshots to verify SQL/store scoping happens BEFORE LIMIT 200.
	base := time.Now().UTC().Add(-10 * time.Hour)
	mem.mu.Lock()
	mem.snapshots[sB].CreatedAt = base
	mem.mu.Unlock()
	for i := 0; i < 205; i++ {
		id := fmt.Sprintf("bulk-a-%03d", i)
		tokHash := fmt.Sprintf("%064x", i+1)
		mem.mu.Lock()
		mem.snapshots[id] = &db.ReviewSnapshot{
			ID:            id,
			TokenHash:     tokHash,
			TokenPreview:  "blk…123",
			Title:         id,
			SourceMachine: "m-a",
			CreatedAt:     base.Add(time.Duration(i+1) * time.Minute),
			UpdatedAt:     base.Add(time.Duration(i+1) * time.Minute),
		}
		mem.mu.Unlock()
	}

	callReviews := func(from, method string, params any) (json.RawMessage, error) {
		rawP, _ := json.Marshal(params)
		out, _, err := h.assistantAppCall(context.Background(), from, assistantwire.AppCall{
			AppID:  assistantwire.AppReviews,
			Method: method,
			Params: rawP,
		})
		return out, err
	}

	// Secondary manager must NOT see unattached snapshots
	if _, err := callReviews("mgr-b", assistantwire.ReviewsGet, assistantwire.ReviewsGetParams{ID: assistantwire.ReviewShareID(sUnattached)}); !errors.Is(err, db.ErrReviewNotFound) {
		t.Fatalf("expected ErrReviewNotFound for unattached snapshot from mgr-b, got %v", err)
	}
	// Secondary manager MUST still receive its older sB despite >200 newer primary snapshots
	rawListB, err := callReviews("mgr-b", assistantwire.ReviewsList, assistantwire.ReviewsListParams{})
	if err != nil {
		t.Fatalf("mgr-b reviews.list failed: %v", err)
	}
	var listB assistantwire.ReviewsListResult
	_ = json.Unmarshal(rawListB, &listB)
	if len(listB.Reviews) != 1 || listB.Reviews[0].ID != assistantwire.ReviewShareID(sB) {
		t.Fatalf("expected mgr-b to see sB (%s), got %+v", sB, listB.Reviews)
	}
}

func assertWellFormedSingleRootSVG(t *testing.T, raw []byte) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(raw))
	roots := 0
	depth := 0
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("output is not valid XML: %v\nsvg=%s", err, string(raw))
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if depth == 0 {
				roots++
				if el.Name.Local != "svg" || el.Name.Space != "http://www.w3.org/2000/svg" {
					t.Fatalf("unexpected root element %+v\nsvg=%s", el.Name, string(raw))
				}
			} else if el.Name.Space != "http://www.w3.org/2000/svg" {
				t.Fatalf("element %+v escaped SVG namespace\nsvg=%s", el.Name, string(raw))
			}
			seen := make(map[string]bool, len(el.Attr))
			for _, a := range el.Attr {
				key := a.Name.Space + "\x00" + a.Name.Local
				if seen[key] {
					t.Fatalf("duplicate XML attribute %q on <%s>\nsvg=%s", a.Name.Local, el.Name.Local, string(raw))
				}
				seen[key] = true
			}
			depth++
		case xml.EndElement:
			depth--
		}
	}
	if roots != 1 {
		t.Fatalf("expected 1 root element, got %d\nsvg=%s", roots, string(raw))
	}
}

func TestSanitizeSVGBytesSecurityAndWellFormedness(t *testing.T) {
	t.Run("standard svg emits single xmlns and is idempotent across re-sanitization", func(t *testing.T) {
		in := []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="url(#grad1) #000" clip-path="url('#clip1')"/></svg>`)
		pass1, err := sanitizeSVGBytes(in)
		if err != nil {
			t.Fatalf("pass1 sanitizeSVGBytes failed: %v", err)
		}
		assertWellFormedSingleRootSVG(t, pass1)
		if strings.Count(string(pass1), `xmlns="http://www.w3.org/2000/svg"`) != 1 {
			t.Fatalf("expected exactly one xmlns declaration, got: %s", string(pass1))
		}
		if !strings.Contains(string(pass1), `fill="url(#grad1) #000"`) || !strings.Contains(string(pass1), `clip-path="url(&#39;#clip1&#39;)"`) {
			t.Fatalf("safe local url(#...) attributes should be preserved, got: %s", string(pass1))
		}
		pass2, err := sanitizeSVGBytes(pass1)
		if err != nil {
			t.Fatalf("pass2 sanitizeSVGBytes failed: %v", err)
		}
		assertWellFormedSingleRootSVG(t, pass2)
		if !bytes.Equal(pass1, pass2) {
			t.Fatalf("sanitizeSVGBytes is not idempotent:\npass1=%s\npass2=%s", string(pass1), string(pass2))
		}
	})

	t.Run("strips mixed local and external url() values and CSS escapes", func(t *testing.T) {
		in := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect fill="url(#safe) url(https://evil.example/leak)" stroke="url(https://evil.example/s) url(#ok)" clip-path="url(#a) url(//evil.example/x)" mask="\75rl(https://evil.example/m)" marker-end="url(https://evil.example/unclosed"/><circle fill="java&#x09;script:alert(1)" cx="5" cy="5" r="2"/></svg>`)
		out, err := sanitizeSVGBytes(in)
		if err != nil {
			t.Fatalf("sanitizeSVGBytes failed: %v", err)
		}
		assertWellFormedSingleRootSVG(t, out)
		lower := strings.ToLower(string(out))
		for _, bad := range []string{"evil.example", "75rl", "javascript", "script:"} {
			if strings.Contains(lower, bad) {
				t.Fatalf("sanitized SVG retained forbidden payload %q: %s", bad, string(out))
			}
		}
	})

	t.Run("rejects foreign root namespace and strips foreign child namespaces and attributes", func(t *testing.T) {
		if _, err := sanitizeSVGBytes([]byte(`<svg xmlns="http://www.w3.org/1999/xhtml"><rect/></svg>`)); err == nil {
			t.Fatal("expected non-SVG root namespace to be rejected")
		}
		in := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:id="http://www.w3.org/1999/xhtml"><g xmlns="http://www.w3.org/1999/xhtml"><title>foreign-title</title></g><rect id="keep" id="dup" id:id="foreign-attr" width="5" height="5"/></svg>`)
		out, err := sanitizeSVGBytes(in)
		if err != nil {
			t.Fatalf("sanitizeSVGBytes failed: %v", err)
		}
		assertWellFormedSingleRootSVG(t, out)
		s := string(out)
		for _, bad := range []string{"foreign-title", "foreign-attr", "1999/xhtml", "xmlns:id"} {
			if strings.Contains(s, bad) {
				t.Fatalf("sanitized SVG retained foreign namespace artifact %q: %s", bad, s)
			}
		}
		if !strings.Contains(s, `id="keep"`) {
			t.Fatalf("expected valid id attribute to be kept, got: %s", s)
		}
	})

	t.Run("preserves local xlink:href with valid namespace and strips external xlink:href", func(t *testing.T) {
		in := []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="#icon"/><use xlink:href="https://evil.example/x.svg#y"/></svg>`)
		pass1, err := sanitizeSVGBytes(in)
		if err != nil {
			t.Fatalf("sanitizeSVGBytes failed: %v", err)
		}
		assertWellFormedSingleRootSVG(t, pass1)
		s := string(pass1)
		if strings.Contains(s, "evil.example") {
			t.Fatalf("external xlink:href survived sanitization: %s", s)
		}
		if !strings.Contains(s, `xlink:href="#icon"`) || !strings.Contains(s, `xmlns:xlink="http://www.w3.org/1999/xlink"`) {
			t.Fatalf("valid local xlink:href and namespace should be preserved, got: %s", s)
		}
		pass2, err := sanitizeSVGBytes(pass1)
		if err != nil {
			t.Fatalf("pass2 failed: %v", err)
		}
		assertWellFormedSingleRootSVG(t, pass2)
		if !bytes.Equal(pass1, pass2) {
			t.Fatalf("xlink SVG sanitization not idempotent:\npass1=%s\npass2=%s", string(pass1), string(pass2))
		}
	})

	t.Run("rejects multiple root svg elements", func(t *testing.T) {
		if _, err := sanitizeSVGBytes([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg><svg xmlns="http://www.w3.org/2000/svg"><circle/></svg>`)); err == nil {
			t.Fatal("expected multiple root <svg> elements to be rejected")
		}
	})
}
