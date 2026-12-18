package writers

import (
	"context"
	"errors"
	"testing"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	recordingkbport "github.com/nwverse/persona/server/extensions/recording/kbport"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// fakeKBDocPort implements the coarse document port with one canned snapshot or
// error; ReadSnapshot records its arguments for the mapping tests.
type fakeKBDocPort struct {
	recordingkbport.Store
	snap     kbdoc.Snapshot
	err      error
	gotID    kbdoc.DomainID
	gotKinds []kbdoc.DocKind
}

func (f *fakeKBDocPort) ReadSnapshot(_ context.Context, id kbdoc.DomainID, kinds ...kbdoc.DocKind) (kbdoc.Snapshot, error) {
	f.gotID = id
	f.gotKinds = kinds
	if f.err != nil {
		return kbdoc.Snapshot{}, f.err
	}
	return f.snap, nil
}

func kbdocErr(code kbdoc.ErrorCode) error { return &kbdoc.Error{Code: code} }

type providerCore struct {
	recordingwire.Core
	previous recordingwire.Provider
}

func (c providerCore) Provider() recordingwire.Provider { return c.previous }

func TestProviderReusesStateOnlyForTheSameStore(t *testing.T) {
	first := New(providerCore{}, nil)
	second := New(providerCore{previous: first}, nil)
	if second == first || second.state != first.state {
		t.Fatal("replacing the provider lost its store state")
	}
	if fresh := New(providerCore{}, nil); fresh.state == nil || fresh.state == first.state {
		t.Fatal("writers of another store share the audio state")
	}
}

type snapshotCore struct{ recordingwire.Core }

func (snapshotCore) RecordingSnapshot(id recordingwire.ID) (recordingwire.Files, error) {
	if id != recID {
		return nil, ErrNotFound
	}
	return recordingwire.Files{recordingwire.FileMeta: []byte("metadata"), recordingwire.FileMinutes: []byte("minutes")}, nil
}

// The writer sees the file names used in the undo journal, including on a failed lookup.
func TestRecordingSnapshotNames(t *testing.T) {
	st := store{core: snapshotCore{}}
	files, err := st.recordingSnapshot(recID)
	if err != nil || len(files) != 2 || string(files["meta.json"]) != "metadata" || string(files["minutes.json"]) != "minutes" {
		t.Fatalf("snapshot %q: %v", files, err)
	}
	if files, err := st.recordingSnapshot(recID2); files != nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent recording: %q %v", files, err)
	}
}

// ReadMinutesDoc is the one minutes decoder the module shares. It maps a missing
// domain/part and the coarse port's not-found/invalid codes to kbwire's
// ErrNotFound, passes unavailable through, and leaves corrupt JSON as a decode
// error (never ErrNotFound).
func TestReadMinutesDocMappingAndDecode(t *testing.T) {
	id := recordingwire.ID("rec-minutes")
	raw := []byte(`{"version":1,"title":"Design review"}`)
	port := &fakeKBDocPort{snap: kbdoc.Snapshot{Parts: []kbdoc.DocPart{{Kind: kbdoc.DocMinutes, Content: raw}}}}
	m, err := ReadMinutesDoc(port, id)
	if err != nil {
		t.Fatalf("ReadMinutesDoc: %v", err)
	}
	if m.Version != 1 || m.Title != "Design review" {
		t.Fatalf("decoded minutes %+v", m)
	}
	if port.gotID != kbdoc.DomainID(id) || len(port.gotKinds) != 1 || port.gotKinds[0] != kbdoc.DocMinutes {
		t.Fatalf("snapshot args id=%q kinds=%v", port.gotID, port.gotKinds)
	}

	if _, err := ReadMinutesDoc(&fakeKBDocPort{}, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing part: err %v", err)
	}
	for _, code := range []kbdoc.ErrorCode{kbdoc.CodeNotFound, kbdoc.CodeInvalidParams} {
		if _, err := ReadMinutesDoc(&fakeKBDocPort{err: kbdocErr(code)}, id); !errors.Is(err, ErrNotFound) {
			t.Fatalf("code %s: expected ErrNotFound, got %v", code, err)
		}
	}
	unavailable := kbdocErr(kbdoc.CodeUnavailable)
	if _, err := ReadMinutesDoc(&fakeKBDocPort{err: unavailable}, id); errors.Is(err, ErrNotFound) ||
		kbdoc.ErrorCodeOf(err) != kbdoc.CodeUnavailable {
		t.Fatalf("unavailable must propagate, got %v", err)
	}

	corrupt := &fakeKBDocPort{snap: kbdoc.Snapshot{Parts: []kbdoc.DocPart{{Kind: kbdoc.DocMinutes, Content: []byte("{bad")}}}}
	if _, err := ReadMinutesDoc(corrupt, id); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("corrupt JSON must be a decode error, got %v", err)
	}
}

func TestReadRecapDocMappingAndDecode(t *testing.T) {
	id := recordingwire.ID("rec-recap")
	raw := []byte(`{"version":2,"day":"2026-12-18","summary":"done"}`)
	m, err := readRecapDoc(&fakeKBDocPort{snap: kbdoc.Snapshot{Parts: []kbdoc.DocPart{{Kind: kbdoc.DocRecap, Content: raw}}}}, id)
	if err != nil {
		t.Fatalf("readRecapDoc: %v", err)
	}
	if m.Version != 2 || m.Day != "2026-12-18" || m.Summary != "done" {
		t.Fatalf("decoded recap %+v", m)
	}
	if _, err := readRecapDoc(&fakeKBDocPort{}, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing recap part: err %v", err)
	}
	if _, err := readRecapDoc(&fakeKBDocPort{err: kbdocErr(kbdoc.CodeNotFound)}, id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("not-found domain: err %v", err)
	}
}

// A missing photo/artifact book is an empty book with Next=1, never an error;
// the read-side high-water normalization must still apply to hand-written bytes.
func TestReadBooksDocEmptyAndNormalized(t *testing.T) {
	id := recordingwire.ID("rec-books")

	b, err := readPhotosDoc(&fakeKBDocPort{}, id)
	if err != nil || b.Next != 1 || len(b.Photos) != 0 {
		t.Fatalf("empty photos book: %+v err=%v", b, err)
	}
	b, err = readPhotosDoc(&fakeKBDocPort{err: kbdocErr(kbdoc.CodeNotFound)}, id)
	if err != nil || b.Next != 1 {
		t.Fatalf("deleted domain photos must be empty book: %+v err=%v", b, err)
	}
	raw := []byte(`{"next":1,"photos":[{"n":5}],"deleted":[{"n":3}]}`)
	port := &fakeKBDocPort{snap: kbdoc.Snapshot{Books: []kbdoc.BookPatch{{Book: kbdoc.BookPhotos, Data: raw}}}}
	b, err = readPhotosDoc(port, id)
	if err != nil {
		t.Fatalf("readPhotosDoc: %v", err)
	}
	if b.Next != 6 {
		t.Fatalf("photos Next high-water = %d, want 6", b.Next)
	}

	if _, err := readPhotosDoc(&fakeKBDocPort{snap: kbdoc.Snapshot{Books: []kbdoc.BookPatch{
		{Book: kbdoc.BookPhotos, Data: []byte("{bad")},
	}}}, id); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("corrupt photos book must fail decode, got %v", err)
	}

	a, err := readArtifactsDoc(&fakeKBDocPort{}, id)
	if err != nil || a.Next != 1 {
		t.Fatalf("empty artifacts book: %+v err=%v", a, err)
	}
	rawA := []byte(`{"next":1,"artifacts":[{"n":4}]}`)
	a, err = readArtifactsDoc(&fakeKBDocPort{snap: kbdoc.Snapshot{Books: []kbdoc.BookPatch{
		{Book: kbdoc.BookArtifacts, Data: rawA},
	}}}, id)
	if err != nil {
		t.Fatalf("readArtifactsDoc: %v", err)
	}
	if a.Next != 5 {
		t.Fatalf("artifacts Next high-water = %d, want 5", a.Next)
	}
	if _, err := readArtifactsDoc(&fakeKBDocPort{err: kbdocErr(kbdoc.CodeUnavailable)}, id); kbdoc.ErrorCodeOf(err) != kbdoc.CodeUnavailable {
		t.Fatalf("unavailable artifacts must propagate, got %v", err)
	}
}

// Concurrent decodes share no mutable decoder state; the race detector verifies
// the shared helpers are safe to call from the recording workers.
func TestReadMinutesDocConcurrentRace(t *testing.T) {
	done := make(chan struct{})
	for range 16 {
		go func() {
			defer func() { done <- struct{}{} }()
			port := &fakeKBDocPort{snap: kbdoc.Snapshot{Parts: []kbdoc.DocPart{{
				Kind: kbdoc.DocMinutes, Content: []byte(`{"version":1}`),
			}}}}
			for range 100 {
				if _, err := ReadMinutesDoc(port, "rec-race"); err != nil {
					t.Errorf("concurrent read: %v", err)
					return
				}
			}
		}()
	}
	for range 16 {
		<-done
	}
}
