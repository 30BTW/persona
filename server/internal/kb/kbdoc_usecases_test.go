package kb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// kbdocTestEngine builds a writable engine with retention disabled so fixed
// fixtures never land outside the retention window.
func kbdocTestEngine(t *testing.T) *Engine {
	t.Helper()
	e := goldenEngine(t, nil)
	e.RecordingDaysFunc = func() int { return 0 }
	return e
}

func kbdocSeed(t *testing.T, e *Engine, id string, at time.Time, texts ...string) {
	t.Helper()
	u := recUpload(1, at.Add(-time.Minute), true, texts...)
	if _, err := e.PutRecording(id, u, at); err != nil {
		t.Fatalf("seed %s: %v", id, err)
	}
}

func kbdocSegmentsJSON(texts ...string) []byte {
	segs := make([]RecordingSegment, 0, len(texts))
	for i, text := range texts {
		segs = append(segs, RecordingSegment{Start: float64(i * 10), End: float64(i*10 + 9), Text: text})
	}
	raw, err := json.Marshal(segs)
	if err != nil {
		panic(err)
	}
	return raw
}

func TestKBDocCommitDomainCreateCASAndConflict(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()

	// Create-only commit at base revision zero.
	receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:       kbdoc.DomainID(recID),
		BaseRevision:   0,
		IdempotencyKey: "create-1",
		Docs: []kbdoc.DocPart{{
			Kind:    kbdoc.DocSegments,
			Content: kbdocSegmentsJSON("first line", "second line"),
		}},
	})
	if err != nil {
		t.Fatalf("create commit: %v", err)
	}
	if !receipt.Created || receipt.Revision != 1 || receipt.DomainID != kbdoc.DomainID(recID) {
		t.Fatalf("unexpected create receipt: %+v", receipt)
	}

	// A second create at base zero conflicts (the domain exists).
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{DomainID: kbdoc.DomainID(recID), BaseRevision: 0}); err == nil ||
		kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("expected create conflict, got %v", err)
	}

	// Update at the correct base revision with a new transcript bumps to 2;
	// an auxiliary summary part rides along in the same commit.
	receipt, err = k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("revised line")},
			{Kind: kbdoc.DocSummary, Content: []byte("# Summary\n\nDone.")},
		},
	})
	if err != nil {
		t.Fatalf("update commit: %v", err)
	}
	if receipt.Revision != 2 || receipt.Created {
		t.Fatalf("unexpected update receipt: %+v", receipt)
	}

	// A stale base conflicts.
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{DomainID: kbdoc.DomainID(recID), BaseRevision: 1}); err == nil ||
		kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("expected stale-base conflict, got %v", err)
	}

	// Validation: illegal domain id and too many parts.
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{DomainID: "bad/id"}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("expected invalid domain, got %v", err)
	}
	big := kbdoc.Commit{DomainID: kbdoc.DomainID(recID), BaseRevision: 2}
	for i := 0; i < kbdoc.MaxDocParts+1; i++ {
		big.Docs = append(big.Docs, kbdoc.DocPart{Kind: kbdoc.DocSummary, Content: []byte("x")})
	}
	if _, err := k.CommitDomain(ctx, big); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("expected too-many-parts invalid, got %v", err)
	}
}

func TestKBDocUpdateBookPhotosCASSuccessAndConflict(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	kbdocSeed(t, e, recID, at, "meeting one")

	empty, _ := json.Marshal(photoBook{Next: 1, Rev: 0, Photos: []storedPhoto{}})
	rev, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: empty,
	})
	if err != nil {
		t.Fatalf("photos CAS 0->1: %v", err)
	}
	if rev != 1 {
		t.Fatalf("want new rev 1, got %d", rev)
	}

	// Stale revision conflicts.
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: empty,
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("expected photos conflict, got %v", err)
	}

	// Apply a real photo at base 1; the Core normalizes Next and writes photos.md.
	withPhoto, _ := json.Marshal(photoBook{Next: 2, Rev: 1, Photos: []storedPhoto{{
		N: 1, ID: "11111111-1111-4111-8111-111111111111", Mime: PhotoJPEG,
		Width: 10, Height: 10, Caption: "whiteboard", AddedAt: at,
	}}})
	rev, err = k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 1, Data: withPhoto,
	})
	if err != nil {
		t.Fatalf("photos CAS 1->2: %v", err)
	}
	if rev != 2 {
		t.Fatalf("want rev 2, got %d", rev)
	}
	b, err := e.Store.readPhotos(recID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Rev != 2 || b.Next < 2 || len(b.Photos) != 1 || b.Photos[0].Caption != "whiteboard" {
		t.Fatalf("book not persisted as expected: %+v", b)
	}

	// Unknown domain -> not found.
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID2), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: empty,
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("expected not_found, got %v", err)
	}
}

func TestKBDocUpdateBookArtifactsAndMeetingCAS(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	kbdocSeed(t, e, recID, at, "meeting two")

	art, _ := json.Marshal(artifactBook{Next: 1, Rev: 0, Artifacts: []storedArtifact{}})
	rev, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookArtifacts, Revision: 0, Data: art,
	})
	if err != nil || rev != 1 {
		t.Fatalf("artifacts CAS: rev=%d err=%v", rev, err)
	}
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookArtifacts, Revision: 0, Data: art,
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("expected artifacts conflict, got %v", err)
	}

	// Meeting CAS starts at revision sum 0 and bumps the changed part.
	meeting := []byte(`{"room":{"state":"started","session_id":"s1"}}`)
	rev, err = k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookMeeting, Revision: 0, Data: meeting,
	})
	if err != nil {
		t.Fatalf("meeting CAS 0: %v", err)
	}
	if rev <= 0 {
		t.Fatalf("meeting revision should advance, got %d", rev)
	}
	// Stale meeting base conflicts.
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookMeeting, Revision: 0, Data: meeting,
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("expected meeting conflict, got %v", err)
	}
	// The current revision is accepted and an identical replacement is a no-op.
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookMeeting, Revision: rev, Data: meeting,
	}); err != nil {
		t.Fatalf("meeting same revision replay: %v", err)
	}
}

func TestKBDocPutGetAssetChunksAndBounds(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	kbdocSeed(t, e, recID, at, "asset meeting")

	payload := bytes.Repeat([]byte("abcdefghij"), 100) // 1000 bytes
	ref, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
		ID: "img-1", Kind: kbdoc.AssetImage, MIME: "image/png", Data: payload,
	})
	if err != nil {
		t.Fatalf("put asset: %v", err)
	}
	if ref.Bytes != int64(len(payload)) || ref.SHA256 == "" || ref.ID != "img-1" {
		t.Fatalf("bad ref: %+v", ref)
	}

	// Idempotent same id + same content returns the same ref.
	ref2, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
		ID: "img-1", Kind: kbdoc.AssetImage, MIME: "image/png", Data: payload,
	})
	if err != nil || ref2.SHA256 != ref.SHA256 {
		t.Fatalf("idempotent replay failed: %+v err=%v", ref2, err)
	}
	// Same id different content is a conflict.
	if _, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
		ID: "img-1", Kind: kbdoc.AssetImage, MIME: "image/png", Data: []byte("different"),
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("expected asset conflict, got %v", err)
	}

	// Chunk through the whole payload with a 128-byte window.
	var got bytes.Buffer
	offset := int64(0)
	for {
		chunk, err := k.GetAsset(ctx, kbdoc.DomainID(recID), "img-1", offset, 128)
		if err != nil {
			t.Fatalf("get chunk at %d: %v", offset, err)
		}
		got.Write(chunk.Data)
		if !chunk.HasMore {
			if chunk.Next != 0 {
				t.Fatalf("final chunk Next should be 0, got %d", chunk.Next)
			}
			break
		}
		if chunk.Next <= offset {
			t.Fatalf("cursor did not advance: offset=%d next=%d", offset, chunk.Next)
		}
		offset = chunk.Next
	}
	if !bytes.Equal(got.Bytes(), payload) {
		t.Fatalf("reassembled payload mismatch: len %d want %d", got.Len(), len(payload))
	}

	// A final slice at the exact end is valid and empty.
	end, err := k.GetAsset(ctx, kbdoc.DomainID(recID), "img-1", int64(len(payload)), 128)
	if err != nil || len(end.Data) != 0 || end.HasMore {
		t.Fatalf("end slice: %+v err=%v", end, err)
	}

	// Bounds / rejection.
	for _, tc := range []struct {
		name   string
		offset int64
		max    int64
	}{
		{"negative offset", -1, 128},
		{"zero max", 0, 0},
		{"negative max", 0, -1},
		{"max over cap", 0, kbdocMaxChunkBytes + 1},
		{"offset beyond end", int64(len(payload)) + 1, 128},
	} {
		if _, err := k.GetAsset(ctx, kbdoc.DomainID(recID), "img-1", tc.offset, tc.max); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
			t.Errorf("%s: want invalid_params, got %v", tc.name, err)
		}
	}
	if _, err := k.GetAsset(ctx, kbdoc.DomainID(recID), "nope", 0, 128); kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("missing asset want not_found, got %v", err)
	}
	if _, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
		ID: "big", Kind: kbdoc.AssetImage, MIME: "image/jpeg", Data: make([]byte, kbdoc.MaxAssetBytes+1),
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("oversize asset want invalid_params, got %v", err)
	}
	if _, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
		ID: "../escape", Kind: kbdoc.AssetImage, MIME: "image/png", Data: []byte("x"),
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("path-like asset id want invalid_params, got %v", err)
	}
	if _, err := k.PutAsset(ctx, kbdoc.DomainID(recID2), kbdoc.AssetPut{
		ID: "x", Kind: kbdoc.AssetImage, MIME: "image/png", Data: []byte("x"),
	}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("asset on missing domain want not_found, got %v", err)
	}
}

func TestKBDocReadSnapshotAggregatesPartsBooksAssets(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	kbdocSeed(t, e, recID, at, "alpha", "beta")

	// Add minutes and a bounded asset through the use cases.
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     kbdoc.DomainID(recID),
		BaseRevision: 1,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMinutes, Content: []byte(`{"markdown":"# Minutes\n\n- a decision"}`)}},
	}); err != nil {
		t.Fatalf("minutes commit: %v", err)
	}
	if _, err := k.PutAsset(ctx, kbdoc.DomainID(recID), kbdoc.AssetPut{
		ID: "pic-9", Kind: kbdoc.AssetImage, MIME: "image/jpeg", Data: []byte("jpeg-bytes"),
	}); err != nil {
		t.Fatal(err)
	}
	book, _ := json.Marshal(photoBook{Next: 1, Rev: 0})
	if _, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
		Book: kbdoc.BookPhotos, Revision: 0, Data: book,
	}); err != nil {
		t.Fatal(err)
	}

	snap, err := k.ReadSnapshot(ctx, kbdoc.DomainID(recID),
		kbdoc.DocMeta, kbdoc.DocSegments, kbdoc.DocTranscript, kbdoc.DocMinutes)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[kbdoc.DocKind]bool{}
	for _, p := range snap.Parts {
		kinds[p.Kind] = true
		if len(p.Content) == 0 {
			t.Errorf("empty part %s", p.Kind)
		}
	}
	for _, want := range []kbdoc.DocKind{kbdoc.DocMeta, kbdoc.DocSegments, kbdoc.DocTranscript, kbdoc.DocMinutes} {
		if !kinds[want] {
			t.Errorf("snapshot missing part %s; have %+v", want, kinds)
		}
	}
	if len(snap.Books) != 1 { // only photos.json exists after the UpdateBook call
		t.Fatalf("want 1 book (photos), got %d: %+v", len(snap.Books), snap.Books)
	}
	if snap.Books[0].Book != kbdoc.BookPhotos || snap.Books[0].Revision != 1 {
		t.Fatalf("unexpected photo book patch: %+v", snap.Books[0])
	}
	if len(snap.Assets) != 1 || snap.Assets[0].ID != "pic-9" {
		t.Fatalf("want one asset ref pic-9, got %+v", snap.Assets)
	}
	if snap.Revision <= 0 || snap.UpdatedAt.IsZero() {
		t.Fatalf("snapshot missing revision/updated: %+v", snap)
	}

	// Unknown kind is rejected.
	if _, err := k.ReadSnapshot(ctx, kbdoc.DomainID(recID), kbdoc.DocKind("nope")); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("unknown kind want invalid, got %v", err)
	}
	// Missing domain.
	if _, err := k.ReadSnapshot(ctx, kbdoc.DomainID(recID2)); kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatalf("missing snapshot want not_found, got %v", err)
	}
}

func TestKBDocListPaginationCursor(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	ids := []string{recID, recID2, "33333333-3333-4333-8333-333333333333"}
	base := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	for i, id := range ids {
		at := base.Add(time.Duration(i+1) * time.Hour)
		kbdocSeed(t, e, id, at, fmt.Sprintf("meeting %d", i))
	}

	page, err := k.List(ctx, kbdoc.ListQuery{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || !page.More || page.Next == "" {
		t.Fatalf("page1 bad: %+v", page)
	}
	// Newest first: ids[2], ids[1].
	if page.Items[0].DomainID != kbdoc.DomainID(ids[2]) || page.Items[1].DomainID != kbdoc.DomainID(ids[1]) {
		t.Fatalf("page1 order wrong: %s, %s", page.Items[0].DomainID, page.Items[1].DomainID)
	}
	if len(page.Items[0].Parts) != 0 || len(page.Items[0].Assets) != 0 {
		t.Fatalf("list items must be metadata-only: %+v", page.Items[0])
	}

	page2, err := k.List(ctx, kbdoc.ListQuery{Limit: 2, Cursor: page.Next})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Items) != 1 || page2.More || page2.Next != "" {
		t.Fatalf("page2 bad: %+v", page2)
	}
	if page2.Items[0].DomainID != kbdoc.DomainID(ids[0]) {
		t.Fatalf("page2 should hold oldest %s, got %s", ids[0], page2.Items[0].DomainID)
	}

	// Default limit and clamping do not error on a small store.
	if _, err := k.List(ctx, kbdoc.ListQuery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := k.List(ctx, kbdoc.ListQuery{Limit: -1}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("negative limit want invalid, got %v", err)
	}
	if _, err := k.List(ctx, kbdoc.ListQuery{Cursor: "not-base64!!"}); kbdoc.ErrorCodeOf(err) != kbdoc.CodeInvalidParams {
		t.Fatalf("bad cursor want invalid, got %v", err)
	}
}

// TestKBDocConcurrentRace exercises the coarse entries under -race: many
// goroutines commit distinct domains and CAS the same book/assets. CAS
// conflicts are expected and must surface as kbdoc conflict errors, never as a
// data race or a panic.
func TestKBDocConcurrentRace(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	at := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)

	const n = 16
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i)
			_, _ = k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     kbdoc.DomainID(id),
				BaseRevision: 0,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON(fmt.Sprintf("line %d", i))}},
			})
			_, _ = k.PutAsset(ctx, kbdoc.DomainID(id), kbdoc.AssetPut{
				ID: "a", Kind: kbdoc.AssetFile, MIME: "application/octet-stream", Data: []byte("payload"),
			})
			_, _ = k.GetAsset(ctx, kbdoc.DomainID(id), "a", 0, 8)
			_, _ = k.ReadSnapshot(ctx, kbdoc.DomainID(id), kbdoc.DocMeta)
		}(i)
	}
	wg.Wait()

	// Concurrent CAS on one photos book: exactly one writer wins each revision.
	kbdocSeed(t, e, recID, at, "race meeting")
	book, _ := json.Marshal(photoBook{Next: 1, Rev: 0})
	var casWG sync.WaitGroup
	var wins int64
	var mu sync.Mutex
	for i := 0; i < 8; i++ {
		casWG.Add(1)
		go func() {
			defer casWG.Done()
			rev, err := k.UpdateBook(ctx, kbdoc.DomainID(recID), kbdoc.BookPatch{
				Book: kbdoc.BookPhotos, Revision: 0, Data: book,
			})
			if err == nil && rev == 1 {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	casWG.Wait()
	if wins != 1 {
		t.Fatalf("exactly one CAS writer should win, got %d", wins)
	}
}

func TestKBDocErrorCodeMappingHelpers(t *testing.T) {
	err := kbdocConflict("revision", "x")
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("code mapping: %v", err)
	}
	if kbdoc.ErrorCodeOf(errors.New("plain")) != "" {
		t.Fatal("plain error should carry no kbdoc code")
	}
}

func TestKBDocCommitDomainCreateWithoutMetaStillPersists(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID2)

	// A create-only commit (base revision zero) that carries only an asset and
	// no meta/segments part must still write meta.json: the store recognizes a
	// domain by that file, so skipping commitRecording here would leave the
	// asset in an unreachable ghost directory.
	payload := []byte("asset-only-create-bytes")
	receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: 0,
		Assets: []kbdoc.AssetPut{{
			ID: "a-only", Kind: kbdoc.AssetImage, MIME: "image/png", Data: payload,
		}},
	})
	if err != nil {
		t.Fatalf("asset-only create commit: %v", err)
	}
	if !receipt.Created || receipt.Revision != 1 || receipt.Unchanged {
		t.Fatalf("unexpected create receipt: %+v", receipt)
	}

	// The domain is now resolvable and listed.
	if _, _, err := k.requireDomain(id); err != nil {
		t.Fatalf("domain not persisted after asset-only create: %v", err)
	}
	page, err := k.List(ctx, kbdoc.ListQuery{Limit: 50})
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	found := false
	for _, item := range page.Items {
		if item.DomainID == id {
			found = true
		}
	}
	if !found {
		t.Fatalf("asset-only-created domain missing from list: %+v", page.Items)
	}

	// Its asset is reachable through the manifest path.
	chunk, err := k.GetAsset(ctx, id, "a-only", 0, kbdoc.MaxAssetBytes)
	if err != nil {
		t.Fatalf("get asset after create: %v", err)
	}
	if !bytes.Equal(chunk.Data, payload) || chunk.HasMore {
		t.Fatalf("asset payload mismatch: hasMore=%v len=%d", chunk.HasMore, len(chunk.Data))
	}
}

// TestKBDocCommitDomainPreflightFailuresLeaveNoDomain closes P2-1: a create
// commit (base_revision 0) whose auxiliary payload is invalid or whose CAS
// base is stale must fail before any disk write, so the domain does not exist
// and the unchanged base_revision 0 retry succeeds.
func TestKBDocCommitDomainPreflightFailuresLeaveNoDomain(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()

	validPhotos, _ := json.Marshal(photoBook{Next: 1, Rev: 0, Photos: []storedPhoto{}})
	cases := []struct {
		name     string
		commit   kbdoc.Commit
		wantCode kbdoc.ErrorCode
	}{
		{
			name: "invalid minutes JSON",
			commit: kbdoc.Commit{Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocMinutes, Content: []byte("{not-json")},
			}},
			wantCode: kbdoc.CodeInvalidParams,
		},
		{
			name: "invalid meeting JSON",
			commit: kbdoc.Commit{Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocMeeting, Content: []byte("{not-json")},
			}},
			wantCode: kbdoc.CodeInvalidParams,
		},
		{
			name: "invalid book JSON",
			commit: kbdoc.Commit{ReplaceBooks: []kbdoc.BookPatch{
				{Book: kbdoc.BookPhotos, Revision: 0, Data: []byte("{not-json")},
			}},
			wantCode: kbdoc.CodeInvalidParams,
		},
		{
			name: "stale photos book revision on create",
			commit: kbdoc.Commit{ReplaceBooks: []kbdoc.BookPatch{
				{Book: kbdoc.BookPhotos, Revision: 7, Data: validPhotos},
			}},
			wantCode: kbdoc.CodeConflict,
		},
		{
			name: "stale meeting book revision on create",
			commit: kbdoc.Commit{ReplaceBooks: []kbdoc.BookPatch{
				{Book: kbdoc.BookMeeting, Revision: 3, Data: []byte(`{"room":{"state":"started"}}`)},
			}},
			wantCode: kbdoc.CodeConflict,
		},
		{
			name: "meeting doc part with meeting book patch",
			commit: kbdoc.Commit{
				Docs: []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Revision: 0, Content: []byte(`{"room":{"state":"started"}}`)}},
				ReplaceBooks: []kbdoc.BookPatch{
					{Book: kbdoc.BookMeeting, Revision: 0, Data: []byte(`{"room":{"state":"started"}}`)},
				},
			},
			wantCode: kbdoc.CodeConflict,
		},
		{
			name: "reserved legacy asset id",
			commit: kbdoc.Commit{Assets: []kbdoc.AssetPut{{
				ID: "photo-1", Kind: kbdoc.AssetImage, MIME: "image/png", Data: []byte("bytes"),
			}}},
			wantCode: kbdoc.CodeInvalidParams,
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := kbdoc.DomainID(fmt.Sprintf("b0000000-0000-4000-8000-%012x", i+1))
			tc.commit.DomainID = id
			tc.commit.BaseRevision = 0

			if _, err := k.CommitDomain(ctx, tc.commit); kbdoc.ErrorCodeOf(err) != tc.wantCode {
				t.Fatalf("want %s, got %v", tc.wantCode, err)
			}
			if _, ok := e.Store.Recording(string(id)); ok {
				t.Fatalf("failed preflight must not create domain %s", id)
			}

			// The corrected create with the same base_revision 0 must succeed.
			receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     id,
				BaseRevision: 0,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("retry line")}},
			})
			if err != nil {
				t.Fatalf("base_revision 0 retry after preflight failure: %v", err)
			}
			if !receipt.Created || receipt.Revision != 1 {
				t.Fatalf("unexpected retry receipt: %+v", receipt)
			}
		})
	}
}

// meetingCASRevision reads the meeting book's scalar CAS token from a snapshot.
func meetingCASRevision(t *testing.T, snap kbdoc.Snapshot) int64 {
	t.Helper()
	for _, b := range snap.Books {
		if b.Book == kbdoc.BookMeeting {
			return b.Revision
		}
	}
	return 0
}

func storedMeetingSession(t *testing.T, e *Engine, rid string) string {
	t.Helper()
	r, ok := e.Store.Recording(rid)
	if !ok || r.Conv == nil || r.Conv.Room == nil {
		return ""
	}
	return r.Conv.Room.SessionID
}

// TestKBDocCommitDomainMeetingCASConflict closes P2-2: a pure DocMeeting
// commit enforces the meeting book CAS. A stale revision conflicts without
// overwriting the newer write; reading the new revision and retrying succeeds.
func TestKBDocCommitDomainMeetingCASConflict(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID)

	created, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: 0,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("meeting cas")}},
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	recordRev := created.Revision

	meetingA := []byte(`{"room":{"state":"started","session_id":"sess-a"}}`)
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: recordRev,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Revision: 0, Content: meetingA}},
	}); err != nil {
		t.Fatalf("first meeting commit at rev 0: %v", err)
	}
	if got := storedMeetingSession(t, e, recID); got != "sess-a" {
		t.Fatalf("first meeting not persisted, session=%q", got)
	}

	snap, err := k.ReadSnapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	revA := meetingCASRevision(t, snap)
	if revA <= 0 {
		t.Fatalf("meeting revision should advance after first write, got %d", revA)
	}

	// A second commit still based on the old revision 0 must conflict and
	// must not overwrite session A.
	meetingB := []byte(`{"room":{"state":"started","session_id":"sess-b"}}`)
	_, err = k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: recordRev, // meeting-only commits do not advance the record rev
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Revision: 0, Content: meetingB}},
	})
	var ke *kbdoc.Error
	if !errors.As(err, &ke) || ke.Code != kbdoc.CodeConflict || ke.Field != "revision" {
		t.Fatalf("want revision conflict, got %v", err)
	}
	if got := storedMeetingSession(t, e, recID); got != "sess-a" {
		t.Fatalf("stale meeting commit overwrote session: %q", got)
	}

	// Re-reading the current meeting revision and retrying succeeds.
	snap, err = k.ReadSnapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: recordRev,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Revision: meetingCASRevision(t, snap), Content: meetingB}},
	}); err != nil {
		t.Fatalf("meeting commit at fresh revision: %v", err)
	}
	if got := storedMeetingSession(t, e, recID); got != "sess-b" {
		t.Fatalf("retry did not persist session B, got %q", got)
	}
}

// TestKBDocCommitDomainChainedBookPatches verifies that several replacements
// of the same book in one commit chain through the simulated revisions and the
// locked apply produces the same result.
func TestKBDocCommitDomainChainedBookPatches(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID)
	empty, _ := json.Marshal(photoBook{Next: 1, Rev: 0, Photos: []storedPhoto{}})

	// A stale second patch inside the same create must fail before the domain
	// exists (the first patch would have advanced the book to revision 1).
	_, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: 0,
		ReplaceBooks: []kbdoc.BookPatch{
			{Book: kbdoc.BookPhotos, Revision: 0, Data: empty},
			{Book: kbdoc.BookPhotos, Revision: 0, Data: empty},
		},
	})
	if kbdoc.ErrorCodeOf(err) != kbdoc.CodeConflict {
		t.Fatalf("want chained conflict, got %v", err)
	}
	if _, ok := e.Store.Recording(recID); ok {
		t.Fatal("chained-CAS failure must leave no domain")
	}

	// Correctly chained bases 0 then 1 both apply.
	receipt, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: 0,
		ReplaceBooks: []kbdoc.BookPatch{
			{Book: kbdoc.BookPhotos, Revision: 0, Data: empty},
			{Book: kbdoc.BookPhotos, Revision: 1, Data: empty},
		},
	})
	if err != nil {
		t.Fatalf("chained book patches: %v", err)
	}
	if !receipt.Created {
		t.Fatalf("want created receipt: %+v", receipt)
	}
	b, err := e.Store.readPhotos(recID)
	if err != nil {
		t.Fatal(err)
	}
	if b.Rev != 2 {
		t.Fatalf("want final photos rev 2, got %d", b.Rev)
	}
}

// TestKBDocCommitDomainMeetingCASConcurrent runs the stale meeting CAS under
// -race: N pure DocMeeting commits all base on revision zero; exactly one wins
// and the rest conflict, with no data race or silent overwrite.
func TestKBDocCommitDomainMeetingCASConcurrent(t *testing.T) {
	e := kbdocTestEngine(t)
	k := e.KBDoc()
	ctx := context.Background()
	id := kbdoc.DomainID(recID2)

	if _, err := k.CommitDomain(ctx, kbdoc.Commit{
		DomainID:     id,
		BaseRevision: 0,
		Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocSegments, Content: kbdocSegmentsJSON("race meeting")}},
	}); err != nil {
		t.Fatalf("create: %v", err)
	}

	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	var wins, conflicts int
	var winnerSession string
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			session := fmt.Sprintf("race-sess-%d", i)
			content := []byte(fmt.Sprintf(`{"room":{"state":"started","session_id":"%s"}}`, session))
			_, err := k.CommitDomain(ctx, kbdoc.Commit{
				DomainID:     id,
				BaseRevision: 1,
				Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeeting, Revision: 0, Content: content}},
			})
			mu.Lock()
			defer mu.Unlock()
			switch kbdoc.ErrorCodeOf(err) {
			case "":
				wins++
				winnerSession = session
			case kbdoc.CodeConflict:
				conflicts++
			default:
				t.Errorf("unexpected meeting commit error: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if wins != 1 || conflicts != n-1 {
		t.Fatalf("want exactly 1 win and %d conflicts, got wins=%d conflicts=%d", n-1, wins, conflicts)
	}
	if got := storedMeetingSession(t, e, string(id)); got != winnerSession {
		t.Fatalf("stored session %q does not match winner %q", got, winnerSession)
	}
}
