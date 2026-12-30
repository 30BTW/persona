package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// moreBitbucket holds total open pull requests and answers them in pages of 50 by start offset, the way
// Bitbucket Server does: every page but the last carries nextPageStart.
type moreBitbucket struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
	total int
}

func newMoreBitbucket(t *testing.T, total int) *moreBitbucket {
	f := &moreBitbucket{total: total}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.RequestURI())
		f.mu.Unlock()
		if r.URL.Path != "/projects/ENG/repos/reader/pull-requests" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		page := prPage{Limit: 50, Start: start}
		for n := start; n < start+50 && n < f.total; n++ {
			page.Values = append(page.Values, pullRequest{ID: int64(n + 1), Title: fmt.Sprintf("change-%d", n+1), State: "OPEN", Open: true})
		}
		page.Size = len(page.Values)
		if start+50 < f.total {
			next := start + 50
			page.NextPageStart = &next
		} else {
			page.IsLastPage = true
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *moreBitbucket) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func TestLoadMoreRetainsEarlierPullRequests(t *testing.T) {
	f := newMoreBitbucket(t, 51)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}
	st := pageState{Project: "ENG", Repo: "reader", Mode: "list"}
	v, err := a.page(t.Context(), r, st)
	if err != nil || len(v.Sections[0].Items) != 50 || v.Sections[0].More == nil {
		t.Fatalf("initial view: %+v, %v", v, err)
	}
	r.Action, r.State = "more", ext.EncodeState(st)
	result, err := a.action(t.Context(), r)
	if err != nil || result.View == nil {
		t.Fatalf("more action: %+v, %v", result, err)
	}
	items := result.View.Sections[0].Items
	if len(items) != 51 || items[0].Key != "pr-1" || items[len(items)-1].Key != "pr-51" {
		t.Fatalf("more did not retain the whole list: count=%d", len(items))
	}
	if result.View.Sections[0].More != nil {
		t.Fatal("the last page still offers more")
	}
	if err := wire.CheckView(result.View); err != nil {
		t.Fatal(err)
	}
	if paths := strings.Join(f.paths, "\n"); !strings.Contains(paths, "start=0") || !strings.Contains(paths, "start=50") {
		t.Fatalf("page requests: %s", paths)
	}
}

func TestLoadMoreStopsAtViewLimit(t *testing.T) {
	f := newMoreBitbucket(t, 1000)
	v, err := f.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{Project: "ENG", Repo: "reader", Mode: "list", Start: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 250 || v.Sections[0].More != nil {
		t.Fatalf("view cap: items=%d more=%+v", len(v.Sections[0].Items), v.Sections[0].More)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if paths := strings.Join(f.paths, "\n"); strings.Contains(paths, "start=250") {
		t.Fatalf("loaded past the cap: %s", paths)
	}
}

type scriptedPRServer struct {
	srv    *httptest.Server
	mu     sync.Mutex
	starts []int
	token  string
}

func newScriptedPRServer(t *testing.T, handler func(start int, w http.ResponseWriter)) *scriptedPRServer {
	t.Helper()
	s := &scriptedPRServer{token: testToken}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+s.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path != "/projects/ENG/repos/reader/pull-requests" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		s.mu.Lock()
		s.starts = append(s.starts, start)
		s.mu.Unlock()
		handler(start, w)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *scriptedPRServer) app() *app {
	return &app{client: newClient(s.srv.URL, testToken), receipts: newWriteStore("")}
}

func (s *scriptedPRServer) takeStarts() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]int(nil), s.starts...)
	s.starts = nil
	return out
}

func assertIntSlice(t *testing.T, got, want []int, label string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s = %v, want %v", label, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s = %v, want %v", label, got, want)
		}
	}
}

func moreApprovedPR(id int64, title string) pullRequest {
	pr := pullRequest{ID: id, Title: title, State: "OPEN", Open: true}
	pr.Reviewers = append(pr.Reviewers, struct {
		User     user   `json:"user"`
		Approved bool   `json:"approved"`
		Status   string `json:"status"`
	}{Approved: true, Status: "APPROVED"})
	return pr
}

func moreUIReq(action, state string) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, Action: action, State: state}}
}

func TestLoadMoreSkipsEmptyBoundariesForSparseCursors(t *testing.T) {
	next75, next125 := 75, 125
	pages := map[int]prPage{
		0:   {Values: []pullRequest{moreApprovedPR(1, "alpha one")}, Size: 1, Limit: 50, Start: 0, NextPageStart: &next75},
		75:  {Values: []pullRequest{moreApprovedPR(76, "alpha seventy-six")}, Size: 1, Limit: 50, Start: 75, NextPageStart: &next125},
		125: {Values: []pullRequest{moreApprovedPR(126, "alpha one-twenty-six")}, Size: 1, Limit: 50, Start: 125, IsLastPage: true},
	}
	s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
		p, ok := pages[start]
		if !ok {
			t.Errorf("unexpected start=%d", start)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(p)
	})
	a := s.app()
	req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	initState := pageState{Project: "ENG", Repo: "reader", Mode: "list", Query: "alpha", FocusFilter: "approved"}

	v, err := a.page(t.Context(), req, initState)
	if err != nil {
		t.Fatal(err)
	}
	assertIntSlice(t, s.takeStarts(), []int{0}, "initial starts")
	if v.Sections[0].More == nil {
		t.Fatal("initial view missing More")
	}
	if got := decodePageState(t, v.State); got.Start != 0 || got.Query != "alpha" || got.FocusFilter != "approved" {
		t.Fatalf("initial state = %+v", got)
	}

	// First Load more click skips empty boundary 50 and fetches 75 directly.
	req.Action, req.State = "more", v.State
	res, err := a.action(t.Context(), req)
	if err != nil || res.View == nil {
		t.Fatalf("first more: %+v, %v", res, err)
	}
	assertIntSlice(t, s.takeStarts(), []int{0, 75}, "first more starts")
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if len(res.View.Sections[0].Items) != 2 || res.View.Sections[0].Items[0].Key != "pr-1" || res.View.Sections[0].Items[1].Key != "pr-76" {
		t.Fatalf("first more items = %+v", res.View.Sections[0].Items)
	}
	if res.View.Sections[0].More == nil {
		t.Fatal("first more dropped More while cursor 125 remains")
	}
	st1 := decodePageState(t, res.View.State)
	if st1.Start != 100 || st1.Query != "alpha" || st1.FocusFilter != "approved" {
		t.Fatalf("state after first more = %+v", st1)
	}

	// Second Load more click fetches 125 and clears More.
	req.Action, req.State = "more", res.View.State
	res2, err := a.action(t.Context(), req)
	if err != nil || res2.View == nil {
		t.Fatalf("second more: %+v, %v", res2, err)
	}
	assertIntSlice(t, s.takeStarts(), []int{0, 75, 125}, "second more starts")
	if len(res2.View.Sections[0].Items) != 3 || res2.View.Sections[0].Items[2].Key != "pr-126" {
		t.Fatalf("second more items = %+v", res2.View.Sections[0].Items)
	}
	if res2.View.Sections[0].More != nil {
		t.Fatal("last page still offers More")
	}
	if st2 := decodePageState(t, res2.View.State); st2.Start != 150 || st2.Query != "alpha" || st2.FocusFilter != "approved" {
		t.Fatalf("state after second more = %+v", st2)
	}
}

func TestLoadMoreSkipsMultipleEmptyBoundaries(t *testing.T) {
	next175, next260 := 175, 260
	pages := map[int]prPage{
		0:   {Values: []pullRequest{{ID: 1, Title: "p0"}}, Start: 0, NextPageStart: &next175},
		175: {Values: []pullRequest{{ID: 176, Title: "p175"}}, Start: 175, NextPageStart: &next260},
		260: {Values: []pullRequest{{ID: 261, Title: "p260"}}, Start: 260, IsLastPage: true},
	}
	s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(pages[start])
	})
	a := s.app()
	req := moreUIReq("more", ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"}))
	res1, err := a.action(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	assertIntSlice(t, s.takeStarts(), []int{0, 175}, "first multi-gap more")
	if st := decodePageState(t, res1.View.State); st.Start != 200 {
		t.Fatalf("saved start = %d, want 200", st.Start)
	}
	if res1.View.Sections[0].More == nil {
		t.Fatal("expected More for cursor 260")
	}

	req.State = res1.View.State
	res2, err := a.action(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	assertIntSlice(t, s.takeStarts(), []int{0, 175, 260}, "second multi-gap more")
	if st := decodePageState(t, res2.View.State); st.Start != 300 {
		t.Fatalf("saved start = %d, want 300", st.Start)
	}
	if res2.View.Sections[0].More != nil {
		t.Fatal("unexpected More on last page")
	}
}

func TestLoadMorePreservesPopulatedBoundariesForShortAndMixedCursors(t *testing.T) {
	t.Run("short cursor populates boundary 50 before skipping empty boundary 100", func(t *testing.T) {
		next25, next125 := 25, 125
		pages := map[int]prPage{
			0:   {Values: []pullRequest{{ID: 1, Title: "p0"}}, Size: 1, Limit: 25, Start: 0, NextPageStart: &next25},
			25:  {Values: []pullRequest{{ID: 26, Title: "p25"}}, Size: 1, Limit: 25, Start: 25, NextPageStart: &next125},
			125: {Values: []pullRequest{{ID: 126, Title: "p125"}}, Size: 1, Limit: 25, Start: 125, IsLastPage: true},
		}
		s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(pages[start])
		})
		a := s.app()
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		v, err := a.page(t.Context(), req, pageState{Project: "ENG", Repo: "reader", Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0}, "initial")

		// Click 1 fetches 25 and stops at populated boundary 50 without jumping to 125.
		req.Action, req.State = "more", v.State
		res1, err := a.action(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0, 25}, "click 1")
		if len(res1.View.Sections[0].Items) != 2 || res1.View.Sections[0].More == nil {
			t.Fatalf("click 1 items=%d more=%+v", len(res1.View.Sections[0].Items), res1.View.Sections[0].More)
		}
		if st := decodePageState(t, res1.View.State); st.Start != 50 {
			t.Fatalf("click 1 saved start=%d, want 50", st.Start)
		}

		// Click 2 skips empty boundary 100 and fetches 125.
		req.Action, req.State = "more", res1.View.State
		res2, err := a.action(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0, 25, 125}, "click 2")
		if len(res2.View.Sections[0].Items) != 3 || res2.View.Sections[0].More != nil {
			t.Fatalf("click 2 items=%d more=%+v", len(res2.View.Sections[0].Items), res2.View.Sections[0].More)
		}
		if st := decodePageState(t, res2.View.State); st.Start != 150 {
			t.Fatalf("click 2 saved start=%d, want 150", st.Start)
		}
	})

	t.Run("sparse boundary 100 includes all cursors up to 100 and matches refresh replay", func(t *testing.T) {
		next75, next80, next125 := 75, 80, 125
		pages := map[int]prPage{
			0:   {Values: []pullRequest{{ID: 1, Title: "p0"}}, Start: 0, NextPageStart: &next75},
			75:  {Values: []pullRequest{{ID: 76, Title: "p75"}}, Start: 75, NextPageStart: &next80},
			80:  {Values: []pullRequest{{ID: 81, Title: "p80"}}, Start: 80, NextPageStart: &next125},
			125: {Values: []pullRequest{{ID: 126, Title: "p125"}}, Start: 125, IsLastPage: true},
		}
		s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(pages[start])
		})
		a := s.app()
		req := moreUIReq("more", ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"}))
		res, err := a.action(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0, 75, 80}, "more starts")
		if len(res.View.Sections[0].Items) != 3 || res.View.Sections[0].More == nil {
			t.Fatalf("items=%d more=%+v", len(res.View.Sections[0].Items), res.View.Sections[0].More)
		}
		// Refreshing with the saved state replays the exact same populated boundary.
		refreshed, err := a.render(t.Context(), moreUIReq("", res.View.State))
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0, 75, 80}, "refresh starts")
		if len(refreshed.Sections[0].Items) != 3 {
			t.Fatalf("refresh items=%d, want 3", len(refreshed.Sections[0].Items))
		}
	})
}

func TestLoadMoreRepeatedCappedAndFailedCursors(t *testing.T) {
	t.Run("repeated or backward sparse cursor fails closed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			next int
		}{
			{"stalled", 75},
			{"backward", 50},
		} {
			t.Run(tc.name, func(t *testing.T) {
				next75, bad := 75, tc.next
				s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
					w.Header().Set("Content-Type", "application/json")
					if start == 0 {
						_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: "p0"}}, Start: 0, NextPageStart: &next75})
						return
					}
					_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 2, Title: "p75"}}, Start: 75, NextPageStart: &bad})
				})
				req := moreUIReq("more", ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"}))
				if _, err := s.app().action(t.Context(), req); err == nil {
					t.Fatalf("expected non-advancing cursor error for %s", tc.name)
				}
				assertIntSlice(t, s.takeStarts(), []int{0, 75}, tc.name+" starts")
			})
		}
	})

	t.Run("duplicate PR IDs across sparse pages are deduplicated", func(t *testing.T) {
		next75 := 75
		s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			if start == 0 {
				_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: "one"}}, Start: 0, NextPageStart: &next75})
				return
			}
			_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: "one dup"}, {ID: 2, Title: "two"}}, Start: 75, IsLastPage: true})
		})
		req := moreUIReq("more", ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"}))
		res, err := s.app().action(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0, 75}, "dedup starts")
		if len(res.View.Sections[0].Items) != 2 || res.View.Sections[0].Items[0].Key != "pr-1" || res.View.Sections[0].Items[1].Key != "pr-2" {
			t.Fatalf("dedup items = %+v", res.View.Sections[0].Items)
		}
	})

	t.Run("capped cursor at maxViewStart loads and cursor past maxViewStart stops", func(t *testing.T) {
		nextAtCap, nextPastCap := maxViewStart, maxViewStart+1
		s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			switch start {
			case 0:
				_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: "p0"}}, Start: 0, NextPageStart: &nextAtCap})
			case maxViewStart:
				_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 2, Title: "p1000"}}, Start: maxViewStart, NextPageStart: &nextPastCap})
			default:
				t.Errorf("fetched past cap: start=%d", start)
				w.WriteHeader(http.StatusInternalServerError)
			}
		})
		a := s.app()
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
		v, err := a.page(t.Context(), req, pageState{Project: "ENG", Repo: "reader", Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if v.Sections[0].More == nil {
			t.Fatal("expected More when nextPageStart == maxViewStart")
		}
		assertIntSlice(t, s.takeStarts(), []int{0}, "initial cap")

		req.Action, req.State = "more", v.State
		res, err := a.action(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0, maxViewStart}, "more at cap")
		if len(res.View.Sections[0].Items) != 2 || res.View.Sections[0].More != nil {
			t.Fatalf("at cap items=%d more=%+v", len(res.View.Sections[0].Items), res.View.Sections[0].More)
		}
		if st := decodePageState(t, res.View.State); st.Start != maxViewStart {
			t.Fatalf("saved start=%d, want %d", st.Start, maxViewStart)
		}

		// Cursor strictly greater than maxViewStart is never offered or fetched.
		s2 := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			if start != 0 {
				t.Errorf("fetched cursor past maxViewStart: start=%d", start)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: "p0"}}, Start: 0, NextPageStart: &nextPastCap})
		})
		a2 := s2.app()
		v2, err := a2.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Project: "ENG", Repo: "reader", Mode: "list"})
		if err != nil {
			t.Fatal(err)
		}
		if v2.Sections[0].More != nil {
			t.Fatal("offered More when nextPageStart > maxViewStart")
		}
		s2.takeStarts()
		res2, err := a2.action(t.Context(), moreUIReq("more", v2.State))
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s2.takeStarts(), []int{0}, "past cap more")
		if res2.View.Sections[0].More != nil {
			t.Fatal("offered More past maxViewStart")
		}
	})

	t.Run("item limit and request limit stop sparse Load more", func(t *testing.T) {
		next75 := 75
		fullPage := make([]pullRequest, maxViewPullRequests)
		for i := range fullPage {
			fullPage[i] = pullRequest{ID: int64(i + 1), Title: fmt.Sprintf("pr-%d", i+1)}
		}
		s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			if start != 0 {
				t.Errorf("fetched start=%d after hitting maxViewPullRequests", start)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(prPage{Values: fullPage, Start: 0, NextPageStart: &next75})
		})
		res, err := s.app().action(t.Context(), moreUIReq("more", ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"})))
		if err != nil {
			t.Fatal(err)
		}
		assertIntSlice(t, s.takeStarts(), []int{0}, "item cap starts")
		if len(res.View.Sections[0].Items) != maxViewPullRequests || res.View.Sections[0].More != nil {
			t.Fatalf("item cap items=%d more=%+v", len(res.View.Sections[0].Items), res.View.Sections[0].More)
		}

		// Multi-click sparse sequence stops at maxListPages.
		sPages := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
			next := start + 75
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: int64(start + 1), Title: fmt.Sprintf("s-%d", start)}}, Start: start, NextPageStart: &next})
		})
		aPages := sPages.app()
		state := ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"})
		var lastView *wire.View
		for clicks := 0; clicks < maxListPages; clicks++ {
			res, err := aPages.action(t.Context(), moreUIReq("more", state))
			if err != nil {
				t.Fatalf("click %d failed: %v", clicks, err)
			}
			starts := sPages.takeStarts()
			if len(starts) > maxListPages {
				t.Fatalf("click %d fetched %d pages > maxListPages(%d)", clicks, len(starts), maxListPages)
			}
			lastView = res.View
			state = res.View.State
			if res.View.Sections[0].More == nil {
				break
			}
		}
		if lastView == nil || lastView.Sections[0].More != nil || len(lastView.Sections[0].Items) != maxListPages {
			t.Fatalf("page cap did not stop cleanly: items=%d more=%+v", len(lastView.Sections[0].Items), lastView.Sections[0].More)
		}
	})

	t.Run("failed request and authorization failure on sparse page propagate error", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			status    int
			wantState string
		}{
			{"server error", http.StatusInternalServerError, "error"},
			{"unauthorized", http.StatusUnauthorized, "not_signed_in"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				next75 := 75
				s := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
					if start == 0 {
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: "p0"}}, Start: 0, NextPageStart: &next75})
						return
					}
					w.WriteHeader(tc.status)
				})
				a := s.app()
				req := moreUIReq("more", ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list"}))
				res, err := a.action(t.Context(), req)
				if err == nil {
					t.Fatalf("expected error for %s, got %+v", tc.name, res)
				}
				assertIntSlice(t, s.takeStarts(), []int{0, 75}, tc.name+" starts")
				if st := a.status(); st["state"] != tc.wantState {
					t.Fatalf("status after %s = %+v, want %s", tc.name, st, tc.wantState)
				}
			})
		}
	})
}

func TestLoadMoreStateLimitAccountsForSkippedSparseBoundary(t *testing.T) {
	// Craft a list state where adding `,"s":50` (7 bytes) fits wire.StateMost,
	// while adding `,"s":100` (8 bytes) exceeds wire.StateMost by 1 byte.
	st := pageState{Project: "ENG", Repo: "reader", Mode: "list"}
	st.Query = strings.Repeat("a", wire.StateMost)
	excess := len(ext.EncodeState(st)) - (wire.StateMost - len(`,"s":50`))
	st.Query = strings.Repeat("a", len(st.Query)-excess)

	st50 := st
	st50.Start = 50
	st100 := st
	st100.Start = 100
	if len(ext.EncodeState(st50)) != wire.StateMost || len(ext.EncodeState(st100)) != wire.StateMost+1 {
		t.Fatalf("unexpected encoded lengths: s=50 -> %d, s=100 -> %d (limit %d)", len(ext.EncodeState(st50)), len(ext.EncodeState(st100)), wire.StateMost)
	}

	next50, next75 := 50, 75
	s50 := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: st.Query}}, Start: start, NextPageStart: &next50})
	})
	v50, err := s50.app().page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if v50.Sections[0].More == nil {
		t.Fatal("expected More when next boundary 50 fits StateMost")
	}

	s75 := newScriptedPRServer(t, func(start int, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		if start == 0 {
			_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 1, Title: st.Query}}, Start: 0, NextPageStart: &next75})
			return
		}
		_ = json.NewEncoder(w).Encode(prPage{Values: []pullRequest{{ID: 2, Title: st.Query}}, Start: 75, IsLastPage: true})
	})
	a75 := s75.app()
	v75, err := a75.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if v75.Sections[0].More != nil {
		t.Fatalf("offered More even though skipped sparse boundary 100 exceeds StateMost: %+v", v75.Sections[0].More)
	}
	// If Load more runs anyway at this boundary, boundStateForView keeps the view state within wire.StateMost.
	s75.takeStarts()
	moreState := st
	moreState.Start = 50
	boundedView, err := a75.pageWithPrevStart(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, moreState, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertIntSlice(t, s75.takeStarts(), []int{0, 75}, "bounded sparse more starts")
	if len(boundedView.State) > wire.StateMost {
		t.Fatalf("bounded more state length = %d > %d", len(boundedView.State), wire.StateMost)
	}
	if got := decodePageState(t, boundedView.State); got.Start != 100 || got.Query != "" {
		t.Fatalf("bounded more state = %+v, want Start=100 and Query trimmed", got)
	}
	if err := wire.CheckView(boundedView); err != nil {
		t.Fatal(err)
	}

	// Shrinking Query by 1 byte lets Start=100 fit and re-enables More.
	st.Query = st.Query[:len(st.Query)-1]
	s75.takeStarts()
	vFit, err := a75.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, st)
	if err != nil {
		t.Fatal(err)
	}
	if vFit.Sections[0].More == nil {
		t.Fatal("expected More once Start=100 fits StateMost")
	}

	// readState still rejects invalid start values and oversized states on Load more actions.
	for _, raw := range []string{
		ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list", Start: -1}),
		ext.EncodeState(pageState{Project: "ENG", Repo: "reader", Mode: "list", Start: maxViewStart + 1}),
		strings.Repeat("x", wire.StateMost+1),
	} {
		if _, err := a75.action(t.Context(), moreUIReq("more", raw)); err == nil {
			t.Fatalf("action(more) accepted invalid state len=%d", len(raw))
		}
	}
}
