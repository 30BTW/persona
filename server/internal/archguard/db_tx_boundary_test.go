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

// dbTxBoundaryViolation describes one structural R1/R2 transaction-boundary violation (#18578).
type dbTxBoundaryViolation struct {
	Rule string
	File string
	Line int
	Msg  string
}

var bannedReentrantSymbols = []string{
	"WithConversationEpoch",
	"WithDrainedConversationEpoch",
	"WithTodoRecoverySweep",
	"WithExternalInboxSweep",
}

// checkDBTxBoundaryAST enforces the #18578 structural rules over parsed Go files:
//   - db-tx-callback-no-tx (R2): an exported With* function/method that starts a transaction
//     must not invoke a callback parameter whose signature omits pgx.Tx.
//   - db-pure-callback-no-ctx (R2): a transaction-bearing function/method that invokes a
//     non-tx callback (e.g. a pure in-memory guard) must not pass or accept context.Context
//     in that callback signature.
//   - db-rows-callback (R1): a function/method must not invoke a callback parameter while
//     iterating an open pgx.Rows (`for rows.Next()`).
//   - db-banned-symbol: removed legacy re-entrant lock wrappers must never reappear.
func checkDBTxBoundaryAST(fset *token.FileSet, files map[string]*ast.File) []dbTxBoundaryViolation {
	var out []dbTxBoundaryViolation
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		f := files[name]
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Type == nil {
				continue
			}
			// Rule 4: banned historical symbol names.
			for _, banned := range bannedReentrantSymbols {
				if fn.Name.Name == banned {
					pos := fset.Position(fn.Pos())
					out = append(out, dbTxBoundaryViolation{
						Rule: "db-banned-symbol",
						File: name,
						Line: pos.Line,
						Msg:  "banned re-entrant transaction wrapper " + banned + " must not be reintroduced (#18578)",
					})
				}
			}

			cbParams := funcCallbackParams(fn.Type)
			if len(cbParams) == 0 {
				continue
			}

			// Rule 3: invoking a callback parameter inside `for <rows>.Next()`.
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				forStmt, ok := n.(*ast.ForStmt)
				if !ok || !isRowsNextCall(forStmt.Cond) {
					return true
				}
				ast.Inspect(forStmt.Body, func(inner ast.Node) bool {
					call, ok := inner.(*ast.CallExpr)
					if !ok {
						return true
					}
					if id, ok := call.Fun.(*ast.Ident); ok {
						if _, isCB := cbParams[id.Name]; isCB {
							pos := fset.Position(call.Pos())
							out = append(out, dbTxBoundaryViolation{
								Rule: "db-rows-callback",
								File: name,
								Line: pos.Line,
								Msg:  fn.Name.Name + " invokes callback " + id.Name + " while holding open pgx.Rows",
							})
						}
					}
					return true
				})
				return true
			})

			if !startsDBTransaction(fn.Body) {
				continue
			}

			for paramName, ft := range cbParams {
				if !callsIdent(fn.Body, paramName) {
					continue
				}
				hasTx := funcTypeHasParamMatching(ft, isPgxTxExpr)
				hasCtx := funcTypeHasParamMatching(ft, isContextExpr)

				// Rule 1: exported With* holding a transaction must pass pgx.Tx to its callback.
				if ast.IsExported(fn.Name.Name) && strings.HasPrefix(fn.Name.Name, "With") && !hasTx {
					pos := fset.Position(fn.Pos())
					out = append(out, dbTxBoundaryViolation{
						Rule: "db-tx-callback-no-tx",
						File: name,
						Line: pos.Line,
						Msg:  fn.Name.Name + " holds a DB transaction and invokes callback " + paramName + " without passing pgx.Tx (R2)",
					})
				}
				// Rule 2: non-tx callbacks invoked inside a transaction must never accept context.Context.
				if !hasTx && hasCtx {
					pos := fset.Position(fn.Pos())
					out = append(out, dbTxBoundaryViolation{
						Rule: "db-pure-callback-no-ctx",
						File: name,
						Line: pos.Line,
						Msg:  fn.Name.Name + " holds a DB transaction and invokes non-tx callback " + paramName + " that accepts context.Context (R2)",
					})
				}
			}
		}
	}
	return out
}

func funcCallbackParams(ft *ast.FuncType) map[string]*ast.FuncType {
	out := map[string]*ast.FuncType{}
	if ft.Params == nil {
		return out
	}
	for _, field := range ft.Params.List {
		sub, ok := field.Type.(*ast.FuncType)
		if !ok {
			continue
		}
		for _, id := range field.Names {
			out[id.Name] = sub
		}
	}
	return out
}

func funcTypeHasParamMatching(ft *ast.FuncType, match func(ast.Expr) bool) bool {
	if ft == nil || ft.Params == nil {
		return false
	}
	for _, field := range ft.Params.List {
		if match(field.Type) {
			return true
		}
	}
	return false
}

func isPgxTxExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "pgx" && sel.Sel.Name == "Tx"
}

func isContextExpr(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "context" && sel.Sel.Name == "Context"
}

func isRowsNextCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Next" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && strings.Contains(strings.ToLower(id.Name), "row")
}

func startsDBTransaction(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			switch fun.Sel.Name {
			case "Begin", "BeginTx", "BeginFunc", "BeginTxFunc", "Transaction", "TransactionContext", "ReadSnapshot", "txFunc":
				found = true
				return false
			}
		case *ast.Ident:
			switch fun.Name {
			case "ReadSnapshot", "conversationTransaction":
				found = true
				return false
			}
		}
		return true
	})
	return found
}

func callsIdent(body *ast.BlockStmt, name string) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if found {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
			found = true
			return false
		}
		return true
	})
	return found
}

// scanDBTxBoundary checks transaction and row callbacks in db, externalsourcestore,
// and every package under assistant/task. It checks for banned wrappers throughout internal.
func scanDBTxBoundary(internalRoot string) ([]dbTxBoundaryViolation, error) {
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	var violations []dbTxBoundaryViolation
	err := filepath.WalkDir(internalRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(internalRoot, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		source := string(raw)
		for _, sym := range bannedReentrantSymbols {
			if offset := strings.Index(source, sym); offset >= 0 {
				violations = append(violations, dbTxBoundaryViolation{
					Rule: "db-banned-symbol",
					File: name,
					Line: 1 + strings.Count(source[:offset], "\n"),
					Msg:  "still references removed symbol " + sym,
				})
			}
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		if dir == "db" || dir == "assistant/externalsourcestore" || under(dir, "assistant/task") {
			parsed, err := parser.ParseFile(fset, path, raw, 0)
			if err != nil {
				return err
			}
			files[name] = parsed
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return append(violations, checkDBTxBoundaryAST(fset, files)...), nil
}

func TestDBTxBoundaryGuardProduction(t *testing.T) {
	t.Parallel()
	violations, err := scanDBTxBoundary("..")
	if err != nil {
		t.Fatalf("walk server/internal: %v", err)
	}
	for _, v := range violations {
		t.Errorf("[%s] internal/%s:%d: %s", v.Rule, v.File, v.Line, v.Msg)
	}
}

// TestDBTxBoundaryGuardCatchesPlantedViolations exercises the production scan
// with both prohibited and allowed callback patterns.
func TestDBTxBoundaryGuardCatchesPlantedViolations(t *testing.T) {
	planted := map[string]string{
		"db/bad_with_no_tx.go": `package db
import (
	"context"
	"github.com/jackc/pgx/v5"
)
func (d *DB) WithLeakyLock(ctx context.Context, fn func() error) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error { return fn() })
}
`,
		"assistant/task/events/store/bad_guard_with_ctx.go": `package store
import (
	"context"
	"github.com/jackc/pgx/v5"
)
func (d *DB) SaveWithCtxGuard(ctx context.Context, guard func(context.Context) error) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error { return guard(ctx) })
}
`,
		"assistant/task/bad_rows_callback.go": `package task
import "context"
func (d *DB) StreamItems(ctx context.Context, each func([]byte) error) error {
	rows, err := d.pool.Query(ctx, "SELECT data FROM t")
	if err != nil { return err }
	defer rows.Close()
	for rows.Next() {
		if err := each(rows.RawValues()[0]); err != nil { return err }
	}
	return rows.Err()
}
`,
		"assistant/bad_banned_name.go": `package assistant
import "context"
func (d *DB) WithTodoRecoverySweep(ctx context.Context, fn func() error) error { return fn() }
`,
		"assistant/task/events/good_compliant.go": `package events
import (
	"bytes"
	"context"
	"github.com/jackc/pgx/v5"
)
func (d *DB) WithProperTx(ctx context.Context, fn func(pgx.Tx) error) error {
	return d.Transaction(ctx, func(tx pgx.Tx) error { return fn(tx) })
}
func (d *DB) SafeOwnedItems(ctx context.Context, each func([]byte) error) error {
	rows, err := d.pool.Query(ctx, "SELECT data FROM t")
	if err != nil { return err }
	var out [][]byte
	for rows.Next() {
		out = append(out, bytes.Clone(rows.RawValues()[0]))
	}
	rows.Close()
	for _, b := range out {
		if err := each(b); err != nil { return err }
	}
	return nil
}
`,
	}

	// The AST scan excludes neighboring packages, test files, and testdata.
	bad := planted["assistant/task/bad_rows_callback.go"]
	planted["assistant/taskrunner/outside.go"] = bad
	planted["assistant/task/events/ignored_test.go"] = bad
	planted["assistant/task/testdata/ignored.go"] = bad

	root := t.TempDir()
	for name, src := range planted {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	got, err := scanDBTxBoundary(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"db-tx-callback-no-tx@bad_with_no_tx.go":        false,
		"db-pure-callback-no-ctx@bad_guard_with_ctx.go": false,
		"db-rows-callback@bad_rows_callback.go":         false,
		"db-banned-symbol@bad_banned_name.go":           false,
	}
	for _, v := range got {
		key := v.Rule + "@" + filepath.Base(v.File)
		if _, expected := want[key]; !expected {
			t.Errorf("unexpected finding (false positive): %s (line %d: %s)", key, v.Line, v.Msg)
			continue
		}
		want[key] = true
	}
	for key, seen := range want {
		if !seen {
			t.Errorf("planted violation %s was NOT caught", key)
		}
	}
}
