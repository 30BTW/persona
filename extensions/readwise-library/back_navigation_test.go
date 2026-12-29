package main

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func decodeViewState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	if v == nil {
		t.Fatal("expected non-nil view")
	}
	st, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: v.State}})
	if err != nil {
		t.Fatalf("decode view state %q: %v", v.State, err)
	}
	return st
}

func hasComponentKey(v *wire.View, key string) bool {
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Key == key {
				return true
			}
		}
	}
	return false
}

func hasComponentType(v *wire.View, typ string) bool {
	for _, sec := range v.Sections {
		for _, item := range sec.Items {
			if item.Type == typ {
				return true
			}
		}
	}
	return false
}

func TestBackFromCreateAndEditNoteReturnsValidViews(t *testing.T) {
	f := newFakeLibrary(t)
	a := f.app()

	t.Run("back from create opened at books root returns to books list", func(t *testing.T) {
		rootView, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
		if err != nil {
			t.Fatalf("render books root: %v", err)
		}
		// Find the Create highlight button pushed from the books root.
		var createState string
		for _, sec := range rootView.Sections {
			for _, item := range sec.Items {
				if item.Action != nil && item.Action.ID == "create" && item.Action.Push != nil {
					createState = item.Action.Push.State
				}
			}
		}
		if createState == "" {
			t.Fatal("books root view missing create push state")
		}
		pushed, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: createState}})
		if err != nil {
			t.Fatalf("decode create push state: %v", err)
		}
		if pushed.Mode != "create" || pushed.BookID != 0 {
			t.Fatalf("unexpected create push state: %+v", pushed)
		}

		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     createState,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from create failed: %v", err)
		}
		if err := wire.CheckView(res.View); err != nil {
			t.Fatalf("CheckView after back from create: %v", err)
		}
		got := decodeViewState(t, res.View)
		if got.Mode != "" || got.BookID != 0 || got.HighlightID != 0 || got.DraftID != "" {
			t.Fatalf("back from create state = %+v, want root books mode with cleared IDs and draft", got)
		}
		if got.Text != "" || got.Title != "" || got.Author != "" || got.Note != "" || got.SourceURL != "" || got.TagName != "" {
			t.Fatalf("back from create left draft fields populated: %+v", got)
		}
		if res.View.Title != textsFor("en").library || !hasComponentKey(res.View, "book-7") || hasComponentType(res.View, wire.ComponentField) {
			t.Fatalf("back from create did not render books list: title=%q", res.View.Title)
		}
	})

	t.Run("back from edit-note returns to highlight detail and preserves book context", func(t *testing.T) {
		detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     ext.EncodeState(pageState{Mode: "detail", BookID: 7, BookName: "Reading context", HighlightID: 42}),
		}})
		if err != nil {
			t.Fatalf("render detail: %v", err)
		}
		var editState string
		for _, sec := range detail.Sections {
			for _, item := range sec.Items {
				if item.Action != nil && item.Action.ID == "edit-note" && item.Action.Push != nil {
					editState = item.Action.Push.State
				}
			}
		}
		if editState == "" {
			t.Fatal("detail view missing edit-note push state")
		}
		pushedEdit, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: editState}})
		if err != nil {
			t.Fatalf("decode edit-note push state: %v", err)
		}
		if pushedEdit.Mode != "edit-note" || pushedEdit.BookID != 7 || pushedEdit.BookName != "Reading context" || pushedEdit.HighlightID != 42 {
			t.Fatalf("unexpected edit-note push state: %+v", pushedEdit)
		}

		backToDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     editState,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from edit-note failed: %v", err)
		}
		if err := wire.CheckView(backToDetail.View); err != nil {
			t.Fatalf("CheckView after back from edit-note: %v", err)
		}
		detailState := decodeViewState(t, backToDetail.View)
		if detailState.Mode != "detail" || detailState.HighlightID != 42 || detailState.BookID != 7 || detailState.BookName != "Reading context" || detailState.Note != "" {
			t.Fatalf("back from edit-note state = %+v, want detail for highlight 42 in book 7 with cleared draft note", detailState)
		}
		if backToDetail.View.Title != "Highlight #42" {
			t.Fatalf("back from edit-note title = %q, want %q", backToDetail.View.Title, "Highlight #42")
		}

		// Backing out of the restored detail view should return to the book's highlights list.
		backToHighlights, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     backToDetail.View.State,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from restored detail failed: %v", err)
		}
		if err := wire.CheckView(backToHighlights.View); err != nil {
			t.Fatalf("CheckView after back to highlights: %v", err)
		}
		highlightsState := decodeViewState(t, backToHighlights.View)
		if highlightsState.Mode != "highlights" || highlightsState.BookID != 7 || highlightsState.BookName != "Reading context" || highlightsState.HighlightID != 0 || highlightsState.DraftID != "" {
			t.Fatalf("back from restored detail state = %+v, want highlights list for book 7", highlightsState)
		}
		if backToHighlights.View.Title != "Reading context" || !hasComponentKey(backToHighlights.View, "highlight-42") {
			t.Fatalf("back from restored detail did not render highlights list: title=%q", backToHighlights.View.Title)
		}
	})

	t.Run("detail without BookID inherits item BookID for edit-note and subsequent back navigation", func(t *testing.T) {
		detail, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     ext.EncodeState(pageState{Mode: "detail", HighlightID: 42}),
		}})
		if err != nil {
			t.Fatalf("render detail without BookID: %v", err)
		}
		var editState string
		for _, sec := range detail.Sections {
			for _, item := range sec.Items {
				if item.Action != nil && item.Action.ID == "edit-note" && item.Action.Push != nil {
					editState = item.Action.Push.State
				}
			}
		}
		if editState == "" {
			t.Fatal("detail view missing edit-note push state")
		}
		pushedEdit, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: editState}})
		if err != nil {
			t.Fatalf("decode edit-note push state: %v", err)
		}
		if pushedEdit.BookID != 7 || pushedEdit.HighlightID != 42 {
			t.Fatalf("edit-note push state = %+v, want inherited BookID 7 and HighlightID 42", pushedEdit)
		}

		backToDetail, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     editState,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from edit-note failed: %v", err)
		}
		if err := wire.CheckView(backToDetail.View); err != nil {
			t.Fatalf("CheckView after back from edit-note: %v", err)
		}
		detailState := decodeViewState(t, backToDetail.View)
		if detailState.Mode != "detail" || detailState.BookID != 7 || detailState.HighlightID != 42 {
			t.Fatalf("back from edit-note state = %+v, want detail with inherited BookID 7 and HighlightID 42", detailState)
		}

		backToHighlights, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    "en",
			UIVersion: 6,
			State:     backToDetail.View.State,
			Action:    "back",
		}})
		if err != nil {
			t.Fatalf("back from detail with inherited BookID failed: %v", err)
		}
		if err := wire.CheckView(backToHighlights.View); err != nil {
			t.Fatalf("CheckView after back to highlights: %v", err)
		}
		highlightsState := decodeViewState(t, backToHighlights.View)
		if highlightsState.Mode != "highlights" || highlightsState.BookID != 7 || highlightsState.HighlightID != 0 {
			t.Fatalf("back from detail state = %+v, want highlights list for book 7", highlightsState)
		}
	})

	t.Run("back navigation boundary and fallback routes", func(t *testing.T) {
		cases := []struct {
			name            string
			from            pageState
			wantMode        string
			wantBookID      int64
			wantHighlightID int64
		}{
			{
				name:            "create with draft fields clears draft and returns to root",
				from:            pageState{Mode: "create", DraftID: "d-create", Text: "quote", Title: "Book", Author: "Auth", Note: "note", SourceURL: "https://example.com"},
				wantMode:        "",
				wantBookID:      0,
				wantHighlightID: 0,
			},
			{
				name:            "edit-note without highlight falls back to book highlights",
				from:            pageState{Mode: "edit-note", BookID: 7, BookName: "Reading context", DraftID: "d-note", Note: "unsaved"},
				wantMode:        "highlights",
				wantBookID:      7,
				wantHighlightID: 0,
			},
			{
				name:            "edit-note without highlight or book falls back to root",
				from:            pageState{Mode: "edit-note", DraftID: "d-note", Note: "unsaved"},
				wantMode:        "",
				wantBookID:      0,
				wantHighlightID: 0,
			},
			{
				name:            "add-tag with book returns to book highlights and clears tag draft",
				from:            pageState{Mode: "add-tag", BookID: 7, BookName: "Reading context", DraftID: "d-tag", TagName: "reading"},
				wantMode:        "highlights",
				wantBookID:      7,
				wantHighlightID: 0,
			},
			{
				name:            "detail without book returns to root",
				from:            pageState{Mode: "detail", HighlightID: 42},
				wantMode:        "",
				wantBookID:      0,
				wantHighlightID: 0,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale:    "en",
					UIVersion: 6,
					State:     ext.EncodeState(tc.from),
					Action:    "back",
				}})
				if err != nil {
					t.Fatalf("back action failed: %v", err)
				}
				if err := wire.CheckView(res.View); err != nil {
					t.Fatalf("CheckView failed: %v", err)
				}
				got := decodeViewState(t, res.View)
				if got.Mode != tc.wantMode || got.BookID != tc.wantBookID || got.HighlightID != tc.wantHighlightID {
					t.Fatalf("got state %+v, want mode=%q bookID=%d highlightID=%d", got, tc.wantMode, tc.wantBookID, tc.wantHighlightID)
				}
				if got.DraftID != "" || got.Text != "" || got.Title != "" || got.Author != "" || got.Note != "" || got.SourceURL != "" || got.TagName != "" {
					t.Fatalf("back action left draft state populated: %+v", got)
				}
			})
		}
	})
}
