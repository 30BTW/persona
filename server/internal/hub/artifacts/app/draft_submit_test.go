package artifactapp

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifacts/rules"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type concurrentDraftSubmitStore struct {
	SubmitStore
	mu        sync.Mutex
	artifacts map[string]db.PublishedArtifact
	drafts    map[string]int64
	previews  map[string]string
}

func (s *concurrentDraftSubmitStore) GetArtifactForOwner(_ context.Context, issuer, ownerSubject, artifactID string) (db.PublishedArtifact, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	art, ok := s.artifacts[artifactID]
	if !ok || art.Issuer != issuer || art.OwnerSubject != ownerSubject {
		return db.PublishedArtifact{}, db.ErrArtifactNotFound
	}
	return art, nil
}

func (s *concurrentDraftSubmitStore) CreateArtifactDraft(_ context.Context, in db.ArtifactDraftInput, _ int) (db.PublishedArtifactDraft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.drafts == nil {
		s.drafts = map[string]int64{}
	}
	revision := int64(len(s.drafts) + 1)
	id := fmt.Sprintf("draft-%d", revision)
	s.drafts[id] = revision
	return db.PublishedArtifactDraft{
		DraftID:             id,
		Revision:            revision,
		ContentSHA256:       in.ContentSHA256,
		Title:               in.Title,
		Summary:             in.Summary,
		NetworkLevel:        in.NetworkLevel,
		AllowDownloads:      in.AllowDownloads,
		SuggestedExpiryDays: in.SuggestedExpiryDays,
		FileCount:           in.FileCount,
		TotalBytes:          in.TotalBytes,
	}, nil
}

func (s *concurrentDraftSubmitStore) CreateArtifactPreview(_ context.Context, in db.PublishedArtifactPreview) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.previews == nil {
		s.previews = map[string]string{}
	}
	if _, exists := s.previews[in.TokenHash]; exists {
		return fmt.Errorf("duplicate preview token")
	}
	s.previews[in.TokenHash] = in.TargetID
	return nil
}

func TestSubmitDraftConcurrentCreatesIndependentDraftsAndPreviews(t *testing.T) {
	store := &concurrentDraftSubmitStore{}
	blobs := &Blobs{}
	now := time.Now().UTC()
	content := []byte("<!doctype html><title>concurrent drafts</title>")
	sha, err := blobs.Put(context.Background(), "", nil, content, 0, now)
	if err != nil {
		t.Fatalf("put blob: %v", err)
	}
	opt := DraftOptions{
		BundleLimits:             artifactrules.NewLimits(1<<20, 1<<20, 10),
		MaxPendingDraftsPerOwner: 100,
		MaxVersionsPerSite:       20,
		DefaultNetwork:           artifactrules.CSPStandard,
		ResolveOrigin: func(_, _, machineName, sessionTitle string) (string, string) {
			return machineName, sessionTitle
		},
		PreviewURL: func(rawToken string) string {
			return "https://pages.example/preview/" + rawToken
		},
	}
	params := assistantwire.ArtifactDraftSubmitParams{
		MachineID:      "machine",
		ConversationID: "conversation",
		Interactive:    true,
		Title:          "Concurrent draft",
		Files: []assistantwire.ArtifactFileEntry{{
			Path:        "index.html",
			SHA256:      sha,
			SizeBytes:   int64(len(content)),
			ContentType: "text/html; charset=utf-8",
		}},
	}

	const n = 32
	start := make(chan struct{})
	results := make(chan assistantwire.ArtifactDraftSubmitResult, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			result, err := SubmitDraft(context.Background(), store, blobs, opt,
				"issuer", "owner", "manager", now, params)
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Errorf("concurrent submit: %v", err)
	}

	ids := map[assistantwire.ArtifactDraftID]bool{}
	for result := range results {
		if result.Status != assistantwire.ArtifactSubmitPendingConfirmation {
			t.Errorf("status = %q, want pending confirmation", result.Status)
		}
		if result.DraftID == "" || result.Revision == 0 || result.PreviewURL == "" {
			t.Errorf("incomplete result: %+v", result)
		}
		if ids[result.DraftID] {
			t.Errorf("duplicate draft ID %q", result.DraftID)
		}
		ids[result.DraftID] = true
	}
	if len(ids) != n || len(store.drafts) != n || len(store.previews) != n {
		t.Fatalf("drafts=%d unique IDs=%d previews=%d, want %d each", len(store.drafts), len(ids), len(store.previews), n)
	}
}

func TestSubmitDraftExplicitKeepCurrentExpiryOnUpdate(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	existingExp := now.Add(5 * 24 * time.Hour)
	store := &concurrentDraftSubmitStore{
		artifacts: map[string]db.PublishedArtifact{
			"art-1": {
				ArtifactID:     "art-1",
				Issuer:         "issuer",
				OwnerSubject:   "owner",
				Title:          "Existing page",
				NetworkLevel:   artifactrules.CSPStandard,
				AllowDownloads: false,
				Status:         "active",
				ExpiresAt:      &existingExp,
			},
		},
	}
	blobs := &Blobs{}
	content := []byte("<!doctype html><title>update</title>")
	sha, err := blobs.Put(context.Background(), "", nil, content, 0, now)
	if err != nil {
		t.Fatalf("put blob: %v", err)
	}
	opt := DraftOptions{
		BundleLimits:             artifactrules.NewLimits(1<<20, 1<<20, 10),
		MaxPendingDraftsPerOwner: 100,
		MaxVersionsPerSite:       20,
		DefaultNetwork:           artifactrules.CSPStandard,
		Paused:                   func() bool { return false },
		ResolveOrigin: func(_, _, machineName, sessionTitle string) (string, string) {
			return machineName, sessionTitle
		},
		PreviewURL: func(rawToken string) string {
			return "https://pages.example/preview/" + rawToken
		},
	}
	files := []assistantwire.ArtifactFileEntry{{
		Path:        "index.html",
		SHA256:      sha,
		SizeBytes:   int64(len(content)),
		ContentType: "text/html; charset=utf-8",
	}}
	keep := assistantwire.ArtifactExpiryKeepCurrent

	// Update draft explicitly passing SuggestedExpiryDays = ArtifactExpiryKeepCurrent (-1) must succeed.
	res, err := SubmitDraft(context.Background(), store, blobs, opt,
		"issuer", "owner", "manager", now, assistantwire.ArtifactDraftSubmitParams{
			TargetArtifactID:    "art-1",
			MachineID:           "machine",
			ConversationID:      "conv",
			Interactive:         true,
			SuggestedExpiryDays: &keep,
			Files:               files,
		})
	if err != nil {
		t.Fatalf("update SubmitDraft with explicit ArtifactExpiryKeepCurrent failed: %v", err)
	}
	if res.SuggestedExpiryDays != assistantwire.ArtifactExpiryKeepCurrent {
		t.Fatalf("SuggestedExpiryDays = %d, want %d", res.SuggestedExpiryDays, assistantwire.ArtifactExpiryKeepCurrent)
	}
	if !res.CurrentExpiresAt.Equal(existingExp) || res.CurrentExpiryLongTerm {
		t.Fatalf("CurrentExpiresAt = %v (longTerm=%v), want %v", res.CurrentExpiresAt, res.CurrentExpiryLongTerm, existingExp)
	}

	// New draft (no TargetArtifactID) explicitly passing ArtifactExpiryKeepCurrent (-1) must still fail with invalid_expiry.
	_, err = SubmitDraft(context.Background(), store, blobs, opt,
		"issuer", "owner", "manager", now, assistantwire.ArtifactDraftSubmitParams{
			MachineID:           "machine",
			ConversationID:      "conv",
			Interactive:         true,
			SuggestedExpiryDays: &keep,
			Files:               files,
		})
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "invalid_expiry" {
		t.Fatalf("new draft with ArtifactExpiryKeepCurrent err = %v, want rpc invalid_expiry", err)
	}
}

func TestRapidSubmitDraftExpiryPolicy(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	existingExp := now.Add(7 * 24 * time.Hour)
	blobs := &Blobs{}
	content := []byte("<!doctype html><title>prop</title>")
	sha, err := blobs.Put(context.Background(), "", nil, content, 0, now)
	if err != nil {
		t.Fatalf("put blob: %v", err)
	}
	opt := DraftOptions{
		BundleLimits:             artifactrules.NewLimits(1<<20, 1<<20, 10),
		MaxPendingDraftsPerOwner: 1000,
		MaxVersionsPerSite:       20,
		DefaultNetwork:           artifactrules.CSPStandard,
		Paused:                   func() bool { return false },
		ResolveOrigin: func(_, _, machineName, sessionTitle string) (string, string) {
			return machineName, sessionTitle
		},
		PreviewURL: func(rawToken string) string {
			return "https://pages.example/preview/" + rawToken
		},
	}
	files := []assistantwire.ArtifactFileEntry{{
		Path:        "index.html",
		SHA256:      sha,
		SizeBytes:   int64(len(content)),
		ContentType: "text/html; charset=utf-8",
	}}

	rapid.Check(t, func(rt *rapid.T) {
		store := &concurrentDraftSubmitStore{
			artifacts: map[string]db.PublishedArtifact{
				"art-1": {
					ArtifactID:   "art-1",
					Issuer:       "issuer",
					OwnerSubject: "owner",
					Title:        "Existing",
					NetworkLevel: artifactrules.CSPStandard,
					Status:       "active",
					ExpiresAt:    &existingExp,
				},
			},
		}
		isUpdate := rapid.Bool().Draw(rt, "isUpdate")
		hasExplicit := rapid.Bool().Draw(rt, "hasExplicit")
		days := rapid.IntRange(-5, 40).Draw(rt, "days")

		params := assistantwire.ArtifactDraftSubmitParams{
			MachineID:      "machine",
			ConversationID: "conv",
			Interactive:    true,
			Files:          files,
		}
		if isUpdate {
			params.TargetArtifactID = "art-1"
		}
		if hasExplicit {
			d := days
			params.SuggestedExpiryDays = &d
		}

		res, err := SubmitDraft(context.Background(), store, blobs, opt, "issuer", "owner", "manager", now, params)
		wantValid := !hasExplicit ||
			days == 0 || days == 1 || days == 7 || days == 30 ||
			(isUpdate && days == assistantwire.ArtifactExpiryKeepCurrent)
		if wantValid {
			if err != nil {
				rt.Fatalf("isUpdate=%v hasExplicit=%v days=%d: unexpected error %v", isUpdate, hasExplicit, days, err)
			}
			wantDays := 7
			if isUpdate {
				wantDays = assistantwire.ArtifactExpiryKeepCurrent
			}
			if hasExplicit {
				wantDays = days
			}
			if res.SuggestedExpiryDays != wantDays {
				rt.Fatalf("isUpdate=%v hasExplicit=%v days=%d: got SuggestedExpiryDays=%d, want %d", isUpdate, hasExplicit, days, res.SuggestedExpiryDays, wantDays)
			}
		} else {
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "invalid_expiry" {
				rt.Fatalf("isUpdate=%v hasExplicit=%v days=%d: err=%v, want rpc invalid_expiry", isUpdate, hasExplicit, days, err)
			}
		}
	})
}
