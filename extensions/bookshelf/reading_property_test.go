package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// propertyBook is a small three-chapter text with keywords spread over pages, written so ParseTXT does not treat it
// as hard-wrapped (15 non-empty lines).
func propertyBookText() string {
	fillA := "这是用来填满页面的一段普通文字，内容平平淡淡，读起来像散步一样慢慢往前走，"
	fillB := "字句之间没有惊涛骇浪，只是安静地把这一页铺满，好让翻页时有东西可看，也让每章都有好几页。"
	para := func(word string) string { return fillA + word + "，" + fillB }
	return strings.Join([]string{
		"第一章 晨光",
		para("关键词甲"),
		para("普通句子一"),
		para("普通句子二"),
		para("普通句子三"),
		"第二章 夜色",
		para("keyword beta"),
		para("关键词甲"),
		para("普通句子四"),
		para("普通句子五"),
		"第三章 归途",
		para("GAMMA"),
		para("delta丁"),
		para("关键词甲"),
		para("普通句子六"),
	}, "\n") + "\n"
}

// storeSnapshot copies a Store's in-memory state (bookmarks deep-copied) for comparison with disk.
func storeSnapshot(s *Store) (map[string]Progress, map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.load()
	books := make(map[string]Progress, len(s.data))
	for k, v := range s.data {
		v.Bookmarks = cloneBookmarks(v.Bookmarks)
		books[k] = v
	}
	prefs := make(map[string]int, len(s.prefs))
	for k, v := range s.prefs {
		prefs[k] = v
	}
	return books, prefs
}

// propertyApp is a bounded state machine over one book, one progress file and the real App: pages are turned, page
// lengths and layouts change, searches run and jump, bookmarks toggle, jump and delete, and the program restarts from
// progress.json. Every step holds the view budget and the book/progress/bookmark invariants.
func TestReadingSearchBookmarksProperty(t *testing.T) {
	const (
		seeds = 20
		steps = 70
	)
	books := t.TempDir()
	bookPath := filepath.Join(books, "寻词记.txt")
	if err := os.WriteFile(bookPath, []byte(propertyBookText()), 0o644); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	dataPath := filepath.Join(dataDir, "progress.json")
	clock := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	now := func() time.Time { clock = clock.Add(time.Minute); return clock }
	makeApp := func() *App {
		return &App{Lib: &Library{Dir: books}, Store: &Store{Path: dataPath}, PageChars: 200, PanelLines: 8, Now: now}
	}
	queries := []string{"关键词甲", "keyword beta", "GAMMA", "delta丁", "不存在词"}

	counters := map[string]int{}
	bump := func(name string) { counters[name]++ }

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		a := makeApp()
		// fresh store for each seed
		_ = os.Remove(dataPath)
		list, err := a.Lib.List()
		if err != nil || len(list) != 1 {
			t.Fatalf("seed %d: list: %v %v", seed, list, err)
		}
		bookID := list[0].ID
		book, err := a.Lib.Open(list[0])
		if err != nil {
			t.Fatal(err)
		}
		panel := false
		view := propRender(t, a, panel, "")
		kind := func() string { return decodeState(view.State).View }

		do := func(action string, values map[string]string) *wire.ActionResult {
			t.Helper()
			q := req(view.State, action, 15)
			q.Values = values
			var res *wire.ActionResult
			var err error
			if panel {
				pq := panelReq(view.State, action)
				pq.UIVersion = 15
				pq.Values = values
				res, err = a.PanelAction(context.Background(), pq)
			} else {
				res, err = a.Action(context.Background(), q)
			}
			if err != nil || res == nil {
				t.Fatalf("seed %d: %s: %+v %v", seed, action, res, err)
			}
			if res.View != nil {
				view = res.View
			}
			return res
		}
		measure := func() Measure {
			la := a
			if panel {
				la = a.panel()
			}
			return la.measure()
		}
		verify := func(step int) {
			t.Helper()
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatalf("seed %d step %d: marshal: %v", seed, step, err)
			}
			if err := exttest.CheckView(raw, false); err != nil {
				t.Fatalf("seed %d step %d: view not drawable: %v\n%s", seed, step, err, raw)
			}
			st := decodeState(view.State)
			bms := a.Store.Bookmarks(bookID)
			if err := checkBookmarks(bms); err != nil {
				t.Fatalf("seed %d step %d: invalid bookmarks %+v: %v", seed, step, bms, err)
			}
			if total := totalBookmarks(func() map[string]Progress {
				b, _ := storeSnapshot(a.Store)
				return b
			}()); total > maxBookmarksTotal {
				t.Fatalf("seed %d step %d: %d bookmarks total", seed, step, total)
			}
			switch st.View {
			case "read":
				if st.Chapter < 0 || st.Chapter >= len(book.Chapters) {
					t.Fatalf("seed %d step %d: chapter %d out of range", seed, step, st.Chapter)
				}
				ch := book.Chapters[st.Chapter]
				if st.Offset < 0 || st.Offset > ch.Runes() {
					t.Fatalf("seed %d step %d: offset %d out of range (%d)", seed, step, st.Offset, ch.Runes())
				}
				p, ok := a.Store.Get(bookID)
				if !ok || p.Chapter != st.Chapter || p.Offset != st.Offset {
					t.Fatalf("seed %d step %d: progress %+v %v != state %+v", seed, step, p, ok, st)
				}
				pages := Paginate(ch, measure())
				pi := PageOf(pages, st.Offset)
				if got, _ := pageOfFooter(t, view); got != pi+1 {
					t.Fatalf("seed %d step %d: page footer %d, want %d (offset %d)", seed, step, got, pi+1, st.Offset)
				}
				start := pages[pi].Start
				end := ch.Runes()
				if pi+1 < len(pages) {
					end = pages[pi+1].Start
				}
				if end <= start {
					end = start + 1
				}
				bookmarked := false
				for _, bm := range bms {
					if bm.Chapter == st.Chapter && bm.Offset >= start && bm.Offset < end {
						bookmarked = true
					}
				}
				wantTitle := zhHans.addBookmark
				if bookmarked {
					wantTitle = zhHans.removeBookmark
				}
				if got := buttonWithAction(view, "bm"); got == nil || got.Title != wantTitle {
					t.Fatalf("seed %d step %d: bookmark button %+v, want %q (bookmarked=%v)", seed, step, got, wantTitle, bookmarked)
				}
			case "toc":
				if st.Book != bookID {
					t.Fatalf("seed %d step %d: toc for book %q", seed, step, st.Book)
				}
				if len([]rune(st.Query)) > maxQueryRunes {
					t.Fatalf("seed %d step %d: toc query too long: %d", seed, step, len([]rune(st.Query)))
				}
				rowsB, _ := bookmarkRowsOf(view)
				sorted := append([]Bookmark(nil), bms...)
				sortBookmarks(sorted)
				if len(rowsB) != len(sorted) {
					t.Fatalf("seed %d step %d: %d bookmark rows, %d stored", seed, step, len(rowsB), len(sorted))
				}
				for i, bm := range sorted {
					if rowsB[i].Action == nil || rowsB[i].Action.ID != fmt.Sprintf("jump:%d:%d", bm.Chapter, bm.Offset) {
						t.Fatalf("seed %d step %d: bookmark row %d %+v, want %+v", seed, step, i, rowsB[i].Action, bm)
					}
				}
				var searchSec *wire.Section
				for i := range view.Sections {
					if view.Sections[i].Title == zhHans.searchTitle {
						searchSec = &view.Sections[i]
					}
				}
				if searchSec == nil {
					t.Fatalf("seed %d step %d: toc has no search section", seed, step)
				}
				var fieldVal string
				for _, c := range searchSec.Items {
					if c.Type == "field" {
						fieldVal = c.Value
					}
				}
				if fieldVal != st.Query {
					t.Fatalf("seed %d step %d: search field %q, state query %q", seed, step, fieldVal, st.Query)
				}
				if st.Query != "" {
					hits, _, serr := Search(book, st.Query)
					if serr != nil {
						t.Fatalf("seed %d step %d: toc query %q: %v", seed, step, st.Query, serr)
					}
					if got := searchRows(view); len(got) != len(hits) {
						t.Fatalf("seed %d step %d: %d search rows, want %d", seed, step, len(got), len(hits))
					}
					if searchSec.Footer == "" {
						t.Fatalf("seed %d step %d: toc query %q has no footer", seed, step, st.Query)
					}
				} else if searchSec.Footer != "" {
					t.Fatalf("seed %d step %d: empty query has footer %q", seed, step, searchSec.Footer)
				}
			}
			// memory and disk always agree
			memBooks, memPrefs := storeSnapshot(a.Store)
			diskBooks, diskPrefs, err := readStoreDisk(dataPath)
			if err != nil {
				t.Fatalf("seed %d step %d: read disk: %v", seed, step, err)
			}
			if !reflect.DeepEqual(memBooks, diskBooks) || !reflect.DeepEqual(memPrefs, diskPrefs) {
				t.Fatalf("seed %d step %d: memory %+v/%v != disk %+v/%v", seed, step, memBooks, memPrefs, diskBooks, diskPrefs)
			}
		}
		ensureRead := func() {
			t.Helper()
			if kind() != "read" {
				do("open:"+bookID, nil)
				if kind() != "read" {
					t.Fatalf("seed %d: open did not reach read: %s", seed, view.State)
				}
			}
		}
		ensureToc := func() {
			t.Helper()
			if kind() != "toc" {
				do("open:"+bookID, nil)
				do("toc", nil)
				if kind() != "toc" {
					t.Fatalf("seed %d: toc did not reach toc: %s", seed, view.State)
				}
			}
		}
		verify(-1)

		for step := 0; step < steps; step++ {
			op := rng.IntN(100)
			switch {
			case op < 10: // turn forward
				ensureRead()
				res := do("next", nil)
				if res.View == nil {
					if res.Toast == "" {
						t.Fatalf("seed %d step %d: next gave neither view nor toast", seed, step)
					}
					bump("nextEnd")
				} else {
					bump("next")
				}
			case op < 18: // turn back
				ensureRead()
				res := do("prev", nil)
				if res.View == nil {
					if res.Toast == "" {
						t.Fatalf("seed %d step %d: prev gave neither view nor toast", seed, step)
					}
					bump("prevEnd")
				} else {
					bump("prev")
				}
			case op < 26: // open the contents
				ensureToc()
				bump("toc")
			case op < 40: // search, sometimes jumping to a hit
				ensureToc()
				// occasionally send an empty or overlong query to check rejection
				roll := rng.IntN(100)
				var q string
				switch {
				case roll < 8:
					q = "   "
				case roll < 14:
					q = strings.Repeat("字", maxQueryRunes+1)
				default:
					q = queries[rng.IntN(len(queries))]
				}
				res := do("search", map[string]string{"q": q})
				cleaned, cerr := cleanQuery(q)
				if cerr != nil {
					if res.View != nil || res.Toast == "" {
						t.Fatalf("seed %d step %d: invalid query %q accepted: %+v", seed, step, q, res)
					}
					bump("searchRejected")
					break
				}
				if res.View == nil {
					t.Fatalf("seed %d step %d: search %q gave no view", seed, step, q)
				}
				if got := decodeState(view.State).Query; got != cleaned {
					t.Fatalf("seed %d step %d: state query %q, want %q", seed, step, got, cleaned)
				}
				rowsH := searchRows(view)
				bump("search")
				if len(rowsH) == 0 {
					bump("searchNoHit")
				} else {
					bump("searchHit")
					if rng.IntN(100) < 70 {
						row := rowsH[rng.IntN(len(rowsH))]
						c, o, ok := parsePlace(strings.TrimPrefix(row.Action.ID, "jump:"))
						if !ok {
							t.Fatalf("seed %d step %d: hit action %q", seed, step, row.Action.ID)
						}
						jres := do(row.Action.ID, nil)
						if jres.View == nil || kind() != "read" {
							t.Fatalf("seed %d step %d: hit jump gave %+v", seed, step, jres)
						}
						jst := decodeState(view.State)
						if jst.Chapter != c || jst.Offset != o {
							t.Fatalf("seed %d step %d: hit jump at %+v, want %d:%d", seed, step, jst, c, o)
						}
						if !strings.Contains(strings.ToLower(squash(pageText(view))), strings.ToLower(squash(cleaned))) {
							t.Fatalf("seed %d step %d: jumped page lacks %q: %q", seed, step, cleaned, clip(pageText(view), 60))
						}
						if p, ok := a.Store.Get(bookID); !ok || p.Chapter != c || p.Offset != o {
							t.Fatalf("seed %d step %d: progress after hit jump %+v %v", seed, step, p, ok)
						}
						bump("jumpHit")
					}
				}
			case op < 52: // toggle a bookmark on the current page
				ensureRead()
				before := len(a.Store.Bookmarks(bookID))
				res := do("bm", nil)
				after := len(a.Store.Bookmarks(bookID))
				switch res.Toast {
				case zhHans.bookmarkAdded:
					if after != before+1 {
						t.Fatalf("seed %d step %d: add bookmark count %d -> %d", seed, step, before, after)
					}
					bump("toggleAdd")
				case zhHans.bookmarkRemoved:
					if after >= before {
						t.Fatalf("seed %d step %d: remove bookmark count %d -> %d", seed, step, before, after)
					}
					bump("toggleRemove")
				case fmt.Sprintf(zhHans.bookmarkBookFull, maxBookmarksPerBook), fmt.Sprintf(zhHans.bookmarkAllFull, maxBookmarksTotal):
					if after != before {
						t.Fatalf("seed %d step %d: refused bookmark changed count", seed, step)
					}
					bump("toggleLimit")
				default:
					t.Fatalf("seed %d step %d: unexpected bookmark toast %q", seed, step, res.Toast)
				}
			case op < 60: // jump to a listed bookmark
				ensureToc()
				rowsB, _ := bookmarkRowsOf(view)
				if len(rowsB) == 0 {
					break
				}
				row := rowsB[rng.IntN(len(rowsB))]
				c, o, ok := parsePlace(strings.TrimPrefix(row.Action.ID, "jump:"))
				if !ok {
					t.Fatalf("seed %d step %d: bookmark action %q", seed, step, row.Action.ID)
				}
				res := do(row.Action.ID, nil)
				if res.View == nil || kind() != "read" {
					t.Fatalf("seed %d step %d: bookmark jump gave %+v", seed, step, res)
				}
				jst := decodeState(view.State)
				if jst.Chapter != c || jst.Offset != o {
					t.Fatalf("seed %d step %d: bookmark jump at %+v, want %d:%d", seed, step, jst, c, o)
				}
				ch := book.Chapters[c]
				rs := chapterRunes(ch)
				if o < 0 || o >= len(rs) {
					t.Fatalf("seed %d step %d: bookmark offset %d outside chapter (%d)", seed, step, o, len(rs))
				}
				pages := Paginate(ch, measure())
				pi := PageOf(pages, o)
				end := ch.Runes()
				if pi+1 < len(pages) {
					end = pages[pi+1].Start
				}
				probe := string(rs[o:min(end, o+6)])
				if !strings.Contains(squash(pageText(view)), squash(probe)) {
					t.Fatalf("seed %d step %d: bookmark page lacks %q: %q", seed, step, probe, clip(pageText(view), 60))
				}
				bump("jumpBookmark")
			case op < 68: // delete a listed bookmark
				ensureToc()
				_, dels := bookmarkRowsOf(view)
				if len(dels) == 0 {
					break
				}
				del := dels[rng.IntN(len(dels))]
				before := len(a.Store.Bookmarks(bookID))
				res := do(del.Action.ID, nil)
				if res.Toast != zhHans.bookmarkDeleted {
					t.Fatalf("seed %d step %d: delete toast %q", seed, step, res.Toast)
				}
				if got := len(a.Store.Bookmarks(bookID)); got != before-1 {
					t.Fatalf("seed %d step %d: delete count %d -> %d", seed, step, before, got)
				}
				bump("deleteBookmark")
			case op < 80: // change the page length
				ensureToc()
				action := "len:+"
				if rng.IntN(2) == 0 {
					action = "len:-"
				}
				res := do(action, nil)
				if res.View == nil {
					if res.Toast == "" {
						t.Fatalf("seed %d step %d: %s gave neither view nor toast", seed, step, action)
					}
					bump("lenBound")
				} else {
					if kind() != "toc" {
						t.Fatalf("seed %d step %d: %s gave %s", seed, step, action, kind())
					}
					bump("lenChange")
				}
			case op < 88: // switch layout
				before := decodeState(view.State)
				if panel {
					panel = false
					view = propRender(t, a, panel, view.State)
					bump("fullRender")
				} else {
					panel = true
					view = propRender(t, a, panel, view.State)
					bump("panelRender")
				}
				if kind() == "read" {
					st := decodeState(view.State)
					if p, ok := a.Store.Get(bookID); !ok || p.Chapter != st.Chapter || p.Offset != st.Offset {
						t.Fatalf("seed %d step %d: layout switch progress %+v != %+v", seed, step, p, st)
					}
					if before.View == "read" && (st.Chapter != before.Chapter || st.Offset != before.Offset) {
						t.Fatalf("seed %d step %d: layout switch moved the place from %+v to %+v", seed, step, before, st)
					}
				}
			case op < 94: // restart the program from progress.json
				prevState := view.State
				prevKind := kind()
				prevDecoded := decodeState(prevState)
				prevProgress, _ := a.Store.Get(bookID)
				a = makeApp()
				loaded, _ := storeSnapshot(a.Store)
				diskBooks, _, err := readStoreDisk(dataPath)
				if err != nil {
					t.Fatalf("seed %d step %d: restart read: %v", seed, step, err)
				}
				if !reflect.DeepEqual(loaded, diskBooks) {
					t.Fatalf("seed %d step %d: restart loaded %+v != disk %+v", seed, step, loaded, diskBooks)
				}
				view = propRender(t, a, panel, prevState)
				if prevKind == "read" {
					st := decodeState(view.State)
					if st.View != "read" || st.Chapter != prevProgress.Chapter || st.Offset != prevProgress.Offset {
						t.Fatalf("seed %d step %d: restart at %+v, left at %+v", seed, step, st, prevProgress)
					}
				}
				if prevKind == "read" || prevKind == "toc" {
					if got := decodeState(view.State).Query; got != prevDecoded.Query {
						t.Fatalf("seed %d step %d: restart lost query %q, want %q", seed, step, got, prevDecoded.Query)
					}
				}
				bump("restart")
			default: // shelf
				view = propRender(t, a, panel, "")
				bump("shelf")
				if kind() == "read" {
					bump("shelfResume")
				} else {
					bump("shelfListed")
				}
			}
			verify(step)
		}
	}

	required := []string{
		"next", "prev", "nextEnd", "prevEnd", "toc",
		"search", "searchHit", "searchNoHit", "searchRejected", "jumpHit",
		"toggleAdd", "toggleRemove", "jumpBookmark", "deleteBookmark",
		"lenChange", "lenBound", "panelRender", "fullRender", "restart", "shelf", "shelfResume", "shelfListed",
	}
	for _, name := range required {
		if counters[name] == 0 {
			t.Fatalf("anti-vacuity failure: transition %q had 0 hits (all: %v)", name, counters)
		}
	}
	if t.Failed() {
		t.Logf("counters: %v", counters)
	} else {
		t.Logf("state machine coverage over %d seeds x %d steps: %v", seeds, steps, counters)
	}
}

// sortBookmarks orders bookmarks as the contents page lists them: by chapter, then offset.
func sortBookmarks(bms []Bookmark) {
	for i := 1; i < len(bms); i++ {
		for j := i; j > 0; j-- {
			if bms[j-1].Chapter < bms[j].Chapter ||
				(bms[j-1].Chapter == bms[j].Chapter && bms[j-1].Offset <= bms[j].Offset) {
				break
			}
			bms[j-1], bms[j] = bms[j], bms[j-1]
		}
	}
}

// propRender renders state in the chosen layout and holds the view to the hub's check.
func propRender(t *testing.T, a *App, panel bool, state string) *wire.View {
	t.Helper()
	var v *wire.View
	var err error
	if panel {
		v, err = a.PanelRender(context.Background(), panelReq(state, ""))
	} else {
		v, err = a.Render(context.Background(), req(state, "", 15))
	}
	if err != nil || v == nil {
		t.Fatalf("render panel=%v state=%s: %v %v", panel, state, v, err)
	}
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := exttest.CheckView(raw, false); err != nil {
		t.Fatalf("view not drawable: %v\n%s", err, raw)
	}
	return v
}
