package main

import (
	"errors"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

var errInjectedWrite = errors.New("injected write failure")

// newInjectableStore builds a Store whose writes go through writeFn, so a test
// can force persistence failures without changing directory permissions.
func newInjectableStore(t *testing.T) (*Store, *bool, func()) {
	t.Helper()
	dir := t.TempDir()
	s := &Store{Path: filepath.Join(dir, "progress.json")}
	fail := false
	s.writeFn = func(path string, data []byte) error {
		if fail {
			return errInjectedWrite
		}
		return pluginkit.WriteFileAtomic(path, data, 0o600)
	}
	return s, &fail, func() { _ = os.Remove(s.Path) }
}

// TestStorePutRollsBackWhenWriteFails pins memory/disk agreement when a book
// write fails, both for a new id and for an existing one.
func TestStorePutRollsBackWhenWriteFails(t *testing.T) {
	s, fail, _ := newInjectableStore(t)
	base := Progress{Title: "One", Chapter: 1, Offset: 10, Updated: time.Unix(100, 0)}
	if err := s.Put("a", base); err != nil {
		t.Fatal(err)
	}
	oldRaw, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}

	*fail = true
	if err := s.Put("a", Progress{Title: "Two", Chapter: 2}); !errors.Is(err, errInjectedWrite) {
		t.Fatalf("Put error = %v, want injected failure", err)
	}
	if p, ok := s.Get("a"); !ok || p.Title != "One" || p.Chapter != 1 {
		t.Fatalf("existing entry not rolled back: %+v %v", p, ok)
	}
	after, _ := os.ReadFile(s.Path)
	if string(after) != string(oldRaw) {
		t.Fatal("disk changed after a failed write")
	}

	if err := s.Put("b", Progress{Title: "New"}); !errors.Is(err, errInjectedWrite) {
		t.Fatalf("new Put error = %v, want injected failure", err)
	}
	if _, ok := s.Get("b"); ok {
		t.Fatal("failed new entry remained in memory")
	}

	*fail = false
	if err := s.SetPref("panel_lines", 24); err != nil {
		t.Fatal(err)
	}
	*fail = true
	if err := s.SetPref("panel_lines", 30); !errors.Is(err, errInjectedWrite) {
		t.Fatalf("SetPref error = %v, want injected failure", err)
	}
	if got := s.Pref("panel_lines"); got != 24 {
		t.Fatalf("pref not rolled back, got %d want 24", got)
	}
	*fail = false
	if err := s.SetPref("panel_lines", 0); err != nil {
		t.Fatal(err)
	}
	if got := s.Pref("panel_lines"); got != 0 {
		t.Fatalf("pref was not forgotten after successful delete, got %d", got)
	}
}

// TestStorePropertySequential models concurrent-free writes, pref changes,
// injected disk failures and restarts across 16 seeded runs. After every step
// in-memory state must equal the disk state, and every transition class must
// have been exercised (anti-vacuity).
func TestStorePropertySequential(t *testing.T) {
	const numSeeds = 16
	const steps = 140

	var (
		totalPuts       int
		totalPrefs      int
		totalFailures   int
		totalRestarts   int
		totalReads      int
		totalDeletePref int
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		path := filepath.Join(dir, "progress.json")
		s := &Store{Path: path}
		fail := false
		s.writeFn = func(p string, data []byte) error {
			if fail {
				return errInjectedWrite
			}
			return pluginkit.WriteFileAtomic(p, data, 0o600)
		}

		oracleBooks := map[string]Progress{}
		oraclePrefs := map[string]int{}

		verify := func(step int) {
			t.Helper()
			s.mu.Lock()
			s.load()
			memBooks := cloneProgress(s.data)
			memPrefs := cloneInts(s.prefs)
			s.mu.Unlock()
			if !reflect.DeepEqual(memBooks, oracleBooks) || !reflect.DeepEqual(memPrefs, oraclePrefs) {
				t.Fatalf("seed %d step %d: memory %+v/%v != oracle %+v/%v", seed, step, memBooks, memPrefs, oracleBooks, oraclePrefs)
			}
			diskBooks, diskPrefs, err := readStoreDisk(path)
			if err != nil {
				t.Fatalf("seed %d step %d: read disk: %v", seed, step, err)
			}
			if !reflect.DeepEqual(diskBooks, oracleBooks) || !reflect.DeepEqual(diskPrefs, oraclePrefs) {
				t.Fatalf("seed %d step %d: disk %+v/%v != oracle %+v/%v", seed, step, diskBooks, diskPrefs, oracleBooks, oraclePrefs)
			}
		}

		for step := range steps {
			switch rng.IntN(100) {
			case 0, 1, 2, 3, 4:
				// Restart from disk.
				s = &Store{Path: path}
				s.writeFn = func(p string, data []byte) error {
					if fail {
						return errInjectedWrite
					}
					return pluginkit.WriteFileAtomic(p, data, 0o600)
				}
				totalRestarts++
				verify(step)
			case 5, 6:
				// Read-only operations.
				_ = s.Recent()
				_, _ = s.Get("book-1")
				_ = s.Pref("page_lines")
				totalReads++
				verify(step)
			default:
				if rng.IntN(100) < 22 {
					fail = true
				} else {
					fail = false
				}
				kind := rng.IntN(100)
				switch {
				case kind < 55:
					id := "book-" + string(rune('a'+rng.IntN(8)))
					p := Progress{
						Title:        string(rune('A'+rng.IntN(26))) + " title",
						Rel:          "dir/" + id + ".txt",
						Chapter:      rng.IntN(40),
						Offset:       rng.IntN(10000),
						Page:         rng.IntN(12),
						ChapterTitle: "Chapter",
						Percent:      rng.Float64(),
						Updated:      time.Unix(int64(1700000000+step), 0).UTC(),
					}
					err := s.Put(id, p)
					if fail {
						if !errors.Is(err, errInjectedWrite) {
							t.Fatalf("seed %d step %d: expected injected failure, got %v", seed, step, err)
						}
						totalFailures++
					} else {
						if err != nil {
							t.Fatalf("seed %d step %d: Put: %v", seed, step, err)
						}
						oracleBooks[id] = p
						totalPuts++
					}
				case kind < 85:
					name := []string{"page_lines", "panel_lines"}[rng.IntN(2)]
					v := []int{8, 20, 24, 40}[rng.IntN(4)]
					err := s.SetPref(name, v)
					if fail {
						if !errors.Is(err, errInjectedWrite) {
							t.Fatalf("seed %d step %d: expected pref failure, got %v", seed, step, err)
						}
						totalFailures++
					} else {
						if err != nil {
							t.Fatalf("seed %d step %d: SetPref: %v", seed, step, err)
						}
						oraclePrefs[name] = v
						totalPrefs++
					}
				default:
					name := []string{"page_lines", "panel_lines"}[rng.IntN(2)]
					err := s.SetPref(name, 0)
					if fail {
						if !errors.Is(err, errInjectedWrite) {
							t.Fatalf("seed %d step %d: expected delete failure, got %v", seed, step, err)
						}
						totalFailures++
					} else {
						if err != nil {
							t.Fatalf("seed %d step %d: delete pref: %v", seed, step, err)
						}
						delete(oraclePrefs, name)
						totalDeletePref++
					}
				}
				verify(step)
			}
		}
	}

	checks := map[string]int{
		"puts":       totalPuts,
		"prefs":      totalPrefs,
		"failures":   totalFailures,
		"restarts":   totalRestarts,
		"reads":      totalReads,
		"deletePref": totalDeletePref,
	}
	for name, n := range checks {
		if n == 0 {
			t.Fatalf("anti-vacuity failure: transition %q had 0 hits", name)
		}
	}
}

// TestStoreConcurrentWritesAreConsistent runs many writers and readers at once
// (race detector) and proves every id and its final value survive in memory and
// on disk.
func TestStoreConcurrentWritesAreConsistent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "progress.json")
	s := &Store{Path: path}

	const writers = 8
	const perWriter = 40
	start := make(chan struct{})
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			id := "book-" + string(rune('a'+w))
			<-start
			for i := range perWriter {
				p := Progress{Title: id, Chapter: i, Offset: i * 10, Updated: time.Unix(int64(1700000000+i), 0).UTC()}
				if err := s.Put(id, p); err != nil {
					t.Errorf("Put %s: %v", id, err)
					return
				}
				if err := s.SetPref("panel_lines", 8+(i%33)); err != nil {
					t.Errorf("SetPref: %v", err)
					return
				}
				_ = s.Recent()
				_, _ = s.Get(id)
				_ = s.Pref("panel_lines")
			}
		}(w)
	}
	close(start)
	wg.Wait()

	s.mu.Lock()
	mem := cloneProgress(s.data)
	s.mu.Unlock()
	if len(mem) != writers {
		t.Fatalf("memory has %d books, want %d", len(mem), writers)
	}
	for w := range writers {
		id := "book-" + string(rune('a'+w))
		if p := mem[id]; p.Chapter != perWriter-1 {
			t.Fatalf("%s final chapter = %d, want %d", id, p.Chapter, perWriter-1)
		}
	}

	diskBooks, diskPrefs, err := readStoreDisk(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(diskBooks, mem) {
		t.Fatalf("disk books != memory: %+v vs %+v", diskBooks, mem)
	}
	if len(diskPrefs) != 1 {
		t.Fatalf("prefs on disk = %v, want one key", diskPrefs)
	}

	// Reopening through the strict loader sees the same state.
	reopened := &Store{Path: path}
	if got := reopened.Recent(); len(got) != writers {
		t.Fatalf("reopened Recent = %d ids, want %d", len(got), writers)
	}
}

func cloneProgress(in map[string]Progress) map[string]Progress {
	out := make(map[string]Progress, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func cloneInts(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func readStoreDisk(path string) (map[string]Progress, map[string]int, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Progress{}, map[string]int{}, nil
	}
	if err != nil {
		return nil, nil, err
	}
	books := map[string]Progress{}
	prefs := map[string]int{}
	if err := decodeStoreFile(raw, maxStoreFile, books, prefs); err != nil {
		return nil, nil, err
	}
	return books, prefs, nil
}

// TestStoreRejectsLooseJSON pins strict single-object decoding of progress.json.
func TestStoreRejectsLooseJSON(t *testing.T) {
	cases := map[string]string{
		"unknown top key":        `{"books":{},"bogus":1}`,
		"folded top key":         `{"Books":{"x":{"title":"t"}}}`,
		"duplicate book key":     `{"books":{"x":{"title":"a"},"x":{"title":"b"}}}`,
		"unknown progress field": `{"books":{"x":{"title":"t","nope":1}}}`,
		"folded progress field":  `{"books":{"x":{"TITLE":"t"}}}`,
		"invalid utf8":           `{"books":{"x":{"title":"bad\xff"}}}`,
		"trailing token":         `{"books":{}} extra`,
		"trailing object":        `{"books":{}} {}`,
		"trailing array":         `{"books":{}} []`,
		"trailing scalar":        `{"books":{}} 123`,
		"null books":             `{"books":null}`,
		"null prefs":             `{"prefs":null}`,
		"null progress":          `{"books":{"x":null}}`,
		"percent too high":       `{"books":{"x":{"percent":1.5}}}`,
		"percent negative":       `{"books":{"x":{"percent":-0.1}}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "progress.json")
			if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			s := &Store{Path: path}
			if _, ok := s.Get("x"); ok {
				t.Fatalf("loose JSON was accepted: %s", raw)
			}
		})
	}

	// A valid file round-trips.
	path := filepath.Join(t.TempDir(), "progress.json")
	if err := os.WriteFile(path, []byte(`{"books":{"x":{"title":"t","chapter":2}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Store{Path: path}
	if p, ok := s.Get("x"); !ok || p.Chapter != 2 {
		t.Fatalf("valid JSON rejected: %+v %v", p, ok)
	}
}

// TestStoreRejectsOversizedAndSymlinkedFile guards unbounded reads and a
// symlinked progress file pointing outside the data directory.
func TestStoreRejectsOversizedAndSymlinkedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "progress.json")
	// Larger than the 4 MiB store cap.
	big := `{"books":{"big":{"title":"` + strings.Repeat("A", 5000000) + `"}}}`
	if err := os.WriteFile(path, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Store{Path: path}
	if _, ok := s.Get("big"); ok {
		t.Fatal("oversized progress file was accepted")
	}

	outside := filepath.Join(t.TempDir(), "real.json")
	if err := os.WriteFile(outside, []byte(`{"books":{"secret":{"title":"s"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "progress.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	s2 := &Store{Path: link}
	if _, ok := s2.Get("secret"); ok {
		t.Fatal("symlinked progress file was followed")
	}
}

// TestStorePutValidatesAndCleans pins the write/restart invariant: invalid
// keys and positions are rejected before mutation, and stored titles are
// cleaned exactly as the loader cleans them.
func TestStorePutValidatesAndCleans(t *testing.T) {
	s, _, _ := newInjectableStore(t)
	invalid := []struct {
		name string
		id   string
		p    Progress
	}{
		{"empty id", "", Progress{Percent: 0}},
		{"negative chapter", "x", Progress{Chapter: -1}},
		{"negative offset", "x", Progress{Offset: -1}},
		{"negative page", "x", Progress{Page: -1}},
		{"percent too high", "x", Progress{Percent: 1.1}},
		{"percent negative", "x", Progress{Percent: -0.1}},
		{"percent NaN", "x", Progress{Percent: math.NaN()}},
		{"percent Inf", "x", Progress{Percent: math.Inf(1)}},
	}
	for _, tc := range invalid {
		if err := s.Put(tc.id, tc.p); err == nil {
			t.Fatalf("%s: accepted invalid progress", tc.name)
		}
	}
	if err := s.SetPref("", 8); err == nil {
		t.Fatal("empty preference name accepted")
	}
	if _, ok := s.Get("x"); ok {
		t.Fatal("rejected Put mutated the store")
	}

	want := Progress{
		Title:        "Title\u202e",
		ChapterTitle: "Chapter\u061c",
		Chapter:      2,
		Offset:       12,
		Page:         0,
		Percent:      0.25,
		Updated:      time.Unix(1700000000, 0).UTC(),
	}
	if err := s.Put("book-a", want); err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get("book-a")
	if !ok {
		t.Fatal("valid Put missing")
	}
	if strings.ContainsAny(got.Title+got.ChapterTitle, "\u202e\u061c") {
		t.Fatalf("stored titles not cleaned: %+v", got)
	}

	// A fresh store reading the file must agree with memory.
	reopened := &Store{Path: s.Path}
	again, ok := reopened.Get("book-a")
	if !ok {
		t.Fatal("cleaned progress did not survive a restart")
	}
	if again.Title != got.Title || again.ChapterTitle != got.ChapterTitle ||
		again.Chapter != got.Chapter || again.Offset != got.Offset ||
		again.Percent != got.Percent || !again.Updated.Equal(got.Updated) {
		t.Fatalf("restart mismatch: mem=%+v disk=%+v", got, again)
	}
}

// TestStoreRejectsSymlinkedDataDirectory ensures a data directory that is a
// symlink outside the intended location is not followed for reads.
func TestStoreRejectsSymlinkedDataDirectory(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "progress.json"),
		[]byte(`{"books":{"secret":{"title":"s"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "data")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	s := &Store{Path: filepath.Join(linkDir, "progress.json")}
	if _, ok := s.Get("secret"); ok {
		t.Fatal("symlinked data directory was followed")
	}
}
