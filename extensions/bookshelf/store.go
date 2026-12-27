package main

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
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

var (
	errInvalidProgress = errors.New("invalid book progress")
	errInvalidPref     = errors.New("invalid page length preference")
)

// validStoreKey reports whether a progress or preference key is a nonempty,
// UTF-8 string within the length bound.
func validStoreKey(id string) bool {
	return id != "" && len(id) <= maxStoreIDBytes && utf8.ValidString(id)
}

// Progress is where a book was left: the chapter and the rune offset in it (the page is derived from the offset, so
// a changed page size still opens at the same text), with what was shown then for the shelf and the card.
type Progress struct {
	Title        string    `json:"title"`
	Rel          string    `json:"rel"`
	Chapter      int       `json:"chapter"`
	Offset       int       `json:"offset"`
	Page         int       `json:"page"`
	ChapterTitle string    `json:"chapter_title"`
	Percent      float64   `json:"percent"`
	Updated      time.Time `json:"updated"`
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

// Get is a book's progress.
func (s *Store) Get(id string) (Progress, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	p, ok := s.data[id]
	return p, ok
}

// Put saves a book's progress (written to a temporary file, then renamed over the old one).
func (s *Store) Put(id string, p Progress) error {
	if !validStoreKey(id) || p.Chapter < 0 || p.Offset < 0 || p.Page < 0 || !validPercent(p.Percent) {
		return errInvalidProgress
	}
	// Clean before storing so the in-memory value and a restarted load agree.
	p.Title = cleanTitle(p.Title)
	p.ChapterTitle = cleanTitle(p.ChapterTitle)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	old, existed := s.data[id]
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

// save writes the file (to a temporary file, then renamed over the old one); the caller holds mu.
func (s *Store) save() error {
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
