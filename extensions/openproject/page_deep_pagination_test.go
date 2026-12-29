package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDeepPaginationStateRoundTripsThroughReadState(t *testing.T) {
	openprojectClearProxyEnv(t)
	if maxListNextPage < 7 {
		t.Fatalf("maxListNextPage = %d, deep page 6 next pointer 7 must be legal", maxListNextPage)
	}
	for offset := 0; offset <= 6; offset++ {
		next := offset + 1
		raw := ext.EncodeState(pageState{Offset: offset, Next: next, DueFilter: "overdue"})
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: raw}}); err != nil {
			t.Fatalf("legal deep pagination state offset=%d next=%d rejected: %v", offset, next, err)
		}
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Offset: 6, Next: 7})}}); err != nil {
		t.Fatalf("page 6 next 7 state rejected: %v", err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{Offset: 7, Next: maxListNextPage + 1})}}); err == nil {
		t.Fatalf("next pointer above legal bound %d was accepted", maxListNextPage)
	}

	pages := map[int][]workPackage{}
	for p := 1; p <= 10; p++ {
		batch := make([]workPackage, workPackagePageSize)
		for i := range batch {
			batch[i] = dueTestItem(int64((p-1)*workPackagePageSize+i+1), "Work package", "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
		}
		pages[p] = batch
	}
	f := newFocusOpenProject(t, pages)
	a := f.app(dueTestNow())

	// A deep state with Offset 6 and Next 7 renders, passes CheckView, and its
	// returned state round-trips through readState.
	deepState := ext.EncodeState(pageState{Offset: 6, Next: 7})
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", State: deepState}})
	if err != nil {
		t.Fatalf("render deep state: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("deep view CheckView: %v", err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}); err != nil {
		t.Fatalf("deep view state rejected by readState: %v", err)
	}
	if got := len(focusRowKeys(&v.Sections[0])); got != maxViewWorkPackages {
		t.Fatalf("deep view rows = %d, want %d", got, maxViewWorkPackages)
	}

	// Following the next pointer from page 6 through both the value action and
	// the older colon action id succeeds and leaves a readable state.
	more, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "more", State: deepState, Values: map[string]string{"offset": "7"}}})
	if err != nil || more.View == nil {
		t.Fatalf("more from deep state: %v %+v", err, more)
	}
	if err := wire.CheckView(more.View); err != nil {
		t.Fatalf("more deep view CheckView: %v", err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: more.View.State}}); err != nil {
		t.Fatalf("more deep state rejected by readState: %v", err)
	}
	oldMore, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3, TZ: "UTC", Action: "more:7", State: deepState}})
	if err != nil || oldMore.View == nil {
		t.Fatalf("old more from deep state: %v %+v", err, oldMore)
	}
	if err := wire.CheckView(oldMore.View); err != nil {
		t.Fatalf("old more deep view CheckView: %v", err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: oldMore.View.State}}); err != nil {
		t.Fatalf("old more deep state rejected by readState: %v", err)
	}

	// Any other action on the deep state (filter toggle, detail) must not be
	// locked out by readState.
	filtered, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: "due-filter", State: deepState, Values: map[string]string{"due": "overdue"}}})
	if err != nil || filtered.View == nil {
		t.Fatalf("filter on deep state: %v %+v", err, filtered)
	}
	if err := wire.CheckView(filtered.View); err != nil {
		t.Fatal(err)
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: filtered.View.State}}); err != nil {
		t.Fatalf("filtered deep state rejected by readState: %v", err)
	}

	// Short pages with next links can also be walked page by page and every
	// returned state must decode again.
	shortPages := map[int][]workPackage{}
	for p := 1; p <= 10; p++ {
		batch := make([]workPackage, 10)
		for i := range batch {
			id := int64((p-1)*10 + i + 1)
			batch[i] = dueTestItem(id, fmt.Sprintf("Short %d", id), "/api/v3/projects/7", "Reading", "New", dueTestDay(10))
		}
		shortPages[p] = batch
	}
	short := newFocusOpenProject(t, shortPages)
	short.next = map[int]bool{}
	for p := 1; p <= 10; p++ {
		short.next[p] = true
	}
	sa := short.app(dueTestNow())
	state := ext.EncodeState(pageState{})
	walked := 0
	for {
		view, err := sa.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", State: state}})
		if err != nil {
			t.Fatalf("short page %d render: %v", walked+1, err)
		}
		if err := wire.CheckView(view); err != nil {
			t.Fatalf("short page %d CheckView: %v", walked+1, err)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: view.State}}); err != nil {
			t.Fatalf("short page %d state rejected: %v", walked+1, err)
		}
		walked++
		moreAction := view.Sections[0].More
		if moreAction == nil {
			break
		}
		res, err := sa.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6, TZ: "UTC", Action: moreAction.Action.ID, State: view.State, Values: moreAction.Action.Values}})
		if err != nil || res.View == nil {
			t.Fatalf("short page %d more: %v %+v", walked, err, res)
		}
		if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}}); err != nil {
			t.Fatalf("short page %d more state rejected: %v", walked, err)
		}
		state = res.View.State
	}
	if walked != maxListPages {
		t.Fatalf("walked %d short pages, want %d", walked, maxListPages)
	}
	if _, err := json.Marshal(pageState{Offset: 6, Next: 7}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(deepState, `"o":6`) || !strings.Contains(deepState, `"g":7`) {
		t.Fatalf("deep state JSON = %q", deepState)
	}
	_ = time.UTC
}
