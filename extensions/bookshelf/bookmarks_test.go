package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func bookmarkSectionOf(v *wire.View) *wire.Section {
	for i := range v.Sections {
		s := &v.Sections[i]
		if s.Title == zhHans.bookmarks || s.Title == english.bookmarks || s.Title == japanese.bookmarks {
			return s
		}
	}
	return nil
}

// bookmarkRowsOf returns the bookmark rows (jump rows) and delete buttons from a contents view.
func bookmarkRowsOf(v *wire.View) (rows, dels []wire.Component) {
	sec := bookmarkSectionOf(v)
	if sec == nil {
		return nil, nil
	}
	for _, c := range sec.Items {
		switch c.Type {
		case "row":
			rows = append(rows, c)
		case "button":
			if c.Action != nil && strings.HasPrefix(c.Action.ID, "bmdel:") {
				dels = append(dels, c)
			}
		}
	}
	return rows, dels
}

// buttonWithAction returns the button whose action id is exactly id.
func buttonWithAction(v *wire.View, id string) *wire.Component {
	for _, s := range v.Sections {
		for i := range s.Items {
			c := &s.Items[i]
			if c.Type == "button" && c.Action != nil && c.Action.ID == id {
				return c
			}
		}
	}
	return nil
}

// allButtons returns every button's title in section order.
func allButtons(v *wire.View) []string {
	var out []string
	for _, s := range v.Sections {
		for _, c := range s.Items {
			if c.Type == "button" {
				out = append(out, c.Title)
			}
		}
	}
	return out
}

func TestBookmarkToggleOnReadingPage(t *testing.T) {
	a, id, b := novelApp(t)
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	bm := buttonWithAction(page, "bm")
	if bm == nil || bm.Title != "加书签" || bm.Key != "nav-bookmark" {
		t.Fatalf("reading bar bookmark button: %+v", bm)
	}
	// add a bookmark on the current page
	res, added := actResult(t, a, page.State, "bm")
	if res.Toast != "已加书签" || added == nil {
		t.Fatalf("add bookmark: %+v", res)
	}
	if got := buttonWithAction(added, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("bookmarked page button: %+v", got)
	}
	st := decodeState(added.State)
	got := a.Store.Bookmarks(id)
	if len(got) != 1 || got[0] != (Bookmark{Chapter: st.Chapter, Offset: st.Offset}) {
		t.Fatalf("stored bookmarks %+v, state %+v", got, st)
	}
	// pressing again removes it: no duplicate stacks on the same page
	res, removed := actResult(t, a, added.State, "bm")
	if res.Toast != "已取消书签" || removed == nil {
		t.Fatalf("remove bookmark: %+v", res)
	}
	if got := buttonWithAction(removed, "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("unbookmarked page button: %+v", got)
	}
	if n := len(a.Store.Bookmarks(id)); n != 0 {
		t.Fatalf("%d bookmarks after toggle off", n)
	}
	// adding on page 1 and page 2 keeps one bookmark per page; going back shows Remove bookmark
	_, page1 := actResult(t, a, removed.State, "bm")
	next := act(t, a, page1, "next")
	if got := buttonWithAction(next, "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("next page should not look bookmarked: %+v", got)
	}
	_, page2 := actResult(t, a, next.State, "bm")
	if got := buttonWithAction(page2, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("second page button: %+v", got)
	}
	if n := len(a.Store.Bookmarks(id)); n != 2 {
		t.Fatalf("%d bookmarks, want 2", n)
	}
	back := act(t, a, page2, "prev")
	if got := buttonWithAction(back, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("previous page button: %+v", got)
	}
	// rendering a page saves progress without touching bookmarks
	for i := 0; i < 3; i++ {
		_ = render(t, a, back.State)
	}
	if n := len(a.Store.Bookmarks(id)); n != 2 {
		t.Fatalf("page renders changed bookmarks: %d", n)
	}
	// a page whose range already holds a bookmark removes it rather than adding a second one, even at another offset
	s := a.Store
	bms := s.Bookmarks(id)
	if len(bms) != 2 {
		t.Fatalf("bookmarks %+v", bms)
	}
	ch := bms[1].Chapter
	off := bms[1].Offset
	// the page holding off extends to the next page's start or the chapter end
	pages := Paginate(b.Chapters[ch], a.measure())
	pi := PageOf(pages, off)
	start := pages[pi].Start
	end := b.Chapters[ch].Runes()
	if pi+1 < len(pages) {
		end = pages[pi+1].Start
	}
	if end <= start {
		end = start + 1
	}
	// toggling at another offset within the same page removes the existing bookmark instead of stacking
	other := start
	if other == off {
		other = min(off+1, end-1)
	}
	addedFlag, err := s.ToggleBookmark(id, ch, other, start, end, 0)
	if err != nil || addedFlag {
		t.Fatalf("toggle within existing page: added=%v err=%v", addedFlag, err)
	}
	if n := len(s.Bookmarks(id)); n != 1 {
		t.Fatalf("%d bookmarks after page-range toggle, want 1", n)
	}
}

func TestBookmarksListJumpAndDelete(t *testing.T) {
	a, id, b := novelApp(t)
	ctx := context.Background()
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	// bookmark chapter 2 page 1 and page 2, and chapter 3 page 1
	ch2 := act(t, a, page, "ch:2")
	_, ch2p1 := actResult(t, a, ch2.State, "bm")
	ch2p2 := act(t, a, ch2p1, "next")
	_, ch2p2bm := actResult(t, a, ch2p2.State, "bm")
	ch3 := act(t, a, ch2p2bm, "ch:3")
	_, ch3bm := actResult(t, a, ch3.State, "bm")
	bms := a.Store.Bookmarks(id)
	if len(bms) != 3 {
		t.Fatalf("%d bookmarks, want 3: %+v", len(bms), bms)
	}

	toc := act(t, a, ch3bm, "toc")
	sec := bookmarkSectionOf(toc)
	if sec == nil || sec.Title != "书签" {
		t.Fatalf("bookmark section missing: %+v", toc.Sections)
	}
	rowsB, dels := bookmarkRowsOf(toc)
	if len(rowsB) != 3 || len(dels) != 3 {
		t.Fatalf("%d rows, %d delete buttons", len(rowsB), len(dels))
	}
	// sorted in reading order: chapter 2 offset A, chapter 2 offset B, chapter 3 offset C
	want := append([]Bookmark(nil), bms...)
	sort.Slice(want, func(i, j int) bool {
		if want[i].Chapter != want[j].Chapter {
			return want[i].Chapter < want[j].Chapter
		}
		return want[i].Offset < want[j].Offset
	})
	for i, bm := range want {
		r := rowsB[i]
		ch := b.Chapters[bm.Chapter]
		if r.Title != clip(cleanTitle(ch.Title), 80) {
			t.Fatalf("bookmark %d title %q, want %q", i, r.Title, ch.Title)
		}
		if r.Subtitle == "" || utf8.RuneCountInString(r.Subtitle) > excerptMost {
			t.Fatalf("bookmark %d subtitle %q", i, r.Subtitle)
		}
		if want := wantPercentText(b, bm.Chapter, bm.Offset); r.Value != want || r.Value == "" {
			t.Fatalf("bookmark %d value %q, want %q", i, r.Value, want)
		}
		wantAction := fmt.Sprintf("jump:%d:%d", bm.Chapter, bm.Offset)
		if r.Action == nil || r.Action.ID != wantAction {
			t.Fatalf("bookmark %d action %+v, want %s", i, r.Action, wantAction)
		}
		if dels[i].Title != "删除" || dels[i].Action.ID != fmt.Sprintf("bmdel:%d:%d", bm.Chapter, bm.Offset) {
			t.Fatalf("delete %d: %+v", i, dels[i])
		}
	}

	// jump to the first bookmark: exact offset, page holds the text at that offset, progress updated
	bm := want[0]
	jumped := act(t, a, toc, rowsB[0].Action.ID)
	st := decodeState(jumped.State)
	if st.View != "read" || st.Chapter != bm.Chapter || st.Offset != bm.Offset {
		t.Fatalf("bookmark jump state %+v, want %+v", st, bm)
	}
	rs := chapterRunes(b.Chapters[bm.Chapter])
	probe := string(rs[bm.Offset:min(len(rs), bm.Offset+6)])
	if !strings.Contains(squash(pageText(jumped)), squash(probe)) {
		t.Fatalf("bookmark jump page %q lacks %q", clip(pageText(jumped), 40), probe)
	}
	if p, ok := a.Store.Get(id); !ok || p.Chapter != bm.Chapter || p.Offset != bm.Offset {
		t.Fatalf("progress after bookmark jump: %+v %v", p, ok)
	}

	// delete one bookmark from the contents page
	toc2 := act(t, a, jumped, "toc")
	_, afterDel := actResult(t, a, toc2.State, "bmdel:"+strings.TrimPrefix(rowsB[0].Action.ID, "jump:"))
	rowsAfter, _ := bookmarkRowsOf(afterDel)
	if len(rowsAfter) != 2 || len(a.Store.Bookmarks(id)) != 2 {
		t.Fatalf("after delete: %d rows, %d stored", len(rowsAfter), len(a.Store.Bookmarks(id)))
	}
	for _, r := range rowsAfter {
		if r.Action.ID == rowsB[0].Action.ID {
			t.Fatal("deleted bookmark still listed")
		}
	}
	// deleting a bookmark that is not there is a harmless no-op
	res, noop := actResult(t, a, afterDel.State, "bmdel:99:123")
	if res.Toast != "已删除书签" || noop == nil || len(noop.Sections) == 0 {
		t.Fatalf("no-op delete: %+v", res)
	}
	// delete the rest: the section disappears
	cur := afterDel
	for _, r := range rowsAfter {
		_, nextView := actResult(t, a, cur.State, "bmdel:"+strings.TrimPrefix(r.Action.ID, "jump:"))
		cur = nextView
	}
	if n := len(a.Store.Bookmarks(id)); n != 0 {
		t.Fatalf("%d bookmarks left", n)
	}
	if bookmarkSectionOf(act(t, a, cur, "toc")) != nil {
		t.Fatal("empty bookmark section still drawn")
	}

	// malformed jump/delete actions are ignored; an out-of-range jump clamps to the last page
	if res, err := a.Action(ctx, req(toc.State, "jump:bad", 15)); err != nil || res != nil {
		t.Fatalf("malformed jump: %+v %v", res, err)
	}
	if res, err := a.Action(ctx, req(toc.State, "bmdel:-1:0", 15)); err != nil || res != nil {
		t.Fatalf("malformed delete: %+v %v", res, err)
	}
	if res, err := a.Action(ctx, req(toc.State, "jump:0:-5", 15)); err != nil || res != nil {
		t.Fatalf("negative jump: %+v %v", res, err)
	}
	far := act(t, a, toc, "jump:2:999999")
	if decodeState(far.State).Chapter != 2 {
		t.Fatalf("far jump state %+v", decodeState(far.State))
	}
	if pageSec(far).Title != clip(b.Chapters[2].Title, 60) {
		t.Fatalf("far jump landed in %q", pageSec(far).Title)
	}
}

func TestBookmarksRelocateAcrossPageLengthAndPanel(t *testing.T) {
	books := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "长篇.txt"), []byte(zhNovel(4, 40)), 0o644); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	a := newApp(t, books, data)
	list, err := a.Lib.List()
	if err != nil || len(list) != 1 {
		t.Fatalf("%v %v", list, err)
	}
	id := list[0].ID
	b, err := a.Lib.Open(list[0])
	if err != nil {
		t.Fatal(err)
	}
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	ch2 := act(t, a, page, "ch:2")
	p2 := act(t, a, ch2, "next")
	_, marked := actResult(t, a, p2.State, "bm")
	at := decodeState(marked.State)
	bm := Bookmark{Chapter: at.Chapter, Offset: at.Offset}
	if got := a.Store.Bookmarks(id); len(got) != 1 || got[0] != bm {
		t.Fatalf("bookmark %+v, want %+v", got, bm)
	}
	rs := chapterRunes(b.Chapters[bm.Chapter])
	probe := string(rs[bm.Offset:min(len(rs), bm.Offset+8)])

	// change the full page's length from the contents page and jump to the bookmark
	toc := act(t, a, marked, "toc")
	_, tocLong := actResult(t, a, toc.State, "len:+")
	rowsLong, _ := bookmarkRowsOf(tocLong)
	if len(rowsLong) != 1 {
		t.Fatalf("bookmark rows after len:+: %+v", rowsLong)
	}
	jumped := act(t, a, tocLong, rowsLong[0].Action.ID)
	if st := decodeState(jumped.State); st.Chapter != bm.Chapter || st.Offset != bm.Offset {
		t.Fatalf("jump after len:+ at %+v, want %+v", st, bm)
	}
	if !strings.Contains(squash(pageText(jumped)), squash(probe)) {
		t.Fatalf("page after len:+ lacks %q: %q", probe, clip(pageText(jumped), 40))
	}
	pagesLong := Paginate(b.Chapters[bm.Chapter], a.measure())
	if got, _ := pageOfFooter(t, jumped); got != PageOf(pagesLong, bm.Offset)+1 {
		t.Fatalf("page after len:+ = %d, want %d", got, PageOf(pagesLong, bm.Offset)+1)
	}

	// a restarted app with a different page_chars setting and a fresh store reads the same bookmark and lands right
	smaller := &App{Lib: &Library{Dir: books}, Store: &Store{Path: filepath.Join(data, "progress.json")}, PageChars: 300,
		Now: func() time.Time { return time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC) }}
	if err := smaller.Store.SetPref("page_lines", 0); err != nil {
		t.Fatal(err)
	}
	smallToc := act(t, smaller, render(t, smaller, ""), "open:"+id)
	smallToc = act(t, smaller, smallToc, "toc")
	rowsSmall, _ := bookmarkRowsOf(smallToc)
	if len(rowsSmall) != 1 || rowsSmall[0].Action.ID != fmt.Sprintf("jump:%d:%d", bm.Chapter, bm.Offset) {
		t.Fatalf("restarted contents bookmarks: %+v", rowsSmall)
	}
	smallJump := act(t, smaller, smallToc, rowsSmall[0].Action.ID)
	if st := decodeState(smallJump.State); st.Chapter != bm.Chapter || st.Offset != bm.Offset {
		t.Fatalf("restarted jump at %+v", st)
	}
	if !strings.Contains(squash(pageText(smallJump)), squash(probe)) {
		t.Fatalf("restarted page lacks %q", probe)
	}
	pagesSmall := Paginate(b.Chapters[bm.Chapter], MeasureFor(300, pageLineChars))
	if got, _ := pageOfFooter(t, smallJump); got != PageOf(pagesSmall, bm.Offset)+1 {
		t.Fatalf("restarted page %d, want %d", got, PageOf(pagesSmall, bm.Offset)+1)
	}

	// the side panel shares the same bookmark: it opens at the saved offset and shows Remove bookmark
	panel := panelRender(t, a, "")
	if st := decodeState(panel.State); st.Chapter != bm.Chapter || st.Offset != bm.Offset {
		t.Fatalf("panel resumed at %+v", st)
	}
	if got := buttonWithAction(panel, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("panel page bookmark button: %+v", got)
	}
	if !strings.Contains(squash(pageText(panel)), squash(probe)) {
		t.Fatalf("panel page lacks %q", probe)
	}
	panelPages := Paginate(b.Chapters[bm.Chapter], Measure{LineChars: panelLineChars, Lines: a.panel().lines()})
	if got, _ := pageOfFooter(t, panel); got != PageOf(panelPages, bm.Offset)+1 {
		t.Fatalf("panel page %d, want %d", got, PageOf(panelPages, bm.Offset)+1)
	}
	// panel contents: jump under a changed panel page length
	panelToc := panelAct(t, a, panel, "toc")
	_, panelTocLong := panelActResult(t, a, panelToc.State, "len:+")
	prows, _ := bookmarkRowsOf(panelTocLong)
	if len(prows) != 1 {
		t.Fatalf("panel bookmark rows: %+v", prows)
	}
	pjump := panelAct(t, a, panelTocLong, prows[0].Action.ID)
	if st := decodeState(pjump.State); st.Chapter != bm.Chapter || st.Offset != bm.Offset {
		t.Fatalf("panel jump at %+v", st)
	}
	if !strings.Contains(squash(pageText(pjump)), squash(probe)) {
		t.Fatalf("panel jump page lacks %q", probe)
	}
	panelPagesLong := Paginate(b.Chapters[bm.Chapter], Measure{LineChars: panelLineChars, Lines: a.panel().lines()})
	if got, _ := pageOfFooter(t, pjump); got != PageOf(panelPagesLong, bm.Offset)+1 {
		t.Fatalf("panel jump page %d, want %d", got, PageOf(panelPagesLong, bm.Offset)+1)
	}
	// toggling in the panel removes the same bookmark the full page added
	pres, pto := panelActResult(t, a, pjump.State, "bm")
	if pres.Toast != "已取消书签" || pto == nil || len(a.Store.Bookmarks(id)) != 0 {
		t.Fatalf("panel toggle off: %+v bookmarks=%+v", pres, a.Store.Bookmarks(id))
	}
	if got := buttonWithAction(render(t, a, pto.State), "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("full page after panel removal: %+v", got)
	}
}

// manyBookmarks returns n distinct bookmarks for one book, at offsets 0..n-1 of chapter 0.
func manyBookmarks(n int) []Bookmark {
	out := make([]Bookmark, n)
	for i := range out {
		out[i] = Bookmark{Chapter: 0, Offset: i}
	}
	return out
}

func rawProgressWithBookmarks(id string, bms []Bookmark) []byte {
	raw, _ := json.Marshal(map[string]any{"books": map[string]any{id: map[string]any{
		"title": "t", "chapter": 0, "offset": 0, "bookmarks": bms,
	}}})
	return raw
}

func TestBookmarkLimitsAndSymmetricCapacity(t *testing.T) {
	// per-book limit on ToggleBookmark: the 51st is refused and the readable file is untouched
	s := &Store{Path: filepath.Join(t.TempDir(), "progress.json")}
	base := Progress{Title: "T", Chapter: 0, Offset: 0, Bookmarks: manyBookmarks(maxBookmarksPerBook)}
	if err := s.Put("b1", base); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	if added, err := s.ToggleBookmark("b1", 1, 0, 0, 1, 0); added || !errors.Is(err, errTooManyBookmarksPerBook) {
		t.Fatalf("over per-book limit: added=%v err=%v", added, err)
	}
	if after, _ := os.ReadFile(s.Path); string(after) != string(before) {
		t.Fatal("over-limit toggle changed the progress file")
	}
	if n := len(s.Bookmarks("b1")); n != maxBookmarksPerBook {
		t.Fatalf("%d bookmarks after refusal", n)
	}
	// removing is allowed at the limit, and adding back succeeds
	if added, err := s.ToggleBookmark("b1", 0, 0, 0, 1, 0); added || err != nil {
		t.Fatalf("remove at limit: added=%v err=%v", added, err)
	}
	if n := len(s.Bookmarks("b1")); n != maxBookmarksPerBook-1 {
		t.Fatalf("%d after removal", n)
	}
	if added, err := s.ToggleBookmark("b1", 1, 0, 0, 1, 0); !added || err != nil {
		t.Fatalf("add back: added=%v err=%v", added, err)
	}
	// Put enforces the same per-book limit, duplicates and negative positions
	if err := s.Put("b2", Progress{Bookmarks: manyBookmarks(maxBookmarksPerBook + 1)}); !errors.Is(err, errTooManyBookmarksPerBook) {
		t.Fatalf("Put over limit: %v", err)
	}
	dup := []Bookmark{{Chapter: 0, Offset: 5}, {Chapter: 0, Offset: 5}}
	if err := s.Put("b2", Progress{Bookmarks: dup}); !errors.Is(err, errInvalidBookmark) {
		t.Fatalf("Put duplicate: %v", err)
	}
	for _, bad := range []Bookmark{{Chapter: -1, Offset: 0}, {Chapter: 0, Offset: -1}} {
		if err := s.Put("b2", Progress{Bookmarks: []Bookmark{bad}}); !errors.Is(err, errInvalidBookmark) {
			t.Fatalf("Put %+v: %v", bad, err)
		}
	}
	if _, err := s.ToggleBookmark("b2", 0, 0, 0, 0, 0); !errors.Is(err, errInvalidBookmark) {
		t.Fatalf("empty page range: %v", err)
	}
	if _, err := s.ToggleBookmark("b2", 0, 5, 0, 5, 0); !errors.Is(err, errInvalidBookmark) {
		t.Fatalf("offset at range end: %v", err)
	}
	if err := s.RemoveBookmark("b2", -1, 0); !errors.Is(err, errInvalidBookmark) {
		t.Fatalf("RemoveBookmark negative: %v", err)
	}

	// read/write symmetry: a 50-bookmark file decodes, re-Puts and decodes identically
	raw50 := rawProgressWithBookmarks("b1", manyBookmarks(maxBookmarksPerBook))
	books, prefs := map[string]Progress{}, map[string]int{}
	if err := decodeStoreFile(raw50, maxStoreFile, books, prefs); err != nil {
		t.Fatalf("decode 50 bookmarks: %v", err)
	}
	if len(books["b1"].Bookmarks) != maxBookmarksPerBook {
		t.Fatalf("decoded %d bookmarks", len(books["b1"].Bookmarks))
	}
	s2 := &Store{Path: filepath.Join(t.TempDir(), "progress.json")}
	if err := s2.Put("b1", books["b1"]); err != nil {
		t.Fatalf("re-Put decoded 50: %v", err)
	}
	again := map[string]Progress{}
	if err := decodeStoreFile(mustRead(t, s2.Path), maxStoreFile, again, map[string]int{}); err != nil {
		t.Fatalf("re-decode 50: %v", err)
	}
	if len(again["b1"].Bookmarks) != maxBookmarksPerBook || again["b1"].Bookmarks[0] != books["b1"].Bookmarks[0] {
		t.Fatalf("round-trip mismatch: %+v", again["b1"].Bookmarks)
	}
	// 51 bookmarks on disk are refused on read, symmetrically with the writer
	raw51 := rawProgressWithBookmarks("b1", manyBookmarks(maxBookmarksPerBook+1))
	if err := decodeStoreFile(raw51, maxStoreFile, map[string]Progress{}, map[string]int{}); !errors.Is(err, errTooManyBookmarksPerBook) {
		t.Fatalf("decode 51 bookmarks: %v", err)
	}
	badPath := filepath.Join(t.TempDir(), "progress.json")
	if err := os.WriteFile(badPath, raw51, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := (&Store{Path: badPath}).Get("b1"); ok {
		t.Fatal("store loaded a 51-bookmark book")
	}

	// global limit: 40 books of 50 bookmarks = maxBookmarksTotal
	const booksAtLimit = maxBookmarksTotal / maxBookmarksPerBook
	gs := &Store{Path: filepath.Join(t.TempDir(), "progress.json")}
	for i := 0; i < booksAtLimit; i++ {
		id := fmt.Sprintf("g-%02d", i)
		if err := gs.Put(id, Progress{Title: id, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatalf("fill %s: %v", id, err)
		}
	}
	beforeG, err := os.ReadFile(gs.Path)
	if err != nil {
		t.Fatal(err)
	}
	if len(beforeG) >= maxStoreFile {
		t.Fatalf("2000 bookmarks file is %d bytes", len(beforeG))
	}
	if added, err := gs.ToggleBookmark("one-more", 0, 0, 0, 1, 0); added || !errors.Is(err, errTooManyBookmarksTotal) {
		t.Fatalf("over global limit toggle: added=%v err=%v", added, err)
	}
	if err := gs.Put("one-more", Progress{Bookmarks: []Bookmark{{Chapter: 0, Offset: 0}}}); !errors.Is(err, errTooManyBookmarksTotal) {
		t.Fatalf("over global limit Put: %v", err)
	}
	if after, _ := os.ReadFile(gs.Path); string(after) != string(beforeG) {
		t.Fatal("global-limit refusal changed the progress file")
	}
	// replacing an existing book with the same bookmark count is allowed (total unchanged)
	if err := gs.Put("g-00", Progress{Title: "updated", Chapter: 2, Offset: 4, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
		t.Fatalf("replace at global limit: %v", err)
	}
	// freeing one slot lets a new bookmark in, and the file reads back symmetrically
	if err := gs.RemoveBookmark("g-00", 0, 0); err != nil {
		t.Fatal(err)
	}
	if added, err := gs.ToggleBookmark("one-more", 0, 0, 0, 1, 0); !added || err != nil {
		t.Fatalf("add after freeing: added=%v err=%v", added, err)
	}
	decoded := map[string]Progress{}
	if err := decodeStoreFile(mustRead(t, gs.Path), maxStoreFile, decoded, map[string]int{}); err != nil {
		t.Fatalf("decode global-limit file: %v", err)
	}
	if totalBookmarks(decoded) != maxBookmarksTotal {
		t.Fatalf("%d bookmarks decoded, want %d", totalBookmarks(decoded), maxBookmarksTotal)
	}
	// a file holding one more than the global limit is refused on read
	rawOver := map[string]any{"books": map[string]any{}}
	for i := 0; i < booksAtLimit; i++ {
		rawOver["books"].(map[string]any)[fmt.Sprintf("g-%02d", i)] = map[string]any{"title": "t", "bookmarks": manyBookmarks(maxBookmarksPerBook)}
	}
	rawOver["books"].(map[string]any)["extra"] = map[string]any{"title": "t", "bookmarks": []Bookmark{{Chapter: 0, Offset: 0}}}
	rawOverBytes, _ := json.Marshal(rawOver)
	if err := decodeStoreFile(rawOverBytes, maxStoreFile, map[string]Progress{}, map[string]int{}); !errors.Is(err, errTooManyBookmarksTotal) {
		t.Fatalf("decode over global limit: %v", err)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestBookmarkLimitMessagesStayLocalizedAndPathFree drives the app into both bookmark limits and checks the toasts
// name the limit in the reader's words and never quote a host path.
func TestBookmarkLimitMessagesStayLocalizedAndPathFree(t *testing.T) {
	a, id, _ := novelApp(t)
	booksDir := a.Lib.Dir
	dataDir := filepath.Dir(a.Store.Path)
	// fill this book to the per-book limit through the store
	bms := make([]Bookmark, maxBookmarksPerBook)
	for i := range bms {
		bms[i] = Bookmark{Chapter: 0, Offset: i}
	}
	if err := a.Store.Put(id, Progress{Title: "长篇", Chapter: 0, Offset: 0, Bookmarks: bms}); err != nil {
		t.Fatal(err)
	}
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	// open a page whose range has no bookmark (chapter 2 page 1)
	ch2 := act(t, a, page, "ch:2")
	res, view := actResult(t, a, ch2.State, "bm")
	want := fmt.Sprintf(zhHans.bookmarkBookFull, maxBookmarksPerBook)
	if res.Toast != want || view == nil {
		t.Fatalf("per-book limit toast %q, want %q", res.Toast, want)
	}
	for _, p := range []string{booksDir, dataDir, filepath.Dir(booksDir)} {
		if strings.Contains(res.Toast, p) {
			t.Fatalf("toast leaks host path %q: %q", p, res.Toast)
		}
	}
	if n := len(a.Store.Bookmarks(id)); n != maxBookmarksPerBook {
		t.Fatalf("%d bookmarks after refusal", n)
	}
	// global limit with reachable books: fill the rest of the quota with 39 more listed books (all manageable from the
	// shelf), then try to bookmark a fresh listed book; nothing can be pruned, so the refusal is final and path-free.
	gs := a.Store
	others := maxBookmarksTotal/maxBookmarksPerBook - 1
	for i := 0; i < others; i++ {
		name := fmt.Sprintf("extra-%02d.txt", i)
		if err := os.WriteFile(filepath.Join(booksDir, name), []byte("第一章 甲\n只有一段。\n第二章 乙\n另一段。\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	list, err := a.Lib.List()
	if err != nil {
		t.Fatal(err)
	}
	filled := 0
	for _, e := range list {
		if e.ID == id || e.Title == "第二本" {
			continue
		}
		if err := gs.Put(e.ID, Progress{Title: e.Title, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatalf("fill %s: %v", e.ID, err)
		}
		filled++
	}
	if filled != others {
		t.Fatalf("filled %d reachable books, want %d", filled, others)
	}
	// a second book with no bookmarks, listed and reachable
	if err := os.WriteFile(filepath.Join(booksDir, "第二本.txt"), []byte("第一章 甲\n只有一段。\n第二章 乙\n另一段。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shelf2 := render(t, a, "")
	var open2 string
	for _, r := range rows(shelf2) {
		if r.Title == "第二本" {
			open2 = r.Action.ID
		}
	}
	if open2 == "" {
		t.Fatalf("second book not listed: %+v", rows(shelf2))
	}
	page2 := act(t, a, shelf2, open2)
	secondID := strings.TrimPrefix(open2, "open:")
	beforeBooks, beforePrefs, err := readStoreDisk(a.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	res, view = actResult(t, a, page2.State, "bm")
	want = fmt.Sprintf(zhHans.bookmarkAllFull, maxBookmarksTotal)
	if res.Toast != want || view == nil {
		t.Fatalf("global limit toast %q, want %q", res.Toast, want)
	}
	afterBooks, afterPrefs, err := readStoreDisk(a.Store.Path)
	if err != nil {
		t.Fatalf("progress file after refusal: %v", err)
	}
	if !reflect.DeepEqual(afterPrefs, beforePrefs) || len(afterBooks) != len(beforeBooks) {
		t.Fatalf("refusal changed progress structure: %d -> %d books", len(beforeBooks), len(afterBooks))
	}
	for bid, p := range beforeBooks {
		if !reflect.DeepEqual(afterBooks[bid].Bookmarks, p.Bookmarks) {
			t.Fatalf("refusal changed bookmarks of %s", bid)
		}
	}
	if len(afterBooks[secondID].Bookmarks) != 0 || totalBookmarks(afterBooks) != maxBookmarksTotal {
		t.Fatalf("refusal stored a bookmark: %+v", afterBooks[secondID].Bookmarks)
	}
	for _, p := range []string{booksDir, dataDir} {
		if strings.Contains(res.Toast, p) {
			t.Fatalf("toast leaks host path %q: %q", p, res.Toast)
		}
	}
	// a generic write failure shows the generic message, never the injected path
	bad := &Store{Path: a.Store.Path}
	bad.writeFn = func(string, []byte) error { return errors.New("open /secret/host/progress.json: permission denied") }
	bad.data = map[string]Progress{id: {Title: "长篇", Chapter: 0, Offset: 0}}
	a.Store = bad
	res, view = actResult(t, a, page.State, "bm")
	if res.Toast != zhHans.bookmarkSaveFailed || view == nil || strings.Contains(res.Toast, "/secret") {
		t.Fatalf("generic save failure toast %q", res.Toast)
	}
}

func TestProgressJSONBackwardCompatibilityAndStrictness(t *testing.T) {
	// a progress file from before bookmarks reads unchanged; saving keeps its fields and adds bookmarks
	legacy := `{"books":{"x":{"title":"旧书","rel":"a.txt","chapter":3,"offset":120,"page":1,"chapter_title":"第三章","percent":0.25,"updated":"2026-12-14T10:00:00Z"}},"prefs":{"panel_lines":28}}`
	path := filepath.Join(t.TempDir(), "progress.json")
	if err := os.WriteFile(path, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &Store{Path: path}
	p, ok := s.Get("x")
	if !ok || p.Chapter != 3 || p.Offset != 120 || p.Title != "旧书" || p.Bookmarks != nil {
		t.Fatalf("legacy progress read: %+v %v", p, ok)
	}
	if got := s.Bookmarks("x"); got != nil {
		t.Fatalf("legacy bookmarks %+v", got)
	}
	if added, err := s.ToggleBookmark("x", 3, 120, 100, 200, 0); !added || err != nil {
		t.Fatalf("add to legacy book: added=%v err=%v", added, err)
	}
	again := &Store{Path: path}
	p2, ok := again.Get("x")
	if !ok || p2.Chapter != 3 || p2.Offset != 120 || p2.Percent != 0.25 || len(p2.Bookmarks) != 1 ||
		p2.Bookmarks[0] != (Bookmark{Chapter: 3, Offset: 120}) || again.Pref("panel_lines") != 28 {
		t.Fatalf("reloaded progress %+v prefs=%d", p2, again.Pref("panel_lines"))
	}
	raw := string(mustRead(t, path))
	if !strings.Contains(raw, `"bookmarks"`) || !strings.Contains(raw, `"chapter_title": "第三章"`) {
		t.Fatalf("saved JSON missing fields: %s", raw)
	}
	// a book without bookmarks omits the field entirely (omitempty), and an empty array normalises away
	path2 := filepath.Join(t.TempDir(), "progress.json")
	s2 := &Store{Path: path2}
	if err := s2.Put("y", Progress{Title: "无书签", Chapter: 1, Offset: 2}); err != nil {
		t.Fatal(err)
	}
	if raw2 := string(mustRead(t, path2)); strings.Contains(raw2, `"bookmarks"`) {
		t.Fatalf("empty bookmarks not omitted: %s", raw2)
	}
	if err := os.WriteFile(path2, []byte(`{"books":{"y":{"title":"t","chapter":1,"offset":2,"bookmarks":[]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s3 := &Store{Path: path2}
	if p, ok := s3.Get("y"); !ok || p.Bookmarks != nil {
		t.Fatalf("empty bookmarks array: %+v %v", p, ok)
	}
	if err := s3.PutProgress("y", Progress{Title: "t", Chapter: 1, Offset: 2}); err != nil {
		t.Fatal(err)
	}
	if raw3 := string(mustRead(t, path2)); strings.Contains(raw3, `"bookmarks"`) {
		t.Fatalf("re-saved empty bookmarks not omitted: %s", raw3)
	}

	// strict decoding of the bookmarks field: every malformed shape is refused
	bm := func(inner string) string {
		return `{"books":{"x":{"title":"t","chapter":0,"offset":0,"bookmarks":` + inner + `}}}`
	}
	cases := map[string]string{
		"null bookmarks":     bm(`null`),
		"object bookmarks":   bm(`{}`),
		"string bookmarks":   bm(`"x"`),
		"null entry":         bm(`[null]`),
		"number entry":       bm(`[123]`),
		"array entry":        bm(`[[]]`),
		"unknown field":      bm(`[{"chapter":0,"offset":1,"nope":2}]`),
		"folded field":       bm(`[{"Chapter":0,"offset":1}]`),
		"negative chapter":   bm(`[{"chapter":-1,"offset":0}]`),
		"negative offset":    bm(`[{"chapter":0,"offset":-1}]`),
		"duplicate place":    bm(`[{"chapter":0,"offset":1},{"chapter":0,"offset":1}]`),
		"fractional chapter": bm(`[{"chapter":0.5,"offset":0}]`),
		"null chapter":       bm(`[{"chapter":null,"offset":0}]`),
		"null offset":        bm(`[{"chapter":0,"offset":null}]`),
		"missing offset":     bm(`[{"chapter":0}]`),
		"missing chapter":    bm(`[{"offset":0}]`),
		"empty bookmark":     bm(`[{}]`),
	}
	for name, rawCase := range cases {
		if err := decodeStoreFile([]byte(rawCase), maxStoreFile, map[string]Progress{}, map[string]int{}); err == nil {
			t.Errorf("%s: accepted %s", name, rawCase)
		}
		p := filepath.Join(t.TempDir(), "progress.json")
		if err := os.WriteFile(p, []byte(rawCase), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := (&Store{Path: p}).Get("x"); ok {
			t.Errorf("%s: store loaded malformed bookmarks: %s", name, rawCase)
		}
	}
	// a valid bookmark entry reads, with title/position cleaned like Put
	valid := `{"books":{"x":{"title":"t","chapter":2,"bookmarks":[{"chapter":1,"offset":5},{"chapter":1,"offset":9}]}}}`
	books := map[string]Progress{}
	if err := decodeStoreFile([]byte(valid), maxStoreFile, books, map[string]int{}); err != nil {
		t.Fatalf("valid bookmarks rejected: %v", err)
	}
	if got := books["x"].Bookmarks; len(got) != 2 || got[0] != (Bookmark{1, 5}) || got[1] != (Bookmark{1, 9}) {
		t.Fatalf("valid bookmarks decoded %+v", got)
	}
}

func TestStoreBookmarkRollbackAndGetCopy(t *testing.T) {
	s, fail, _ := newInjectableStore(t)
	base := Progress{Title: "One", Chapter: 0, Offset: 0, Updated: time.Unix(100, 0)}
	if err := s.Put("a", base); err != nil {
		t.Fatal(err)
	}
	if added, err := s.ToggleBookmark("a", 0, 0, 0, 1, 0); !added || err != nil {
		t.Fatalf("add: %v %v", added, err)
	}
	oldRaw := mustRead(t, s.Path)

	// Get returns a copy of the bookmarks slice
	got, _ := s.Get("a")
	if len(got.Bookmarks) != 1 {
		t.Fatalf("bookmarks %+v", got.Bookmarks)
	}
	got.Bookmarks[0].Offset = 999
	if again, _ := s.Get("a"); again.Bookmarks[0].Offset != 0 {
		t.Fatal("Get exposed the store's bookmarks slice")
	}
	if bms := s.Bookmarks("a"); len(bms) != 1 {
		t.Fatalf("Bookmarks: %+v", bms)
	} else {
		bms[0].Offset = 777
		if again := s.Bookmarks("a"); again[0].Offset != 0 {
			t.Fatal("Bookmarks exposed the store's slice")
		}
	}

	*fail = true
	if added, err := s.ToggleBookmark("a", 1, 0, 0, 1, 0); added || !errors.Is(err, errInjectedWrite) {
		t.Fatalf("failed toggle add: added=%v err=%v", added, err)
	}
	if bms := s.Bookmarks("a"); len(bms) != 1 || bms[0].Offset != 0 {
		t.Fatalf("failed add mutated memory: %+v", bms)
	}
	if added, err := s.ToggleBookmark("a", 0, 0, 0, 1, 0); added || !errors.Is(err, errInjectedWrite) {
		t.Fatalf("failed toggle remove: added=%v err=%v", added, err)
	}
	if bms := s.Bookmarks("a"); len(bms) != 1 || bms[0].Offset != 0 {
		t.Fatalf("failed remove mutated memory: %+v", bms)
	}
	if err := s.RemoveBookmark("a", 0, 0); !errors.Is(err, errInjectedWrite) {
		t.Fatalf("failed RemoveBookmark: %v", err)
	}
	if bms := s.Bookmarks("a"); len(bms) != 1 {
		t.Fatalf("failed remove mutated memory: %+v", bms)
	}
	if err := s.PutProgress("a", Progress{Title: "Two", Chapter: 5, Offset: 50}); !errors.Is(err, errInjectedWrite) {
		t.Fatalf("failed PutProgress: %v", err)
	}
	if p, _ := s.Get("a"); p.Title != "One" || p.Chapter != 0 || len(p.Bookmarks) != 1 {
		t.Fatalf("failed PutProgress mutated memory: %+v", p)
	}
	if after := mustRead(t, s.Path); string(after) != string(oldRaw) {
		t.Fatal("disk changed after failed bookmark writes")
	}
	// PutProgress succeeds with bookmarks kept, and Put replaces them
	*fail = false
	if err := s.PutProgress("a", Progress{Title: "Two", Chapter: 5, Offset: 50}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Get("a"); p.Title != "Two" || p.Chapter != 5 || len(p.Bookmarks) != 1 || p.Bookmarks[0].Offset != 0 {
		t.Fatalf("PutProgress did not keep bookmarks: %+v", p)
	}
	if err := s.Put("a", Progress{Title: "Three", Chapter: 1, Offset: 1}); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Get("a"); p.Title != "Three" || p.Bookmarks != nil {
		t.Fatalf("Put did not replace bookmarks: %+v", p)
	}
}

func TestBookmarkAtomicWriteAndSymlinkSafety(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	path := filepath.Join(dir, "progress.json")
	s := &Store{Path: path}
	if added, err := s.ToggleBookmark("book-1", 0, 0, 0, 1, 0); !added || err != nil {
		t.Fatalf("first bookmark: %v %v", added, err)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("dir mode %v %v", info, err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("file mode %v %v", info, err)
		}
	}
	assertNoBookshelfTempFiles(t, dir, path)

	// read-only directory: the bookmark write fails, the previous file is untouched, no temp remains
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		original := mustRead(t, path)
		if err := os.Chmod(dir, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if added, err := s.ToggleBookmark("book-1", 1, 0, 0, 1, 0); added || err == nil {
			t.Fatalf("write in read-only dir: added=%v err=%v", added, err)
		}
		if after := mustRead(t, path); string(after) != string(original) {
			t.Fatal("read-only failure changed the progress file")
		}
		assertNoBookshelfTempFiles(t, dir, path)
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// a symlinked progress file is never read; writing replaces the link, not its target
	outside := filepath.Join(t.TempDir(), "outside.json")
	outsideBody := `{"books":{"secret":{"title":"s"}}}`
	if err := os.WriteFile(outside, []byte(outsideBody), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := t.TempDir()
	link := filepath.Join(linkDir, "progress.json")
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	ls := &Store{Path: link}
	if _, ok := ls.Get("secret"); ok {
		t.Fatal("symlinked progress file was followed")
	}
	if added, err := ls.ToggleBookmark("mine", 0, 0, 0, 1, 0); !added || err != nil {
		t.Fatalf("toggle over symlink: %v %v", added, err)
	}
	if body := string(mustRead(t, outside)); body != outsideBody {
		t.Fatalf("write followed the symlink: %s", body)
	}
	if info, err := os.Lstat(link); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("link was not replaced by a regular file: %v %v", info, err)
	}
	if bms := (&Store{Path: link}).Bookmarks("mine"); len(bms) != 1 {
		t.Fatalf("written bookmarks %+v", bms)
	}

	// a symlinked data directory is refused on write and its target is untouched
	root := t.TempDir()
	target := filepath.Join(root, "outside")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(target, "progress.json")
	if err := os.WriteFile(targetFile, []byte(outsideBody), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir2 := filepath.Join(root, "data")
	if err := os.Symlink(target, linkDir2); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	ds := &Store{Path: filepath.Join(linkDir2, "progress.json")}
	if added, err := ds.ToggleBookmark("mine", 0, 0, 0, 1, 0); added || err == nil {
		t.Fatalf("write through symlinked dir: added=%v err=%v", added, err)
	}
	if body := string(mustRead(t, targetFile)); body != outsideBody {
		t.Fatalf("symlinked data dir target changed: %s", body)
	}
}

func TestBookmarksConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "progress.json")
	s := &Store{Path: path}
	if err := s.Put("book", Progress{Title: "T", Chapter: 0, Offset: 0}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				// disjoint page ranges per goroutine: at most one bookmark each
				page := w*100 + i
				if _, err := s.ToggleBookmark("book", 0, page, page, page+1, 0); err != nil {
					t.Errorf("toggle: %v", err)
					return
				}
				if i%3 == 0 {
					if err := s.RemoveBookmark("book", 0, page); err != nil {
						t.Errorf("remove: %v", err)
						return
					}
				}
			}
		}(w)
	}
	for w := 0; w < 2; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 60; i++ {
				if err := s.PutProgress("book", Progress{Title: "T", Chapter: 0, Offset: i}); err != nil {
					t.Errorf("PutProgress: %v", err)
					return
				}
				_, _ = s.Get("book")
				_ = s.Bookmarks("book")
				_ = s.Recent()
			}
		}(w)
	}
	wg.Wait()
	bms := s.Bookmarks("book")
	if len(bms) > maxBookmarksPerBook {
		t.Fatalf("%d bookmarks", len(bms))
	}
	seen := map[Bookmark]bool{}
	for _, bm := range bms {
		if seen[bm] {
			t.Fatalf("duplicate bookmark %+v", bm)
		}
		seen[bm] = true
	}
	diskBooks, _, err := readStoreDisk(path)
	if err != nil {
		t.Fatalf("disk after concurrency: %v", err)
	}
	if len(diskBooks["book"].Bookmarks) != len(bms) {
		t.Fatalf("disk bookmarks %d != memory %d", len(diskBooks["book"].Bookmarks), len(bms))
	}
	// concurrent app renders and bookmark toggles under the race detector
	books := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "并发.txt"), []byte(zhNovel(3, 20)), 0o644); err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	clock := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	a := &App{Lib: &Library{Dir: books}, Store: &Store{Path: filepath.Join(t.TempDir(), "progress.json")}, PageChars: 600,
		Now: func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			clock = clock.Add(time.Minute)
			return clock
		}}
	shelf := render(t, a, "")
	open := rows(shelf)[0].Action.ID
	base := act(t, a, shelf, open)
	var awg sync.WaitGroup
	for w := 0; w < 4; w++ {
		awg.Add(1)
		go func(w int) {
			defer awg.Done()
			for i := 0; i < 20; i++ {
				q := req(base.State, "", 15)
				if w%2 == 0 {
					q.Action = "bm"
				} else if i%2 == 0 {
					q.Action = "next"
				} else {
					q.Action = "prev"
				}
				var res *wire.ActionResult
				var err error
				if w%3 == 0 {
					res, err = a.PanelAction(context.Background(), panelReq(base.State, q.Action))
				} else {
					res, err = a.Action(context.Background(), q)
				}
				if err != nil {
					t.Errorf("app action: %v", err)
					return
				}
				if res != nil && res.View != nil {
					raw, err := json.Marshal(res.View)
					if err != nil {
						t.Errorf("marshal view: %v", err)
						return
					}
					if err := exttest.CheckView(raw, false); err != nil {
						t.Errorf("view not drawable: %v\n%s", err, raw)
						return
					}
				}
			}
		}(w)
	}
	awg.Wait()
	if bms := a.Store.Bookmarks(a.Lib.listIDForTest(t, "并发.txt")); len(bms) > maxBookmarksPerBook {
		t.Fatalf("app bookmarks over limit: %d", len(bms))
	}
}

// listIDForTest finds a book's id by file name.
func (l *Library) listIDForTest(t *testing.T, name string) string {
	t.Helper()
	list, err := l.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if filepath.Base(e.Path) == name {
			return e.ID
		}
	}
	t.Fatalf("book %q not found", name)
	return ""
}

func TestSearchAndBookmarksLocalized(t *testing.T) {
	han := regexp.MustCompile(`\p{Han}`)
	// every new user-facing string exists in all three languages; English has no Han, Chinese and Japanese are localized
	newTexts := func(tx *texts) []string {
		return []string{
			tx.searchTitle, tx.searchLabel, tx.searchPlaceholder, tx.searchButton, tx.searchEmpty,
			tx.searchTooLong, tx.searchNoHits, tx.searchCount, tx.searchMore,
			tx.addBookmark, tx.removeBookmark, tx.bookmarkAdded, tx.bookmarkRemoved, tx.bookmarkDeleted,
			tx.bookmarkBookFull, tx.bookmarkAllFull, tx.bookmarks, tx.deleteBookmark, tx.bookmarkSaveFailed,
		}
	}
	for _, s := range newTexts(english) {
		if s == "" || han.MatchString(s) {
			t.Errorf("English text missing or has Han: %q", s)
		}
	}
	for _, s := range newTexts(zhHans) {
		if s == "" || !han.MatchString(s) {
			t.Errorf("Chinese text missing or not Chinese: %q", s)
		}
	}
	for _, s := range newTexts(japanese) {
		if s == "" {
			t.Errorf("Japanese text missing: %q", s)
		}
	}
	if japanese.addBookmark == english.addBookmark || japanese.searchTitle == english.searchTitle {
		t.Error("Japanese new texts are still English fallbacks")
	}

	for _, tc := range []struct {
		locale string
		tx     *texts
	}{
		{"zh-Hans", zhHans},
		{"en", english},
		{"ja", japanese},
	} {
		a, id, _ := novelApp(t)
		a = a.in(tc.locale)
		// search and bookmark on the same book
		shelf := render(t, a, "")
		page := act(t, a, shelf, "open:"+id)
		if got := buttonWithAction(page, "bm"); got == nil || got.Title != tc.tx.addBookmark {
			t.Fatalf("%s: unbookmarked button %+v", tc.locale, got)
		}
		res, marked := actResult(t, a, page.State, "bm")
		if res.Toast != tc.tx.bookmarkAdded {
			t.Fatalf("%s: add toast %q, want %q", tc.locale, res.Toast, tc.tx.bookmarkAdded)
		}
		if got := buttonWithAction(marked, "bm"); got == nil || got.Title != tc.tx.removeBookmark {
			t.Fatalf("%s: bookmarked button %+v", tc.locale, got)
		}
		toc := act(t, a, marked, "toc")
		sec := searchSectionView(t, toc)
		var gotLabel, gotBtn string
		for _, c := range sec.Items {
			if c.Type == "field" {
				gotLabel = c.Label
			}
			if c.Type == "button" && c.Action != nil && c.Action.ID == "search" {
				gotBtn = c.Title
			}
		}
		if sec.Title != tc.tx.searchTitle || gotLabel != tc.tx.searchLabel || gotBtn != tc.tx.searchButton {
			t.Fatalf("%s: search section %q / %q / %q", tc.locale, sec.Title, gotLabel, gotBtn)
		}
		if bmSec := bookmarkSectionOf(toc); bmSec == nil || bmSec.Title != tc.tx.bookmarks {
			t.Fatalf("%s: bookmark section %+v", tc.locale, bmSec)
		}
		_, dels := bookmarkRowsOf(toc)
		if len(dels) != 1 || dels[0].Title != tc.tx.deleteBookmark {
			t.Fatalf("%s: delete button %+v", tc.locale, dels)
		}
		// search for an English word that exists in the book (none of the test novel's words are English), then a
		// Chinese word that exists, then a missing one; the footer follows the locale
		query := "不存在"
		if tc.locale == "en" {
			query = "missingword"
		}
		_, found := doSearch(t, a, toc.State, query, false)
		if found == nil || !strings.Contains(searchFooter(found), query) {
			t.Fatalf("%s: no-hit footer %q", tc.locale, searchFooter(found))
		}
		if tc.locale == "en" && han.MatchString(searchFooter(found)) {
			t.Fatalf("en no-hit footer has Han: %q", searchFooter(found))
		}
		// a Chinese word from the novel matches in every locale
		_, hitView := doSearch(t, a, toc.State, "山路崎岖", false)
		hits := searchRows(hitView)
		if len(hits) == 0 {
			t.Fatalf("%s: no hits for 山路崎岖", tc.locale)
		}
		if tc.locale == "en" && han.MatchString(searchFooter(hitView)) {
			t.Fatalf("en hit footer has Han: %q", searchFooter(hitView))
		}
		// jumping works in every locale
		jumped := act(t, a, hitView, hits[0].Action.ID)
		if !strings.Contains(pageText(jumped), "山路崎岖") {
			t.Fatalf("%s: jumped page lacks 山路崎岖", tc.locale)
		}
		// delete the bookmark and check its localized toast
		_, dels = bookmarkRowsOf(toc)
		dres, _ := actResult(t, a, toc.State, dels[0].Action.ID)
		if dres.Toast != tc.tx.bookmarkDeleted {
			t.Fatalf("%s: delete toast %q, want %q", tc.locale, dres.Toast, tc.tx.bookmarkDeleted)
		}
	}
}

// TestSearchAndBookmarksOverProtocol drives the real program over the process protocol with the hub's values map,
// restarts it on the same data directory and checks search results and bookmarks persist.
func TestSearchAndBookmarksOverProtocol(t *testing.T) {
	books := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "寻词记.txt"), []byte(searchTxt), 0o644); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	cfg := json.RawMessage(`{"books_dir": ` + strconvQuote(books) + `, "page_chars": 600}`)
	start := func() *exttest.Host {
		return exttest.StartWith(t, manifest, exttest.Serve(t, program(&App{})), func(p *wire.InitializeParams) {
			p.Config = cfg
			p.Extension.DataDir = data
		})
	}
	h := start()
	params := func(state, action string) wire.UIParams {
		return wire.UIParams{Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 15, Locale: "zh-Hans",
			State: state, Action: action}
	}
	var shelf wire.View
	if err := h.Call("ui.render", params("", ""), &shelf); err != nil {
		t.Fatal(err)
	}
	checkView(t, &shelf, false)
	var res wire.ActionResult
	if err := h.Call("ui.action", params(shelf.State, rows(&shelf)[0].Action.ID), &res); err != nil || res.View == nil {
		t.Fatalf("open: %+v %v", res, err)
	}
	checkView(t, res.View, false)
	readState := res.View.State
	// bookmark the current page through the protocol
	if err := h.Call("ui.action", params(readState, "bm"), &res); err != nil || res.View == nil {
		t.Fatalf("bm: %+v %v", res, err)
	}
	if res.Toast != zhHans.bookmarkAdded {
		t.Fatalf("bm toast %q", res.Toast)
	}
	checkView(t, res.View, false)
	if got := buttonWithAction(res.View, "bm"); got == nil || got.Title != zhHans.removeBookmark {
		t.Fatalf("bookmarked bar: %+v", got)
	}
	// contents: search with the hub's values map
	if err := h.Call("ui.action", params(res.View.State, "toc"), &res); err != nil || res.View == nil {
		t.Fatalf("toc: %+v %v", res, err)
	}
	checkView(t, res.View, false)
	tocState := res.View.State
	searchParams := params(tocState, "search")
	searchParams.Values = map[string]string{"q": "KEYWORD_ALPHA"}
	if err := h.Call("ui.action", searchParams, &res); err != nil || res.View == nil {
		t.Fatalf("search: %+v %v", res, err)
	}
	checkView(t, res.View, false)
	hits := searchRows(res.View)
	if len(hits) != 5 {
		t.Fatalf("%d hits over protocol", len(hits))
	}
	// jump to the third hit
	if err := h.Call("ui.action", params(res.View.State, hits[2].Action.ID), &res); err != nil || res.View == nil {
		t.Fatalf("jump: %+v %v", res, err)
	}
	checkView(t, res.View, false)
	jumpedState := res.View.State

	// restart the program on the same data directory: bookmarks and progress are still there
	h2 := start()
	if err := h2.Call("ui.action", params(jumpedState, "toc"), &res); err != nil || res.View == nil {
		t.Fatalf("restart toc: %+v %v", res, err)
	}
	checkView(t, res.View, false)
	if len(searchRows(res.View)) != 5 {
		t.Fatalf("search results lost after restart: %+v", searchRows(res.View))
	}
	brows, dels := bookmarkRowsOf(res.View)
	if len(brows) != 1 || len(dels) != 1 {
		t.Fatalf("bookmarks after restart: %d rows %d deletes", len(brows), len(dels))
	}
	if err := h2.Call("ui.action", params(res.View.State, dels[0].Action.ID), &res); err != nil || res.View == nil {
		t.Fatalf("delete bookmark: %+v %v", res, err)
	}
	if res.Toast != zhHans.bookmarkDeleted {
		t.Fatalf("delete toast %q", res.Toast)
	}
	checkView(t, res.View, false)
	if brows2, _ := bookmarkRowsOf(res.View); len(brows2) != 0 {
		t.Fatalf("bookmark still listed after delete: %+v", brows2)
	}
}

// TestStaleBookmarkOnLastPage pins a bookmark left past the end of a chapter by an edited book: the chapter's last
// page counts it as its own (shows Remove bookmark and removes it), so a stale entry cannot stack a second bookmark.
func TestStaleBookmarkOnLastPage(t *testing.T) {
	a, id, b := novelApp(t)
	ch := 1
	stale := Bookmark{Chapter: ch, Offset: b.Chapters[ch].Runes() + 500}
	if err := a.Store.Put(id, Progress{Title: b.Title, Chapter: ch, Offset: 0, Bookmarks: []Bookmark{stale}}); err != nil {
		t.Fatal(err)
	}
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	first := act(t, a, page, "ch:1")
	if got := buttonWithAction(first, "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("first page should not look bookmarked by a stale last-page entry: %+v", got)
	}
	// jumping past the chapter's end lands on its last page, which owns the stale bookmark
	last := act(t, a, first, fmt.Sprintf("jump:%d:%d", ch, stale.Offset))
	if got := buttonWithAction(last, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("last page should show Remove bookmark for the stale entry: %+v", got)
	}
	res, removed := actResult(t, a, last.State, "bm")
	if res.Toast != "已取消书签" || removed == nil {
		t.Fatalf("toggle stale bookmark: %+v", res)
	}
	if bms := a.Store.Bookmarks(id); len(bms) != 0 {
		t.Fatalf("stale bookmark not removed: %+v", bms)
	}
	if got := buttonWithAction(removed, "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("after removing stale bookmark: %+v", got)
	}
}

// TestStaleBookmarkChapterNormalization covers a bookmark whose chapter is past the end of a book replaced by a
// shorter edition: the contents page shows it at the end of the last chapter and jumps there, the reading page marks
// the last page of the last chapter as bookmarked, toggling removes the stale entry instead of stacking a new one,
// and the contents delete button still removes the original entry by its stored chapter and offset.
func TestStaleBookmarkChapterNormalization(t *testing.T) {
	a, id, b := novelApp(t)
	last := len(b.Chapters) - 1
	lastCh := b.Chapters[last]
	lastRunes := chapterRunes(lastCh)
	lastOffset := len(lastRunes) - 1
	if lastOffset < 0 {
		t.Fatal("last chapter is empty")
	}
	stale := Bookmark{Chapter: len(b.Chapters) + 2, Offset: 123}
	valid := Bookmark{Chapter: 1, Offset: 0}
	if err := a.Store.Put(id, Progress{Title: b.Title, Chapter: 0, Offset: 0, Bookmarks: []Bookmark{valid, stale}}); err != nil {
		t.Fatal(err)
	}
	wantExcerpt := excerptAt(lastRunes, len(lastRunes), excerptMost)
	wantTail := string(lastRunes[max(0, len(lastRunes)-4):])
	if wantExcerpt == "" || !strings.Contains(squash(wantExcerpt), squash(wantTail)) {
		t.Fatalf("test setup: last chapter excerpt %q", wantExcerpt)
	}
	wantValue := wantPercentText(b, last, lastOffset)

	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	toc := act(t, a, page, "toc")
	brows, dels := bookmarkRowsOf(toc)
	if len(brows) != 2 || len(dels) != 2 {
		t.Fatalf("%d bookmark rows, %d delete buttons", len(brows), len(dels))
	}
	// rows sort by the stored chapter: valid (chapter 1) first, stale (chapter past the end) second
	staleRow := brows[1]
	if staleRow.Title != clip(cleanTitle(lastCh.Title), 80) {
		t.Fatalf("stale bookmark title %q, want last chapter %q", staleRow.Title, lastCh.Title)
	}
	if staleRow.Subtitle != wantExcerpt {
		t.Fatalf("stale bookmark excerpt %q, want last chapter end %q", staleRow.Subtitle, wantExcerpt)
	}
	if !utf8.ValidString(staleRow.Subtitle) || utf8.RuneCountInString(staleRow.Subtitle) > excerptMost ||
		strings.ContainsAny(staleRow.Subtitle, "\n\r") {
		t.Fatalf("stale bookmark excerpt not bounded/single-line: %q", staleRow.Subtitle)
	}
	if !strings.HasSuffix(squash(staleRow.Subtitle), squash(string(lastRunes[len(lastRunes)-6:]))) {
		t.Fatalf("stale bookmark excerpt %q does not end with the last chapter's end", staleRow.Subtitle)
	}
	if old := excerptAt(lastRunes, stale.Offset, excerptMost); staleRow.Subtitle == old && stale.Offset < len(lastRunes) {
		t.Fatalf("stale bookmark excerpt %q still slices the last chapter at the old offset", staleRow.Subtitle)
	}
	if staleRow.Value != wantValue || wantValue != "100%" {
		t.Fatalf("stale bookmark value %q, want %q (100%%)", staleRow.Value, wantValue)
	}
	wantJump := fmt.Sprintf("jump:%d:%d", last, lastOffset)
	if staleRow.Action == nil || staleRow.Action.ID != wantJump {
		t.Fatalf("stale bookmark jump %+v, want %s", staleRow.Action, wantJump)
	}
	wantDelete := fmt.Sprintf("bmdel:%d:%d", stale.Chapter, stale.Offset)
	if dels[1].Action == nil || dels[1].Action.ID != wantDelete {
		t.Fatalf("stale bookmark delete %+v, want %s", dels[1].Action, wantDelete)
	}
	// the side panel shows the same normalized jump and lands on the last page under its own layout
	ptoc := panelRender(t, a, toc.State)
	prows, _ := bookmarkRowsOf(ptoc)
	if len(prows) != 2 || prows[1].Action == nil || prows[1].Action.ID != wantJump {
		t.Fatalf("panel stale bookmark row: %+v", prows)
	}
	pjump := panelAct(t, a, ptoc, prows[1].Action.ID)
	if pst := decodeState(pjump.State); pst.Chapter != last || pst.Offset != lastOffset {
		t.Fatalf("panel stale jump state %+v", pst)
	}
	panelPages := Paginate(lastCh, Measure{LineChars: panelLineChars, Lines: a.panel().lines()})
	if got, _ := pageOfFooter(t, pjump); got != len(panelPages) {
		t.Fatalf("panel stale jump page %d, want %d", got, len(panelPages))
	}
	if got := buttonWithAction(pjump, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("panel last page of last chapter button: %+v", got)
	}

	// tapping the stale bookmark lands on the last page of the last chapter and shows Remove bookmark
	jumped := act(t, a, toc, staleRow.Action.ID)
	st := decodeState(jumped.State)
	if st.Chapter != last || st.Offset != lastOffset {
		t.Fatalf("stale bookmark jump state %+v, want chapter %d offset %d", st, last, lastOffset)
	}
	pages := Paginate(lastCh, a.measure())
	if len(pages) < 2 {
		t.Fatalf("last chapter has %d pages; need a non-last page to compare", len(pages))
	}
	if got, total := pageOfFooter(t, jumped); got != len(pages) || total != len(pages) {
		t.Fatalf("stale bookmark landed on page %d/%d, want last page %d", got, total, len(pages))
	}
	if !strings.Contains(squash(pageText(jumped)), squash(wantTail)) {
		t.Fatalf("stale bookmark page lacks the chapter end %q", wantTail)
	}
	if p, ok := a.Store.Get(id); !ok || p.Chapter != last || p.Offset != lastOffset {
		t.Fatalf("progress after stale jump %+v %v", p, ok)
	}
	if got := buttonWithAction(jumped, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("last page of last chapter should show Remove bookmark: %+v", got)
	}
	// toggling removes the stale bookmark (and leaves the valid one), without adding a duplicate
	res, after := actResult(t, a, jumped.State, "bm")
	if res.Toast != "已取消书签" || after == nil {
		t.Fatalf("toggle stale bookmark: %+v", res)
	}
	bms := a.Store.Bookmarks(id)
	if len(bms) != 1 || bms[0] != valid {
		t.Fatalf("bookmarks after toggling stale entry: %+v, want only %+v", bms, valid)
	}
	if got := buttonWithAction(after, "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("after removing stale bookmark: %+v", got)
	}
	// an earlier page of the last chapter does not count the stale bookmark
	firstOfLast := act(t, a, after, fmt.Sprintf("ch:%d", last))
	if got := buttonWithAction(firstOfLast, "bm"); got == nil || got.Title != "加书签" {
		t.Fatalf("first page of last chapter: %+v", got)
	}

	// contents delete removes the original entry by its stored chapter and offset
	if err := a.Store.Put(id, Progress{Title: b.Title, Chapter: 0, Offset: 0, Bookmarks: []Bookmark{valid, stale}}); err != nil {
		t.Fatal(err)
	}
	toc2 := act(t, a, firstOfLast, "toc")
	_, dels2 := bookmarkRowsOf(toc2)
	if len(dels2) != 2 || dels2[1].Action.ID != wantDelete {
		t.Fatalf("delete buttons %+v", dels2)
	}
	dres, afterDel := actResult(t, a, toc2.State, wantDelete)
	if dres.Toast != "已删除书签" || afterDel == nil {
		t.Fatalf("delete stale bookmark: %+v", dres)
	}
	if bms := a.Store.Bookmarks(id); len(bms) != 1 || bms[0] != valid {
		t.Fatalf("bookmarks after deleting stale entry: %+v", bms)
	}

	// several stale chapters are cleaned together from the reading page's last page
	stale2 := Bookmark{Chapter: len(b.Chapters) + 9, Offset: 7}
	if err := a.Store.Put(id, Progress{Title: b.Title, Chapter: 0, Offset: 0, Bookmarks: []Bookmark{stale, stale2}}); err != nil {
		t.Fatal(err)
	}
	page2 := act(t, a, shelf, "open:"+id)
	far := act(t, a, page2, fmt.Sprintf("jump:%d:%d", last, len(lastRunes)+500))
	if got := buttonWithAction(far, "bm"); got == nil || got.Title != "取消书签" {
		t.Fatalf("clamped last page with stale bookmarks: %+v", got)
	}
	res, cleared := actResult(t, a, far.State, "bm")
	if res.Toast != "已取消书签" || cleared == nil {
		t.Fatalf("clear stale bookmarks: %+v", res)
	}
	if bms := a.Store.Bookmarks(id); len(bms) != 0 {
		t.Fatalf("stale bookmarks left after toggle: %+v", bms)
	}
}

// TestBookmarkGlobalLimitPrunesUnreachableBooks fills the global quota with books the shelf can no longer list
// (deleted, renamed or hidden) and proves adding a bookmark on a listed book prunes those unreachable bookmarks,
// keeps their reading progress, and finishes the addition in one action.
func TestBookmarkGlobalLimitPrunesUnreachableBooks(t *testing.T) {
	a, id, _ := novelApp(t)
	ghostIDs := make([]string, 0, maxBookmarksTotal/maxBookmarksPerBook)
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		ghostIDs = append(ghostIDs, gid)
		p := Progress{Title: "Ghost " + gid, Chapter: 2, Offset: 10, Updated: time.Unix(2000000000+int64(i), 0).UTC(),
			Bookmarks: manyBookmarks(maxBookmarksPerBook)}
		if err := a.Store.Put(gid, p); err != nil {
			t.Fatalf("fill %s: %v", gid, err)
		}
	}
	if total := totalBookmarks(func() map[string]Progress {
		m, _ := storeSnapshot(a.Store)
		return m
	}()); total != maxBookmarksTotal {
		t.Fatalf("setup total %d, want %d", total, maxBookmarksTotal)
	}
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	ch2 := act(t, a, page, "ch:2")
	res, marked := actResult(t, a, ch2.State, "bm")
	if res.Toast != "已加书签" || marked == nil {
		t.Fatalf("add bookmark at global limit with unreachable ghosts: %+v", res)
	}
	st := decodeState(marked.State)
	if bms := a.Store.Bookmarks(id); len(bms) != 1 || bms[0] != (Bookmark{Chapter: st.Chapter, Offset: st.Offset}) {
		t.Fatalf("bookmark not added after pruning: %+v", bms)
	}
	for _, gid := range ghostIDs {
		p, ok := a.Store.Get(gid)
		if !ok || p.Title != "Ghost "+gid || p.Chapter != 2 || p.Offset != 10 {
			t.Fatalf("ghost progress lost for %s: %+v %v", gid, p, ok)
		}
		if len(p.Bookmarks) != 0 {
			t.Fatalf("ghost bookmarks not pruned for %s: %d", gid, len(p.Bookmarks))
		}
	}
	memBooks, memPrefs := storeSnapshot(a.Store)
	diskBooks, diskPrefs, err := readStoreDisk(a.Store.Path)
	if err != nil {
		t.Fatalf("progress file after prune: %v", err)
	}
	if !reflect.DeepEqual(memBooks, diskBooks) || !reflect.DeepEqual(memPrefs, diskPrefs) {
		t.Fatalf("memory != disk after prune:\nmem=%+v\ndisk=%+v", memBooks, diskBooks)
	}
	if total := totalBookmarks(diskBooks); total != 1 {
		t.Fatalf("total bookmarks after prune and add = %d, want 1", total)
	}
	if err := decodeStoreFile(mustRead(t, a.Store.Path), maxStoreFile, map[string]Progress{}, map[string]int{}); err != nil {
		t.Fatalf("pruned progress file is not readable: %v", err)
	}

	// a folder that cannot be listed right now prunes nothing: the ghosts stay and the limit refusal is returned
	entry, ok, err := a.Lib.Find(id)
	if err != nil || !ok {
		t.Fatalf("find: %v %v", ok, err)
	}
	// remove the one real bookmark, then refill the quota with ghosts only
	if err := a.Store.RemoveBookmark(id, st.Chapter, st.Offset); err != nil {
		t.Fatal(err)
	}
	for _, gid := range ghostIDs {
		if err := a.Store.Put(gid, Progress{Title: "Ghost " + gid, Chapter: 2, Offset: 10,
			Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(t.TempDir(), "gone")
	a.Lib = &Library{Dir: missing}
	if added, err := a.toggleBookmark(entry, 0, 0, 0, 1, 0); added || !errors.Is(err, errTooManyBookmarksTotal) {
		t.Fatalf("toggle with unlistable folder: added=%v err=%v", added, err)
	}
	for _, gid := range ghostIDs {
		if n := len(a.Store.Bookmarks(gid)); n != maxBookmarksPerBook {
			t.Fatalf("unlistable folder pruned %s: %d bookmarks", gid, n)
		}
	}
	// a folder that is not there at all is also an error for manageableBooks
	if set, err := a.manageableBooks(id); err == nil || set != nil {
		t.Fatalf("manageableBooks on a missing folder: %v %v", set, err)
	}
}

// TestManageableBooksMatchesShelf pins the manageable set to the books the shelf actually lists (reading first, then
// by title, at most shelfRows) plus the book being worked on now.
func TestManageableBooksMatchesShelf(t *testing.T) {
	dir := t.TempDir()
	const total = shelfRows + 5
	ids := make(map[string]string, total) // title -> id
	for i := 1; i <= total; i++ {
		title := fmt.Sprintf("b%03d", i)
		name := title + ".txt"
		if err := os.WriteFile(filepath.Join(dir, name), []byte("第一章 甲\n正文。\n第二章 乙\n正文二。\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = name
	}
	a := newApp(t, dir, t.TempDir())
	list, err := a.Lib.List()
	if err != nil || len(list) != total {
		t.Fatalf("list: %d %v", len(list), err)
	}
	for _, e := range list {
		ids[e.Title] = e.ID
	}
	// nothing read: the shelf lists the first shelfRows books by title
	shelf := render(t, a, "")
	shelfIDs := map[string]struct{}{}
	for _, r := range rows(shelf) {
		shelfIDs[strings.TrimPrefix(r.Action.ID, "open:")] = struct{}{}
	}
	if len(shelfIDs) != shelfRows {
		t.Fatalf("shelf lists %d books, want %d", len(shelfIDs), shelfRows)
	}
	got, err := a.manageableBooks("")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, shelfIDs) {
		t.Fatalf("manageable set (%d) != shelf rows (%d)", len(got), len(shelfIDs))
	}
	if _, ok := got[ids["b255"]]; ok {
		t.Fatal("hidden book b255 should not be manageable")
	}
	if _, ok := got[ids["b250"]]; !ok {
		t.Fatal("b250 should be listed and manageable")
	}
	// a hidden book being worked on now is always kept
	hidden := ids[fmt.Sprintf("b%03d", total)]
	withCurrent, err := a.manageableBooks(hidden)
	if err != nil {
		t.Fatal(err)
	}
	if len(withCurrent) != shelfRows+1 {
		t.Fatalf("with current hidden book: %d entries, want %d", len(withCurrent), shelfRows+1)
	}
	if _, ok := withCurrent[hidden]; !ok {
		t.Fatal("current book missing from manageable set")
	}
	// reading a hidden book moves it to the front of the shelf and pushes the last listed book out
	if err := a.Store.Put(hidden, Progress{Title: "b255", Chapter: 0, Offset: 0, Updated: time.Unix(1800000000, 0).UTC()}); err != nil {
		t.Fatal(err)
	}
	shelf = render(t, a, "")
	shelfIDs = map[string]struct{}{}
	for _, r := range rows(shelf) {
		shelfIDs[strings.TrimPrefix(r.Action.ID, "open:")] = struct{}{}
	}
	got, err = a.manageableBooks("")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, shelfIDs) {
		t.Fatalf("after reading hidden book: manageable set (%d) != shelf rows (%d)", len(got), len(shelfIDs))
	}
	if _, ok := got[hidden]; !ok {
		t.Fatal("reading book missing from manageable set")
	}
	if _, ok := got[ids["b250"]]; ok {
		t.Fatal("b250 should have been pushed out of the shelf")
	}
	// a folder that cannot be listed yields an error and no set
	a.Lib = &Library{Dir: filepath.Join(t.TempDir(), "missing")}
	if set, err := a.manageableBooks(""); err == nil || set != nil {
		t.Fatalf("missing folder: %v %v", set, err)
	}
}

// TestPruneUnreachableBookmarks pins the store method: only unreachable books lose their bookmarks, reading progress
// stays, a nil or empty-of-ghosts set writes nothing, an empty set prunes all bookmarks, and a failed save restores
// memory exactly.
func TestPruneUnreachableBookmarks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "progress.json")
	writes := 0
	s := &Store{Path: path}
	s.writeFn = func(p string, data []byte) error {
		writes++
		return pluginkit.WriteFileAtomic(p, data, 0o600)
	}
	if err := s.Put("reach", Progress{Title: "R", Chapter: 1, Offset: 2, Bookmarks: []Bookmark{{0, 0}, {0, 1}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put("ghost", Progress{Title: "G", Chapter: 3, Offset: 4, Bookmarks: []Bookmark{{1, 1}, {1, 2}}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put("plain", Progress{Title: "P", Chapter: 0, Offset: 0}); err != nil {
		t.Fatal(err)
	}
	beforeWrites := writes
	reachable := map[string]struct{}{"reach": {}, "plain": {}}
	if err := s.PruneUnreachableBookmarks(reachable); err != nil {
		t.Fatal(err)
	}
	if writes != beforeWrites+1 {
		t.Fatalf("prune wrote %d times, want 1", writes-beforeWrites)
	}
	if got := s.Bookmarks("reach"); len(got) != 2 {
		t.Fatalf("reachable bookmarks changed: %+v", got)
	}
	gp, ok := s.Get("ghost")
	if !ok || gp.Title != "G" || gp.Chapter != 3 || gp.Offset != 4 || gp.Bookmarks != nil {
		t.Fatalf("ghost after prune: %+v %v", gp, ok)
	}
	if p, ok := s.Get("plain"); !ok || p.Title != "P" || p.Bookmarks != nil {
		t.Fatalf("plain after prune: %+v %v", p, ok)
	}
	// nothing left to prune: no write
	beforeWrites = writes
	if err := s.PruneUnreachableBookmarks(reachable); err != nil {
		t.Fatal(err)
	}
	if writes != beforeWrites {
		t.Fatal("no-op prune wrote the file")
	}
	// nil set is a no-op
	if err := s.PruneUnreachableBookmarks(nil); err != nil {
		t.Fatal(err)
	}
	if writes != beforeWrites || len(s.Bookmarks("reach")) != 2 {
		t.Fatal("nil reachable set changed state")
	}
	// failed save rolls back the pruned bookmarks
	if err := s.Put("ghost", Progress{Title: "G", Chapter: 3, Offset: 4, Bookmarks: []Bookmark{{1, 1}}}); err != nil {
		t.Fatal(err)
	}
	rawBefore := mustRead(t, path)
	s.writeFn = func(string, []byte) error { return errInjectedWrite }
	if err := s.PruneUnreachableBookmarks(reachable); !errors.Is(err, errInjectedWrite) {
		t.Fatalf("failed prune: %v", err)
	}
	if got := s.Bookmarks("ghost"); len(got) != 1 || got[0] != (Bookmark{1, 1}) {
		t.Fatalf("failed prune did not roll back memory: %+v", got)
	}
	if after := mustRead(t, path); string(after) != string(rawBefore) {
		t.Fatal("failed prune changed the progress file")
	}
	// empty (non-nil) set prunes every bookmark, keeping progress entries
	s.writeFn = func(p string, data []byte) error { return pluginkit.WriteFileAtomic(p, data, 0o600) }
	if err := s.PruneUnreachableBookmarks(map[string]struct{}{}); err != nil {
		t.Fatal(err)
	}
	books, _, err := readStoreDisk(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(books) != 3 || totalBookmarks(books) != 0 {
		t.Fatalf("after pruning all: %d books, %d bookmarks", len(books), totalBookmarks(books))
	}
}

// TestBookmarkPruneRefusesPartialListing reproduces a readable root with an unreadable subfolder: the tolerant shelf
// scan still lists the root book, but the strict scan fails, so the global-limit path must not prune any ghost
// bookmarks, must not add a bookmark, and must show the limit message. Once the subfolder is readable again, the same
// action prunes the unreachable bookmarks and adds the bookmark. The walk hook makes this work as root and on Windows.
func TestBookmarkPruneRefusesPartialListing(t *testing.T) {
	a, id, _ := novelApp(t)
	booksDir := a.Lib.Dir
	locked := filepath.Join(booksDir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTinyBook(t, locked, "inside.txt")
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if err := a.Store.Put(gid, Progress{Title: "Ghost " + gid, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatal(err)
		}
	}
	shelf := render(t, a, "")
	page := act(t, a, shelf, "open:"+id)
	ch2 := act(t, a, page, "ch:2")

	oldWalk := walkDir
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if p == locked && err == nil {
				if werr := fn(p, d, fs.ErrPermission); werr != nil {
					return werr
				}
				return filepath.SkipDir
			}
			return fn(p, d, err)
		})
	}
	t.Cleanup(func() { walkDir = oldWalk })

	// the tolerant scan still shows the root book, while the strict scan reports the unreadable subfolder
	if tolerant, err := a.Lib.List(); err != nil || len(tolerant) != 1 {
		t.Fatalf("tolerant List with unreadable subfolder: %d %v", len(tolerant), err)
	}
	if set, err := a.manageableBooks(id); err == nil || set != nil {
		t.Fatalf("manageableBooks on a partial listing: %v %v", set, err)
	}
	res, view := actResult(t, a, ch2.State, "bm")
	want := fmt.Sprintf(zhHans.bookmarkAllFull, maxBookmarksTotal)
	if res.Toast != want || view == nil {
		t.Fatalf("partial listing toast %q, want %q", res.Toast, want)
	}
	if bms := a.Store.Bookmarks(id); len(bms) != 0 {
		t.Fatalf("bookmark added on a partial listing: %+v", bms)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if n := len(a.Store.Bookmarks(gid)); n != maxBookmarksPerBook {
			t.Fatalf("partial listing pruned %s: %d bookmarks", gid, n)
		}
	}

	// with the subfolder readable again the strict scan is complete, ghosts are pruned and the bookmark is added
	walkDir = oldWalk
	res, marked := actResult(t, a, ch2.State, "bm")
	if res.Toast != "已加书签" || marked == nil {
		t.Fatalf("after restoring the listing: %+v", res)
	}
	if n := len(a.Store.Bookmarks(id)); n != 1 {
		t.Fatalf("bookmarks after restoring the listing: %d", n)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if n := len(a.Store.Bookmarks(gid)); n != 0 {
			t.Fatalf("ghost %s not pruned after complete listing: %d", gid, n)
		}
	}
}

// TestBookmarkPruneRefusesUnreadableSubfolderOnDisk runs the same protection against a real chmod 000 subfolder on
// Linux and macOS as a non-root user.
func TestBookmarkPruneRefusesUnreadableSubfolderOnDisk(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions as a non-root user")
	}
	dir := t.TempDir()
	writeTinyBook(t, dir, "visible.txt")
	locked := filepath.Join(dir, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTinyBook(t, locked, "inside.txt")
	a := newApp(t, dir, t.TempDir())
	list, err := a.Lib.List()
	if err != nil {
		t.Fatal(err)
	}
	var id string
	for _, e := range list {
		if filepath.Base(e.Path) == "visible.txt" {
			id = e.ID
		}
	}
	if id == "" {
		t.Fatalf("visible book not listed: %+v", list)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if err := a.Store.Put(gid, Progress{Title: "Ghost " + gid, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Skipf("chmod 000 unsupported: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	shelf := render(t, a, "")
	if len(rows(shelf)) != 1 {
		t.Fatalf("tolerant shelf with locked subfolder lists %d books, want 1", len(rows(shelf)))
	}
	page := act(t, a, shelf, "open:"+id)
	if set, err := a.manageableBooks(id); err == nil || set != nil {
		t.Fatalf("manageableBooks with locked subfolder: %v %v", set, err)
	}
	res, view := actResult(t, a, page.State, "bm")
	want := fmt.Sprintf(zhHans.bookmarkAllFull, maxBookmarksTotal)
	if res.Toast != want || view == nil {
		t.Fatalf("locked subfolder toast %q, want %q", res.Toast, want)
	}
	if bms := a.Store.Bookmarks(id); len(bms) != 0 {
		t.Fatalf("bookmark added with locked subfolder: %+v", bms)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if n := len(a.Store.Bookmarks(gid)); n != maxBookmarksPerBook {
			t.Fatalf("locked subfolder pruned %s: %d bookmarks", gid, n)
		}
	}
	if err := os.Chmod(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	res, marked := actResult(t, a, page.State, "bm")
	if res.Toast != "已加书签" || marked == nil {
		t.Fatalf("after unlocking the subfolder: %+v", res)
	}
	if n := len(a.Store.Bookmarks(id)); n != 1 {
		t.Fatalf("bookmarks after unlocking: %d", n)
	}
}

// TestBookmarkPruneRefusesTruncatedLibrary pins that a folder holding more books than maxBooks is treated as an
// incomplete listing for pruning: the global-limit refusal stands, ghost bookmarks stay, and no bookmark is added.
func TestBookmarkPruneRefusesTruncatedLibrary(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= maxBooks+1; i++ {
		writeTinyBook(t, dir, fmt.Sprintf("b%04d.txt", i))
	}
	a := newApp(t, dir, t.TempDir())
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if err := a.Store.Put(gid, Progress{Title: "Ghost " + gid, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatal(err)
		}
	}
	list, err := a.Lib.List()
	if err != nil || len(list) != maxBooks {
		t.Fatalf("tolerant List on %d books: %d %v", maxBooks+1, len(list), err)
	}
	entry := list[0]
	if set, err := a.manageableBooks(entry.ID); err == nil || set != nil {
		t.Fatalf("manageableBooks on a truncated listing: %v %v", set, err)
	}
	state := State{View: "read", Book: entry.ID}.encode()
	res, view := actResult(t, a, state, "bm")
	want := fmt.Sprintf(zhHans.bookmarkAllFull, maxBookmarksTotal)
	if res.Toast != want || view == nil {
		t.Fatalf("truncated listing toast %q, want %q", res.Toast, want)
	}
	if n := len(a.Store.Bookmarks(entry.ID)); n != 0 {
		t.Fatalf("bookmark added on a truncated listing: %d", n)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if n := len(a.Store.Bookmarks(gid)); n != maxBookmarksPerBook {
			t.Fatalf("truncated listing pruned %s: %d bookmarks", gid, n)
		}
	}
}

// TestBookmarkPruneSkipsSymlinks pins that an unrelated symbolic link in the books folder never disables bookmark
// quota cleanup: both scans skip links without following them, and with the global quota full a bookmark is still
// added after pruning unreachable ghost bookmarks.
func TestBookmarkPruneSkipsSymlinks(t *testing.T) {
	a, id, _ := novelApp(t)
	booksDir := a.Lib.Dir
	outsideDir := t.TempDir()
	writeTinyBook(t, outsideDir, "outside.txt")
	if err := os.Symlink(filepath.Join(outsideDir, "outside.txt"), filepath.Join(booksDir, "link.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(booksDir, "linkdir")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	list, err := a.Lib.ListComplete()
	if err != nil || len(list) != 1 || list[0].ID != id {
		t.Fatalf("ListComplete with symlinks in the folder: %+v %v", list, err)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if err := a.Store.Put(gid, Progress{Title: "Ghost " + gid, Bookmarks: manyBookmarks(maxBookmarksPerBook)}); err != nil {
			t.Fatal(err)
		}
	}
	shelf := render(t, a, "")
	if len(rows(shelf)) != 1 {
		t.Fatalf("shelf with symlinks lists %d books, want 1", len(rows(shelf)))
	}
	page := act(t, a, shelf, "open:"+id)
	ch2 := act(t, a, page, "ch:2")
	if set, err := a.manageableBooks(id); err != nil || len(set) != 1 {
		t.Fatalf("manageableBooks with symlinks: %v %v", set, err)
	}
	res, marked := actResult(t, a, ch2.State, "bm")
	if res.Toast != "已加书签" || marked == nil {
		t.Fatalf("add bookmark with symlinks present: %+v", res)
	}
	if n := len(a.Store.Bookmarks(id)); n != 1 {
		t.Fatalf("bookmarks after add: %d", n)
	}
	for i := 0; i < maxBookmarksTotal/maxBookmarksPerBook; i++ {
		gid := fmt.Sprintf("ghost-%02d", i)
		if n := len(a.Store.Bookmarks(gid)); n != 0 {
			t.Fatalf("ghost %s not pruned with symlinks present: %d", gid, n)
		}
	}
}
