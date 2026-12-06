package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"testing"
	"time"
)

func artifactRandID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func TestArtifactsSchemaAndOwnerAdmission(t *testing.T) {
	d := open(t)
	ctx := context.Background()

	// Ensure hub migrations remain strictly expand-only.
	violations, err := CheckEmbeddedMigrations(HubSet)
	if err != nil {
		t.Fatalf("CheckEmbeddedMigrations: %v", err)
	}
	if len(violations) > 0 {
		t.Fatalf("unexpected migration contract violations: %v", violations)
	}

	issuer := "hub-" + artifactRandID("")
	makeCred := func(role, kind, machineID string) (string, string) {
		t.Helper()
		id := artifactRandID("dev_")
		hash := artifactRandID("tokhash_")
		dt := DeviceToken{
			ID:        id,
			Name:      "test-" + kind,
			Kind:      kind,
			Role:      role,
			MachineID: machineID,
		}
		if err := d.CreateDeviceToken(ctx, dt, hash); err != nil {
			t.Fatalf("CreateDeviceToken(%s/%s): %v", role, kind, err)
		}
		return id, hash
	}

	// Single-user hub (no owner_subjects for this issuer):
	// interactive human device is admitted as "hub:<issuer>".
	webID, webHash := makeCred("full", "web", "")
	caller, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash)
	if err != nil {
		t.Fatalf("single-user web device admitted: %v", err)
	}
	if caller.OwnerSubject != "hub:"+issuer {
		t.Fatalf("single-user subject = %q, want %q", caller.OwnerSubject, "hub:"+issuer)
	}

	// Single-user hub MUST refuse non-interactive/machine/manager/master/restricted credentials.
	for _, tc := range []struct {
		name, role, kind, machine string
	}{
		{"node_link_role", "link", "link", "box-1"},
		{"node_link_full_role", "full", "link", "box-1"},
		{"node_machine_bound_web", "full", "web", "box-1"},
		{"manager_kind", "full", "manager", ""},
		{"assistant_kind", "full", "assistant", ""},
		{"node_kind", "full", "node", ""},
		{"extension_kind", "full", "extension", ""},
		{"peer_kind", "full", "peer", ""},
		{"pair_kind", "full", "pair", ""},
		{"master_kind", "full", "master", ""},
		{"readonly_role", "readonly", "readonly", ""},
		{"answer_role", "answer", "watch", ""},
		{"scoped_role", "scoped", "web", ""},
	} {
		id, hash := makeCred(tc.role, tc.kind, tc.machine)
		if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, id, hash); !errors.Is(err, ErrOwnerAdmission) {
			t.Errorf("single-user hub admitted %s (role=%s kind=%s machine=%s): got err=%v, want ErrOwnerAdmission",
				tc.name, tc.role, tc.kind, tc.machine, err)
		}
	}
	// Empty credential ID (raw hub master token) must also be refused.
	if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, "", ""); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("single-user hub admitted raw master token: got %v, want ErrOwnerAdmission", err)
	}

	// Enrolling an owner switches this issuer to strict registered-owner isolation.
	subA, err := d.CreateOwnerSubject(ctx, issuer, "Owner A", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject A: %v", err)
	}
	subB, err := d.CreateOwnerSubject(ctx, issuer, "Owner B", "admin-1", "test")
	if err != nil {
		t.Fatalf("CreateOwnerSubject B: %v", err)
	}
	// Previously admitted single-user web device is now refused until enrolled.
	if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("unenrolled device on registered hub: got %v, want ErrOwnerAdmission", err)
	}
	if _, err := d.EnrollOwner(ctx, issuer, webID, subA.Subject, "admin-1", "enroll A", 0); err != nil {
		t.Fatalf("EnrollOwner A: %v", err)
	}
	callerA, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash)
	if err != nil || callerA.OwnerSubject != subA.Subject {
		t.Fatalf("enrolled owner A: caller=%+v err=%v", callerA, err)
	}
	// Revoking the device immediately revokes admission.
	if ok, err := d.RevokeDeviceToken(ctx, webID); err != nil || !ok {
		t.Fatalf("RevokeDeviceToken: ok=%v err=%v", ok, err)
	}
	if _, err := d.AdmitArtifactHumanOwner(ctx, issuer, webID, webHash); !errors.Is(err, ErrOwnerAdmission) {
		t.Fatalf("revoked device admitted: got %v, want ErrOwnerAdmission", err)
	}
	_ = subB
}

func TestArtifactsLifecycleAutoUpdateAndQuotas(t *testing.T) {
	d := open(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	issuer := "hub-" + artifactRandID("")

	// Blob dedup + quota counting.
	sha1 := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	sha2 := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	if err := d.UpsertArtifactBlob(ctx, sha1, 1024, now); err != nil {
		t.Fatalf("UpsertArtifactBlob 1: %v", err)
	}
	if err := d.UpsertArtifactBlob(ctx, sha1, 1024, now); err != nil {
		t.Fatalf("UpsertArtifactBlob dup: %v", err)
	}
	if err := d.UpsertArtifactBlob(ctx, sha2, 2048, now); err != nil {
		t.Fatalf("UpsertArtifactBlob 2: %v", err)
	}
	has, err := d.HasArtifactBlobs(ctx, []string{sha1, sha2, "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"})
	if err != nil {
		t.Fatalf("HasArtifactBlobs: %v", err)
	}
	if !has[sha1] || !has[sha2] || len(has) != 2 {
		t.Fatalf("HasArtifactBlobs = %v, want {sha1, sha2}", has)
	}

	// Create draft for owner A.
	manifest1 := []byte(`[{"path":"index.html","sha256":"` + sha1 + `","size_bytes":1024,"content_type":"text/html; charset=utf-8"}]`)
	draft, err := d.CreateArtifactDraft(ctx, ArtifactDraftInput{
		DraftID:             artifactRandID("drf_"),
		Issuer:              issuer,
		OwnerSubject:        "owner-a",
		SourceKind:          "assistant_tool",
		SourceManager:       "assistant",
		SourceMachine:       "mac-1",
		SourceConversation:  "conv-1",
		AllowAutoUpdateOpt:  true,
		Title:               "Demo Report",
		Summary:             "Interactive report",
		NetworkLevel:        "standard",
		AllowDownloads:      false,
		EntryPath:           "index.html",
		ManifestJSON:        manifest1,
		ContentSHA256:       "digest-v1",
		TotalBytes:          1024,
		FileCount:           1,
		WarningsJSON:        []byte(`[]`),
		SuggestedExpiryDays: 7,
		ExpiresAt:           now.Add(7 * 24 * time.Hour),
		Now:                 now,
	}, 20)
	if err != nil {
		t.Fatalf("CreateArtifactDraft: %v", err)
	}

	// Publishing with mismatched content_sha256 or stale revision must fail with ErrArtifactDraftChanged.
	if _, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "wrong-digest",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		AutoUpdate:       true,
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	}); !errors.Is(err, ErrArtifactDraftChanged) {
		t.Fatalf("publish wrong digest = %v, want ErrArtifactDraftChanged", err)
	}

	// Cross-owner publish must fail with ErrArtifactNotFound.
	if _, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-b",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "digest-v1",
		TokenHash:        artifactRandID("th_"),
		TokenSealed:      "sealed-1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	}); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("cross-owner publish = %v, want ErrArtifactNotFound", err)
	}

	// Valid publish with auto-update enabled for conv-1.
	tokHash1 := artifactRandID("th_")
	art, err := d.PublishArtifactDraft(ctx, ArtifactPublishInput{
		DraftID:          draft.DraftID,
		Issuer:           issuer,
		OwnerSubject:     "owner-a",
		ExpectedRevision: draft.Revision,
		ContentSHA256:    "digest-v1",
		TokenHash:        tokHash1,
		TokenSealed:      "sealed-1",
		ExpiresAt:        artifactPtrTime(now.Add(7 * 24 * time.Hour)),
		AutoUpdate:       true,
		ByActor:          "dev_1",
		MaxActivePerUser: 100,
		MaxVersions:      20,
		Now:              now,
	})
	if err != nil {
		t.Fatalf("PublishArtifactDraft: %v", err)
	}
	if art.CurrentVersion != 1 || !art.AutoUpdateEnabled || art.AutoUpdateConversation != "conv-1" {
		t.Fatalf("published artifact unexpected: %+v", art)
	}

	// Auto-update from ANOTHER conversation must be refused with ErrArtifactAutoUpdateBlocked.
	manifest2 := []byte(`[{"path":"index.html","sha256":"` + sha2 + `","size_bytes":2048,"content_type":"text/html; charset=utf-8"}]`)
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-other",
		Title:          "Demo Report",
		NetworkLevel:   "standard",
		AllowDownloads: false,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		MaxVersions:    20,
		Now:            now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("auto-update from other conv = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Auto-update escalating network (standard -> open) must be refused.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-1",
		Title:          "Demo Report",
		NetworkLevel:   "open",
		AllowDownloads: false,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		MaxVersions:    20,
		Now:            now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("auto-update network escalation = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Auto-update escalating downloads (false -> true) must be refused.
	if _, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-1",
		Title:          "Demo Report",
		NetworkLevel:   "standard",
		AllowDownloads: true,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		MaxVersions:    20,
		Now:            now.Add(time.Minute),
	}); !errors.Is(err, ErrArtifactAutoUpdateBlocked) {
		t.Fatalf("auto-update downloads escalation = %v, want ErrArtifactAutoUpdateBlocked", err)
	}

	// Eligible auto-update from same conv commits version 2 and keeps same token hash.
	updated, err := d.AutoUpdateArtifact(ctx, ArtifactAutoUpdateInput{
		ArtifactID:     art.ArtifactID,
		Issuer:         issuer,
		OwnerSubject:   "owner-a",
		Manager:        "assistant",
		Machine:        "mac-1",
		Conversation:   "conv-1",
		Title:          "Demo Report",
		NetworkLevel:   "standard",
		AllowDownloads: false,
		EntryPath:      "index.html",
		ManifestJSON:   manifest2,
		ContentSHA256:  "digest-v2",
		TotalBytes:     2048,
		FileCount:      1,
		Note:           "Updated chart",
		MaxVersions:    20,
		Now:            now.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("AutoUpdateArtifact eligible: %v", err)
	}
	if updated.CurrentVersion != 2 || updated.TokenHash != tokHash1 {
		t.Fatalf("updated = %+v, want v2 same token", updated)
	}

	// Restore to version 1 creates version 3 and disables auto-update.
	restored, err := d.RestoreArtifactVersionForOwner(ctx, issuer, "owner-a", art.ArtifactID, 1, updated.Revision, "dev_1", 20, now.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("RestoreArtifactVersionForOwner: %v", err)
	}
	if restored.CurrentVersion != 3 || restored.ContentSHA256 != "digest-v1" || restored.AutoUpdateEnabled {
		t.Fatalf("restored = %+v, want v3 digest-v1 auto_update=false", restored)
	}

	// Admin list must return tokenless rows; admin revoke marks revoked_by_kind='admin'.
	adminRows, err := d.AdminListArtifacts(ctx, issuer, 100)
	if err != nil || len(adminRows) != 1 || adminRows[0].ArtifactID != art.ArtifactID {
		t.Fatalf("AdminListArtifacts = %+v err=%v", adminRows, err)
	}
	if err := d.AdminRevokeArtifact(ctx, issuer, art.ArtifactID, "admin-hash", "policy violation", now.Add(4*time.Minute)); err != nil {
		t.Fatalf("AdminRevokeArtifact: %v", err)
	}
	afterRevoke, err := d.GetArtifactByTokenHash(ctx, tokHash1)
	if err != nil || afterRevoke.Status != "revoked" || afterRevoke.RevokedByKind != "admin" {
		t.Fatalf("after AdminRevoke: %+v err=%v", afterRevoke, err)
	}
}

func artifactPtrTime(t time.Time) *time.Time { return &t }
