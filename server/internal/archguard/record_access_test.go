package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// What a session is restricted to, runs in and was started with is written by the record store itself, stateFile in
// server/internal/node/session_state.go (#33387). testdata/record_access.txt lists each function of the node root outside
// that file that touches the store's fields, its locks first of all, with the fields. The list is exact and only gets
// shorter: what other code reads of the records is a named query there that returns copies, and what it changes an
// operation there.
//
// An access is a use of a field as the type checker sees it (structAccesses), so a local or a parameter does not hide it.
const (
	recordStoreFile  = "session_state.go"
	recordAccessList = "record_access.txt"
)

func TestSessionRecordAccess(t *testing.T) {
	packages, err := sessionPackages()
	if err != nil {
		t.Fatal(err)
	}
	c := packages[nodePackage]
	var read []string
	files := slices.DeleteFunc(slices.Clone(c.files), func(f *ast.File) bool {
		read = append(read, filepath.Base(c.fset.Position(f.Package).Filename))
		return read[len(read)-1] == recordStoreFile
	})
	if len(files) != len(c.files)-1 {
		t.Fatalf("the node root has no %s: name in recordStoreFile where stateFile is now", recordStoreFile)
	}
	now, err := structAccesses(c.pkg, c.info, files, "stateFile")
	if err != nil {
		t.Fatal(err)
	}
	all, err := filepath.Glob(filepath.Join(serverDir, "internal", "node", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range all {
		if strings.HasSuffix(name, "_test.go") || slices.Contains(read, filepath.Base(name)) {
			continue
		}
		// Another build's file has no types here, so it may not reach into the store at all.
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			field, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if store, ok := field.X.(*ast.SelectorExpr); ok && store.Sel.Name == "state" && slices.Contains([]string{"mu", "persistMu", "Sessions"}, field.Sel.Name) {
				t.Errorf("%s touches the session records in another build", fset.Position(n.Pos()))
			}
			return true
		})
	}
	listed, problems := parseAccessList(recordAccessList, readTestdata(t, recordAccessList))
	var base []string
	if text, ok := testdataAtBase(t, domainMergeBase(t), recordAccessList); ok {
		base, _ = parseAccessList(recordAccessList, text)
	}
	for _, failure := range slices.Concat(problems, judgeAccessList(recordAccessList, "the session records", now, listed, base)) {
		t.Error(guardDiagnostic(t.Name(), failure+". WHY the store orders its locks and what it sends the hub, and a restriction holds only while nothing else writes a record",
			"in server/internal/node/"+recordStoreFile+", add a query that returns copies of the fields it needs, or an operation of stateFile that makes the change"))
	}
	t.Logf("%d accesses:\n%s", len(now), formatRelayAccess(now))
}
