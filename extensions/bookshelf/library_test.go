package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestLibraryExcludesSymlinkedBooks pins the read-side confinement: a symlink
// placed in the books folder that points outside it must not be listed or read.
func TestLibraryExcludesSymlinkedBooks(t *testing.T) {
	books := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("top secret body"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(books, "real.txt"), []byte("real book"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(books, "evil.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}

	lib := &Library{Dir: books}
	list, err := lib.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.Rel == "evil.txt" {
			t.Fatalf("symlinked book was listed: %+v", e)
		}
	}
	if _, ok, err := lib.Find(bookID("evil.txt")); err != nil || ok {
		t.Fatalf("Find(evil.txt) = (ok=%v, err=%v), want false", ok, err)
	}
}

// TestOpenRejectsSymlinkedPath opens an Entry whose path is a symlink directly,
// closing the gap between listing and opening.
func TestOpenRejectsSymlinkedPath(t *testing.T) {
	books := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "target.txt")
	if err := os.WriteFile(target, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(books, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	lib := &Library{Dir: books}
	e := Entry{ID: bookID("link.txt"), Path: link, Rel: "link.txt", Format: "txt"}
	if _, err := lib.Open(e); err == nil {
		t.Fatal("Open followed a symlink outside the books folder")
	}
}

// TestOpenRejectsSymlinkedSubdirectory covers an intermediate directory that
// points outside the library: the final component is a regular file, but the
// resolved path escapes root, so Open must refuse it.
func TestOpenRejectsSymlinkedSubdirectory(t *testing.T) {
	books := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(secret, []byte("outside secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(books, "sub")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	lib := &Library{Dir: books}
	e := Entry{
		ID:     bookID(filepath.Join("sub", "secret.txt")),
		Path:   filepath.Join(books, "sub", "secret.txt"),
		Rel:    filepath.Join("sub", "secret.txt"),
		Format: "txt",
	}
	if _, err := lib.Open(e); err == nil {
		t.Fatal("Open followed a symlinked subdirectory outside the library")
	}

	// Listing must not descend into the symlinked directory.
	list, err := lib.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, got := range list {
		if strings.HasPrefix(filepath.ToSlash(got.Rel), "sub/") {
			t.Fatalf("list descended into symlinked directory: %+v", got)
		}
	}

	// An empty Rel derived from an absolute path outside root is rejected too.
	e2 := Entry{Path: secret, Format: "txt"}
	if _, err := lib.Open(e2); err == nil {
		t.Fatal("Open accepted a path outside root with empty Rel")
	}
}

// TestOpenCleansFallbackTitle covers the metadata-free EPUB path: when the
// parser supplies no title, the file name is cleaned before it is shown.
func TestOpenCleansFallbackTitle(t *testing.T) {
	books := t.TempDir()
	opf := `<?xml version="1.0" encoding="utf-8"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
<metadata xmlns:dc="http://purl.org/dc/elements/1.1/"></metadata>
<manifest><item id="c1" href="c1.xhtml" media-type="application/xhtml+xml"/></manifest>
<spine><itemref idref="c1"/></spine></package>`
	container := `<?xml version="1.0"?><container xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles><rootfile full-path="opf.opf"/></rootfiles></container>`
	data := zipOf(t, map[string]string{
		"META-INF/container.xml": container,
		"opf.opf":                opf,
		"c1.xhtml":               `<html><body><p>hello</p></body></html>`,
	})
	name := "book\u202e.epub"
	path := filepath.Join(books, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	lib := &Library{Dir: books}
	b, err := lib.Open(Entry{Path: path, Rel: name, Format: "epub", Size: int64(len(data))})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsRune(b.Title, 0x202E) || strings.ContainsRune(b.Title, 0x061C) {
		t.Fatalf("fallback title kept BiDi marks: %q", b.Title)
	}
	if b.Title == "" {
		t.Fatal("fallback title is empty")
	}
}

// TestNonPrintableStemTitleLocalizedAtRender ensures a file whose stem is only
// BiDi/control/whitespace keeps the library locale-neutral (empty title) and
// is filled with the localized placeholder at the view boundary for every
// shipped language; the rendered shelf passes wire.CheckView.
func TestNonPrintableStemTitleLocalizedAtRender(t *testing.T) {
	books := t.TempDir()
	data := t.TempDir()
	name := "\u202e.txt"
	if err := os.WriteFile(filepath.Join(books, name), []byte("body"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := &Library{Dir: books}
	list, err := lib.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("listed %d books, want 1", len(list))
	}
	if list[0].Title != "" {
		t.Fatalf("library must keep the title locale-neutral, got %q", list[0].Title)
	}
	b, err := lib.Open(list[0])
	if err != nil {
		t.Fatal(err)
	}
	if b.Title != "" {
		t.Fatalf("opened title must stay empty internally, got %q", b.Title)
	}

	a := newApp(t, books, data)
	for locale, want := range map[string]string{
		"":        "\u672a\u547d\u540d",
		"zh-Hans": "\u672a\u547d\u540d",
		"en":      "Untitled",
		"ja":      "\u7121\u984c",
	} {
		v := shelfView(t, a, locale)
		var got string
		for _, sec := range v.Sections {
			for _, c := range sec.Items {
				if c.Type == "row" && c.Title != "" {
					got = c.Title
				}
			}
		}
		if got != want {
			t.Fatalf("locale %q: row title = %q, want %q", locale, got, want)
		}
	}
}

// shelfView renders the shelf in locale and holds it to the hub's view check.
func shelfView(t *testing.T, a *App, locale string) *wire.View {
	t.Helper()
	v, err := a.Render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: pageShelf, Placement: "nav_page", Size: "full", UIVersion: 15, Locale: locale,
	}})
	if err != nil {
		t.Fatal(err)
	}
	checkView(t, v, false)
	return v
}
