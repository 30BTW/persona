package kb

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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

// trimWatch is a meeting whose meeting.json has words Persona said, with the file of the cited photo and some audio in
// attachments/, and what its trims were heard to do.
type trimWatch struct {
	t                *testing.T
	e                *Engine
	id               string
	start            time.Time
	indexed, changed int
}

func watchTrim(t *testing.T, id string) *trimWatch {
	t.Helper()
	w := &trimWatch{t: t, id: id, start: time.Now().Add(-time.Hour)}
	var docs *KBDoc
	w.e, docs = assetMeeting(t, id, w.start)
	if _, err := docs.UpdateBook(t.Context(), kbdoc.DomainID(id), kbdoc.BookPatch{Book: kbdoc.BookMeeting, Data: []byte(
		`{"transcription":{"mode":"hub","state":"final","timeline":{"speaking":[{"start":1,"end":2,"text":"SECRET"}]}}}`)}); err != nil {
		t.Fatal(err)
	}
	w.write("x", photosDir, w.photoFile(1))
	w.write("x", photosDir, recordingwire.DirAudio, "0.pcm")
	if !w.said() || !w.has("transcript.md") {
		t.Fatal("the fixture has no words")
	}
	w.e.Index = func(string, string, string, Tagging, string, time.Time) { w.indexed++ }
	w.e.Changed = func(c Change) {
		if c.What == "messages" {
			w.changed++
		}
	}
	w.e.ObserveChanges()
	return w
}

func (w *trimWatch) photoFile(n int) string {
	return storedPhoto{N: n, Mime: photoUpload(n, 1, "", "").Mime}.FileName()
}

func (w *trimWatch) path(names ...string) string {
	return w.e.Store.path(KindRecording, w.id, names...)
}

func (w *trimWatch) has(names ...string) bool {
	_, err := os.Lstat(w.path(names...))
	return err == nil
}

func (w *trimWatch) write(text string, names ...string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(w.path(names...)), 0o700); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(w.path(names...), []byte(text), 0o600); err != nil {
		w.t.Fatal(err)
	}
}

// lock makes a directory, with something in it, that cannot be removed until unlock.
func (w *trimWatch) lock(names ...string) (unlock func()) {
	w.t.Helper()
	dir := w.path(names...)
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		if err := os.Remove(dir); err != nil {
			w.t.Fatal(err)
		}
	}
	w.write("x", append(slices.Clone(names), "held")...)
	mode := func(m os.FileMode) {
		if err := os.Chmod(dir, m); err != nil && !os.IsNotExist(err) {
			w.t.Error(err)
		}
	}
	mode(0o500)
	w.t.Cleanup(func() { mode(0o700) })
	return func() { mode(0o700) }
}

func (w *trimWatch) said() bool {
	w.t.Helper()
	raw, err := os.ReadFile(w.path(meetingFile))
	if err != nil {
		w.t.Fatal(err)
	}
	return strings.Contains(string(raw), "SECRET")
}

func (w *trimWatch) prune() { w.e.PruneRecordings(w.start.AddDate(0, 0, 30)) }

// wordsGone checks that the trim did all but the images, and that the index and the clients heard of it once.
func (w *trimWatch) wordsGone() {
	w.t.Helper()
	if w.said() || w.has("transcript.md") || w.has("segments.json") {
		w.t.Errorf("what was said is still there: meeting.json %v, transcript.md %v, segments.json %v", w.said(), w.has("transcript.md"), w.has("segments.json"))
	}
	if w.has(photosDir, recordingwire.DirAudio) {
		w.t.Error("the audio is still there")
	}
	if w.indexed != 1 || w.changed != 1 {
		w.t.Errorf("indexed %d times, told %d times, want once", w.indexed, w.changed)
	}
}

// What was said goes with the transcript although it cannot be told which images the minutes cite: Persona's own words in
// meeting.json too. The index and the clients hear of it once, and only the images wait for a later pass.
func TestATrimThatCannotReadTheCitesClearsWhatWasSaid(t *testing.T) {
	for _, file := range []string{photosFile, artifactsFile, kbdocAssetManifestName} {
		t.Run(file, func(t *testing.T) {
			w := watchTrim(t, "55555555-5555-4555-8555-555555555555")
			w.write("{", file)
			for range 2 {
				w.prune()
				w.wordsGone()
			}
			if _, files := photosWithImage(t, w.e, w.id); files != 3 || !w.has(photosDir, w.photoFile(1)) {
				t.Errorf("%d image files left, want all 3 and the one in attachments", files)
			}
		})
	}
}

// Nor does an image, or a list of them, that cannot be changed hold back what was said. The cited one stays throughout,
// and once the rest can go it goes.
func TestAnImageThatCannotGoHoldsBackNothingElse(t *testing.T) {
	for name, tc := range map[string]struct {
		breaks func(w *trimWatch) (repair func())
		passes int // that fail
	}{
		// The trim removes what blocks the list with the rest, so the next pass can write it.
		"the photos' list": {func(w *trimWatch) func() { w.write("x", photosFile+".tmp", "held"); return func() {} }, 1},
		"the documents' list": {func(w *trimWatch) func() {
			w.write(`{"next":2,"artifacts":[{"n":1,"id":"d1","kind":"doc"}]}`, artifactsFile)
			w.write("x", artifactsFile+".tmp", "held")
			return func() {}
		}, 1},
		"a photo's file": {func(w *trimWatch) func() { return w.lock(photosDir, w.photoFile(2)) }, 2},
		"a stored image": {func(w *trimWatch) func() { return w.lock(kbdocAssetBlobDir) }, 2},
	} {
		t.Run(name, func(t *testing.T) {
			w := watchTrim(t, "66666666-6666-4666-8666-666666666666")
			_, before := photosWithImage(t, w.e, w.id)
			repair := tc.breaks(w)
			for range tc.passes {
				w.prune()
				w.wordsGone()
				if _, files := photosWithImage(t, w.e, w.id); files < before || !w.has(photosDir, w.photoFile(1)) {
					t.Errorf("%d image files left, want all %d and the one in attachments", files, before)
				}
			}
			repair()
			for range 2 {
				w.prune()
				have, files := photosWithImage(t, w.e, w.id)
				if !slices.Equal(have, []int{1}) || files != 1 || !w.has(photosDir, w.photoFile(1)) || w.has(photosDir, w.photoFile(2)) {
					t.Errorf("once they can go: images of %v in %d files", have, files)
				}
				if w.indexed != 2 || w.changed != 2 {
					t.Errorf("indexed %d times, told %d times, want once more for the images", w.indexed, w.changed)
				}
			}
		})
	}
}

// Audio or a transcript that cannot be removed is no image: the trim is not done, whatever becomes of the images, and is
// not told as done until a later pass removed it.
func TestATrimThatLeavesWordsOrAudioIsNotDone(t *testing.T) {
	for name, held := range map[string][]string{
		"audio":      {photosDir, recordingwire.DirAudio},
		"transcript": {"transcript.md"},
	} {
		for _, images := range []string{"images can go", "images are left too"} {
			t.Run(name+", "+images, func(t *testing.T) {
				w := watchTrim(t, "77777777-7777-4777-8777-777777777777")
				if images == "images are left too" {
					w.write("{", photosFile)
				}
				unlock := w.lock(held...)
				for range 2 {
					w.prune()
					if !w.has(held...) {
						t.Fatal("the fixture did not hold it")
					}
					if w.indexed != 0 || w.changed != 0 || !w.said() {
						t.Errorf("told as done: indexed %d times, told %d times, words left %v", w.indexed, w.changed, w.said())
					}
				}
				unlock()
				w.prune()
				w.wordsGone()
			})
		}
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

// A photo the owner deletes leaves no image behind, whichever way the change comes; the others stay.
func TestADeletedPhotosImageGoes(t *testing.T) {
	const id = "22222222-2222-4222-8222-222222222222"
	for name, change := range map[string]func(e *Engine, docs *KBDoc, p kbdoc.BookPatch) error{
		"the book": func(_ *Engine, docs *KBDoc, p kbdoc.BookPatch) error {
			_, err := docs.UpdateBook(t.Context(), id, p)
			return err
		},
		"a group of changes": func(e *Engine, docs *KBDoc, p kbdoc.BookPatch) error {
			r, _ := e.Store.Recording(id)
			_, err := docs.CommitDomain(t.Context(), kbdoc.Commit{DomainID: id, BaseRevision: kbdocToken(r), IdempotencyKey: "k", ReplaceBooks: []kbdoc.BookPatch{p}})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, docs := assetMeeting(t, id, time.Now().Add(-time.Hour))
			if err := change(e, docs, withoutPhoto2(t, docs, id)); err != nil {
				t.Fatal(err)
			}
			if have, files := photosWithImage(t, e, id); !slices.Equal(have, []int{1, 3}) || files != 2 {
				t.Errorf("images of %v in %d files, want those of 1 and 3", have, files)
			}
		})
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
