package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func stateReq(locale string, st pageState) *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{
		Locale: locale, UIVersion: 6, State: ext.EncodeState(st),
	}}
}

func TestHardeningDraftPrefixLeavesRequestIDWithinLimit(t *testing.T) {
	if len(uiImportPrefix)+maxDraftIDLen != maxRequestIDLen {
		t.Fatalf("draft cap %d + prefix %d != request cap %d", maxDraftIDLen, len(uiImportPrefix), maxRequestIDLen)
	}
	if !validDraftID(repeatByte(maxDraftIDLen, 'd')) {
		t.Fatal("max-length draft rejected")
	}
	if validDraftID(repeatByte(maxDraftIDLen+1, 'd')) {
		t.Fatal("over-length draft accepted")
	}
}

func TestHardeningReadStateBoundsPageAndDraft(t *testing.T) {
	for _, st := range []pageState{
		{Page: maxViewPages + 1},
		{DraftID: repeatByte(maxDraftIDLen+11, 'd')},
	} {
		if _, err := readState(stateReq("en", st)); err == nil {
			t.Fatalf("accepted out-of-bounds state %+v", st)
		}
	}
	if _, err := readState(stateReq("en", pageState{Page: maxViewPages, DraftID: repeatByte(maxDraftIDLen, 'd')})); err != nil {
		t.Fatalf("boundary state rejected: %v", err)
	}
}

func TestHardeningMoreActionRejectsOverCapPage(t *testing.T) {
	f := newMoreMealie(t, 300)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "more",
		Values: map[string]string{"page": strconv.Itoa(maxViewPages + 1)},
		State:  ext.EncodeState(pageState{Page: maxViewPages}),
	}}
	if _, err := a.action(t.Context(), r); err == nil {
		t.Fatal("more action accepted a page over the hard cap")
	}
}

func TestHardeningListFooterDisclosesCap(t *testing.T) {
	f := newMoreMealie(t, 300)
	a := f.app()
	st := pageState{Page: maxViewPages}
	v, err := a.page(t.Context(), stateReq("en", st), st)
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].Footer == "" {
		t.Fatalf("expected truncation footer, got items=%d more=%v", len(v.Sections[0].Items), v.Sections[0].More)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func TestHardeningListZeroVisibleRowsFooterIsCountFree(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		_ = json.NewEncoder(w).Encode(recipePage{
			Items:      []recipe{{Name: "no slug row"}},
			Page:       page,
			PerPage:    30,
			Total:      300,
			TotalPages: 10,
		})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	st := pageState{Page: maxViewPages}
	v, err := a.page(t.Context(), stateReq("en", st), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) == 0 {
		t.Fatal("expected an empty placeholder component")
	}
	if v.Sections[0].Footer == "" {
		t.Fatal("expected a count-free truncation footer")
	}
	for _, c := range v.Sections[0].Items {
		if c.Type == wire.ComponentText && c.Text != "" {
			t.Fatalf("truncation notice leaked into items: %q", c.Text)
		}
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func repeatByte(n int, b byte) string {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return string(out)
}

func TestHardeningConfirmImportRequiresValidDraft(t *testing.T) {
	f := newFakeMealie(t)
	a := f.app()
	validState := pageState{
		Mode:    "review-import",
		DraftID: repeatByte(maxDraftIDLen, 'd'),
		URL:     "https://recipes.example.com/dinner",
	}
	r := &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "confirm-import", State: ext.EncodeState(validState),
	}}
	result, err := a.action(t.Context(), r)
	if err != nil {
		t.Fatalf("valid max-length draft rejected: %v", err)
	}
	if result == nil || result.Toast == "" {
		t.Fatalf("missing toast: %+v", result)
	}

	for _, draft := range []string{"", "../escape", "bad id", strings.Repeat("d", maxDraftIDLen+1)} {
		st := validState
		st.DraftID = draft
		bad := &ext.UIRequest{UIParams: wire.UIParams{
			Locale: "en", UIVersion: 6, Action: "confirm-import", State: ext.EncodeState(st),
		}}
		if _, err := a.action(t.Context(), bad); err == nil {
			t.Fatalf("confirm accepted invalid draft %q", draft)
		}
	}
}

func TestHardeningTruncationAtItemCapWithoutServerMorePages(t *testing.T) {
	// 260 recipes fit 9 pages; the view cap keeps 250 and the server reports no
	// tenth page, but the dropped rows still require a truncation footer.
	f := newMoreMealie(t, 260)
	a := f.app()
	st := pageState{Page: maxViewPages}
	v, err := a.page(t.Context(), stateReq("en", st), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 250 {
		t.Fatalf("items=%d, want 250", len(v.Sections[0].Items))
	}
	if v.Sections[0].Footer == "" || !strings.Contains(v.Sections[0].Footer, "250") {
		t.Fatalf("footer=%q should disclose 250 shown", v.Sections[0].Footer)
	}
	if v.Sections[0].More != nil {
		t.Fatal("no tenth page should be offered")
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}

	// Exactly 250 is the cap, not truncation: no footer and no More.
	exact := newMoreMealie(t, 250)
	ea := exact.app()
	v, err = ea.page(t.Context(), stateReq("en", st), st)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 250 {
		t.Fatalf("exact items=%d, want 250", len(v.Sections[0].Items))
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("exact cap reported truncation: %q", v.Sections[0].Footer)
	}
	if v.Sections[0].More != nil {
		t.Fatal("exact cap offered More")
	}
}

func TestHardeningEmptyPageStopsAndHidesMore(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page > 1 {
			_ = json.NewEncoder(w).Encode(recipePage{Items: []recipe{}, Page: page, TotalPages: 10, Total: 300})
			return
		}
		_ = json.NewEncoder(w).Encode(recipePage{Items: []recipe{{Name: "One", Slug: "one"}}, Page: 1, PerPage: 30, Total: 300, TotalPages: 10})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	st := pageState{Page: 3}
	v, err := a.page(t.Context(), stateReq("en", st), st)
	if err != nil {
		t.Fatal(err)
	}
	if v.Sections[0].More != nil {
		t.Fatal("empty page did not hide Load more")
	}
	if len(v.Sections[0].Items) != 1 {
		t.Fatalf("items=%d, want 1", len(v.Sections[0].Items))
	}
}
