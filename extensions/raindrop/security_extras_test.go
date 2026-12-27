package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHardeningTruncationDisclosureIsLocalized(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			f := newFakeRaindrop(t)
			f.count = 1000
			a := f.app()
			v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: 6,
			}}, pageState{Mode: "list", Pages: searchPagesMost - 1})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("CheckView: %v", err)
			}
			want := fmt.Sprintf(textsFor(locale).listTruncated, 200)
			if v.Sections[0].Footer != want {
				t.Fatalf("footer %q, want %q", v.Sections[0].Footer, want)
			}
			if strings.ContainsAny(v.Sections[0].Footer, "�") {
				t.Fatal("footer contains replacement rune")
			}
		})
	}
}

func TestHardeningCollectionTruncationNoticeIsLocalized(t *testing.T) {
	for _, locale := range []string{"en", "zh-Hans", "ja"} {
		t.Run(locale, func(t *testing.T) {
			srv := auditCollectionsServer(t, 120, 0)
			defer srv.Close()
			a := &app{api: newAPIClient(srv.URL, syntheticToken), receipts: newSaveStore("")}
			v, err := a.saveView(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale, UIVersion: 6,
			}}, pageState{Mode: "form", Save: saveArgs{CollectionID: 1119}})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("CheckView: %v", err)
			}
			want := fmt.Sprintf(textsFor(locale).collectionsTruncated, maxCollectionChoices-1)
			found := false
			for _, item := range v.Sections[0].Items {
				if item.Type == wire.ComponentText && item.Text == want {
					found = true
				}
			}
			if !found {
				t.Fatalf("missing localized collection truncation notice %q", want)
			}
		})
	}
}

func TestHardeningStrictReceiptFile(t *testing.T) {
	valid := map[string]string{
		"r1": `{"key":"k","status":"pending","started_at":"2026-01-01T00:00:00Z"}`,
		// Top-level receipt ids are case-sensitive map keys.
		"Req-1": `{"key":"k2","status":"saved","started_at":"2026-01-01T00:00:00Z","item":{"_id":1,"link":"https://example.com"}}`,
		"req-1": `{"key":"k3","status":"saved","started_at":"2026-01-01T00:00:00Z","item":{"_id":2,"link":"https://example.com"}}`,
	}
	dir := t.TempDir()
	raw := "{"
	first := true
	for id, body := range valid {
		if !first {
			raw += ","
		}
		first = false
		raw += fmt.Sprintf("%q:%s", id, body)
	}
	raw += "}"
	if err := os.WriteFile(filepath.Join(dir, "save-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openSaveStore(dir); err != nil {
		t.Fatalf("case-sensitive valid receipts rejected: %v", err)
	}

	bad := []string{
		`[]`, `null`, `{}{}`,
		`{"r1":{"key":"k","status":"pending"},"r1":{"key":"k","status":"saved"}}`,
		`{"r1":{"key":"k","status":"done"}}`,
		`{"r1":{"key":"k","status":"pending","extra":1}}`,
		`{"r1":{"key":"k","status":"pending","ſtatus":"saved"}}`,
		`{" r1 ":{"key":"k","status":"pending"}}`,
		fmt.Sprintf(`{"%s":{"key":"k","status":"pending"}}`, strings.Repeat("a", 129)),
	}
	for i, payload := range bad {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, "save-receipts.json"), []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openSaveStore(d); err == nil {
			t.Fatalf("case %d: invalid receipt payload accepted: %s", i, payload)
		}
	}
}

func TestHardeningReceiptSymlinkAndDirectoryPaths(t *testing.T) {
	// Symlinked receipt file is rejected on open and on write.
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "save-receipts.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openSaveStore(dir); err == nil {
		t.Fatal("openSaveStore accepted a symlinked receipt file")
	}
	s := newSaveStore(link)
	if err := s.write(); err == nil {
		t.Fatal("write accepted a symlinked receipt file")
	}

	// A directory occupying the receipt path is rejected.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "save-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openSaveStore(dir2); err == nil {
		t.Fatal("openSaveStore accepted a directory as the receipt file")
	}
}

func TestHardeningFoldKeySimpleFoldOrbits(t *testing.T) {
	orbits := 0
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		f := unicode.SimpleFold(r)
		if f == r {
			continue
		}
		orbits++
		if foldKey(string(r)) != foldKey(string(f)) {
			t.Fatalf("foldKey mismatch between U+%04X and U+%04X", r, f)
		}
	}
	if orbits < 1000 {
		t.Fatalf("anti-vacuity: only %d SimpleFold orbits checked", orbits)
	}
}
