package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestStrictArgumentsRejectFoldedDuplicateKeysAndDeepNesting(t *testing.T) {
	var in struct {
		ID string `json:"id"`
	}
	if err := decode(json.RawMessage(`{"id":"doc-1","ID":"doc-2"}`), &in); err == nil {
		t.Fatal("case-folded duplicate key was accepted")
	}
	if in.ID != "" {
		t.Fatalf("value leaked after rejected decode: %q", in.ID)
	}

	var nested map[string]any
	raw := []byte(`{"a":` + strings.Repeat(`{"b":`, 100) + `0` + strings.Repeat(`}`, 100) + `}`)
	if err := decode(json.RawMessage(raw), &nested); err == nil {
		t.Fatal("deep JSON nesting was accepted without a depth limit")
	}

	invalidUTF8 := json.RawMessage("{\"id\":\"bad\xff\"}")
	if err := decode(invalidUTF8, &in); err == nil {
		t.Fatal("invalid UTF-8 was accepted")
	}
}

func TestStrictArgumentsAllowLargeLegalSurrogateEscapes(t *testing.T) {
	var in updateArgs
	notes := strings.Repeat("\\uD83D\\uDE00", 10000)
	raw := json.RawMessage(`{"id":"doc-1","notes":"` + notes + `"}`)
	if err := decode(raw, &in); err != nil {
		t.Fatalf("legal 10k-rune surrogate pair payload rejected: %v", err)
	}
	patch, err := in.patch()
	if err != nil || patch.Notes == nil || len([]rune(*patch.Notes)) != 10000 {
		t.Fatalf("patch = %+v, err = %v", patch, err)
	}

	tooLarge := json.RawMessage(`{"id":"doc-1","notes":"` + strings.Repeat("\\uD83D\\uDE00", 60000) + `"}`)
	if err := decode(tooLarge, &in); err == nil {
		t.Fatal("oversized JSON payload was accepted")
	}
}

func TestConnectorEnvelopeRejectsDuplicateKeysAndKeepsAdditiveFields(t *testing.T) {
	a := newApp()
	_, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{"contribution":"readwise","contribution":"readwise"}`))
	if err == nil {
		t.Fatal("duplicate connector envelope key accepted")
	}

	out, err := a.connector(t.Context(), "tools.list", json.RawMessage(`{"contribution":"readwise","future_field":true}`))
	if err != nil {
		t.Fatalf("additive connector field rejected: %v", err)
	}
	if _, ok := out.(map[string]any); !ok {
		t.Fatalf("unexpected tools.list result %T", out)
	}

	if _, err := a.connector(t.Context(), "tools.list", json.RawMessage(`[]`)); err == nil {
		t.Fatal("top-level JSON array accepted")
	}
}

func TestQueueFooterDisclosesCapWithoutCountingEmptyState(t *testing.T) {
	for _, total := range []int{251, 1000} {
		f := newMoreReader(t, total)
		a := f.app()
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
		if err != nil {
			t.Fatal(err)
		}
		for v.Sections[0].More != nil {
			v = loadMore(t, a, v)
		}
		rows := len(documentRows(v))
		if total == 251 && rows != 250 {
			t.Fatalf("total=%d rows=%d", total, rows)
		}
		if v.Sections[0].Footer == "" {
			t.Fatalf("total=%d missing truncation footer", total)
		}
		if total == 251 && !strings.Contains(v.Sections[0].Footer, "250") {
			t.Fatalf("footer %q does not show 250 rows", v.Sections[0].Footer)
		}
		for _, c := range v.Sections[0].Items {
			if c.Type == wire.ComponentText && strings.Contains(c.Text, "250") {
				t.Fatal("truncation notice was placed in Items")
			}
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
	}

	exact := newMoreReader(t, 250)
	ea := exact.app()
	v, err := ea.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	for v.Sections[0].More != nil {
		v = loadMore(t, ea, v)
	}
	if len(documentRows(v)) != 250 {
		t.Fatalf("exact total rows=%d", len(documentRows(v)))
	}
	if v.Sections[0].Footer != "" {
		t.Fatalf("exact cap reported truncation: %q", v.Sections[0].Footer)
	}
}

func TestQueueZeroVisibleRowsFooterHasNoCount(t *testing.T) {
	f := newMoreReader(t, 1000)
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Query: "definitely-no-match"})
	if err != nil {
		t.Fatal(err)
	}
	for v.Sections[0].More != nil {
		v = loadMore(t, a, v)
	}
	if rows := len(documentRows(v)); rows != 0 {
		t.Fatalf("rows=%d, want 0", rows)
	}
	if !sectionHasEmpty(v) {
		t.Fatal("missing empty placeholder")
	}
	if footer := v.Sections[0].Footer; footer == "" || strings.ContainsAny(footer, "0123456789") {
		t.Fatalf("footer=%q should be nonempty and count-free", footer)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func sectionHasEmpty(v *wire.View) bool {
	for _, c := range v.Sections[0].Items {
		if c.Type == wire.ComponentEmpty {
			return true
		}
	}
	return false
}
