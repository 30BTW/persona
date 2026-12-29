package archguard

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// sourceScan is one walk over Go files for a guard: which files it reads, and which of those it needs parsed.
type sourceScan struct {
	root  string
	skip  func(path string, d fs.DirEntry) bool // the directories left out; nil: none
	tests bool                                  // _test.go files as well
	only  func(path string) bool                // of those files, the ones to read; nil: every one
	// holds says from a file's text whether the guard can find anything in it: a file it turns down is not parsed and
	// not visited. nil: every file is.
	holds func(src []byte) bool
	mode  parser.Mode
}

// scannedFile is a file a sourceScan hands its guard. Each has a file set of its own.
type scannedFile struct {
	path string
	src  []byte
	fset *token.FileSet
	ast  *ast.File
	err  error
}

// each reads and parses the scan's files several at a time and hands them to visit one by one, in the order of the
// walk, so a guard's findings and their order do not depend on the machine. Only the few files on their way are held.
// It stops at the first error: the walk's, a file's or visit's.
func (s sourceScan) each(visit func(f scannedFile) error) error {
	var paths []string
	err := filepath.WalkDir(s.root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir():
			if s.skip != nil && s.skip(path, d) {
				return filepath.SkipDir
			}
		case strings.HasSuffix(path, ".go") && (s.tests || !strings.HasSuffix(path, "_test.go")) && (s.only == nil || s.only(path)):
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return err
	}
	done := make(chan struct{})
	defer close(done)
	coming := make(chan chan scannedFile, 2*runtime.GOMAXPROCS(0)) // its room bounds the files read ahead of visit
	go func() {
		defer close(coming)
		for _, path := range paths {
			one := make(chan scannedFile, 1)
			select {
			case coming <- one:
				go func() { one <- s.read(path) }()
			case <-done:
				return
			}
		}
	}()
	for one := range coming {
		f := <-one
		if f.err != nil {
			return f.err
		}
		if f.ast == nil {
			continue
		}
		if err := visit(f); err != nil {
			return err
		}
	}
	return nil
}

func (s sourceScan) read(path string) scannedFile {
	f := scannedFile{path: path, fset: token.NewFileSet()}
	if f.src, f.err = os.ReadFile(path); f.err != nil || s.holds != nil && !s.holds(f.src) {
		return f
	}
	// Scans parse per call and release the AST when the guard finishes; only the hot root directories
	// (assistant, hub) share a retained parse via productionDir. The scan modes skip object resolution, so a
	// guard that reads ast.Ident.Obj (recover_test.go, upgrade_imports_test.go) parses its own files.
	f.ast, f.err = parser.ParseFile(f.fset, path, f.src, s.mode)
	return f
}

// mentions is a sourceScan's holds for a guard that looks for identifiers: Go writes an identifier one way only, so a
// file whose text holds none of words names none of them.
func mentions(words ...string) func(src []byte) bool {
	return func(src []byte) bool {
		return slices.ContainsFunc(words, func(w string) bool { return bytes.Contains(src, []byte(w)) })
	}
}

func skipTestdata(_ string, d fs.DirEntry) bool { return d.Name() == "testdata" }

// A scan visits exactly the files it is asked for, in the walk's order, and stops at what is wrong with one.
func TestSourceScan(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var all []string
	for _, dir := range []string{"a", "b", "c"} {
		for i := range 40 {
			rel := dir + "/f" + string(rune('A'+i/26)) + string(rune('a'+i%26)) + ".go"
			write(rel, "package p\n\nvar Wanted int\n")
			all = append(all, rel)
		}
	}
	write("b/a_test.go", "package p\n\nvar Wanted int\n")
	write("b/other.go", "package p\n")
	write("b/notes.txt", "Wanted")
	write("b/testdata/x.go", "package p\n\nvar Wanted int\n")
	scan := func(s sourceScan, stop string) ([]string, error) {
		var got []string
		s.root = root
		err := s.each(func(f scannedFile) error {
			rel, err := filepath.Rel(root, f.path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if got = append(got, rel); f.ast.Name.Name != "p" || f.fset.Position(f.ast.Package).Filename != f.path {
				t.Errorf("%s came with another file's syntax", rel)
			}
			if rel == stop {
				return errors.New("stopped at " + rel)
			}
			return nil
		})
		return got, err
	}
	wanted := sourceScan{skip: skipTestdata, holds: mentions("Unheard", "Wanted")}
	if got, err := scan(wanted, ""); err != nil || !slices.Equal(got, all) {
		t.Errorf("a scan visits %v (%v), want %v", got, err, all)
	}
	if got, err := scan(wanted, all[50]); err == nil || !slices.Equal(got, all[:51]) {
		t.Errorf("a scan stopped at %s visits %v (%v)", all[50], got, err)
	}
	inB := sourceScan{tests: true, only: func(path string) bool { return filepath.Base(filepath.Dir(path)) != "a" }}
	if got, err := scan(inB, ""); err != nil || len(got) != 80+3 || !slices.Contains(got, "b/a_test.go") ||
		!slices.Contains(got, "b/other.go") || !slices.Contains(got, "b/testdata/x.go") {
		t.Errorf("a scan of every file outside a visits %v (%v)", got, err)
	}
	write("b/fAb.go", "package p\n\nfunc Wanted( {\n")
	if got, err := scan(wanted, ""); err == nil || !strings.Contains(err.Error(), "fAb.go") || !slices.Equal(got, all[:41]) {
		t.Errorf("a scan over a file that does not parse visits %v (%v)", got, err)
	}
	if err := (sourceScan{root: filepath.Join(root, "none")}).each(func(scannedFile) error { return nil }); err == nil {
		t.Error("a scan of a directory that is not there succeeds")
	}
}
