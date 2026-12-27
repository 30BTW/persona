// logsecretguard.go enforces that credential values are never written to
// logging or error sinks across top-level extensions/. It is a small AST
// scanner with a shrink-only baseline.
//
// The gate is deliberately conservative: it only treats a value as a
// credential when it comes from a high-certainty source (a sensitive
// Authorization/Cookie/API-key header read, a sensitive environment variable,
// or an identifier/field whose name clearly denotes a raw credential such as
// apiKey, accessToken, clientSecret or password) and the same value reaches a
// log/slog/fmt/error sink. Length checks, emptiness tests, boolean predicates,
// explicit redaction/hashing helpers and %t formatting are treated as safe,
// so counting a token or proving it is non-empty never fails the gate.
//
// Call resolution follows the real import graph (stdlib log, log/slog, fmt and
// os, plus errors) and local shadowing of package names is respected, so a
// business type method named Error/Info is never mistaken for a logger.
package httpguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// logSecretGuardKindLeak classifies a credential value reaching a sink.
const logSecretGuardKindLeak FindingKind = "log_secret_leak"

// logSecretGuardBaselineFilename is the shrink-only baseline file name.
const logSecretGuardBaselineFilename = "log_secret_baseline.json"

// logSecretGuardBaselinePath is the repository-relative baseline path.
const logSecretGuardBaselinePath = "tools/httpguard/" + logSecretGuardBaselineFilename

// logSecretGuardBaselineDescription documents the baseline contract.
const logSecretGuardBaselineDescription = "Shrink-only baseline of credential values (Authorization/Cookie/API-key headers, sensitive environment variables, and credential-named identifiers/fields such as apiKey/accessToken/clientSecret/password) reaching log, slog, fmt stdout/stderr, or error constructors in extensions/ non-test Go code. Counts may stay the same or decrease, never increase; files not listed allow 0. Never log raw credentials; log only length, presence booleans, or a redacted/hashed form."

// logSecretGuardAnalyzer holds per-file import and constant tables.
type logSecretGuardAnalyzer struct {
	fset     *token.FileSet
	relPath  string
	file     *ast.File
	findings []Finding

	// pkgNames maps a local package name to its import path.
	pkgNames map[string]string
	// dotPaths lists import paths imported with a dot.
	dotPaths map[string]bool
	// consts maps a constant name to its best-effort string value.
	consts map[string]string

	// abbrevOK permits the abbreviated identifier "tok" to count as a
	// credential while inspecting a value whose slog key is sensitive.
	abbrevOK bool

	// loggerVars names local values statically typed as *slog.Logger.
	loggerVars map[string]bool
}

// logSecretGuardScanFile parses one Go source buffer and returns credential
// leak findings. It is the prefixed public entry point for the guard.
func LogSecretGuardScanFile(relPath string, src []byte) ([]Finding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	return logSecretGuardScanParsedFile(fset, relPath, file), nil
}

// logSecretGuardScanExtensionsDir walks extensions/ and scans every non-test
// Go file outside testdata, returning findings and the number of files checked.
func logSecretGuardScanExtensionsDir(repoRoot string) ([]Finding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []Finding
	checked := 0
	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(repoRoot, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		fileFindings, err := LogSecretGuardScanFile(rel, src)
		if err != nil {
			return err
		}
		findings = append(findings, fileFindings...)
		checked++
		return nil
	})
	if err != nil {
		return nil, checked, err
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].File != findings[j].File {
			return findings[i].File < findings[j].File
		}
		if findings[i].Line != findings[j].Line {
			return findings[i].Line < findings[j].Line
		}
		return findings[i].Detail < findings[j].Detail
	})
	return findings, checked, nil
}

// logSecretGuardScanParsedFile runs the analyzer over a parsed file.
func logSecretGuardScanParsedFile(fset *token.FileSet, relPath string, file *ast.File) []Finding {
	a := &logSecretGuardAnalyzer{
		fset:     fset,
		relPath:  relPath,
		file:     file,
		pkgNames: map[string]string{},
		dotPaths: map[string]bool{},
		consts:   map[string]string{},
	}
	a.collectImports()
	a.collectConsts()
	a.scanPackageLevel()
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		a.analyzeFunc(fn)
	}
	return a.findings
}

// logSecretGuardCollectImports builds local-name -> import-path resolution.
func (a *logSecretGuardAnalyzer) collectImports() {
	for _, spec := range a.file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		if spec.Name == nil {
			name := filepath.Base(path)
			a.pkgNames[name] = path
			continue
		}
		switch spec.Name.Name {
		case "_":
			continue
		case ".":
			a.dotPaths[path] = true
		default:
			a.pkgNames[spec.Name.Name] = path
		}
	}
}

// logSecretGuardCollectConsts records string constants declared at file scope
// and inside functions (the latter is added per function too). Best effort:
// only plain single-string constants are recorded.
func (a *logSecretGuardAnalyzer) collectConsts() {
	for _, decl := range a.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if v, ok := logSecretGuardEvalStringExpr(vs.Values[i]); ok {
						a.consts[name.Name] = v
					}
				}
			}
		}
	}
}

// logSecretGuardEvalStringExpr evaluates a literal string expression.
func logSecretGuardEvalStringExpr(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if s, err := strconv.Unquote(x.Value); err == nil {
				return s, true
			}
		}
	case *ast.ParenExpr:
		return logSecretGuardEvalStringExpr(x.X)
	}
	return "", false
}

// logSecretGuardPackageShadowNames returns top-level names that could shadow
// an imported package name inside every function (package-level vars/funcs).
func (a *logSecretGuardAnalyzer) packageShadowNames() map[string]bool {
	names := map[string]bool{}
	for _, decl := range a.file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			names[d.Name.Name] = true
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if vs, ok := spec.(*ast.ValueSpec); ok {
					for _, n := range vs.Names {
						names[n.Name] = true
					}
				}
			}
		}
	}
	return names
}

// logSecretGuardFuncBoundNames collects every identifier declared in a
// function, so a local variable named log/fmt/os/slog shadows the package.
func logSecretGuardFuncBoundNames(fn *ast.FuncDecl) map[string]bool {
	bound := map[string]bool{}
	addFieldList := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, field := range fl.List {
			for _, n := range field.Names {
				bound[n.Name] = true
			}
		}
	}
	addFieldList(fn.Recv)
	if fn.Type != nil {
		addFieldList(fn.Type.Params)
		addFieldList(fn.Type.Results)
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			for _, lhs := range x.Lhs {
				if id, ok := lhs.(*ast.Ident); ok {
					bound[id.Name] = true
				}
			}
		case *ast.ValueSpec:
			for _, n := range x.Names {
				bound[n.Name] = true
			}
		case *ast.RangeStmt:
			if id, ok := x.Key.(*ast.Ident); ok {
				bound[id.Name] = true
			}
			if id, ok := x.Value.(*ast.Ident); ok {
				bound[id.Name] = true
			}
		case *ast.TypeSwitchStmt:
			if a, ok := x.Assign.(*ast.AssignStmt); ok {
				for _, lhs := range a.Lhs {
					if id, ok := lhs.(*ast.Ident); ok {
						bound[id.Name] = true
					}
				}
			}
		case *ast.FuncLit:
			// Parameters of nested literals are still local shadow names;
			// collecting them only makes resolution more conservative.
			if x.Type != nil {
				addFieldList(x.Type.Params)
			}
		}
		return true
	})
	return bound
}

// logSecretGuardScanPackageLevel scans calls in package-level initializers
// (var x = log.Printf(...)).
func (a *logSecretGuardAnalyzer) scanPackageLevel() {
	shadow := a.packageShadowNames()
	for _, decl := range a.file.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, v := range vs.Values {
				a.scanExpr(v, map[string]bool{}, map[string]bool{}, shadow)
			}
		}
	}
}

// analyzeFunc walks a function body in source order so simple assignments
// propagate credential taint to later sink calls.
func (a *logSecretGuardAnalyzer) analyzeFunc(fn *ast.FuncDecl) {
	shadow := a.packageShadowNames()
	for n := range logSecretGuardFuncBoundNames(fn) {
		shadow[n] = true
	}
	tainted := map[string]bool{}
	writers := map[string]bool{}
	loggerVars := map[string]bool{}
	a.collectLoggerVars(fn, shadow, loggerVars)
	a.loggerVars = loggerVars
	defer func() { a.loggerVars = nil }()
	// Local constants inside the function are resolvable for env/header args.
	localConsts := map[string]string{}
	a.collectLocalConsts(fn.Body, localConsts)
	saved := a.consts
	a.consts = localConsts
	defer func() { a.consts = saved }()
	a.walkBlock(fn.Body.List, tainted, writers, shadow)
}

func (a *logSecretGuardAnalyzer) collectLocalConsts(body *ast.BlockStmt, out map[string]string) {
	ast.Inspect(body, func(n ast.Node) bool {
		gd, ok := n.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			return true
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, name := range vs.Names {
				if i < len(vs.Values) {
					if v, ok := logSecretGuardEvalStringExpr(vs.Values[i]); ok {
						out[name.Name] = v
					}
				}
			}
		}
		return true
	})
}

// walkBlock processes statements sequentially.
func (a *logSecretGuardAnalyzer) walkBlock(list []ast.Stmt, tainted, writers map[string]bool, shadow map[string]bool) {
	for _, stmt := range list {
		a.walkStmt(stmt, tainted, writers, shadow)
	}
}

func (a *logSecretGuardAnalyzer) walkStmt(stmt ast.Stmt, tainted, writers map[string]bool, shadow map[string]bool) {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		a.walkBlock(s.List, tainted, writers, shadow)
	case *ast.AssignStmt:
		a.handleAssign(s, tainted, writers, shadow)
	case *ast.DeclStmt:
		if gd, ok := s.Decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, v := range vs.Values {
					a.scanExpr(v, tainted, writers, shadow)
					if i < len(vs.Names) && a.exprCarriesSecret(v, tainted, shadow) {
						tainted[vs.Names[i].Name] = true
					}
					if i < len(vs.Names) && a.isWriterExpr(v, writers, shadow) {
						writers[vs.Names[i].Name] = true
					}
				}
			}
		}
	case *ast.IfStmt:
		if s.Init != nil {
			a.walkStmt(s.Init, tainted, writers, shadow)
		}
		a.scanExpr(s.Cond, tainted, writers, shadow)
		a.walkBlock(s.Body.List, tainted, writers, shadow)
		if s.Else != nil {
			a.walkStmt(s.Else, tainted, writers, shadow)
		}
	case *ast.ForStmt:
		if s.Init != nil {
			a.walkStmt(s.Init, tainted, writers, shadow)
		}
		if s.Cond != nil {
			a.scanExpr(s.Cond, tainted, writers, shadow)
		}
		a.walkBlock(s.Body.List, tainted, writers, shadow)
		if s.Post != nil {
			a.walkStmt(s.Post, tainted, writers, shadow)
		}
	case *ast.RangeStmt:
		a.scanExpr(s.X, tainted, writers, shadow)
		a.walkBlock(s.Body.List, tainted, writers, shadow)
	case *ast.SwitchStmt:
		if s.Init != nil {
			a.walkStmt(s.Init, tainted, writers, shadow)
		}
		if s.Tag != nil {
			a.scanExpr(s.Tag, tainted, writers, shadow)
		}
		for _, cc := range s.Body.List {
			cl, ok := cc.(*ast.CaseClause)
			if !ok {
				continue
			}
			for _, e := range cl.List {
				a.scanExpr(e, tainted, writers, shadow)
			}
			a.walkBlock(cl.Body, tainted, writers, shadow)
		}
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			a.walkStmt(s.Init, tainted, writers, shadow)
		}
		a.walkBlock(s.Body.List, tainted, writers, shadow)
	case *ast.SelectStmt:
		for _, cc := range s.Body.List {
			cl, ok := cc.(*ast.CommClause)
			if !ok {
				continue
			}
			if cl.Comm != nil {
				a.walkStmt(cl.Comm, tainted, writers, shadow)
			}
			a.walkBlock(cl.Body, tainted, writers, shadow)
		}
	case *ast.ReturnStmt:
		for _, e := range s.Results {
			a.scanExpr(e, tainted, writers, shadow)
		}
	case *ast.ExprStmt:
		a.scanExpr(s.X, tainted, writers, shadow)
	case *ast.GoStmt:
		a.scanExpr(s.Call, tainted, writers, shadow)
	case *ast.DeferStmt:
		a.scanExpr(s.Call, tainted, writers, shadow)
	case *ast.SendStmt:
		a.scanExpr(s.Chan, tainted, writers, shadow)
		a.scanExpr(s.Value, tainted, writers, shadow)
	case *ast.LabeledStmt:
		a.walkStmt(s.Stmt, tainted, writers, shadow)
	case *ast.IncDecStmt:
		a.scanExpr(s.X, tainted, writers, shadow)
	default:
		// Fall back to visiting calls without statement ordering.
		ast.Inspect(stmt, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				a.checkCall(call, tainted, writers, shadow)
			}
			return true
		})
	}
}

// handleAssign propagates credential taint and stdout/stderr writer aliases.
func (a *logSecretGuardAnalyzer) handleAssign(s *ast.AssignStmt, tainted, writers map[string]bool, shadow map[string]bool) {
	// Scan RHS calls first so a sink on the right is reported with the
	// pre-assignment taint map.
	for _, rhs := range s.Rhs {
		a.scanExpr(rhs, tainted, writers, shadow)
	}
	if len(s.Lhs) == len(s.Rhs) {
		for i, lhs := range s.Lhs {
			id, ok := lhs.(*ast.Ident)
			if !ok || id.Name == "_" {
				continue
			}
			if a.exprCarriesSecret(s.Rhs[i], tainted, shadow) {
				tainted[id.Name] = true
			}
			if a.isWriterExpr(s.Rhs[i], writers, shadow) {
				writers[id.Name] = true
			}
		}
		return
	}
	// Multi-value RHS (e.g. token, err := lookup()). A credential source call
	// taints every simple identifier on the left.
	if len(s.Rhs) == 1 {
		call, ok := s.Rhs[0].(*ast.CallExpr)
		if ok && a.isSecretSourceCall(call, shadow) {
			for _, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					tainted[id.Name] = true
				}
			}
		}
		if ok && a.isWriterExpr(call, writers, shadow) {
			for _, lhs := range s.Lhs {
				if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
					writers[id.Name] = true
				}
			}
		}
	}
}

// scanExpr walks an expression and checks every call it contains as a sink.
func (a *logSecretGuardAnalyzer) scanExpr(e ast.Expr, tainted, writers map[string]bool, shadow map[string]bool) {
	if e == nil {
		return
	}
	ast.Inspect(e, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		a.checkCall(call, tainted, writers, shadow)
		return true
	})
}

// checkCall classifies a call as a sink and reports credential arguments.
func (a *logSecretGuardAnalyzer) checkCall(call *ast.CallExpr, tainted, writers map[string]bool, shadow map[string]bool) {
	if a.checkStdlibCall(call, tainted, writers, shadow) {
		return
	}
	if a.checkLoggerMethod(call, tainted, shadow) {
		return
	}
	if a.checkErrorCall(call, tainted, shadow) {
		return
	}
}

// logSecretGuardCallName resolves a selector or bare identifier callee to its
// terminal name and, for package selectors, the package local name.
func logSecretGuardCallName(fun ast.Expr) (pkg string, name string, isSelector bool) {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		name = f.Sel.Name
		if id, ok := f.X.(*ast.Ident); ok {
			pkg = id.Name
		}
		return pkg, name, true
	case *ast.Ident:
		return "", f.Name, false
	}
	return "", "", false
}

// logSecretGuardImportPath resolves a package local name to its import path,
// respecting local shadowing.
func (a *logSecretGuardAnalyzer) importPath(pkg string, shadow map[string]bool) (string, bool) {
	if pkg == "" || shadow[pkg] {
		return "", false
	}
	p, ok := a.pkgNames[pkg]
	return p, ok
}

// logSecretGuardIsDotImported reports whether a bare function name belongs
// to a dot-imported package among the supported ones.
func (a *logSecretGuardAnalyzer) dotImportPath(name string) (string, bool) {
	for path := range a.dotPaths {
		if logSecretGuardPackageFuncs(path, name) {
			return path, true
		}
	}
	return "", false
}

func logSecretGuardPackageFuncs(path, name string) bool {
	switch path {
	case "log":
		return logSecretGuardLogMethods[name]
	case "log/slog":
		return logSecretGuardSlogMethods[name]
	case "fmt":
		return logSecretGuardFmtMethods[name]
	case "errors":
		return logSecretGuardErrorsMethods[name]
	}
	return false
}

var logSecretGuardLogMethods = map[string]bool{
	"Print": true, "Printf": true, "Println": true,
	"Fatal": true, "Fatalf": true, "Fatalln": true,
	"Panic": true, "Panicf": true, "Panicln": true,
}

var logSecretGuardSlogMethods = map[string]bool{
	"Info": true, "Debug": true, "Warn": true, "Error": true, "Log": true,
	"InfoContext": true, "DebugContext": true, "WarnContext": true,
	"ErrorContext": true, "LogContext": true, "LogAttrs": true,
}

var logSecretGuardFmtMethods = map[string]bool{
	"Print": true, "Printf": true, "Println": true,
	"Fprint": true, "Fprintf": true, "Fprintln": true,
}

var logSecretGuardErrorsMethods = map[string]bool{
	"New": true, "Errorf": true,
}

// checkStdlibCall handles log, log/slog and fmt package-level calls.
func (a *logSecretGuardAnalyzer) checkStdlibCall(call *ast.CallExpr, tainted, writers map[string]bool, shadow map[string]bool) bool {
	pkg, name, isSelector := logSecretGuardCallName(call.Fun)

	if isSelector {
		path, ok := a.importPath(pkg, shadow)
		if !ok {
			return false
		}
		switch path {
		case "log":
			if logSecretGuardLogMethods[name] {
				a.inspectPlainSink(call, name, 0, tainted, shadow)
				return true
			}
		case "log/slog":
			if logSecretGuardSlogMethods[name] {
				a.inspectSlogSink(call, name, tainted, shadow)
				return true
			}
		case "fmt":
			switch name {
			case "Print", "Println", "Printf":
				if name == "Printf" {
					a.inspectFormattedSink(call, name, 0, tainted, shadow)
				} else {
					a.inspectPlainSink(call, name, 0, tainted, shadow)
				}
				return true
			case "Fprint", "Fprintln", "Fprintf":
				if !a.isWriterArg(call, 0, writers, shadow) {
					// Only os.Stdout/os.Stderr writes are in scope.
					return true
				}
				if name == "Fprintf" {
					a.inspectFormattedSink(call, name, 1, tainted, shadow)
				} else {
					a.inspectPlainSink(call, name, 1, tainted, shadow)
				}
				return true
			}
		}
		return false
	}

	// Bare identifier call through a dot import.
	path, ok := a.dotImportPath(name)
	if !ok {
		return false
	}
	switch path {
	case "log":
		if logSecretGuardLogMethods[name] {
			a.inspectPlainSink(call, name, 0, tainted, shadow)
		}
	case "log/slog":
		if logSecretGuardSlogMethods[name] {
			a.inspectSlogSink(call, name, tainted, shadow)
		}
	case "fmt":
		switch name {
		case "Printf":
			a.inspectFormattedSink(call, name, 0, tainted, shadow)
		case "Fprintf":
			if a.isWriterArg(call, 0, writers, shadow) {
				a.inspectFormattedSink(call, name, 1, tainted, shadow)
			}
		default:
			if logSecretGuardFmtMethods[name] {
				if name == "Fprint" || name == "Fprintln" {
					if a.isWriterArg(call, 0, writers, shadow) {
						a.inspectPlainSink(call, name, 1, tainted, shadow)
					}
				} else {
					a.inspectPlainSink(call, name, 0, tainted, shadow)
				}
			}
		}
	}
	return true
}

// checkErrorCall handles fmt.Errorf and errors.New/Errorf as error sinks.
func (a *logSecretGuardAnalyzer) checkErrorCall(call *ast.CallExpr, tainted, shadow map[string]bool) bool {
	pkg, name, isSelector := logSecretGuardCallName(call.Fun)
	if isSelector {
		path, ok := a.importPath(pkg, shadow)
		if !ok {
			return false
		}
		switch path {
		case "fmt":
			if name == "Errorf" {
				a.inspectFormattedSink(call, name, 0, tainted, shadow)
				return true
			}
		case "errors":
			if name == "New" {
				a.inspectPlainSink(call, name, 0, tainted, shadow)
				return true
			}
			if name == "Errorf" {
				a.inspectFormattedSink(call, name, 0, tainted, shadow)
				return true
			}
		}
		return false
	}
	path, ok := a.dotImportPath(name)
	if !ok {
		return false
	}
	if path == "errors" {
		if name == "New" {
			a.inspectPlainSink(call, name, 0, tainted, shadow)
		} else if name == "Errorf" {
			a.inspectFormattedSink(call, name, 0, tainted, shadow)
		}
		return true
	}
	if path == "fmt" && name == "Errorf" {
		a.inspectFormattedSink(call, name, 0, tainted, shadow)
		return true
	}
	return false
}

// checkLoggerMethod handles slog logger methods such as logger.Info and
// logger.ErrorContext. Receivers are restricted to known logger names or
// variables typed as *slog.Logger so err.Error()/http.Error stay out.
func (a *logSecretGuardAnalyzer) checkLoggerMethod(call *ast.CallExpr, tainted, shadow map[string]bool) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	name := sel.Sel.Name
	if !logSecretGuardSlogMethods[name] {
		return false
	}
	if len(call.Args) == 0 {
		return false
	}
	if !a.isLoggerReceiver(sel.X, shadow) {
		return false
	}
	a.inspectSlogSink(call, name, tainted, shadow)
	return true
}

// collectLoggerVars records parameters, results, receivers, typed locals and
// slog constructor assignments that hold a *slog.Logger.
func (a *logSecretGuardAnalyzer) collectLoggerVars(fn *ast.FuncDecl, shadow map[string]bool, out map[string]bool) {
	addFieldList := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, field := range fl.List {
			if a.isSlogLoggerType(field.Type, shadow) {
				for _, n := range field.Names {
					out[n.Name] = true
				}
			}
		}
	}
	addFieldList(fn.Recv)
	if fn.Type != nil {
		addFieldList(fn.Type.Params)
		addFieldList(fn.Type.Results)
	}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ValueSpec:
			if x.Type != nil && a.isSlogLoggerType(x.Type, shadow) {
				for _, name := range x.Names {
					out[name.Name] = true
				}
			}
		case *ast.AssignStmt:
			for i, rhs := range x.Rhs {
				call, ok := rhs.(*ast.CallExpr)
				if !ok || !a.isSlogConstructor(call, shadow) {
					continue
				}
				if i < len(x.Lhs) {
					if id, ok := x.Lhs[i].(*ast.Ident); ok {
						out[id.Name] = true
					}
				}
			}
		}
		return true
	})
}

// isSlogLoggerType reports whether an AST type is slog.Logger or *slog.Logger.
func (a *logSecretGuardAnalyzer) isSlogLoggerType(t ast.Expr, shadow map[string]bool) bool {
	switch x := t.(type) {
	case *ast.StarExpr:
		return a.isSlogLoggerType(x.X, shadow)
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		if !ok {
			return false
		}
		path, ok := a.importPath(id.Name, shadow)
		return ok && path == "log/slog" && x.Sel.Name == "Logger"
	}
	return false
}

// isSlogConstructor reports whether a call builds a *slog.Logger.
func (a *logSecretGuardAnalyzer) isSlogConstructor(call *ast.CallExpr, shadow map[string]bool) bool {
	pkg, name, isSel := logSecretGuardCallName(call.Fun)
	if !isSel {
		return false
	}
	path, ok := a.importPath(pkg, shadow)
	if !ok || path != "log/slog" {
		return false
	}
	return name == "New" || name == "Default" || name == "With"
}

// isLoggerReceiver reports whether a method receiver is a slog logger. It
// accepts a root identifier named logger/log/slog/logs or a selector field
// with such a name (for example a.log), and is conservative about everything
// else.
func (a *logSecretGuardAnalyzer) isLoggerReceiver(e ast.Expr, shadow map[string]bool) bool {
	switch x := e.(type) {
	case *ast.Ident:
		if a.loggerVars[x.Name] {
			return true
		}
		if shadow[x.Name] {
			return false
		}
		return logSecretGuardLoggerName(x.Name)
	case *ast.SelectorExpr:
		return logSecretGuardLoggerName(x.Sel.Name)
	}
	return false
}

func logSecretGuardLoggerName(name string) bool {
	n := strings.ToLower(name)
	switch n {
	case "logger", "slog", "slogger", "log", "logs", "logr":
		return true
	}
	return strings.HasSuffix(n, "logger") || strings.HasSuffix(n, "slog")
}

// logSecretGuardIsWriterExpr reports whether an expression is os.Stdout or
// os.Stderr (directly or via a tracked local alias).
func (a *logSecretGuardAnalyzer) isWriterExpr(e ast.Expr, writers map[string]bool, shadow map[string]bool) bool {
	if id, ok := e.(*ast.Ident); ok && writers[id.Name] {
		return true
	}
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || shadow[id.Name] {
		return false
	}
	path, ok := a.importPath(id.Name, shadow)
	if !ok || path != "os" {
		return false
	}
	return sel.Sel.Name == "Stdout" || sel.Sel.Name == "Stderr"
}

func (a *logSecretGuardAnalyzer) isWriterArg(call *ast.CallExpr, idx int, writers map[string]bool, shadow map[string]bool) bool {
	if idx >= len(call.Args) {
		return false
	}
	return a.isWriterExpr(call.Args[idx], writers, shadow)
}

// inspectPlainSink checks every argument (or arguments after skipLeading)
// directly for a raw credential value.
func (a *logSecretGuardAnalyzer) inspectPlainSink(call *ast.CallExpr, sinkName string, skipLeading int, tainted, shadow map[string]bool) {
	for i := skipLeading; i < len(call.Args); i++ {
		a.checkValueArg(call.Args[i], sinkName, "", tainted, shadow, false)
	}
}

// inspectFormattedSink checks a Printf-style sink. The format string at
// formatIndex is inspected when dynamic; value arguments after it are mapped
// to verbs so %t (and %T) output is treated as safe.
func (a *logSecretGuardAnalyzer) inspectFormattedSink(call *ast.CallExpr, sinkName string, formatIndex int, tainted, shadow map[string]bool) {
	if formatIndex >= len(call.Args) {
		return
	}
	formatExpr := call.Args[formatIndex]
	// A dynamic format string can itself carry the credential (e.g.
	// log.Printf(token)); a static literal is never a credential.
	if _, isLiteral := formatExpr.(*ast.BasicLit); !isLiteral && a.exprCarriesSecret(formatExpr, tainted, shadow) {
		a.addFinding(call, sinkName, formatExpr, tainted, shadow)
	}
	verbs := logSecretGuardFormatVerbs(formatExpr)
	for j := formatIndex + 1; j < len(call.Args); j++ {
		verb := byte(0)
		k := j - (formatIndex + 1)
		if k < len(verbs) {
			verb = verbs[k]
		}
		if verb == 't' || verb == 'T' || verb == 'w' {
			continue
		}
		a.checkValueArg(call.Args[j], sinkName, string(rune(verb)), tainted, shadow, false)
	}
}

// inspectSlogSink handles slog's message plus alternating key/value pairs
// and Attr constructors. String-literal keys are never inspected as values.
func (a *logSecretGuardAnalyzer) inspectSlogSink(call *ast.CallExpr, method string, tainted, shadow map[string]bool) {
	msgIndex := logSecretGuardSlogMessageIndex(method)
	if msgIndex >= len(call.Args) {
		return
	}
	// A static message literal is never a credential; a dynamic message
	// expression that carries a secret is still a leak.
	msgExpr := call.Args[msgIndex]
	if _, isLit := msgExpr.(*ast.BasicLit); !isLit {
		a.checkValueArg(msgExpr, "slog", "", tainted, shadow, false)
	}
	args := call.Args[msgIndex+1:]
	i := 0
	for i < len(args) {
		arg := args[i]
		if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			// Alternating key followed by its value. The string key itself is
			// never a credential value; only the paired value is inspected.
			sensitiveKey := logSecretGuardIsSensitiveSlogKey(logSecretGuardUnquote(lit.Value))
			if i+1 < len(args) {
				a.inspectSlogValue(args[i+1], sensitiveKey, tainted, shadow)
			}
			i += 2
			continue
		}
		// An Attr-producing call or a bare Attr value.
		a.inspectSlogValue(arg, false, tainted, shadow)
		i++
	}
}

func logSecretGuardSlogMessageIndex(method string) int {
	switch method {
	case "Log", "LogAttrs", "LogContext":
		return 2 // ctx, level, msg
	case "Info", "Debug", "Warn", "Error",
		"InfoContext", "DebugContext", "WarnContext", "ErrorContext":
		if strings.HasSuffix(method, "Context") {
			return 1 // ctx, msg
		}
		return 0
	}
	return 0
}

// inspectSlogValue inspects one slog value expression, descending into
// Attr constructors so the key argument is skipped.
func (a *logSecretGuardAnalyzer) inspectSlogValue(e ast.Expr, sensitiveKey bool, tainted, shadow map[string]bool) {
	if call, ok := e.(*ast.CallExpr); ok {
		pkg, name, isSel := logSecretGuardCallName(call.Fun)
		if isSel {
			// Only descend into slog Attr constructors; other calls are
			// checked as ordinary value expressions.
			if path, ok := a.importPath(pkg, shadow); ok && path == "log/slog" {
				if logSecretGuardSlogAttrName(name) {
					attrKey := ""
					if len(call.Args) > 0 {
						if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							attrKey = logSecretGuardUnquote(lit.Value)
						}
					}
					childSensitive := sensitiveKey || logSecretGuardIsSensitiveSlogKey(attrKey)
					if name == "Group" {
						for _, v := range call.Args[1:] {
							a.inspectSlogValue(v, false, tainted, shadow)
						}
						return
					}
					for _, v := range logSecretGuardSlogAttrValues(name, call.Args) {
						a.inspectSlogValue(v, childSensitive, tainted, shadow)
					}
					return
				}
			}
		}
	}
	a.checkValueArg(e, "slog", "", tainted, shadow, sensitiveKey)
}

// logSecretGuardIsSensitiveSlogKey reports whether a slog attribute key names
// a credential, which lets an abbreviated value name such as "tok" count.
func logSecretGuardIsSensitiveSlogKey(key string) bool {
	if key == "" {
		return false
	}
	if logSecretGuardIsSensitiveHeaderName(key) {
		return true
	}
	n := logSecretGuardNormalizeName(key)
	if logSecretGuardIsNonCredentialName(n) {
		return false
	}
	for _, kw := range logSecretGuardCredentialKeywords {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

func logSecretGuardSlogAttrName(name string) bool {
	switch name {
	case "Any", "String", "Int", "Int64", "Uint64", "Float64", "Bool",
		"Duration", "Time", "LogValuer", "Group", "Attr":
		return true
	}
	return false
}

// logSecretGuardSlogAttrValues returns the value positions of an Attr
// constructor, skipping the key (args[0]).
func logSecretGuardSlogAttrValues(name string, args []ast.Expr) []ast.Expr {
	if name == "Group" {
		// Group(key, attrs...).
		if len(args) <= 1 {
			return nil
		}
		return args[1:]
	}
	if len(args) >= 2 {
		return []ast.Expr{args[1]}
	}
	return nil
}

func (a *logSecretGuardAnalyzer) checkValueArg(e ast.Expr, sinkName, verb string, tainted, shadow map[string]bool, sensitiveKey bool) {
	if e == nil {
		return
	}
	if a.exprIsSafeTransform(e) {
		return
	}
	prev := a.abbrevOK
	a.abbrevOK = sensitiveKey
	defer func() { a.abbrevOK = prev }()
	if a.exprCarriesSecret(e, tainted, shadow) {
		a.addFindingFromExpr(e, sinkName, verb, shadow)
	}
}

// logSecretGuardIsAbbrevTokenName reports the abbreviated token spellings that
// are ambiguous outside a sensitive key-value pair.
func logSecretGuardIsAbbrevTokenName(name string) bool {
	switch logSecretGuardNormalizeName(name) {
	case "tok", "token", "auth":
		// "token" already matches by name; only "tok" needs the key context.
		return name == "tok"
	}
	return false
}

// addFinding records one leak at the call/expression position.
func (a *logSecretGuardAnalyzer) addFinding(call *ast.CallExpr, sinkName string, e ast.Expr, tainted, shadow map[string]bool) {
	a.addFindingFromExpr(e, sinkName, "", shadow)
}

func (a *logSecretGuardAnalyzer) addFindingFromExpr(e ast.Expr, sinkName, verb string, shadow map[string]bool) {
	pos := a.fset.Position(e.Pos())
	root := logSecretGuardRootName(e)
	detail := fmt.Sprintf("credential value %q passed to %s sink", root, sinkName)
	if verb != "" {
		detail += " (format verb %" + verb + ")"
	}
	a.findings = append(a.findings, Finding{
		File:   a.relPath,
		Line:   pos.Line,
		Kind:   logSecretGuardKindLeak,
		Detail: detail,
	})
}

// logSecretGuardRootName returns a safe, non-value identifier description for
// a credential expression (never the literal contents).
func logSecretGuardRootName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return x.Sel.Name
	case *ast.CallExpr:
		if _, name, ok := logSecretGuardCallName(x.Fun); ok && name != "" {
			return name + "(...)"
		}
		return "value(...)"
	case *ast.BinaryExpr:
		return "concatenated value"
	case *ast.UnaryExpr:
		return "value(...)"
	case *ast.ParenExpr:
		return logSecretGuardRootName(x.X)
	}
	return "value"
}

// exprCarriesSecret reports whether an expression evaluates to a raw
// credential value from a high-certainty source or a credential-named root.
func (a *logSecretGuardAnalyzer) exprCarriesSecret(e ast.Expr, tainted, shadow map[string]bool) bool {
	switch x := e.(type) {
	case nil:
		return false
	case *ast.ParenExpr:
		return a.exprCarriesSecret(x.X, tainted, shadow)
	case *ast.Ident:
		if tainted[x.Name] {
			return true
		}
		if logSecretGuardIsCredentialName(x.Name) {
			return true
		}
		// The abbreviated "tok" is only accepted next to a sensitive slog
		// key (for example slog.Info("msg", "token", tok)); elsewhere it is a
		// common JSON/number/capability token and stays unflagged.
		if a.abbrevOK && logSecretGuardIsAbbrevTokenName(x.Name) {
			return true
		}
		return false
	case *ast.SelectorExpr:
		if logSecretGuardIsCredentialName(x.Sel.Name) {
			return true
		}
		if root := logSecretGuardRootIdent(x.X); root != nil && tainted[root.Name] {
			return true
		}
		return false
	case *ast.IndexExpr:
		if root := logSecretGuardRootIdent(x.X); root != nil && tainted[root.Name] {
			return true
		}
		if lit, ok := x.Index.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if logSecretGuardIsSensitiveHeaderName(logSecretGuardUnquote(lit.Value)) {
				return true
			}
		}
		return false
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return a.exprCarriesSecret(x.X, tainted, shadow) ||
				a.exprCarriesSecret(x.Y, tainted, shadow)
		}
		// Comparisons and logical operators yield booleans.
		return false
	case *ast.UnaryExpr:
		switch x.Op {
		case token.MUL, token.AND:
			return a.exprCarriesSecret(x.X, tainted, shadow)
		default:
			return false
		}
	case *ast.CallExpr:
		if a.exprIsSafeTransform(x) {
			return false
		}
		if a.isSecretSourceCall(x, shadow) {
			return true
		}
		if a.isStringPreservingCall(x, shadow) {
			for _, arg := range x.Args {
				if a.exprCarriesSecret(arg, tainted, shadow) {
					return true
				}
			}
		}
		return false
	}
	return false
}

// exprIsSafeTransform reports expressions that never reveal the raw secret:
// length, emptiness/predicate booleans, redaction/hashing and type conversions
// that are not string-preserving in a revealing way.
func (a *logSecretGuardAnalyzer) exprIsSafeTransform(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "len" {
		return true
	}
	if a.isRedactionReplace(call) {
		return true
	}
	pkg, name, isSel := logSecretGuardCallName(call.Fun)
	if isSel {
		if logSecretGuardIsPredicateName(name) {
			return true
		}
		if logSecretGuardIsRedactionName(name) {
			return true
		}
		// sha256.Sum256, hmac.New, md5.Sum, ...
		if logSecretGuardIsHashPackage(pkg) {
			return true
		}
		if pkg == "hex" && logSecretGuardIsHashCallWithDigest(call) {
			return true
		}
		return false
	}
	if id, ok := call.Fun.(*ast.Ident); ok {
		if logSecretGuardIsRedactionName(id.Name) {
			return true
		}
	}
	return false
}

// isRedactionReplace recognizes strings.ReplaceAll(s, secret, mask) where the
// replacement is an empty string or an explicit masking placeholder, which is
// a safe redaction even though ReplaceAll itself preserves content.
func (a *logSecretGuardAnalyzer) isRedactionReplace(call *ast.CallExpr) bool {
	_, name, isSel := logSecretGuardCallName(call.Fun)
	if !isSel || (name != "Replace" && name != "ReplaceAll") {
		return false
	}
	if len(call.Args) < 3 {
		return false
	}
	lit, ok := call.Args[2].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	repl, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false
	}
	if repl == "" {
		return true
	}
	lower := strings.ToLower(repl)
	for _, marker := range []string{"redact", "mask", "censored", "***", "\u2026", "...", "[redacted]", "<redacted>"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	if len([]rune(repl)) >= 2 {
		maskChars := "*/#_-\u2022\u00b7\u2588\u25a0\u25a1"
		allMask := true
		for _, r := range repl {
			if !strings.ContainsRune(maskChars, r) {
				allMask = false
				break
			}
		}
		if allMask {
			return true
		}
	}
	return false
}

// isStringPreservingCall reports functions that keep the secret contents and
// therefore propagate taint to their result (Sprintf, Join, TrimSpace, ...).
func (a *logSecretGuardAnalyzer) isStringPreservingCall(call *ast.CallExpr, shadow map[string]bool) bool {
	_, name, isSel := logSecretGuardCallName(call.Fun)
	if !isSel {
		if id, ok := call.Fun.(*ast.Ident); ok {
			switch id.Name {
			case "string": // []byte -> string conversion preserves content
				return true
			}
		}
		return false
	}
	switch name {
	case "Sprintf", "Sprint", "Sprintln", "Join", "Replace", "ReplaceAll",
		"TrimSpace", "Trim", "TrimPrefix", "TrimSuffix", "ToLower", "ToUpper",
		"ToUpperSpecial", "ToLowerSpecial", "Repeat", "Builder.String":
		return true
	}
	return false
}

func logSecretGuardIsPredicateName(name string) bool {
	switch name {
	case "HasPrefix", "HasSuffix", "Contains", "ContainsAny", "ContainsRune",
		"EqualFold", "Equal", "Compare", "EqualBytes", "ConstantTimeCompare",
		"EqualString":
		return true
	}
	return false
}

func logSecretGuardIsRedactionName(name string) bool {
	lower := strings.ToLower(name)
	for _, prefix := range []string{"redact", "mask", "sanitize", "scrub", "hide", "desensitize"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	if strings.Contains(lower, "redact") || strings.Contains(lower, "mask") ||
		strings.Contains(lower, "sanitize") {
		return true
	}
	return false
}

func logSecretGuardIsHashPackage(pkg string) bool {
	switch pkg {
	case "sha256", "sha512", "sha1", "md5", "hmac", "sha3", "blake2b", "blake2s":
		return true
	}
	return false
}

// logSecretGuardIsHashCallWithDigest detects hex.EncodeToString(sha256...).
func logSecretGuardIsHashCallWithDigest(call *ast.CallExpr) bool {
	if len(call.Args) != 1 {
		return false
	}
	inner, ok := call.Args[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	_, name, isSel := logSecretGuardCallName(inner.Fun)
	if !isSel {
		return false
	}
	pkg, _, _ := logSecretGuardCallName(inner.Fun)
	return logSecretGuardIsHashPackage(pkg) || logSecretGuardIsRedactionName(name)
}

// isSecretSourceCall detects the high-certainty sources: sensitive header
// reads and sensitive environment variable reads.
func (a *logSecretGuardAnalyzer) isSecretSourceCall(call *ast.CallExpr, shadow map[string]bool) bool {
	if a.isSensitiveHeaderRead(call) {
		return true
	}
	if a.isSensitiveEnvRead(call, shadow) {
		return true
	}
	return false
}

// isSensitiveHeaderRead matches expr.Header.Get/Values("Authorization", ...).
func (a *logSecretGuardAnalyzer) isSensitiveHeaderRead(call *ast.CallExpr) bool {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	if sel.Sel.Name != "Get" && sel.Sel.Name != "Values" {
		return false
	}
	headerSel, ok := sel.X.(*ast.SelectorExpr)
	if !ok || headerSel.Sel.Name != "Header" {
		return false
	}
	if len(call.Args) == 0 {
		return false
	}
	name := a.constOrLiteral(call.Args[0])
	if name == "" {
		return false
	}
	return logSecretGuardIsSensitiveHeaderName(name)
}

// isSensitiveEnvRead matches os.Getenv/LookupEnv with a sensitive name.
func (a *logSecretGuardAnalyzer) isSensitiveEnvRead(call *ast.CallExpr, shadow map[string]bool) bool {
	pkg, name, isSel := logSecretGuardCallName(call.Fun)
	if !isSel {
		// Dot-imported os functions are not expected; support via path scan.
		path, ok := a.dotImportPath(name)
		if !ok || path != "os" || (name != "Getenv" && name != "LookupEnv") {
			return false
		}
	} else {
		path, ok := a.importPath(pkg, shadow)
		if !ok || path != "os" || (name != "Getenv" && name != "LookupEnv") {
			return false
		}
	}
	if len(call.Args) == 0 {
		return false
	}
	arg := call.Args[0]
	if lit, ok := arg.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return logSecretGuardEnvNameSensitive(logSecretGuardUnquote(lit.Value))
	}
	if id, ok := arg.(*ast.Ident); ok {
		if v, ok := a.consts[id.Name]; ok && logSecretGuardEnvNameSensitive(v) {
			return true
		}
		// Constant/variable name carrying the credential keyword.
		return logSecretGuardEnvNameSensitive(id.Name)
	}
	return false
}

// constOrLiteral resolves a string literal or a constant identifier to text.
func (a *logSecretGuardAnalyzer) constOrLiteral(e ast.Expr) string {
	if lit, ok := e.(*ast.BasicLit); ok && lit.Kind == token.STRING {
		return logSecretGuardUnquote(lit.Value)
	}
	if id, ok := e.(*ast.Ident); ok {
		if v, ok := a.consts[id.Name]; ok {
			return v
		}
		return id.Name
	}
	return ""
}

func logSecretGuardUnquote(v string) string {
	if s, err := strconv.Unquote(v); err == nil {
		return s
	}
	return strings.Trim(v, `"'`)
}

// logSecretGuardIsSensitiveHeaderName checks a canonical header name.
func logSecretGuardIsSensitiveHeaderName(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.ReplaceAll(n, "-", "")
	for _, kw := range []string{
		"authorization",
		"proxyauthorization",
		"cookie",
		"setcookie",
		"apikey",
		"xapikey",
		"authtoken",
		"accesstoken",
		"refreshtoken",
		"sessiontoken",
		"privatekey",
	} {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

// logSecretGuardEnvNameSensitive checks an environment variable/constant name
// for credential keywords, excluding path/file/url-style non-secret names.
func logSecretGuardEnvNameSensitive(name string) bool {
	n := logSecretGuardNormalizeName(name)
	if logSecretGuardIsNonCredentialName(n) {
		return false
	}
	for _, kw := range logSecretGuardCredentialKeywords {
		if strings.Contains(n, kw) {
			return true
		}
	}
	return false
}

var logSecretGuardCredentialKeywords = []string{
	"token", "secret", "password", "passwd", "apikey", "privatekey",
	"credential", "bearer", "authorization",
}

// logSecretGuardNormalizeName lowercases and removes separators so api_key and
// APIKey compare equal.
func logSecretGuardNormalizeName(name string) string {
	name = strings.ToLower(name)
	name = strings.NewReplacer("_", "", "-", "", ".", "", " ", "").Replace(name)
	return name
}

// logSecretGuardCredentialWord splits a camel/snake identifier into words.
func logSecretGuardCredentialWords(name string) []string {
	var words []string
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			words = append(words, cur.String())
			cur.Reset()
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		switch {
		case r == '_' || r == '-' || r == '.':
			flush()
		case i > 0 && logSecretGuardIsUpper(r) && (logSecretGuardIsLower(runes[i-1]) || (i+1 < len(runes) && logSecretGuardIsLower(runes[i+1]))):
			flush()
			cur.WriteRune(r)
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	for i := range words {
		words[i] = strings.ToLower(words[i])
	}
	return words
}

func logSecretGuardIsUpper(r rune) bool { return r >= 'A' && r <= 'Z' }
func logSecretGuardIsLower(r rune) bool { return r >= 'a' && r <= 'z' }

// logSecretGuardIsCredentialName reports whether an identifier/field name
// clearly denotes a raw credential value, applying explicit non-credential
// and LLM token-count exemptions first.
func logSecretGuardIsCredentialName(name string) bool {
	if logSecretGuardIsEnvNameConstant(name) {
		return false
	}
	norm := logSecretGuardNormalizeName(name)
	if norm == "" {
		return false
	}
	// Explicit non-credential shapes win over keyword matching.
	if logSecretGuardIsNonCredentialName(norm) {
		return false
	}
	words := logSecretGuardCredentialWords(name)
	if len(words) > 0 {
		first := words[0]
		last := words[len(words)-1]
		// Error sentinels (ErrSecretDetected, errCredential) wrap messages;
		// they are not raw credential values.
		if first == "err" || first == "error" || last == "err" || last == "error" {
			return false
		}
	}
	hasTokenSingular := false
	hasTokenPlural := false
	hasCountWord := false
	hasCredentialPrefix := false
	tokenIndex := -1
	for idx, w := range words {
		switch w {
		case "token":
			hasTokenSingular = true
			tokenIndex = idx
		case "tokens":
			hasTokenPlural = true
			tokenIndex = idx
		case "secret", "password", "passwd", "credential", "bearer", "jwt",
			"authorization", "authz":
			return true
		}
		if logSecretGuardIsCountWord(w) {
			hasCountWord = true
		}
	}
	for idx, w := range words {
		if idx >= tokenIndex && tokenIndex >= 0 {
			break
		}
		if logSecretGuardIsCredentialPrefixWord(w) {
			hasCredentialPrefix = true
		}
	}
	// apiKey / api_key / privateKey / accessKey / secretKey.
	if strings.Contains(norm, "apikey") || strings.Contains(norm, "privatekey") ||
		strings.Contains(norm, "secretkey") || strings.Contains(norm, "accesskey") {
		return true
	}
	if hasTokenSingular {
		// tokenCount, tokenUsage, inputTokens, ... are counters.
		return !hasCountWord
	}
	if hasTokenPlural {
		// Bare "Tokens" is a usage count; only a credential-qualified plural
		// (accessTokens, refreshTokens) denotes raw credential values.
		return hasCredentialPrefix && !hasCountWord
	}
	return false
}

// logSecretGuardIsEnvNameConstant reports an exported env-var name constant
// such as EnvToken or EnvSocket (PascalCase "Env" prefix). The identifier is
// the variable's name, not its secret value.
func logSecretGuardIsEnvNameConstant(name string) bool {
	if !strings.HasPrefix(name, "Env") || len(name) <= 3 {
		return false
	}
	r := rune(name[3])
	return r >= 'A' && r <= 'Z'
}

func logSecretGuardIsCredentialPrefixWord(w string) bool {
	switch w {
	case "access", "refresh", "auth", "session", "bearer", "client", "secret",
		"private", "api", "user", "owner", "account", "jwt", "oauth", "key":
		return true
	}
	return false
}

// logSecretGuardIsCountWord identifies LLM token accounting qualifiers.
func logSecretGuardIsCountWord(w string) bool {
	switch w {
	case "count", "counts", "len", "length", "usage", "used", "limit", "limits",
		"budget", "quota", "num", "number", "max", "min", "input", "output",
		"prompt", "completion", "cached", "cache", "remaining", "total",
		"window", "context", "size", "consumed", "spent", "balance":
		return true
	}
	return false
}

// logSecretGuardIsNonCredentialName lists suffix/prefix shapes that denote a
// path, identifier, file, URL, metadata or boolean rather than a raw secret.
func logSecretGuardIsNonCredentialName(norm string) bool {
	if norm == "" {
		return false
	}
	// Prefix booleans.
	if strings.HasPrefix(norm, "has") || strings.HasPrefix(norm, "is") ||
		strings.HasPrefix(norm, "can") || strings.HasPrefix(norm, "should") {
		return true
	}
	suffixes := []string{
		"path", "paths", "file", "files", "dir", "directory", "url", "uri",
		"id", "ids", "keyid", "keyname", "env", "envs", "count", "counts",
		"len", "length", "expiry", "expiresat", "expires", "expiration",
		"type", "header", "headers", "name", "names", "label", "labelname",
		"fingerprint", "keyfingerprint", "version", "region", "host",
		"endpoint", "issuer", "audience", "subject", "scope", "scopes",
		"kid", "alg", "preview", "cursor",
	}
	for _, suf := range suffixes {
		if strings.HasSuffix(norm, suf) {
			return true
		}
	}
	// Token accounting names even without a trailing count suffix.
	for _, marker := range []string{
		"tokencount", "tokenscount", "maxtokens", "inputtokens",
		"outputtokens", "prompttokens", "completiontokens", "tokentotal",
		"tokensusage", "tokenusage", "tokensused", "tokensusage",
		"pagetoken", "nextpagetoken", "prevpagetoken", "continuationtoken",
	} {
		if norm == marker {
			return true
		}
	}
	return false
}

// logSecretGuardRootIdent returns the leftmost identifier of a selector chain.
func logSecretGuardRootIdent(e ast.Expr) *ast.Ident {
	for {
		switch x := e.(type) {
		case *ast.Ident:
			return x
		case *ast.SelectorExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return nil
		}
	}
}

// logSecretGuardFormatVerbs scans a format literal for the ordered verbs that
// consume value arguments. It mirrors the subset of fmt formatting needed to
// distinguish %t (boolean) from value-rendering verbs.
func logSecretGuardFormatVerbs(formatExpr ast.Expr) []byte {
	lit, ok := formatExpr.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return nil
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return nil
	}
	var verbs []byte
	for i := 0; i < len(s); i++ {
		if s[i] != '%' {
			continue
		}
		if i+1 < len(s) && s[i+1] == '%' {
			i++
			continue
		}
		i++
		// Skip flags.
		for i < len(s) && strings.ContainsRune("+-# 0", rune(s[i])) {
			i++
		}
		// Skip width.
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i < len(s) && s[i] == '.' {
			i++
			for i < len(s) && s[i] >= '0' && s[i] <= '9' {
				i++
			}
		}
		// Precision may also be '*'; skip it.
		if i < len(s) && s[i] == '*' {
			i++
		}
		if i < len(s) {
			verbs = append(verbs, s[i])
		}
	}
	return verbs
}

// logSecretGuardEvaluateBaseline compares findings to the baseline and returns
// blocking problems plus shrink notices.
func logSecretGuardEvaluateBaseline(findings []Finding, baseline map[string]int) (problems []string, notices []string) {
	actual := CountByFile(findings)
	byFile := map[string][]Finding{}
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}
	seen := map[string]bool{}
	var files []string
	for f := range actual {
		seen[f] = true
		files = append(files, f)
	}
	for f := range baseline {
		if !seen[f] {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	for _, file := range files {
		got := actual[file]
		limit := baseline[file]
		switch {
		case got > limit:
			var details []string
			for _, f := range byFile[file] {
				details = append(details, f.String())
			}
			problems = append(problems, fmt.Sprintf(
				"%s: found %d credential sink finding(s), baseline allows %d (%s); remove the raw credential from the sink or log a length/presence/redacted form",
				file, got, limit, strings.Join(details, "; "),
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten %s with UPDATE_LOGSECRETGUARD_BASELINE=1 go -C tools test ./httpguard",
				file, limit, got, logSecretGuardBaselineFilename,
			))
		}
	}
	return problems, notices
}

// logSecretGuardFindRepoRoot walks up from the test working directory until it
// finds the repository root. os.Getwd keeps it correct under -trimpath.
func logSecretGuardFindRepoRoot(t interface {
	Helper()
	Fatalf(string, ...any)
}) string {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "extensions")); err == nil {
			if _, err := os.Stat(filepath.Join(dir, "tools", "httpguard")); err == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repository root from %q", wd)
		}
		dir = parent
	}
}
