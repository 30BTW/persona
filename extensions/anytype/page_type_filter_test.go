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

type filteredAnytype struct {
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []string
	objects []knowledgeObject
}

func newFilteredAnytype(t *testing.T, objects []knowledgeObject) *filteredAnytype {
	f := &filteredAnytype{objects: objects}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.URL.RequestURI())
		objects := append([]knowledgeObject(nil), f.objects...)
		f.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/spaces" && r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(pageOf([]space{{ID: "space-1", Name: "Personal"}}, false))
			return
		}
		if r.URL.Path == "/v1/spaces/space-1/objects" && r.Method == http.MethodGet {
			offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
			if offset >= len(objects) {
				_ = json.NewEncoder(w).Encode(pageOf([]knowledgeObject{}, false))
				return
			}
			end := min(offset+50, len(objects))
			_ = json.NewEncoder(w).Encode(pageOf(objects[offset:end], end < len(objects)))
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/spaces/space-1/objects/") && r.Method == http.MethodGet {
			id := strings.TrimPrefix(r.URL.Path, "/v1/spaces/space-1/objects/")
			for _, item := range objects {
				if item.ID == id {
					_ = json.NewEncoder(w).Encode(objectAnswer{Object: item})
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *filteredAnytype) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), receipts: newWriteStore("")}
}

func uiReq(locale string, version int) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: version}}
}

func findSectionByTitle(v *wire.View, title string) *wire.Section {
	for i := range v.Sections {
		if v.Sections[i].Title == title {
			return &v.Sections[i]
		}
	}
	return nil
}

func findComponentIn(v *wire.View, match func(wire.Component) bool) *wire.Component {
	for i := range v.Sections {
		for j := range v.Sections[i].Items {
			if match(v.Sections[i].Items[j]) {
				return &v.Sections[i].Items[j]
			}
		}
	}
	return nil
}

func viewComponentCount(v *wire.View) int {
	n := 0
	for _, s := range v.Sections {
		n += len(s.Items)
	}
	return n
}

func decodeViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil {
		t.Fatalf("decode view state: %v", err)
	}
	return st
}

func TestListShowsBoundedPopularTypesAndFiltersRows(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "Page one", "page", "Page"),
		typedObject("obj-2", "Page two", "page", "Page"),
		typedObject("obj-3", "Note one", "note", "Note"),
		typedObject("obj-4", "Task one", "task", "Task"),
		typedObject("obj-5", "Idea one", "idea", "Idea"),
		typedObject("obj-6", "Extra one", "extra", "Extra"),
		typedObject("obj-7", "Secret one", "secret", "Page "+testToken),
		typedObject("obj-8", "Marker one", "marker", "[REDACTED] type"),
		typedObject("obj-9", "Long one", "long", strings.Repeat("長", 65)),
	}
	f := newFilteredAnytype(t, objects)
	a := f.app()
	r := uiReq("en", 6)
	st := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"}
	v, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	sec := findSectionByTitle(v, textsFor("en").typeFilter)
	if sec == nil {
		t.Fatalf("type filter section missing: %+v", v.Sections)
	}
	seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented && c.Name == "type" })
	if seg == nil {
		t.Fatalf("segmented type filter missing: %+v", sec.Items)
	}
	if len(seg.Choices) != 5 {
		t.Fatalf("choices = %+v", seg.Choices)
	}
	wantTitles := []string{textsFor("en").allTypes, "Page", "Extra", "Idea", "Note"}
	for i, choice := range seg.Choices {
		if choice.Title != wantTitles[i] {
			t.Fatalf("choice %d = %q, want %q", i, choice.Title, wantTitles[i])
		}
		if strings.Contains(choice.Title, testToken) || strings.Contains(choice.Title, "[REDACTED]") || strings.Contains(choice.Title, "長") {
			t.Fatalf("unsafe type entered control: %+v", choice)
		}
	}
	if strings.Contains(v.State, testToken) || strings.Contains(v.State, "[REDACTED]") || strings.Contains(v.State, "長") {
		t.Fatalf("unsafe type entered state: %s", v.State)
	}
	if got := len(v.Sections[0].Items); got != 9 {
		t.Fatalf("unfiltered rows = %d, want 9", got)
	}

	r2 := uiReq("en", 6)
	r2.Action = "type"
	r2.Values = map[string]string{"type": "Page"}
	r2.State = v.State
	res, err := a.action(t.Context(), r2)
	if err != nil || res.View == nil {
		t.Fatalf("type action: %v %+v", err, res)
	}
	if err := wire.CheckView(res.View); err != nil {
		t.Fatal(err)
	}
	if got := len(res.View.Sections[0].Items); got != 2 {
		t.Fatalf("filtered rows = %d, want 2", got)
	}
	if res.View.Sections[0].Title != fmt.Sprintf(textsFor("en").objects, 2) {
		t.Fatalf("filtered title = %q", res.View.Sections[0].Title)
	}
	active := findComponentIn(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentText && strings.Contains(c.Text, "Page") && strings.Contains(c.Text, "2")
	})
	if active == nil {
		t.Fatalf("active type text missing: %+v", res.View.Sections)
	}
	clear := findComponentIn(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == clearTypeFilterAction
	})
	if clear == nil {
		t.Fatalf("clear-type-filter button missing: %+v", res.View.Sections)
	}
	if decoded := decodeViewState(t, res.View); decoded.TypeFilter != "Page" {
		t.Fatalf("state filter = %q", decoded.TypeFilter)
	}

	r3 := uiReq("en", 6)
	r3.Action = clearTypeFilterAction
	r3.State = res.View.State
	cleared, err := a.action(t.Context(), r3)
	if err != nil || cleared.View == nil {
		t.Fatalf("clear-type-filter: %v %+v", err, cleared)
	}
	if got := len(cleared.View.Sections[0].Items); got != 9 {
		t.Fatalf("rows after clear = %d, want 9", got)
	}
	if decoded := decodeViewState(t, cleared.View); decoded.TypeFilter != "" {
		t.Fatalf("state filter after clear = %q", decoded.TypeFilter)
	}

	// Choosing the all-types sentinel clears the filter as well.
	rAll := uiReq("en", 6)
	rAll.Action = "type"
	rAll.Values = map[string]string{"type": typeAllValue}
	rAll.State = res.View.State
	allView, err := a.action(t.Context(), rAll)
	if err != nil || len(allView.View.Sections[0].Items) != 9 {
		t.Fatalf("all-types sentinel: %v %+v", err, allView)
	}

	// Old-app colon-suffixed action id works without Action.Values.
	rOld := uiReq("en", 3)
	rOld.Action = typeActionPrefix + "Note"
	rOld.State = v.State
	oldView, err := a.action(t.Context(), rOld)
	if err != nil || oldView.View == nil {
		t.Fatalf("colon action: %v %+v", err, oldView)
	}
	if got := len(oldView.View.Sections[0].Items); got != 1 {
		t.Fatalf("colon filtered rows = %d, want 1", got)
	}
	if decoded := decodeViewState(t, oldView.View); decoded.TypeFilter != "Note" {
		t.Fatalf("colon state filter = %q", decoded.TypeFilter)
	}

	// Unsafe or invalid filter values are refused by action and state.
	for _, bad := range []string{testToken, "[REDACTED]", "\u200b\u202e", strings.Repeat("x", maxTypeKeyRunes+1)} {
		rb := uiReq("en", 6)
		rb.Action = "type"
		rb.Values = map[string]string{"type": bad}
		rb.State = v.State
		if _, err := a.action(t.Context(), rb); err == nil {
			t.Errorf("action accepted unsafe type filter %q", bad)
		}
	}
	for _, bad := range []string{"[REDACTED]", " Note ", "No\u202ete", strings.Repeat("x", 65)} {
		encoded := ext.EncodeState(pageState{Mode: "objects", SpaceID: "space-1", TypeFilter: bad})
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: encoded}}); err == nil {
			t.Errorf("readState accepted invalid type filter %q", bad)
		}
	}
	secretState := pageState{Mode: "objects", SpaceID: "space-1", TypeFilter: testToken}
	if _, err := a.page(t.Context(), r, secretState); err == nil {
		t.Error("page accepted secret-bearing filter state")
	}
	secretAction := uiReq("en", 6)
	secretAction.Action = "type"
	secretAction.Values = map[string]string{"type": "Page"}
	secretAction.State = ext.EncodeState(secretState)
	if _, err := a.action(t.Context(), secretAction); err == nil {
		t.Error("action accepted secret-bearing filter state")
	}
	// Filter actions are rejected outside the objects list.
	detailState := ext.EncodeState(pageState{Mode: "detail", SpaceID: "space-1", ObjectID: "obj-1"})
	for _, action := range []string{"type", typeActionPrefix + "Page", clearTypeFilterAction} {
		rd := uiReq("en", 6)
		rd.Action = action
		rd.State = detailState
		rd.Values = map[string]string{"type": "Page"}
		if _, err := a.action(t.Context(), rd); err == nil {
			t.Errorf("%s action accepted in detail mode", action)
		}
	}
}

func TestListTypeFilterVersionsAndLongLabels(t *testing.T) {
	short := []knowledgeObject{
		typedObject("obj-1", "Page one", "page", "Page"),
		typedObject("obj-2", "Page two", "page", "Page"),
		typedObject("obj-3", "Note one", "note", "Note"),
	}
	longLabel := "A very long type label"
	long := []knowledgeObject{
		typedObject("obj-1", "Long one", "long", longLabel),
		typedObject("obj-2", "Long two", "long", longLabel),
		typedObject("obj-3", "Page one", "page", "Page"),
	}
	sf := newFilteredAnytype(t, short)
	sa := sf.app()
	lf := newFilteredAnytype(t, long)
	la := lf.app()
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		tx := textsFor(locale)
		for _, version := range []int{1, 2, 3, 4, 5, 6} {
			r := uiReq(locale, version)
			st := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"}
			v, err := sa.page(t.Context(), r, st)
			if err != nil {
				t.Fatalf("%s v%d: %v", locale, version, err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("%s v%d CheckView: %v", locale, version, err)
			}
			if viewComponentCount(v) > wire.ItemsMost {
				t.Fatalf("%s v%d components = %d", locale, version, viewComponentCount(v))
			}
			seg := findComponentIn(v, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented })
			if version == 1 {
				if seg != nil {
					t.Fatalf("%s v1 used segmented", locale)
				}
				btn := findComponentIn(v, func(c wire.Component) bool {
					return c.Type == wire.ComponentButton && c.Action != nil && strings.HasPrefix(c.Action.ID, typeActionPrefix)
				})
				if btn == nil || btn.Action.ID != typeActionPrefix+"Page" {
					t.Fatalf("%s v1 missing colon-suffixed type button: %+v", locale, v.Sections)
				}
			} else {
				if seg == nil || seg.Name != "type" || seg.Action == nil || seg.Action.ID != "type" {
					t.Fatalf("%s v%d missing segmented type filter: %+v", locale, version, v.Sections)
				}
				if seg.Choices[0].Title != tx.allTypes {
					t.Fatalf("%s v%d all-types title = %q", locale, version, seg.Choices[0].Title)
				}
			}

			// Long labels fall back to buttons at every version; before UI
			// version 4 the button action id carries the label after a colon.
			lv, err := la.page(t.Context(), r, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"})
			if err != nil {
				t.Fatalf("%s v%d long: %v", locale, version, err)
			}
			if err := wire.CheckView(lv); err != nil {
				t.Fatalf("%s v%d long CheckView: %v", locale, version, err)
			}
			if findComponentIn(lv, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("%s v%d long label used segmented", locale, version)
			}
			btn := findComponentIn(lv, func(c wire.Component) bool {
				return c.Type == wire.ComponentButton && c.Action != nil &&
					(c.Action.ID == typeActionPrefix+longLabel || c.Action.Values["type"] == longLabel)
			})
			if btn == nil {
				t.Fatalf("%s v%d long label button missing: %+v", locale, version, lv.Sections)
			}
			if version < 4 {
				if btn.Action.ID != typeActionPrefix+longLabel {
					t.Fatalf("%s v%d long button id = %q", locale, version, btn.Action.ID)
				}
			} else {
				if btn.Action.ID != "type" || btn.Action.Values["type"] != longLabel {
					t.Fatalf("%s v%d long button = %+v", locale, version, btn.Action)
				}
			}

			// An active long filter also falls back to buttons.
			activeView, err := la.page(t.Context(), r, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: longLabel})
			if err != nil {
				t.Fatalf("%s v%d active long: %v", locale, version, err)
			}
			if err := wire.CheckView(activeView); err != nil {
				t.Fatalf("%s v%d active long CheckView: %v", locale, version, err)
			}
			if findComponentIn(activeView, func(c wire.Component) bool { return c.Type == wire.ComponentSegmented }) != nil {
				t.Fatalf("%s v%d active long label used segmented", locale, version)
			}
			if len(activeView.Sections[0].Items) != 2 {
				t.Fatalf("%s v%d active long rows = %d", locale, version, len(activeView.Sections[0].Items))
			}
		}
	}
}

func TestListTypeFilterSurvivesDetailAndBack(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "Page one", "page", "Page"),
		typedObject("obj-2", "Page two", "page", "Page"),
		typedObject("obj-3", "Note one", "note", "Note"),
	}
	f := newFilteredAnytype(t, objects)
	a := f.app()
	r := uiReq("en", 6)
	st := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"}
	v, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	rt := uiReq("en", 6)
	rt.Action = "type"
	rt.Values = map[string]string{"type": "Page"}
	rt.State = v.State
	filtered, err := a.action(t.Context(), rt)
	if err != nil {
		t.Fatal(err)
	}
	row := findComponentIn(filtered.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentRow && c.Action != nil && c.Action.Values["id"] == "obj-1"
	})
	if row == nil {
		t.Fatalf("filtered row missing: %+v", filtered.View.Sections)
	}
	rd := uiReq("en", 6)
	rd.Action = "detail"
	rd.Values = row.Action.Values
	rd.State = filtered.View.State
	detail, err := a.action(t.Context(), rd)
	if err != nil || detail.View == nil {
		t.Fatalf("detail action: %v %+v", err, detail)
	}
	if err := wire.CheckView(detail.View); err != nil {
		t.Fatal(err)
	}
	if ds := decodeViewState(t, detail.View); ds.Mode != "detail" || ds.TypeFilter != "Page" {
		t.Fatalf("detail state lost filter: %+v", ds)
	}
	if detail.View.Title != "Page one" {
		t.Fatalf("detail title = %q", detail.View.Title)
	}

	rb := uiReq("en", 6)
	rb.Action = "back"
	rb.State = detail.View.State
	back, err := a.action(t.Context(), rb)
	if err != nil || back.View == nil {
		t.Fatalf("back action: %v %+v", err, back)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
	if bs := decodeViewState(t, back.View); bs.Mode != "objects" || bs.TypeFilter != "Page" {
		t.Fatalf("back state lost filter: %+v", bs)
	}
	if got := len(back.View.Sections[0].Items); got != 2 {
		t.Fatalf("rows after back = %d, want 2", got)
	}
	if findComponentIn(back.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == clearTypeFilterAction
	}) == nil {
		t.Fatal("back view lost the clear-type-filter control")
	}
}

func TestListTypeFilterOldButtonsWorkWithoutActionValues(t *testing.T) {
	longLabel := "A very long type label"
	objects := []knowledgeObject{
		typedObject("obj-1", "Long one", "long", longLabel),
		typedObject("obj-2", "Page one", "page", "Page"),
	}
	f := newFilteredAnytype(t, objects)
	a := f.app()
	v, err := a.page(t.Context(), uiReq("en", 3), pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"})
	if err != nil {
		t.Fatal(err)
	}
	btn := findComponentIn(v, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == typeActionPrefix+longLabel
	})
	if btn == nil {
		t.Fatalf("old-UI long-label button missing: %+v", v.Sections)
	}
	r := uiReq("en", 3)
	r.Action = btn.Action.ID
	r.State = v.State
	res, err := a.action(t.Context(), r)
	if err != nil || res.View == nil {
		t.Fatalf("old-UI button action without values: %v %+v", err, res)
	}
	if got := len(res.View.Sections[0].Items); got != 1 || res.View.Sections[0].Items[0].Title != "Long one" {
		t.Fatalf("old-UI filtered rows = %+v", res.View.Sections[0].Items)
	}
	clear := findComponentIn(res.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == clearTypeFilterAction
	})
	if clear == nil {
		t.Fatal("old-UI clear-type-filter button missing")
	}
	rc := uiReq("en", 3)
	rc.Action = clear.Action.ID
	rc.State = res.View.State
	cleared, err := a.action(t.Context(), rc)
	if err != nil || len(cleared.View.Sections[0].Items) != 2 {
		t.Fatalf("old-UI clear action: %v %+v", err, cleared)
	}
}

func TestListTypeFilterMoreRequiresFittingNextState(t *testing.T) {
	var objects []knowledgeObject
	for i := 0; i < 51; i++ {
		objects = append(objects, typedObject(fmt.Sprintf("obj-%02d", i+1), fmt.Sprintf("Page %d", i+1), "page", "Page"))
	}
	f := newFilteredAnytype(t, objects)
	a := f.app()
	r := uiReq("en", 6)
	normal := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "Page"}
	v, err := a.page(t.Context(), r, normal)
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More == nil {
		t.Fatal("normal state must offer More")
	}

	// Size a state that fits on its own but whose next pagination state (with
	// the full type filter and offset) exceeds the wire state limit.
	st := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "Page"}
	base := len(ext.EncodeState(st))
	n := wire.StateMost - base - 32
	for {
		st.Body = strings.Repeat("x", n)
		if len(ext.EncodeState(st)) <= wire.StateMost {
			next := st
			next.Offset = 50
			if len(ext.EncodeState(next)) > wire.StateMost {
				break
			}
		}
		n++
		if n > maxBodyChars {
			t.Fatalf("could not size a next-state overflow: base=%d", base)
		}
	}
	if len(ext.EncodeState(st)) > wire.StateMost {
		t.Fatal("test state itself exceeds the wire limit")
	}
	huge, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatalf("huge state page: %v", err)
	}
	if err := wire.CheckView(huge); err != nil {
		t.Fatalf("huge state CheckView: %v", err)
	}
	if huge.Sections[0].More != nil {
		t.Fatal("More was attached even though the next state exceeds StateMost")
	}
	if len(huge.State) > wire.StateMost {
		t.Fatalf("view state is %d bytes", len(huge.State))
	}
}

func TestListTypeFilterFooterHonestTruncationAndSparseMatch(t *testing.T) {
	tx := textsFor("en")
	r := uiReq("en", 6)

	// Underlying loaded list truncated at 250 while the server still has more.
	var many []knowledgeObject
	for i := 0; i < 300; i++ {
		many = append(many, typedObject(fmt.Sprintf("obj-%03d", i+1), fmt.Sprintf("Page %d", i+1), "page", "Page"))
	}
	f := newFilteredAnytype(t, many)
	a := f.app()
	truncatedState := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", Offset: 200}
	v, err := a.page(t.Context(), r, truncatedState)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("truncated list must not offer More")
	}
	if want := fmt.Sprintf(tx.listTruncated, maxViewObjects); v.Sections[0].Footer != want {
		t.Fatalf("truncation footer = %q, want %q", v.Sections[0].Footer, want)
	}
	truncatedState.TypeFilter = "Page"
	filtered, err := a.page(t.Context(), r, truncatedState)
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Sections[0].Footer != fmt.Sprintf(tx.listTruncated, maxViewObjects) {
		t.Fatalf("filtered truncation footer = %q", filtered.Sections[0].Footer)
	}
	truncatedState.TypeFilter = "Note"
	none, err := a.page(t.Context(), r, truncatedState)
	if err != nil {
		t.Fatal(err)
	}
	if none.Sections[0].Footer != tx.listTruncatedEmpty {
		t.Fatalf("truncated empty-filter footer = %q", none.Sections[0].Footer)
	}
	if len(none.Sections[0].Items) != 1 || none.Sections[0].Items[0].Type != wire.ComponentEmpty || none.Sections[0].Items[0].Title != tx.noTypeObjects {
		t.Fatalf("truncated empty-filter state = %+v", none.Sections[0].Items)
	}

	// A sparse filter with zero matches and unscanned pages reports that
	// honestly instead of claiming truncation.
	sparse := make([]knowledgeObject, 0, 51)
	for i := 0; i < 50; i++ {
		sparse = append(sparse, typedObject(fmt.Sprintf("obj-%02d", i+1), fmt.Sprintf("Page %d", i+1), "page", "Page"))
	}
	sparse = append(sparse, typedObject("obj-51", "Note one", "note", "Note"))
	sf := newFilteredAnytype(t, sparse)
	sa := sf.app()
	sv, err := sa.page(t.Context(), r, pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal", TypeFilter: "Note"})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(sv); err != nil {
		t.Fatal(err)
	}
	if sv.Sections[0].More == nil {
		t.Fatal("sparse filter with unscanned pages must keep More")
	}
	if sv.Sections[0].Footer != tx.noTypeObjectsMore {
		t.Fatalf("sparse footer = %q, want %q", sv.Sections[0].Footer, tx.noTypeObjectsMore)
	}
	if strings.Contains(sv.Sections[0].Footer, "first") {
		t.Fatalf("sparse footer misreports truncation: %q", sv.Sections[0].Footer)
	}
	if len(sv.Sections[0].Items) != 1 || sv.Sections[0].Items[0].Type != wire.ComponentEmpty || sv.Sections[0].Items[0].Title != tx.noTypeObjects {
		t.Fatalf("sparse empty state = %+v", sv.Sections[0].Items)
	}
	rm := uiReq("en", 6)
	rm.Action = "more"
	rm.State = sv.State
	more, err := sa.action(t.Context(), rm)
	if err != nil || more.View == nil {
		t.Fatalf("more after sparse: %v %+v", err, more)
	}
	if len(more.View.Sections[0].Items) != 1 || more.View.Sections[0].Items[0].Title != "Note one" {
		t.Fatalf("after more rows = %+v", more.View.Sections[0].Items)
	}
	if more.View.Sections[0].Footer != "" {
		t.Fatalf("filtered narrow result misreported footer: %q", more.View.Sections[0].Footer)
	}
	if more.View.Sections[0].More != nil {
		t.Fatal("exhausted list still offers More")
	}
}

func TestListTypeFilterConcurrentRenderAndActionsRaceFree(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "Page one", "page", "Page"),
		typedObject("obj-2", "Note one", "note", "Note"),
	}
	f := newFilteredAnytype(t, objects)
	a := f.app()
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				st := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"}
				if (g+i)%2 == 1 {
					st.TypeFilter = "Page"
				}
				if _, err := a.page(t.Context(), uiReq("en", 6), st); err != nil {
					errCh <- err
					return
				}
				r := uiReq("en", 6)
				r.Action = "type"
				r.Values = map[string]string{"type": "Note"}
				r.State = ext.EncodeState(st)
				if _, err := a.action(t.Context(), r); err != nil {
					errCh <- err
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

func TestUIVersionThresholdsMatchProtocol(t *testing.T) {
	if minSegmentedUIVersion != 2 || minActionValuesUIVersion != 4 || minCodeUIVersion != 4 {
		t.Fatalf("UI version thresholds = segmented %d, action values %d, code %d; want 2, 4, 4",
			minSegmentedUIVersion, minActionValuesUIVersion, minCodeUIVersion)
	}
}

func TestListTypeFilterSurvivesCreateAndBack(t *testing.T) {
	objects := []knowledgeObject{
		typedObject("obj-1", "Page one", "page", "Page"),
		typedObject("obj-2", "Page two", "page", "Page"),
		typedObject("obj-3", "Note one", "note", "Note"),
	}
	f := newFilteredAnytype(t, objects)
	a := f.app()
	r := uiReq("en", 6)
	st := pageState{Mode: "objects", SpaceID: "space-1", SpaceName: "Personal"}
	v, err := a.page(t.Context(), r, st)
	if err != nil {
		t.Fatal(err)
	}
	rt := uiReq("en", 6)
	rt.Action = "type"
	rt.Values = map[string]string{"type": "Page"}
	rt.State = v.State
	filtered, err := a.action(t.Context(), rt)
	if err != nil {
		t.Fatal(err)
	}
	createBtn := findComponentIn(filtered.View, func(c wire.Component) bool {
		return c.Type == wire.ComponentButton && c.Action != nil && c.Action.ID == "create"
	})
	if createBtn == nil || createBtn.Action.Push == nil {
		t.Fatalf("create button missing: %+v", filtered.View.Sections)
	}
	var pushed pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: createBtn.Action.Push.State}}).DecodeState(&pushed); err != nil {
		t.Fatalf("decode create push state: %v", err)
	}
	if pushed.Mode != "create" || pushed.TypeFilter != "Page" {
		t.Fatalf("create push state lost filter: %+v", pushed)
	}
	createView, err := a.page(t.Context(), r, pushed)
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(createView); err != nil {
		t.Fatal(err)
	}
	rb := uiReq("en", 6)
	rb.Action = "back"
	rb.State = ext.EncodeState(pushed)
	back, err := a.action(t.Context(), rb)
	if err != nil || back.View == nil {
		t.Fatalf("back from create: %v %+v", err, back)
	}
	if err := wire.CheckView(back.View); err != nil {
		t.Fatal(err)
	}
	if bs := decodeViewState(t, back.View); bs.Mode != "objects" || bs.TypeFilter != "Page" {
		t.Fatalf("back from create lost filter: %+v", bs)
	}
	if len(back.View.Sections[0].Items) != 2 {
		t.Fatalf("back from create rows = %d, want 2", len(back.View.Sections[0].Items))
	}

	// The older UI path sends the create action directly with the objects state.
	rc := uiReq("en", 1)
	rc.Action = "create"
	rc.State = filtered.View.State
	created, err := a.action(t.Context(), rc)
	if err != nil || created.View == nil {
		t.Fatalf("create action: %v %+v", err, created)
	}
	if cs := decodeViewState(t, created.View); cs.Mode != "create" || cs.TypeFilter != "Page" {
		t.Fatalf("create action state lost filter: %+v", cs)
	}
	// Reviewing and returning to the form keeps the filter as well.
	rr := uiReq("en", 6)
	rr.Action = "review-create"
	rr.Values = map[string]string{"type_key": "page", "name": "Draft", "body": "Body"}
	rr.State = created.View.State
	reviewed, err := a.action(t.Context(), rr)
	if err != nil || reviewed.View == nil {
		t.Fatalf("review-create: %v %+v", err, reviewed)
	}
	if err := wire.CheckView(reviewed.View); err != nil {
		t.Fatal(err)
	}
	if rs := decodeViewState(t, reviewed.View); rs.TypeFilter != "Page" {
		t.Fatalf("review state lost filter: %+v", rs)
	}
	rback := uiReq("en", 6)
	rback.Action = "create"
	rback.State = reviewed.View.State
	backToCreate, err := a.action(t.Context(), rback)
	if err != nil || backToCreate.View == nil {
		t.Fatalf("back to create form: %v %+v", err, backToCreate)
	}
	if bs := decodeViewState(t, backToCreate.View); bs.Mode != "create" || bs.TypeFilter != "Page" {
		t.Fatalf("create form lost filter: %+v", bs)
	}
}
