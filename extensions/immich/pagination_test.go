package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func testLocales() []string { return []string{"en", "zh-Hans", "ja"} }

func TestRecordCapFooterIsInSectionFooterAndNotItems(t *testing.T) {
	for _, locale := range testLocales() {
		f := newMoreImmich(t, 500)
		a := f.app()
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}
		v, err := a.page(t.Context(), r, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 20 && v.Sections[0].More != nil; i++ {
			v = loadMore(t, a, v)
		}
		sec := v.Sections[0]
		if sec.More != nil {
			t.Fatalf("%s: More still offered at record cap", locale)
		}
		if !strings.Contains(sec.Footer, "250") {
			t.Fatalf("%s: footer %q missing the shown count", locale, sec.Footer)
		}
		for _, item := range sec.Items {
			if item.Type == wire.ComponentEmpty {
				t.Fatalf("%s: cap list must keep its item rows, found empty component", locale)
			}
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: CheckView: %v", locale, err)
		}
	}
}

func TestPageCapHidesMoreAndShowsFooter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		cursor, _ := in["cursor"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(cursor, "c"))
		w.Header().Set("Content-Type", "application/json")
		var out searchResponse
		out.Assets.Items = []asset{{ID: moreAssetID(n + 1), OriginalFileName: fmt.Sprintf("p%d.jpg", n+1), Type: "IMAGE"}}
		next := fmt.Sprintf("c%d", n+1)
		out.Assets.NextCursor = &next
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	for _, locale := range testLocales() {
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		r := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}
		v, err := a.page(context.Background(), r, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 20 && v.Sections[0].More != nil; i++ {
			v = loadMore(t, a, v)
		}
		sec := v.Sections[0]
		if sec.More != nil {
			t.Fatalf("%s: More offered past the page hard cap", locale)
		}
		if sec.Footer == "" {
			t.Fatalf("%s: expected a page-limit footer", locale)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: CheckView: %v", locale, err)
		}
	}
}

func TestAllFilteredAtCapUsesNoCountFooter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		cursor, _ := in["cursor"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(cursor, "c"))
		w.Header().Set("Content-Type", "application/json")
		var out searchResponse
		for i := 0; i < 40; i++ {
			item := sampleAsset()
			item.ID = moreAssetID(n*40 + i + 1)
			item.IsTrashed = true
			out.Assets.Items = append(out.Assets.Items, item)
		}
		next := fmt.Sprintf("c%d", n+1)
		out.Assets.NextCursor = &next
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	pages := make([]string, 6)
	for i := range pages {
		pages[i] = fmt.Sprintf("c%d", i+1)
	}

	for _, locale := range testLocales() {
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		st := pageState{View: "favorites", Pages: pages}
		v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, st)
		if err != nil {
			t.Fatal(err)
		}
		sec := v.Sections[0]
		if len(sec.Items) != 1 || sec.Items[0].Type != wire.ComponentEmpty {
			t.Fatalf("%s: expected exactly one empty component, got %+v", locale, sec.Items)
		}
		want := textsFor(locale).truncatedEmpty
		if sec.Footer != clipText(want, 1800) {
			t.Fatalf("%s: footer = %q, want no-count notice %q", locale, sec.Footer, want)
		}
		if strings.Contains(sec.Footer, "250") || strings.Contains(sec.Footer, "0") {
			t.Fatalf("%s: no-count footer must not state a count: %q", locale, sec.Footer)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: CheckView: %v", locale, err)
		}
	}
}

func TestMoreRejectsStateBeyondHardPageCap(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	pages := make([]string, maxViewPages-1)
	for i := range pages {
		pages[i] = fmt.Sprintf("c%d", i)
	}
	st := pageState{View: "favorites", Cursor: "c9", Pages: pages}
	req := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, State: ext.EncodeState(st), Action: "more",
		Values: map[string]string{"cursor": cursorToken("c9")},
	}}
	if _, err := a.action(context.Background(), req); err == nil {
		t.Fatal("accepted another page beyond the hard cap")
	}
}

func TestDraftIDMustFitUIPrefixBudget(t *testing.T) {
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{DraftID: strings.Repeat("d", maxDraftIDLen+1)})}}); err == nil {
		t.Fatal("readState accepted a draft id that makes the UI request id exceed 128 bytes")
	}
	if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: ext.EncodeState(pageState{DraftID: strings.Repeat("d", maxDraftIDLen)})}}); err != nil {
		t.Fatalf("draft at budget rejected: %v", err)
	}
}

func TestFilterChoicesWithinLimitAndPreserveCurrentValue(t *testing.T) {
	f := newFakeImmich(t)
	a := f.app()
	v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{View: "smart"})
	if err != nil {
		t.Fatal(err)
	}
	if v.Filter == nil || len(v.Filter.Choices) == 0 || len(v.Filter.Choices) > 50 {
		t.Fatalf("filter choices invalid: %+v", v.Filter)
	}
	found := false
	for _, c := range v.Filter.Choices {
		if c.Value == v.Filter.Value {
			found = true
		}
	}
	if !found {
		t.Fatalf("current value %q missing from choices", v.Filter.Value)
	}
}

// TestExactlyRecordCapWithoutCursorDoesNotReportTruncation covers the case where
// the server returned exactly maxViewRecords items and no next cursor: nothing
// was dropped, so no truncation footer may be shown.
func TestExactlyRecordCapWithoutCursorDoesNotReportTruncation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var out searchResponse
		for i := 0; i < maxViewRecords; i++ {
			out.Assets.Items = append(out.Assets.Items, asset{
				ID: moreAssetID(i + 1), OriginalFileName: fmt.Sprintf("p%d.jpg", i), Type: "IMAGE",
			})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	for _, locale := range testLocales() {
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].Footer != "" {
			t.Fatalf("%s: false truncation footer %q for exactly %d items with no cursor", locale, v.Sections[0].Footer, maxViewRecords)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("%s: More offered without a next cursor", locale)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: CheckView: %v", locale, err)
		}
	}
}

// TestExactlyPageCapWithoutCursorDoesNotReportPageLimit covers exactly
// maxViewPages fetched with no further cursor: the page cap did not drop
// anything, so no page-limit footer may be shown.
func TestExactlyPageCapWithoutCursorDoesNotReportPageLimit(t *testing.T) {
	pages := make([]string, maxViewPages-1)
	for i := range pages {
		pages[i] = fmt.Sprintf("c%d", i+1)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		cursor, _ := in["cursor"].(string)
		n, _ := strconv.Atoi(strings.TrimPrefix(cursor, "c"))
		w.Header().Set("Content-Type", "application/json")
		var out searchResponse
		out.Assets.Items = []asset{{ID: moreAssetID(n + 1), OriginalFileName: fmt.Sprintf("p%d.jpg", n+1), Type: "IMAGE"}}
		if cursor != "c9" {
			next := fmt.Sprintf("c%d", n+1)
			out.Assets.NextCursor = &next
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	defer srv.Close()

	for _, locale := range testLocales() {
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		st := pageState{View: "favorites", Pages: pages}
		v, err := a.page(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, st)
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].Footer != "" {
			t.Fatalf("%s: false page-limit footer %q with no next cursor", locale, v.Sections[0].Footer)
		}
		if v.Sections[0].More != nil {
			t.Fatalf("%s: More offered without a next cursor", locale)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: CheckView: %v", locale, err)
		}
	}
}
