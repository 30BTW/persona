package kb

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestEntryIndexInvalidationAndPageIsolation(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	for _, kind := range []string{KindPerson, KindProject} {
		t.Run(kind, func(t *testing.T) {
			put := func(id, name string, sensitive bool) {
				tags := Tagging{Tags: []string{"common", id}}
				if sensitive {
					tags.SensitiveCategories = []string{"finance"}
				}
				var err error
				if kind == KindPerson {
					err = s.PutPerson(&Person{ID: id, Name: name, Tagging: tags})
				} else {
					err = s.PutProject(&Project{Slug: id, Name: name, OneLine: name, Tagging: tags})
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			put("a", "first", false)
			put("b", "second", true)
			rows, err := e.indexedEntries(t.Context(), kind)
			if err != nil || len(rows) != 2 {
				t.Fatalf("list %v %v", rows, err)
			}
			next, _ := e.indexedEntries(t.Context(), kind)
			if next[0] != rows[0] || next[1] != rows[1] {
				t.Fatal("unchanged entries rebuilt")
			}
			read := func(hide bool, want int) {
				page, tags, total, err := e.ListPage(t.Context(), kind, "common", false, nil, time.Time{}, time.Time{}, 0, 1, func(sensitive bool, _ string) bool { return hide && sensitive })
				if err != nil || total != want || len(page) != min(want, 1) || hide && slices.Contains(tags, "b") {
					t.Fatalf("page %+v tags %v total %d err %v", page, tags, total, err)
				}
				if len(page) > 0 {
					page[0].Tags[0] = "mutated"
					if f := page[0].Freshness; f != nil {
						clear(f.Fields)
					}
				}
			}
			read(true, 1)
			read(false, 2)
			for _, en := range e.List(kind, "") {
				if en.Tags[0] != "common" || kind == KindProject && len(en.Freshness.Fields) == 0 {
					t.Fatal("page mutated index")
				}
			}
			put("a", "edited", true)
			read(true, 0)
			if err := os.RemoveAll(s.path(kind, "a")); err != nil {
				t.Fatal(err)
			}
			put("renamed", "new", false)
			read(true, 1)
			if all := e.List(kind, "renamed"); len(all) != 1 || all[0].Name != "new" {
				t.Fatal(all)
			}
			if err := os.RemoveAll(s.path(kind, "renamed")); err != nil {
				t.Fatal(err)
			}
			read(true, 0)
		})
	}
}

func TestProjectIndexTracksEvidenceWithoutBodyReads(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	item := metaCacheTestItem(KindDoc, "guide")
	if err := s.PutChat(&Chat{ID: "thread", Name: "Thread"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutItem(item); err != nil {
		t.Fatal(err)
	}
	for i := range 40 {
		if err := s.PutProject(&Project{Slug: fmt.Sprint("book", i), Items: []string{KindDoc + "/guide"}, Chats: []string{"thread"}}); err != nil {
			t.Fatal(err)
		}
	}
	before := s.itemFullReads.Load()
	reads := s.itemMeta.reads.Load()
	for range 2 {
		if got := len(e.List(KindProject, "")); got != 40 {
			t.Fatal(got)
		}
	}
	if s.itemFullReads.Load() != before || s.itemMeta.reads.Load()-reads > 1 {
		t.Fatal("repeated document reads")
	}
	if err := s.AppendLog("book0", time.Now(), "user", "updated"); err != nil {
		t.Fatal(err)
	}
	first, _ := projectViews(t, e, "book0")
	if err := s.PutSummary(KindChat, "thread", "changed"); err != nil {
		t.Fatal(err)
	}
	second, _ := projectViews(t, e, "book0")
	if len(first.Freshness.Evidence) == len(second.Freshness.Evidence) {
		t.Fatal("stale chat evidence")
	}
}

func TestEntryIndexConcurrentReaders(t *testing.T) {
	e := testEngine(t, nil)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 10 {
				if i == 0 {
					if err := e.Store.PutPerson(&Person{ID: "writer", Name: fmt.Sprint(j)}); err != nil {
						t.Error(err)
					}
					if err := e.Store.PutProject(&Project{Slug: "writer", OneLine: fmt.Sprint(j)}); err != nil {
						t.Error(err)
					}
				} else {
					for _, kind := range []string{KindPerson, KindProject} {
						if _, _, _, err := e.ListPage(context.Background(), kind, "", false, nil, time.Time{}, time.Time{}, 0, 10, nil); err != nil {
							t.Error(err)
						}
					}
				}
			}
		})
	}
	wg.Wait()
}

func TestRankedPagesReuseAndRefresh(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	put := func(id string, score int) {
		t.Helper()
		if err := s.PutPerson(&Person{ID: id, Name: id, LastSeen: time.Unix(100, 0).UTC(), Tagging: Tagging{Tags: []string{"all", id}, Relevance: score}}); err != nil {
			t.Fatal(err)
		}
	}
	put("c", 10)
	put("a", 10)
	put("b", 20)
	idx := &s.peopleList
	var previous []*Entry
	check := func() {
		t.Helper()
		// Rebuild independently in directory order, including equal rank ties.
		var want []Entry
		for _, id := range s.IDs(KindPerson) {
			p, ok := s.Person(id)
			if !ok {
				t.Fatal(id)
			}
			want = append(want, Entry{Kind: KindPerson, ID: p.ID, Name: p.Name, Relevance: p.Relevance, Updated: p.LastSeen, Tags: p.Tags, Importance: p.Importance})
		}
		Rank(want)
		var first *entrySelection
		for i := range want {
			page, tags, total, err := e.ListPage(t.Context(), KindPerson, "all", false, nil, time.Time{}, time.Time{}, i, 1, nil)
			if err != nil || total != len(want) || len(page) != 1 || !reflect.DeepEqual(page[0], want[i]) || len(tags) == 0 || tags[0] != "all" {
				t.Fatalf("offset %d: got %+v tags %v total %d err %v, want %+v", i, page, tags, total, err, want[i])
			}
			page[0].Tags[0], tags[0] = "changed", "changed"
			// Each stable sort builds a new backing array. Hold the old one
			// live so a second sort cannot reuse its address.
			if i == 0 {
				if previous != nil && &previous[0] == &idx.ranked[0] {
					t.Fatal("mutation retained stale ranking")
				}
				previous, first = idx.ranked, idx.selection.Load()
			}
			if &previous[0] != &idx.ranked[0] || first == nil || first != idx.selection.Load() {
				t.Fatal("unchanged page rebuilt the snapshot")
			}
		}
	}
	check()
	put("d", 30)
	check()
	put("a", 50)
	check()
	version := s.MutationVersion()
	if err := os.WriteFile(s.entityPath(KindPerson, "c"), []byte(`{"id":"c","name":"external","tags":["all"],"relevance":80}`), 0600); err != nil {
		t.Fatal(err)
	}
	check()
	if err := os.RemoveAll(s.path(KindPerson, "a")); err != nil {
		t.Fatal(err)
	}
	check()
	if version != s.MutationVersion() {
		t.Fatal("external edits advanced the store version")
	}
	for _, tc := range []struct {
		tag             string
		since, observed time.Time
		total           int
	}{
		{"d", time.Time{}, time.Time{}, 1},
		{"all", time.Unix(101, 0), time.Time{}, 0},
		{"all", time.Time{}, time.Unix(100, 0), 2},
		{"all", time.Time{}, time.Time{}, 3},
	} {
		_, _, total, err := e.ListPage(t.Context(), KindPerson, tc.tag, false, nil, tc.since, tc.observed, 0, 1, nil)
		if err != nil || total != tc.total {
			t.Fatalf("filter %+v: total %d err %v", tc, total, err)
		}
	}
	s.SetEntryIndexCacheBytes(1)
	if idx.selection != nil || idx.ranked != nil {
		t.Fatal("evicted rows pinned by page cache")
	}
}

func TestRankedPagesConcurrentVisibility(t *testing.T) {
	e := testEngine(t, nil)
	for _, id := range []string{"visible", "restricted"} {
		p := &Person{ID: id, Tagging: Tagging{Tags: []string{id}}}
		if id == "restricted" {
			p.SensitiveCategories = []string{"finance"}
		}
		if err := e.Store.PutPerson(p); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			allow := i%2 == 0
			hide := func(sensitive bool, _ string) bool { return sensitive && !allow }
			for range 20 {
				page, tags, total, err := e.ListPage(t.Context(), KindPerson, "", false, nil, time.Time{}, time.Time{}, 0, 2, hide)
				if err != nil || total != len(page) || len(page) == 0 || slices.Contains(tags, "restricted") != allow || !allow && (total != 1 || page[0].ID != "visible") || allow && total != 2 {
					t.Errorf("allow %v: page %+v tags %v total %d err %v", allow, page, tags, total, err)
					return
				}
				page[0].Tags[0] = "changed"
			}
		})
	}
	wg.Wait()
}

func BenchmarkRankedPeoplePage(b *testing.B) {
	s, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	e := &Engine{Store: s}
	for i := range 512 {
		if err := s.PutPerson(&Person{ID: fmt.Sprintf("person-%04d", i), Tagging: Tagging{Relevance: i % 100, Tags: []string{"all"}}}); err != nil {
			b.Fatal(err)
		}
	}
	read := func(b *testing.B, offset int) {
		page, _, total, err := e.ListPage(b.Context(), KindPerson, "all", false, nil, time.Time{}, time.Time{}, offset, 16, nil)
		if err != nil || total != 512 || len(page) != 16 {
			b.Fatalf("total %d page %d err %v", total, len(page), err)
		}
	}
	read(b, 0)
	for _, mode := range []string{"selection-miss", "selection-hit"} {
		b.Run(mode, func(b *testing.B) {
			read(b, 0)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if mode == "selection-miss" {
					s.peopleList.selection.Store(nil)
				}
				read(b, 16*(i%32))
			}
		})
	}
}

func TestProjectSelectionTracksInputsOnly(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	for _, id := range []string{"alpha", "beta"} {
		if err := s.PutProject(&Project{Slug: id, Name: id, OneLine: id}); err != nil {
			t.Fatal(err)
		}
	}
	idx := &s.projectList
	read := func(offset int) *entrySelection {
		t.Helper()
		page, _, total, err := e.ListPage(t.Context(), KindProject, "", false, nil, time.Time{}, time.Time{}, offset, 1, nil)
		if err != nil || total != 2 || len(page) != 1 {
			t.Fatalf("page %v total %d err %v", page, total, err)
		}
		v := idx.selection.Load()
		if v == nil || v.rows[offset].ID != page[0].ID {
			t.Fatal("missing project selection")
		}
		return v
	}
	first := read(0)
	if read(1) != first {
		t.Fatal("project page rebuilt the selection")
	}
	version := s.MutationVersion()
	if err := s.PutPerson(&Person{ID: "unrelated", Name: "Unrelated"}); err != nil {
		t.Fatal(err)
	}
	if version == s.MutationVersion() || read(0) != first {
		t.Fatal("unrelated write should advance the store version and preserve project pages")
	}
	version = s.MutationVersion()
	if err := os.WriteFile(s.path(KindProject, "alpha", "summary.md"), []byte("New project evidence"), 0600); err != nil {
		t.Fatal(err)
	}
	second := read(0)
	if second == first || read(1) != second {
		t.Fatal("external summary edit did not replace the selection exactly once")
	}
	if err := os.WriteFile(s.entityPath(KindProject, "alpha"), []byte(`{"slug":"alpha","name":"Edited","importance":"P0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	third := read(0)
	if third == second || third.rows[0].Name != "Edited" || version != s.MutationVersion() {
		t.Fatal("external metadata edit did not refresh project ranking")
	}
}

func TestSelectionTimeZonesAndPageBounds(t *testing.T) {
	e := testEngine(t, nil)
	s := e.Store
	cutoff, err := time.Parse(time.RFC3339, "2025-01-01T08:00:00+08:00")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		if err := s.PutPerson(&Person{ID: id, Name: id, LastSeen: cutoff, Tagging: Tagging{Tags: []string{id}}}); err != nil {
			t.Fatal(err)
		}
	}
	read := func(tag string, offset, limit int, want string, total int) {
		t.Helper()
		// Force distinct pointers even on platforms that intern whole-hour zones.
		at := cutoff.In(time.FixedZone("offset", 8*60*60))
		page, _, got, err := e.ListPage(t.Context(), KindPerson, tag, false, nil, at, at, offset, limit, nil)
		var ids string
		for _, row := range page {
			ids += row.ID
		}
		if err != nil || got != total || ids != want {
			t.Fatalf("offset %d limit %d: ids %q total %d err %v", offset, limit, ids, got, err)
		}
	}
	read("", 0, 1, "a", 3)
	idx := &s.peopleList
	first := idx.selection.Load()
	read("", 1, 1, "b", 3)
	read("", -1, 2, "ab", 3)
	read("", 1, -1, "", 3)
	read("", 99, 99, "", 3)
	read("", 1, 99, "bc", 3)
	if first == nil || idx.selection.Load() != first {
		t.Fatal("equivalent offsets missed the cached timestamps")
	}
	read("a", 0, 3, "a", 1)
	if rows := idx.selection.Load().rows; len(rows) != 1 || cap(rows) != 1 {
		t.Fatal("sparse selection retained spare capacity")
	}
	rowBytes := idx.bytes
	s.SetEntryIndexCacheBytes(rowBytes + 1)
	read("", 0, 3, "abc", 3)
	if !idx.complete || idx.bytes > rowBytes+1 {
		t.Fatal("ranking should fit just above the row budget")
	}
	s.SetEntryIndexCacheBytes(rowBytes - 1)
	read("", 1, 2, "bc", 3)
	if idx.complete || idx.selection != nil || idx.ranked != nil {
		t.Fatal("partial ranking served from cache")
	}
}

func TestRankedPagesRespectArchiveFence(t *testing.T) {
	e := testEngine(t, nil)
	if err := e.Store.PutPerson(&Person{ID: "a", Name: "first", Tagging: Tagging{Tags: []string{"visible"}}}); err != nil {
		t.Fatal(err)
	}
	var fence []ArchiveExclusion
	e.ArchiveFence = func() []ArchiveExclusion { return fence }
	check := func(want int) {
		t.Helper()
		rows, tags, total, err := e.ListPage(t.Context(), KindPerson, "", false, nil, time.Time{}, time.Time{}, 0, 10, nil)
		if err != nil || len(rows) != want || len(tags) != want || total != want {
			t.Fatalf("rows=%d tags=%v total=%d err=%v, want %d", len(rows), tags, total, err, want)
		}
	}
	check(1)
	fence = []ArchiveExclusion{ExcludeArchive("", nil)}
	check(0)
	fence = nil
	check(1)
}
