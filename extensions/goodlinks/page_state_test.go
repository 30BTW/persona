package main

import (
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func decodeActionState(t *testing.T, v *wire.View) pageState {
	t.Helper()
	if v == nil || v.State == "" {
		t.Fatal("action result carries no state")
	}
	var st pageState
	if err := (&ext.UIRequest{UIParams: wire.UIParams{State: v.State}}).DecodeState(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestWriteActionsRequireDetailModeAndDraft(t *testing.T) {
	for _, tc := range []struct {
		name string
		act  string
		st   pageState
	}{
		{"empty draft in detail", "read", pageState{Mode: "detail", LinkID: "link-1", DraftID: ""}},
		{"star empty draft in detail", "star", pageState{Mode: "detail", LinkID: "link-1", DraftID: ""}},
		{"read outside detail mode", "read", pageState{Mode: "", LinkID: "link-1", DraftID: "draft-1"}},
		{"star outside detail mode", "star", pageState{Mode: "list", LinkID: "link-1", DraftID: "draft-1"}},
		{"missing link id", "read", pageState{Mode: "detail", LinkID: "", DraftID: "draft-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newApp()
			r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
			_, err := a.action(t.Context(), withAction(r, tc.act, tc.st))
			if err == nil {
				t.Fatalf("%s accepted invalid write state %+v", tc.name, tc.st)
			}
		})
	}
}

func TestNavigationClearsDetailState(t *testing.T) {
	f := newFakeGoodLinks(t)
	a := f.app()
	base := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}
	dirty := pageState{Mode: "detail", LinkID: "link-1", DraftID: "stale-draft", View: "unread"}

	t.Run("search", func(t *testing.T) {
		r := withAction(base, "search", dirty)
		r.Values = map[string]string{"q": "context"}
		res, err := a.action(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		st := decodeActionState(t, res.View)
		if st.Mode != "" || st.LinkID != "" || st.DraftID != "" {
			t.Fatalf("search retained detail state: %+v", st)
		}
		if st.View != "search" || st.Query != "context" {
			t.Fatalf("search state = %+v", st)
		}
	})

	t.Run("view", func(t *testing.T) {
		r := withAction(base, "view", dirty)
		r.Values = map[string]string{"view": "starred"}
		res, err := a.action(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		st := decodeActionState(t, res.View)
		if st.Mode != "" || st.LinkID != "" || st.DraftID != "" {
			t.Fatalf("view retained detail state: %+v", st)
		}
		if st.View != "starred" {
			t.Fatalf("view = %q", st.View)
		}
	})

	t.Run("back", func(t *testing.T) {
		res, err := a.action(t.Context(), withAction(base, "back", dirty))
		if err != nil {
			t.Fatal(err)
		}
		st := decodeActionState(t, res.View)
		if st.Mode != "" || st.LinkID != "" || st.DraftID != "" {
			t.Fatalf("back retained detail state: %+v", st)
		}
	})

	t.Run("detail replaces stale draft", func(t *testing.T) {
		r := withAction(base, "detail", dirty)
		r.Values = map[string]string{"id": "link-1"}
		res, err := a.action(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		st := decodeActionState(t, res.View)
		if st.Mode != "detail" || st.LinkID != "link-1" {
			t.Fatalf("detail state = %+v", st)
		}
		if st.DraftID == "" || st.DraftID == "stale-draft" {
			t.Fatalf("draft id not replaced: %q", st.DraftID)
		}
	})
}
