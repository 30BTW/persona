package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A component of the assistant (#22547) may keep test hooks: entry points that only the old package's integration
// tests use, because those tests still run the component through the whole Service. They are a debt of the move, not
// part of the component's surface, so each one has to go as the tests that use it move into the component. Two rules
// hold that: production code never calls one, and a PR may only remove them.
//
// The hooks of one component live in one file of their own, hooks.go, so the rules read them from the source.

// componentHooks are the components whose hooks.go a PR may only shrink: the file, and how many declarations it has
// now (top-level functions and methods, each counted once). Lower the count in the PR that removes one; never raise
// it. A new component with hooks adds a row.
var componentHooks = []struct {
	file  string
	decls int
}{
	{"internal/assistant/knowledge/hooks.go", 3}, // the root's iMessage, recording- and knowledge-history-module tests (#22547, #22701)
}

const componentHooksHint = "move the test that needs it into the component's own package and delete the hook " +
	"(docs/server/architecture.md \"The assistant root package\")"

// TestComponentTestHooksOnlyShrink fails when a component's hooks.go declares more than its row allows, and reports
// a row whose count is too high so it is lowered as the hooks go.
func TestComponentTestHooksOnlyShrink(t *testing.T) {
	for _, c := range componentHooks {
		names := componentHookNames(t, c.file)
		switch {
		case len(names) > c.decls:
			t.Errorf("RULE component-test-hooks %s declares %d test hooks, limit %d (%s) WHY a hook is only there "+
				"until the test that needs it moves into the component FIX %s", c.file, len(names), c.decls,
				strings.Join(names, ", "), componentHooksHint)
		case len(names) < c.decls:
			t.Errorf("%s is down to %d test hooks: lower its row in componentHooks from %d, so it cannot grow back",
				c.file, len(names), c.decls)
		}
	}
}

// TestComponentTestHooksAreNotCalledInProduction fails when a non-test file outside the component's own package
// names one of its test hooks: a hook production code calls can never be deleted.
func TestComponentTestHooksAreNotCalledInProduction(t *testing.T) {
	for _, c := range componentHooks {
		names := componentHookNames(t, c.file)
		pkgDir := filepath.Dir(filepath.Join(serverDir, c.file))
		root := filepath.Join(serverDir, "internal")
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || filepath.Dir(path) == pkgDir {
				return nil
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(serverDir, path)
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok || !slices.Contains(names, sel.Sel.Name) {
					return true
				}
				t.Errorf("RULE component-test-hooks %s names %s, a test hook of %s WHY production code that calls a "+
					"hook keeps it alive forever FIX %s", rel, sel.Sel.Name, c.file, componentHooksHint)
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// componentHookNames are the names hooks.go declares: its top-level functions and its methods, each once.
func componentHookNames(t *testing.T, file string) []string {
	t.Helper()
	path := filepath.Join(serverDir, file)
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v (a component that has no hooks left takes its row off componentHooks)", file, err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Name.Name != "init" {
				out = append(out, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					out = append(out, s.Name.Name)
				case *ast.ValueSpec:
					for _, id := range s.Names {
						out = append(out, id.Name)
					}
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// The names the root package still re-exports from a component's package, in the one file that holds them: the file
// only shrinks (docs/server/architecture.md "The assistant root package"), so the names are listed here and a PR may
// only take one off. A type that moves down later is named from the package it moved to, where it is used; the root
// ratchet counts files and fields, not alias specs, so without this list a PR could grow the file and pass.

// componentAliases are the alias files and exactly the names each declares now.
var componentAliases = []struct {
	file  string
	names []string
}{
	{"internal/assistant/aliases_platform.go", []string{"Store"}}, // the platform base (#22547)
}

// TestComponentAliasesOnlyShrink fails when an alias file declares a name its row does not, and reports a row with a
// name the file no longer declares so it is taken off.
func TestComponentAliasesOnlyShrink(t *testing.T) {
	for _, a := range componentAliases {
		got := componentHookNames(t, a.file)
		want := slices.Sorted(slices.Values(a.names))
		for _, name := range got {
			if !slices.Contains(want, name) {
				t.Errorf("RULE component-aliases %s declares %s WHY the file only shrinks: an alias of a moved type "+
					"keeps the root package naming it FIX name %s from the package it moved to, where it is used "+
					"(docs/server/architecture.md \"The assistant root package\")", a.file, name, name)
			}
		}
		for _, name := range want {
			if !slices.Contains(got, name) {
				t.Errorf("%s no longer declares %s: take it off componentAliases, so it cannot come back", a.file, name)
			}
		}
	}
}
