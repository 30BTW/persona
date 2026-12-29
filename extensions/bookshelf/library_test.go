package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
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

// writeTinyBook writes a small text book that parses as two chapters.
func writeTinyBook(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("第一章 甲\n正文。\n第二章 乙\n正文二。\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestListCompleteMatchesListOnFullFolder pins the strict scan to the same books, order and metadata as the tolerant
// List when the folder is complete and readable.
func TestListCompleteMatchesListOnFullFolder(t *testing.T) {
	dir := shelfDir(t)
	lib := &Library{Dir: dir}
	tolerant, err := lib.List()
	if err != nil {
		t.Fatal(err)
	}
	strict, err := lib.ListComplete()
	if err != nil {
		t.Fatalf("ListComplete on a complete folder: %v", err)
	}
	if len(tolerant) != 2 || !reflect.DeepEqual(tolerant, strict) {
		t.Fatalf("ListComplete %+v != List %+v", strict, tolerant)
	}
}

// TestListCompleteRejectsUnreadableSubfolder pins the difference between the tolerant shelf scan and the strict one:
// an unreadable subfolder or an entry whose state cannot be checked is skipped by List but fails ListComplete. The
// hook covers root and Windows where permission bits cannot simulate the failure; the chmod case covers a real
// permission error on Linux and macOS.
func TestListCompleteRejectsUnreadableSubfolder(t *testing.T) {
	dir := t.TempDir()
	writeTinyBook(t, dir, "visible.txt")
	sub := filepath.Join(dir, "locked")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTinyBook(t, sub, "inside.txt")
	lib := &Library{Dir: dir}

	oldWalk := walkDir
	oldLstat := lstatFile
	t.Cleanup(func() {
		walkDir = oldWalk
		lstatFile = oldLstat
	})
	// portable hook: a permission error when the walk reaches the subfolder
	walkDir = func(root string, fn fs.WalkDirFunc) error {
		return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if p == sub && err == nil {
				if werr := fn(p, d, fs.ErrPermission); werr != nil {
					return werr
				}
				return filepath.SkipDir
			}
			return fn(p, d, err)
		})
	}
	if tolerant, err := lib.List(); err != nil || len(tolerant) != 1 {
		t.Fatalf("tolerant List with unreadable subfolder: %d %v", len(tolerant), err)
	}
	if list, err := lib.ListComplete(); err == nil || list != nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("ListComplete with unreadable subfolder: %v %v", list, err)
	}
	// portable hook: an entry that cannot be checked
	walkDir = oldWalk
	lstatFile = func(p string) (os.FileInfo, error) {
		if p == filepath.Join(dir, "visible.txt") {
			return nil, fs.ErrPermission
		}
		return oldLstat(p)
	}
	if tolerant, err := lib.List(); err != nil || len(tolerant) != 1 {
		t.Fatalf("tolerant List with unchecked entry: %d %v", len(tolerant), err)
	}
	if list, err := lib.ListComplete(); err == nil || list != nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("ListComplete with unchecked entry: %v %v", list, err)
	}
	// a vanished entry is also refused rather than silently dropped from a strict listing
	lstatFile = func(p string) (os.FileInfo, error) {
		if p == filepath.Join(dir, "visible.txt") {
			return nil, fs.ErrNotExist
		}
		return oldLstat(p)
	}
	if list, err := lib.ListComplete(); err == nil || list != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ListComplete with vanished entry: %v %v", list, err)
	}
	lstatFile = oldLstat
	walkDir = oldWalk

	// real permission check on Linux/macOS as a non-root user
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if err := os.Chmod(sub, 0o000); err == nil {
			t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })
			if tolerant, err := lib.List(); err != nil || len(tolerant) != 1 {
				t.Fatalf("tolerant List with chmod 000 subfolder: %d %v", len(tolerant), err)
			}
			if list, err := lib.ListComplete(); err == nil || list != nil {
				t.Fatalf("ListComplete with chmod 000 subfolder: %v %v", list, err)
			}
			if err := os.Chmod(sub, 0o700); err != nil {
				t.Fatal(err)
			}
		}
	}
	list, err := lib.ListComplete()
	if err != nil || len(list) != 2 {
		t.Fatalf("ListComplete after restoring access: %d %v", len(list), err)
	}
}

// TestListCompleteRejectsTruncatedFolder pins that the maxBooks cap is not mistaken for a complete listing: the
// tolerant List keeps its capped behaviour, while ListComplete refuses a folder with one book over the cap and
// succeeds again at exactly the cap. Only a genuine extra regular book triggers truncation: a non-regular entry or a
// symbolic link after the cap is filtered out first and does not fail the strict scan.
func TestListCompleteRejectsTruncatedFolder(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= maxBooks; i++ {
		writeTinyBook(t, dir, fmt.Sprintf("b%04d.txt", i))
	}
	extra := filepath.Join(dir, fmt.Sprintf("z%04d.txt", maxBooks+1))
	writeTinyBook(t, dir, fmt.Sprintf("z%04d.txt", maxBooks+1))
	lib := &Library{Dir: dir}
	tolerant, err := lib.List()
	if err != nil || len(tolerant) != maxBooks {
		t.Fatalf("tolerant List on %d books: %d %v", maxBooks+1, len(tolerant), err)
	}
	if list, err := lib.ListComplete(); err == nil || list != nil || !errors.Is(err, errListTruncated) {
		t.Fatalf("ListComplete on %d books: %d %v", maxBooks+1, len(list), err)
	}
	// a non-regular entry past the cap is skipped before the cap check, so it never looks like a truncated book list
	oldLstat := lstatFile
	lstatFile = func(p string) (os.FileInfo, error) {
		if p == extra {
			return oldLstat(dir)
		}
		return oldLstat(p)
	}
	list, err := lib.ListComplete()
	lstatFile = oldLstat
	if err != nil || len(list) != maxBooks {
		t.Fatalf("ListComplete with a non-regular entry past the cap: %d %v", len(list), err)
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	// a symbolic link past the cap is skipped, not followed and not counted as a truncated book
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, extra); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	list, err = lib.ListComplete()
	if err != nil || len(list) != maxBooks {
		t.Fatalf("ListComplete with a symlink past the cap: %d %v", len(list), err)
	}
	// a directory named like a book past the cap is not a book either
	if err := os.Mkdir(filepath.Join(dir, fmt.Sprintf("z%04d.txt", maxBooks+2)), 0o755); err != nil {
		t.Fatal(err)
	}
	list, err = lib.ListComplete()
	if err != nil || len(list) != maxBooks {
		t.Fatalf("ListComplete with a directory past the cap: %d %v", len(list), err)
	}
}

// TestListCompleteSkipsSymlinks pins the symlink policy for both scans: a symbolic link to an outside file or folder
// is never followed or listed, and it does not make the listing incomplete, because the library never opens a link
// either. Hidden links are ignored like any hidden entry.
func TestListCompleteSkipsSymlinks(t *testing.T) {
	dir := t.TempDir()
	writeTinyBook(t, dir, "real.txt")
	outsideDir := t.TempDir()
	writeTinyBook(t, outsideDir, "outside.txt")
	if err := os.Symlink(filepath.Join(outsideDir, "outside.txt"), filepath.Join(dir, "link.txt")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(outsideDir, filepath.Join(dir, "linkdir")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "missing.png"), filepath.Join(dir, "pic.png")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "outside.txt"), filepath.Join(dir, ".hidden-link")); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	lib := &Library{Dir: dir}
	tolerant, err := lib.List()
	if err != nil || len(tolerant) != 1 || tolerant[0].Rel != "real.txt" {
		t.Fatalf("tolerant List with symlinks: %+v %v", tolerant, err)
	}
	strict, err := lib.ListComplete()
	if err != nil {
		t.Fatalf("ListComplete with symlinks: %v", err)
	}
	if len(strict) != 1 || strict[0].Rel != "real.txt" {
		t.Fatalf("ListComplete followed or listed a symlink: %+v", strict)
	}
	if !reflect.DeepEqual(strict, tolerant) {
		t.Fatalf("ListComplete %+v != List %+v", strict, tolerant)
	}
}
