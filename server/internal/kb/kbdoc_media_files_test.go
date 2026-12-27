package kb

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// assetMeeting is a meeting with three photos and one shared picture as the recording extension stores them: in the
// books, their images as assets. Its minutes cite photo 1.
func assetMeeting(t *testing.T, id string, start time.Time) (*Engine, *KBDoc) {
	t.Helper()
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: store, RecordingDaysFunc: func() int { return 14 }}
	photoMeeting(t, e, id, start)
	docs := e.KBDoc()
	book := photoBook{Next: 4, Photos: []storedPhoto{}}
	for i := 1; i <= 3; i++ {
		u := photoUpload(i, float64(i), "", "")
		book.Photos = append(book.Photos, storedPhoto{N: i, ID: u.ID, At: u.At, Mime: u.Mime, Width: 4, Height: 4, AddedAt: start})
		if _, err := docs.PutAsset(t.Context(), kbdoc.DomainID(id), kbdoc.AssetPut{ID: kbdoc.AssetID(photoKBDocAssetID(string(u.ID))),
			Kind: kbdoc.AssetImage, MIME: u.Mime, Data: u.Data}); err != nil {
			t.Fatal(err)
		}
	}
	updatePhotos(t, docs, id, book)
	path := e.Store.path(KindRecording, id, "minutes.json")
	raw, err := json.Marshal(recordingwire.Minutes{Version: 1, Title: "Review", Decisions: []recordingwire.MinutesPoint{{Text: "Keep the cap", Photo: 1}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeRecordingFile(path, raw); err != nil {
		t.Fatal(err)
	}
	return e, docs
}

func updatePhotos(t *testing.T, docs *KBDoc, id string, book photoBook) {
	t.Helper()
	current, err := docs.ReadBook(t.Context(), kbdoc.DomainID(id), kbdoc.BookPhotos)
	if err != nil && kbdoc.ErrorCodeOf(err) != kbdoc.CodeNotFound {
		t.Fatal(err)
	}
	raw, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := docs.UpdateBook(t.Context(), kbdoc.DomainID(id), kbdoc.BookPatch{Book: kbdoc.BookPhotos, Revision: current.Revision, Data: raw}); err != nil {
		t.Fatal(err)
	}
}

// photosWithImage are the photos whose image can still be read, and how many image files are stored.
func photosWithImage(t *testing.T, e *Engine, id string) (have []int, files int) {
	t.Helper()
	for n := 1; n <= 3; n++ {
		if _, data, err := e.PhotoImage(id, n); err == nil && len(data) > 0 {
			have = append(have, n)
		}
	}
	entries, err := os.ReadDir(e.Store.path(KindRecording, id, kbdocAssetBlobDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return have, len(entries)
}

// A recording past its days keeps the photos its minutes cite, wherever their images are stored, and no other.
func TestATrimKeepsTheImagesTheMinutesCite(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	start := time.Now().Add(-time.Hour)
	e, _ := assetMeeting(t, id, start)
	for range 2 { // the next pass finds nothing left to do
		e.PruneRecordings(start.AddDate(0, 0, 30))
		if r, ok := e.Store.Recording(id); !ok || !r.Trimmed() {
			t.Fatal("not trimmed")
		}
		if have, files := photosWithImage(t, e, id); !slices.Equal(have, []int{1}) || files != 1 {
			t.Fatalf("images of %v in %d files, want the cited one", have, files)
		}
	}
}

// While it cannot be told what the minutes cite, no image goes; the transcript goes all the same, and the next pass
// that can tell finishes.
func TestATrimThatCannotReadTheCitesKeepsTheImages(t *testing.T) {
	const id = "33333333-3333-4333-8333-333333333333"
	start := time.Now().Add(-time.Hour)
	for _, file := range []string{photosFile, artifactsFile, kbdocAssetManifestName} {
		t.Run(file, func(t *testing.T) {
			e, _ := assetMeeting(t, id, start)
			path := e.Store.path(KindRecording, id, file)
			whole, err := os.ReadFile(path)
			missing := os.IsNotExist(err)
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			e.PruneRecordings(start.AddDate(0, 0, 30))
			if _, err := os.Stat(e.Store.path(KindRecording, id, "transcript.md")); !os.IsNotExist(err) {
				t.Errorf("the transcript of a trimmed recording: %v", err)
			}
			if _, files := photosWithImage(t, e, id); files != 3 {
				t.Errorf("%d image files left, want all 3", files)
			}
			if missing {
				err = os.Remove(path)
			} else {
				err = os.WriteFile(path, whole, 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			e.PruneRecordings(start.AddDate(0, 0, 30))
			if have, files := photosWithImage(t, e, id); !slices.Equal(have, []int{1}) || files != 1 {
				t.Errorf("once readable: images of %v in %d files", have, files)
			}
		})
	}
}

// withoutPhoto2 is the change of the photos book that deletes photo 2.
func withoutPhoto2(t *testing.T, docs *KBDoc, id string) kbdoc.BookPatch {
	t.Helper()
	current, err := docs.ReadBook(t.Context(), kbdoc.DomainID(id), kbdoc.BookPhotos)
	if err != nil {
		t.Fatal(err)
	}
	var book photoBook
	if err := json.Unmarshal(current.Data, &book); err != nil {
		t.Fatal(err)
	}
	book.Deleted = append(book.Deleted, PhotoRef{N: book.Photos[1].N, ID: book.Photos[1].ID})
	book.Photos = slices.Delete(book.Photos, 1, 2)
	raw, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	return kbdoc.BookPatch{Book: kbdoc.BookPhotos, Revision: current.Revision, Data: raw}
}

// A photo the owner deletes leaves no image behind; the others stay.
func TestADeletedPhotosImageGoes(t *testing.T) {
	const id = "22222222-2222-4222-8222-222222222222"
	e, docs := assetMeeting(t, id, time.Now().Add(-time.Hour))
	if _, err := docs.UpdateBook(t.Context(), id, withoutPhoto2(t, docs, id)); err != nil {
		t.Fatal(err)
	}
	if have, files := photosWithImage(t, e, id); !slices.Equal(have, []int{1, 3}) || files != 2 {
		t.Errorf("images of %v in %d files, want those of 1 and 3", have, files)
	}
}

// The image goes only once the delete is stored: a write that fails, one made on an older book, and a group of changes
// that is rolled back leave the photo as it was, image and all.
func TestADeleteThatIsNotStoredKeepsTheImage(t *testing.T) {
	const id = "44444444-4444-4444-8444-444444444444"
	for name, try := range map[string]func(e *Engine, docs *KBDoc, p kbdoc.BookPatch) error{
		"the write fails": func(e *Engine, docs *KBDoc, p kbdoc.BookPatch) error {
			block := e.Store.path(KindRecording, id, photosFile+".tmp")
			if err := os.Mkdir(block, 0o700); err != nil {
				t.Fatal(err)
			}
			defer os.Remove(block)
			_, err := docs.UpdateBook(t.Context(), id, p)
			return err
		},
		"an older book": func(_ *Engine, docs *KBDoc, p kbdoc.BookPatch) error {
			p.Revision--
			_, err := docs.UpdateBook(t.Context(), id, p)
			return err
		},
		"rolled back": func(e *Engine, docs *KBDoc, p kbdoc.BookPatch) error {
			e.Store.recordingWrite = func(path string, data []byte) error {
				if strings.HasSuffix(path, kbdocIdempotencyFile) {
					return errors.New("disk full")
				}
				return writeRecordingFile(path, data)
			}
			defer func() { e.Store.recordingWrite = nil }()
			snap, err := docs.ReadSnapshot(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			_, err = docs.CommitDomain(t.Context(), kbdoc.Commit{DomainID: id, BaseRevision: snap.Revision, IdempotencyKey: "k",
				Docs: []kbdoc.DocPart{{Kind: kbdoc.DocSummary, Content: []byte("s")}}, ReplaceBooks: []kbdoc.BookPatch{p}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, docs := assetMeeting(t, id, time.Now().Add(-time.Hour))
			if err := try(e, docs, withoutPhoto2(t, docs, id)); err == nil {
				t.Fatal("the delete was stored")
			}
			if have, files := photosWithImage(t, e, id); !slices.Equal(have, []int{1, 2, 3}) || files != 3 {
				t.Errorf("images of %v in %d files, want all three", have, files)
			}
		})
	}
}
