package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInsideVisibleConfinesAReadToItsFolders(t *testing.T) {
	tmp := t.TempDir()
	work := filepath.Join(tmp, "work")
	site := filepath.Join(work, "site")
	notes := filepath.Join(tmp, "notes")
	for _, p := range []string{"work/site/a.css", "work/site/img/p.png", "work/site/.hidden/x.css", "work/site/.env.css",
		"work/site/notes.txt", "work/css/shared.css", "notes/b.css"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tmp, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{
		"work/site/out.css": filepath.Join(notes, "b.css"), "work/site/alias.css": "a.css",
		"work/site/dot.css": ".hidden/x.css", "work/site/kind.css": "notes.txt",
		"work/site/shared.css": "../css/shared.css", "work/site/dir": notes, "site-link": site,
	} {
		if err := os.Symlink(target, filepath.Join(tmp, link)); err != nil {
			t.Fatal(err)
		}
	}
	siteLink := filepath.Join(tmp, "site-link")
	home := filepath.Join(tmp, "home") // the computer's home folder, beside the folders under test
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	in := func(p string) string { return filepath.Join(site, p) }
	for _, tc := range []struct {
		name  string
		path  string
		roots []string
		want  bool
	}{
		{"no roots confine nothing", in("out.css"), nil, true},
		{"a file in the folder", in("a.css"), []string{site}, true},
		{"a file below it", in("img/p.png"), []string{site}, true},
		{"a hidden folder", in(".hidden/x.css"), []string{site}, false},
		{"a hidden file", in(".env.css"), []string{site}, false},
		{"outside every folder", filepath.Join(work, "css", "shared.css"), []string{site}, false},
		{"inside the second folder", filepath.Join(work, "css", "shared.css"), []string{site, work}, true},
		{"climbing out by name", site + "/../../notes/b.css", []string{site}, false},
		{"a link out of every folder", in("out.css"), []string{site, work}, false},
		{"a link to a folder out", in("dir/b.css"), []string{site, work}, false},
		{"a link inside", in("alias.css"), []string{site}, true},
		{"a link to a hidden file", in("dot.css"), []string{site}, false},
		{"a link to another kind of file", in("kind.css"), []string{site}, false},
		{"a link into a folder that is not a root", in("shared.css"), []string{site}, false},
		{"a link into the second folder", in("shared.css"), []string{site, work}, true},
		{"a folder named through a link", filepath.Join(siteLink, "a.css"), []string{siteLink}, true},
		{"the folder itself", site, []string{site}, false},
		{"a relative folder", in("a.css"), []string{"site"}, false},
		{"too many folders", in("a.css"), strings.Split(strings.Repeat(site+",", maxReadRoots+1), ",")[:maxReadRoots+1], false},
		{"a file that is not there", in("missing.css"), []string{site}, false},
	} {
		if got := InsideVisible(tc.path, tc.roots, home, filepath.EvalSymlinks); got != tc.want {
			t.Errorf("%s: InsideVisible(%s, %v) = %v, want %v", tc.name, tc.path, tc.roots, got, tc.want)
		}
	}
}

// A root that is the home folder, the file system's root or above home (links followed) reaches only the files
// directly in it, on both sides: a link beside the file cannot reach a subfolder. Other roots reach their subfolders.
func TestInsideVisibleReachesOnlyTheFilesDirectlyInAWideFolder(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, "home")
	for _, p := range []string{"home/a.css", "home/notes/b.css", "home/proj/x.css", "home/proj/sub/y.css", "top.css"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tmp, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"home/site.css": "notes/b.css", "home-link": home} {
		if err := os.Symlink(target, filepath.Join(tmp, link)); err != nil {
			t.Fatal(err)
		}
	}
	in := func(p string) string { return filepath.Join(home, p) }
	for _, tc := range []struct {
		name       string
		path, root string
		home       string
		want       bool
	}{
		{"a file directly in the home folder", in("a.css"), home, home, true},
		{"a subfolder of the home folder", in("notes/b.css"), home, home, false},
		{"a link in the home folder to its subfolder", in("site.css"), home, home, false},
		{"the home folder named through a link", filepath.Join(tmp, "home-link", "notes", "b.css"), filepath.Join(tmp, "home-link"), home, false},
		{"a file directly in a folder above home", filepath.Join(tmp, "top.css"), tmp, home, true},
		{"the home folder below a folder above it", in("a.css"), tmp, home, false},
		{"the file system's root", in("a.css"), string(filepath.Separator), home, false},
		{"a subfolder of an ordinary folder", in("proj/sub/y.css"), in("proj"), home, true},
		{"home unknown: a file directly in the folder", in("proj/x.css"), in("proj"), "", true},
		{"home unknown: a subfolder", in("proj/sub/y.css"), in("proj"), "", false},
	} {
		if got := InsideVisible(tc.path, []string{tc.root}, tc.home, filepath.EvalSymlinks); got != tc.want {
			t.Errorf("%s: InsideVisible(%s, %s, home %q) = %v, want %v", tc.name, tc.path, tc.root, tc.home, got, tc.want)
		}
	}
}

// Whether a folder is wide compares names case-insensitively: a home folder written in other letters (the same
// folder on macOS) is still the home folder.
func TestWideFolderIgnoresLetterCase(t *testing.T) {
	p := filepath.FromSlash
	for _, tc := range []struct {
		dir, home string
		want      bool
	}{
		{p("/Users/alice"), p("/Users/alice"), true},
		{p("/users/ALICE"), p("/Users/alice"), true},
		{p("/USERS"), p("/Users/alice"), true},
		{p("/Users/alice/proj"), p("/users/Alice"), false},
		{p("/Users/al"), p("/Users/alice"), false},
		{p("/srv/site"), "", true},
	} {
		if got := wideFolder(tc.dir, tc.home); got != tc.want {
			t.Errorf("wideFolder(%s, %s) = %v, want %v", tc.dir, tc.home, got, tc.want)
		}
	}
}
