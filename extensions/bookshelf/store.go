package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
)

// maxStoreFile bounds the progress file read into memory (a library lists at
// most maxBooks books, each with short titles).
const maxStoreFile = 4 << 20

// maxStoreIDBytes bounds a progress map key. Book ids are 12 hex characters;
// the limit only rejects an empty or abusive client-supplied id.
const maxStoreIDBytes = 256

// Bookmark limits. They are enforced identically when saving (Put, PutProgress,
// ToggleBookmark, save) and when loading (decodeStoreFile), so a file that reads
// is one the store would write again, and an over-limit change is refused before
// the existing progress file is touched.
const (
	maxBookmarksPerBook = 50
	maxBookmarksTotal   = 2000
)

var (
	errInvalidProgress         = errors.New("invalid book progress")
	errInvalidPref             = errors.New("invalid page length preference")
	errInvalidBookmark         = errors.New("invalid bookmark")
	errTooManyBookmarksPerBook = errors.New("too many bookmarks in this book")
	errTooManyBookmarksTotal   = errors.New("too many bookmarks saved")
)

// validStoreKey reports whether a progress or preference key is a nonempty,
// UTF-8 string within the length bound.
func validStoreKey(id string) bool {
	return id != "" && len(id) <= maxStoreIDBytes && utf8.ValidString(id)
}

// Bookmark is a place in a book: a chapter and a rune offset in it, stored the way progress is, so a changed page
// length or layout still jumps to the page holding the same text. Bookmarks live in the book's progress entry.
type Bookmark struct {
	Chapter int `json:"chapter"`
	Offset  int `json:"offset"`
}

// Progress is where a book was left: the chapter and the rune offset in it (the page is derived from the offset, so
// a changed page size still opens at the same text), with what was shown then for the shelf and the card. Bookmarks
// are optional and omitted when a book has none, so progress files written before bookmarks read unchanged.
type Progress struct {
	Title        string     `json:"title"`
	Rel          string     `json:"rel"`
	Chapter      int        `json:"chapter"`
	Offset       int        `json:"offset"`
	Page         int        `json:"page"`
	ChapterTitle string     `json:"chapter_title"`
	Percent      float64    `json:"percent"`
	Updated      time.Time  `json:"updated"`
	Bookmarks    []Bookmark `json:"bookmarks,omitempty"`
}

// Store keeps every book's progress in one JSON file in the extension's own data directory (never next to the books).
type Store struct {
	Path string

	mu      sync.Mutex
	data    map[string]Progress
	prefs   map[string]int
	writeFn func(path string, data []byte) error
}

// file is the progress file: every book's progress, and the reader's choices made on the pages (how long a page is).
type file struct {
	Books map[string]Progress `json:"books"`
	Prefs map[string]int      `json:"prefs,omitempty"`
}

// load reads the progress file once. A missing, unsafe (symlinked or changed
// inode), oversized or invalid file starts from empty maps; the next save
// replaces it atomically with valid data.
func (s *Store) load() {
	if s.data != nil {
		return
	}
	s.data, s.prefs = map[string]Progress{}, map[string]int{}
	raw, ok := s.readFile()
	if !ok {
		return
	}
	books, prefs := map[string]Progress{}, map[string]int{}
	if err := decodeStoreFile(raw, maxStoreFile, books, prefs); err != nil {
		return
	}
	s.data, s.prefs = books, prefs
}

// readFile returns the progress file bytes only when the path is a regular,
// non-symlinked file and the opened handle is the same inode as Lstat observed,
// closing the Lstat-to-Open swap window. It bounds the read to maxStoreFile+1.
func (s *Store) readFile() ([]byte, bool) {
	dir := filepath.Dir(s.Path)
	if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, false
	}
	linfo, err := os.Lstat(s.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, false
	}
	if linfo.Size() > maxStoreFile {
		return nil, false
	}
	f, err := os.Open(s.Path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxStoreFile+1))
	if err != nil || len(raw) > maxStoreFile {
		return nil, false
	}
	return raw, true
}

// Pref is a choice the reader made (0 when none).
func (s *Store) Pref(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return s.prefs[name]
}

// SetPref keeps a choice the reader made; 0 forgets it. The in-memory change is
// rolled back when the file cannot be saved, so memory and disk agree.
func (s *Store) SetPref(name string, v int) error {
	if !validStoreKey(name) {
		return errInvalidPref
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old, existed := s.prefs[name]
	if v == 0 {
		delete(s.prefs, name)
	} else {
		s.prefs[name] = v
	}
	if err := s.save(); err != nil {
		if existed {
			s.prefs[name] = old
		} else {
			delete(s.prefs, name)
		}
		return err
	}
	return nil
}

// Get is a book's progress. The bookmarks slice is a copy, so a caller cannot mutate the store's state.
func (s *Store) Get(id string) (Progress, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	p, ok := s.data[id]
	if ok {
		p.Bookmarks = cloneBookmarks(p.Bookmarks)
	}
	return p, ok
}

// cloneBookmarks copies a bookmark list; an empty list becomes nil so the JSON field stays omitted.
func cloneBookmarks(in []Bookmark) []Bookmark {
	if len(in) == 0 {
		return nil
	}
	out := make([]Bookmark, len(in))
	copy(out, in)
	return out
}

// checkBookmarks validates one book's bookmark list: non-negative positions, no duplicate place, within the per-book
// limit. The same rules hold on load and on save.
func checkBookmarks(bms []Bookmark) error {
	if len(bms) > maxBookmarksPerBook {
		return errTooManyBookmarksPerBook
	}
	seen := make(map[Bookmark]struct{}, len(bms))
	for _, bm := range bms {
		if bm.Chapter < 0 || bm.Offset < 0 {
			return errInvalidBookmark
		}
		if _, dup := seen[bm]; dup {
			return errInvalidBookmark
		}
		seen[bm] = struct{}{}
	}
	return nil
}

// totalBookmarks counts every bookmark stored in data.
func totalBookmarks(data map[string]Progress) int {
	n := 0
	for _, p := range data {
		n += len(p.Bookmarks)
	}
	return n
}

// prepareProgress validates a progress record's own fields (bookmarks excluded) and cleans its titles so memory and a
// restarted load agree.
func prepareProgress(p *Progress) error {
	if p.Chapter < 0 || p.Offset < 0 || p.Page < 0 || !validPercent(p.Percent) {
		return errInvalidProgress
	}
	p.Title = cleanTitle(p.Title)
	p.ChapterTitle = cleanTitle(p.ChapterTitle)
	return nil
}

// Put saves a book's progress, bookmarks included (written to a temporary file, then renamed over the old one). The
// per-book and global bookmark limits are checked before memory or disk changes.
func (s *Store) Put(id string, p Progress) error {
	if !validStoreKey(id) {
		return errInvalidProgress
	}
	if err := prepareProgress(&p); err != nil {
		return err
	}
	p.Bookmarks = cloneBookmarks(p.Bookmarks)
	if err := checkBookmarks(p.Bookmarks); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old, existed := s.data[id]
	if total := totalBookmarks(s.data) - len(old.Bookmarks) + len(p.Bookmarks); total > maxBookmarksTotal {
		return errTooManyBookmarksTotal
	}
	s.data[id] = p
	if err := s.save(); err != nil {
		if existed {
			s.data[id] = old
		} else {
			delete(s.data, id)
		}
		return err
	}
	return nil
}

// PutProgress saves where a book was left and keeps whatever bookmarks the book already has, so turning a page can
// never race away a bookmark added meanwhile.
func (s *Store) PutProgress(id string, p Progress) error {
	if !validStoreKey(id) {
		return errInvalidProgress
	}
	if err := prepareProgress(&p); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old, existed := s.data[id]
	p.Bookmarks = cloneBookmarks(old.Bookmarks)
	s.data[id] = p
	if err := s.save(); err != nil {
		if existed {
			s.data[id] = old
		} else {
			delete(s.data, id)
		}
		return err
	}
	return nil
}

// Bookmarks is a copy of a book's bookmarks in stored order.
func (s *Store) Bookmarks(id string) []Bookmark {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	return cloneBookmarks(s.data[id].Bookmarks)
}

// ToggleBookmark adds a bookmark at (chapter, offset) or, when the page range [pageStart, pageEnd) of that chapter
// already holds one, removes every bookmark in that range. lastChapter is the book's last chapter: on that chapter's
// last page (pageEnd == math.MaxInt) bookmarks whose chapter is past it (left by a longer edition) belong to the page
// too and are removed with it. It returns whether a bookmark was added. The check, the change and the atomic save
// happen under one lock, so the same page never stacks duplicates and limits are symmetric with the loader's.
func (s *Store) ToggleBookmark(id string, chapter, offset, pageStart, pageEnd, lastChapter int) (bool, error) {
	if !validStoreKey(id) || chapter < 0 || offset < 0 || pageStart < 0 || pageEnd <= pageStart || offset < pageStart || offset >= pageEnd || lastChapter < 0 {
		return false, errInvalidBookmark
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old, existed := s.data[id]
	var kept []Bookmark
	removed := false
	lastPageOfLastChapter := chapter == lastChapter && pageEnd == math.MaxInt
	for _, bm := range old.Bookmarks {
		if bm.Chapter == chapter && bm.Offset >= pageStart && bm.Offset < pageEnd {
			removed = true
			continue
		}
		if lastPageOfLastChapter && bm.Chapter > lastChapter {
			removed = true
			continue
		}
		kept = append(kept, bm)
	}
	p := old
	if removed {
		p.Bookmarks = cloneBookmarks(kept)
	} else {
		if len(old.Bookmarks) >= maxBookmarksPerBook {
			return false, errTooManyBookmarksPerBook
		}
		if totalBookmarks(s.data) >= maxBookmarksTotal {
			return false, errTooManyBookmarksTotal
		}
		p.Bookmarks = append(cloneBookmarks(old.Bookmarks), Bookmark{Chapter: chapter, Offset: offset})
	}
	s.data[id] = p
	if err := s.save(); err != nil {
		if existed {
			s.data[id] = old
		} else {
			delete(s.data, id)
		}
		return false, err
	}
	return !removed, nil
}

// RemoveBookmark deletes the bookmark at exactly (chapter, offset); a bookmark that is not there is left alone.
func (s *Store) RemoveBookmark(id string, chapter, offset int) error {
	if !validStoreKey(id) || chapter < 0 || offset < 0 {
		return errInvalidBookmark
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old, existed := s.data[id]
	if !existed {
		return nil
	}
	kept := make([]Bookmark, 0, len(old.Bookmarks))
	removed := false
	for _, bm := range old.Bookmarks {
		if bm.Chapter == chapter && bm.Offset == offset {
			removed = true
			continue
		}
		kept = append(kept, bm)
	}
	if !removed {
		return nil
	}
	p := old
	p.Bookmarks = cloneBookmarks(kept)
	s.data[id] = p
	if err := s.save(); err != nil {
		s.data[id] = old
		return err
	}
	return nil
}

// PruneUnreachableBookmarks drops the bookmarks of every book not in reachable (books the shelf can no longer list
// or open), keeping those books' reading progress. A nil set is a no-op. The change is saved atomically under the
// store lock; when nothing is pruned the file is not written, and a failed save restores memory exactly.
func (s *Store) PruneUnreachableBookmarks(reachable map[string]struct{}) error {
	if reachable == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	type undo struct {
		id  string
		bms []Bookmark
	}
	var undone []undo
	for id, p := range s.data {
		if _, ok := reachable[id]; ok || len(p.Bookmarks) == 0 {
			continue
		}
		undone = append(undone, undo{id: id, bms: cloneBookmarks(p.Bookmarks)})
		p.Bookmarks = nil
		s.data[id] = p
	}
	if len(undone) == 0 {
		return nil
	}
	if err := s.save(); err != nil {
		for _, u := range undone {
			p := s.data[u.id]
			p.Bookmarks = u.bms
			s.data[u.id] = p
		}
		return err
	}
	return nil
}

// save writes the file (to a temporary file, then renamed over the old one); the caller holds mu.
func (s *Store) save() error {
	for _, p := range s.data {
		if err := checkBookmarks(p.Bookmarks); err != nil {
			return err
		}
	}
	if totalBookmarks(s.data) > maxBookmarksTotal {
		return errTooManyBookmarksTotal
	}
	raw, err := json.MarshalIndent(file{Books: s.data, Prefs: s.prefs}, "", " ")
	if err != nil {
		return err
	}
	if len(raw) > maxStoreFile {
		return errors.New("progress data is too large to save")
	}
	dir := filepath.Dir(s.Path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// The data directory is created 0700 and must stay a real directory, not a
	// symlink redirecting the atomic write elsewhere.
	if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("progress data directory is unsafe")
	}
	if s.writeFn != nil {
		return s.writeFn(s.Path, raw)
	}
	return pluginkit.WriteFileAtomic(s.Path, raw, 0o600)
}

// Recent is the ids of books with progress, the most recently read first.
func (s *Store) Recent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	ids := make([]string, 0, len(s.data))
	for id := range s.data {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return s.data[ids[i]].Updated.After(s.data[ids[j]].Updated) })
	return ids
}
