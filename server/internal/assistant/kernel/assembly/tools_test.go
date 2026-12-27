package assembly_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/devicelist/machinetools"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/repository/catalogtools"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/views"
)

// centralNames are the string literals of file's toolNames list and of the case clauses of its functions.
func centralNames(t *testing.T, file string) (listed, cases []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", file), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	literals := func(exprs []ast.Expr) (out []string) {
		for _, e := range exprs {
			if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				s, _ := strconv.Unquote(lit.Value)
				out = append(out, s)
			}
		}
		return out
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.ValueSpec:
			if n.Names[0].Name == "toolNames" {
				listed = literals(n.Values[0].(*ast.CompositeLit).Elts)
			}
		case *ast.CaseClause:
			cases = append(cases, literals(n.List)...)
		}
		return true
	})
	return listed, cases
}

// A package that answers its own tools is the only place that names them: the central list and the central switch have
// none of them, and the whole list has each once.
func TestCentralFilesNameNoModuleTool(t *testing.T) {
	listed, cases := centralNames(t, "tools.go")
	if len(listed) < 50 || !slices.Contains(cases, "agents_list") {
		t.Fatalf("read %d listed names and %d cases of tools.go", len(listed), len(cases))
	}
	owned := slices.Concat(schedule.ToolNames(), machinetools.ToolNames(), models.ToolNames(), catalogtools.ToolNames(), views.ToolNames())
	all := assembly.ToolNames(listed)
	if len(all) != len(listed)+len(owned) {
		t.Fatalf("the whole list has %d names, want %d and %d", len(all), len(listed), len(owned))
	}
	for _, name := range owned {
		if slices.Contains(listed, name) || slices.Contains(cases, name) {
			t.Errorf("tools.go names %s, which its own package answers", name)
		}
		if i := slices.Index(all, name); i < 0 || slices.Contains(all[i+1:], name) {
			t.Errorf("the whole list does not have %s once", name)
		}
	}
}
