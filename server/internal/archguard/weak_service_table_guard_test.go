package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The assistant root once isolated per-Service state without widening the Service struct through package-level
// weak-keyed side tables: a global map keyed by weak.Pointer[Service] (or a strong *Service key) plus weak.Make and
// runtime cleanup. The task-domain freeze left exactly two such historical tables, in the to-do domain. This guard
// is shrink-only: no new file may carry a Service-keyed weak/global side table, and the two frozen files may not
// grow; their counts are pinned exactly so a removal must lower the row and a file that reaches zero loses its
// exemption. The pattern must disappear with the frozen task domain rather than spread.
//
// The scan is syntax-only over non-test production files under internal/assistant (every build variant): comments
// and string literals are not sites.

// weakSideTableFrozen are the only files allowed to carry the pattern, keyed by path relative to the server module.
// The count is the exact number of AST sites weakServiceSites finds (weak.Pointer[Service] references, weak.Make
// calls and direct map[*Service] keys). It only falls.
var weakSideTableFrozen = map[string]int{
	"internal/assistant/todo_blockers_reconcile.go": 4,
	"internal/assistant/todo_v2_attention_gate.go":  4,
}

type weakServiceSite struct {
	path string // server-relative path
	line int
	kind string
}

// isRootServiceType says e is the root Service type or *Service, written exactly that way. A subpackage's own
// Service is a different type and cannot be the root's key; the banned root side table names the root ident.
func isRootServiceType(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name == "Service"
	case *ast.StarExpr:
		return isRootServiceType(t.X)
	}
	return false
}

// weakServiceSites finds the prohibited machinery in one parsed file. path is recorded as given (the caller uses
// the server-relative key).
func weakServiceSites(path string, src []byte) ([]weakServiceSite, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		return nil, err
	}
	return weakServiceSitesIn(path, fset, f), nil
}

func weakServiceSitesIn(path string, fset *token.FileSet, f *ast.File) []weakServiceSite {
	var sites []weakServiceSite
	add := func(pos token.Pos, kind string) {
		sites = append(sites, weakServiceSite{path: path, line: fset.Position(pos).Line, kind: kind})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.IndexExpr:
			// weak.Pointer[Service] / weak.Pointer[*Service]
			if sel, ok := x.X.(*ast.SelectorExpr); ok && isWeakSelector(sel, "Pointer") && isRootServiceType(x.Index) {
				add(x.Pos(), "weak.Pointer[Service]")
			}
		case *ast.CallExpr:
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && isWeakSelector(sel, "Make") {
				add(x.Pos(), "weak.Make")
			}
		case *ast.MapType:
			if isRootServiceType(x.Key) {
				add(x.Pos(), "map[*Service] side table")
			}
		}
		return true
	})
	return sites
}

// isWeakSelector reports sel is weak.<name> (the weak package is imported as weak in these files).
func isWeakSelector(sel *ast.SelectorExpr, name string) bool {
	if sel.Sel == nil || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "weak"
}

// weakAssistantSites are the sites of every non-test .go file under internal/assistant that has any, by the file's path
// relative to the server module. Both guards of the tree read them, and neither changes them.
var weakAssistantSites = sync.OnceValues(func() (map[string][]weakServiceSite, error) {
	sitesByFile := map[string][]weakServiceSite{}
	err := sourceScan{root: filepath.Join(serverDir, "internal", "assistant"),
		skip: func(_ string, d fs.DirEntry) bool { return d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") },
	}.each(func(f scannedFile) error {
		rel := serverPath(f.path)
		if sites := weakServiceSitesIn(rel, f.fset, f.ast); len(sites) > 0 {
			sitesByFile[rel] = sites
		}
		return nil
	})
	return sitesByFile, err
})

// weakSideTableProblems judges scanned sites against the frozen exact counts. It is pure so the planted tests can
// exercise the blocking logic without a worktree.
func weakSideTableProblems(sitesByFile map[string][]weakServiceSite) []string {
	var problems []string
	for rel, sites := range sitesByFile {
		if len(sites) == 0 {
			continue
		}
		frozen, allowed := weakSideTableFrozen[rel]
		switch {
		case !allowed:
			for _, s := range sites {
				problems = append(problems, "NEW "+rel+":"+strconv.Itoa(s.line)+" "+s.kind)
			}
		case len(sites) > frozen:
			problems = append(problems, rel+" grew to "+strconv.Itoa(len(sites))+" sites, above its frozen "+
				strconv.Itoa(frozen))
		case len(sites) < frozen:
			problems = append(problems, rel+" shrank to "+strconv.Itoa(len(sites))+" sites; lower the frozen count "+
				"in weakSideTableFrozen in the same change (remove the row at zero)")
		}
	}
	// Every frozen row must still correspond to a file that carries the pattern.
	for rel := range weakSideTableFrozen {
		if len(sitesByFile[rel]) == 0 {
			problems = append(problems, rel+" has no weak Service side-table site left; remove its weakSideTableFrozen row")
		}
	}
	return problems
}

func TestNoNewWeakServiceSideTables(t *testing.T) {
	t.Parallel()
	sitesByFile, err := weakAssistantSites()
	if err != nil {
		t.Fatal(err)
	}
	if problems := weakSideTableProblems(sitesByFile); len(problems) > 0 {
		t.Errorf("assistant keeps a shrink-only freeze on Service-keyed weak/global side tables:\n  %s\n"+
			"WHY per-Service business state belongs in the component the Service constructs and owns (a field or a "+
			"constructor-injected book), not a package-level weak.Pointer[Service]/map[*Service] registry.\n"+
			"FIX move the state into its domain component; the only allowed sites are the two frozen to-do files, "+
			"which may only shrink. Never add a third file or a new site.",
			strings.Join(problems, "\n  "))
	}
}
