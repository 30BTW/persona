package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestListCapDisclosesTruncation verifies the 250-row view cap is disclosed
// with the exact number of rendered rows, including when the server's last page
// itself runs past the cap. Exactly 250 records must not be flagged.
func TestListCapDisclosesTruncation(t *testing.T) {
	cases := []struct {
		total      int
		wantRows   int
		wantNotice bool
	}{
		{total: 250, wantRows: 250, wantNotice: false},
		{total: 251, wantRows: 250, wantNotice: true},
		{total: 300, wantRows: 250, wantNotice: true},
	}
	for _, tc := range cases {
		f := newMoreReadeck(t, tc.total)
		a := f.app()
		for _, uiVersion := range []int{1, 3, 6} {
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: uiVersion}}
			v, err := a.page(context.Background(), req, pageState{Offset: 240})
			if err != nil {
				t.Fatalf("total=%d ui=%d: %v", tc.total, uiVersion, err)
			}
			rows := 0
			for _, c := range v.Sections[0].Items {
				if c.Action != nil {
					rows++
				}
			}
			if rows != tc.wantRows {
				t.Fatalf("total=%d ui=%d rows=%d want %d", tc.total, uiVersion, rows, tc.wantRows)
			}
			footer := v.Sections[0].Footer
			if tc.wantNotice {
				if footer == "" {
					t.Fatalf("total=%d ui=%d: missing truncation disclosure", tc.total, uiVersion)
				}
				if !strings.Contains(footer, "250") {
					t.Fatalf("total=%d ui=%d: disclosure %q does not match shown row count 250", tc.total, uiVersion, footer)
				}
				if err := wire.CheckView(v); err != nil {
					t.Fatalf("total=%d ui=%d footer view failed CheckView: %v", tc.total, uiVersion, err)
				}
			} else if footer != "" {
				t.Fatalf("total=%d ui=%d: unexpected truncation disclosure %q", tc.total, uiVersion, footer)
			}
		}
	}
}

// TestListCapDisclosureLocalized checks the notice ships in all three locales.
func TestListCapDisclosureLocalized(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		f := newMoreReadeck(t, 251)
		a := f.app()
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}
		v, err := a.page(context.Background(), req, pageState{Offset: 240})
		if err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
		if v.Sections[0].Footer == "" {
			t.Fatalf("%s: missing localized truncation notice", locale)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("%s: %v", locale, err)
		}
	}
}
