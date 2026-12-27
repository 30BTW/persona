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

func TestLongHanHighlightAndDetailViewBounds(t *testing.T) {
	t.Run("han_3500_create_and_update_note", func(t *testing.T) {
		f := newFakeLibrary(t)
		a := f.app()
		passage := strings.Repeat("文", 3500)
		note := strings.Repeat("注", 3500)

		review, err := a.action(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Locale:    "zh-Hans",
				UIVersion: 6,
				State:     ext.EncodeState(pageState{Mode: "create", DraftID: "draft-create"}),
				Action:    "review-create",
				Values: map[string]string{
					"text":  passage,
					"title": "Reading context",
				},
			},
		})
		if err != nil {
			t.Fatalf("review-create: %v", err)
		}
		if err := wire.CheckView(review.View); err != nil {
			t.Fatalf("review-create CheckView: %v", err)
		}
		confirm, err := a.action(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Locale:    "zh-Hans",
				UIVersion: 6,
				State:     review.View.State,
				Action:    "confirm-create",
			},
		})
		if err != nil || !confirm.Pop {
			t.Fatalf("confirm-create: %v %+v", err, confirm)
		}

		reviewNote, err := a.action(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Locale:    "zh-Hans",
				UIVersion: 6,
				State:     ext.EncodeState(pageState{Mode: "edit-note", HighlightID: 42, DraftID: "draft-note"}),
				Action:    "review-note",
				Values:    map[string]string{"note": note},
			},
		})
		if err != nil {
			t.Fatalf("review-note: %v", err)
		}
		if err := wire.CheckView(reviewNote.View); err != nil {
			t.Fatalf("review-note CheckView: %v", err)
		}
		confirmNote, err := a.action(t.Context(), &ext.UIRequest{
			UIParams: wire.UIParams{
				Locale:    "zh-Hans",
				UIVersion: 6,
				State:     reviewNote.View.State,
				Action:    "confirm-note",
			},
		})
		if err != nil || !confirmNote.Pop {
			t.Fatalf("confirm-note: %v %+v", err, confirmNote)
		}
	})

	t.Run("han_8191_note_detail_push_state", func(t *testing.T) {
		item := sampleHighlight()
		item.Note = strings.Repeat("注", 8191)
		v := detailView(
			&ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}},
			pageState{Mode: "detail", HighlightID: 42, DraftID: "draft-1"},
			item,
		)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
	})

	t.Run("multiline_text_and_note_detail", func(t *testing.T) {
		item := sampleHighlight()
		item.Text = strings.Repeat("passage line\n", 200)
		item.Note = strings.Repeat("note line\n", 200)
		v := detailView(
			&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
			pageState{Mode: "detail", HighlightID: 42, DraftID: "draft-1"},
			item,
		)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
	})

	t.Run("ascii_short_control", func(t *testing.T) {
		v := detailView(
			&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
			pageState{Mode: "detail", HighlightID: 42, DraftID: "draft-1"},
			sampleHighlight(),
		)
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("CheckView: %v", err)
		}
	})
}

func TestMoreButtonHiddenAtPageCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
		next := "https://readwise.io/api/v2/highlights/?page=" + strconv.Itoa(pageNum+1)
		_ = json.NewEncoder(w).Encode(page[highlight]{
			Results: []highlight{{ID: 42, Text: "Keep context", BookID: 7}},
			Next:    next,
		})
	}))
	t.Cleanup(srv.Close)

	wantNotice := map[string]string{
		"en":      "Only the first 100 pages are available.",
		"zh-Hans": "仅可查看前 100 页。",
		"ja":      "最初の 100 ページのみ表示できます。",
	}
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}},
			pageState{Mode: "highlights", BookID: 7, Page: maxPage})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		for i, section := range v.Sections {
			if section.More != nil {
				t.Fatalf("%s: More button rendered at page cap in section %d", locale, i)
			}
		}
		if !strings.Contains(readwiseViewText(v), wantNotice[locale]) {
			t.Fatalf("%s: page-limit notice %q missing in:\n%s", locale, wantNotice[locale], readwiseViewText(v))
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s CheckView: %v", locale, err)
		}
	}

	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "highlights", BookID: 7, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	hasMore := false
	for _, section := range v.Sections {
		if section.More != nil {
			hasMore = true
		}
	}
	if !hasMore {
		t.Fatal("More button disappeared below the page cap")
	}

	if _, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Action: "more", State: `{"m":"highlights","b":7,"p":` + strconv.Itoa(maxPage) + `}`,
	}}); err == nil {
		t.Fatal("more action at the cap was accepted")
	}
}

func TestEmptyListCountedBeforePlaceholder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(page[highlight]{Results: []highlight{}})
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}},
		pageState{Mode: "highlights", BookID: 7, Page: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Sections[0].Items) != 1 || v.Sections[0].Items[0].Type != wire.ComponentEmpty {
		t.Fatalf("expected a single empty placeholder, got %+v", v.Sections[0].Items)
	}
	if !strings.Contains(v.Sections[0].Title, "0") {
		t.Fatalf("title must report the real shown count 0, got %q", v.Sections[0].Title)
	}
}
