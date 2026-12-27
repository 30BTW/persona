// Package httpguard enforces cross-extension cookie attribute invariants in
// top-level extensions/ using Go's AST parser and a shrink-only baseline ratchet.
//
// cookieguard.go is self-contained: every top-level symbol declared here carries
// the cookieGuard/CookieGuard prefix so it cannot collide with the other guards.
package httpguard

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// CookieGuardKind identifies one cookie-attribute violation. The string values
// are stable machine-facing rule ids.
type CookieGuardKind string

const (
	CookieGuardMissingHttpOnly    CookieGuardKind = "cookieguard_missing_httponly"
	CookieGuardMissingSameSite    CookieGuardKind = "cookieguard_missing_samesite"
	CookieGuardHeaderMissingFlags CookieGuardKind = "cookieguard_set_cookie_header_missing_flags"
	cookieGuardBaselineFilename                   = "insecure_cookie_baseline.json"
	cookieGuardBaselineRelPath                    = "tools/httpguard/insecure_cookie_baseline.json"
	cookieGuardUpdateEnv                          = "UPDATE_COOKIEGUARD_BASELINE"
	cookieGuardBaseSHAEnv                         = "BASE_SHA"
)

// CookieGuardFinding is one cookie-attribute problem.
type CookieGuardFinding struct {
	File   string
	Line   int
	Kind   CookieGuardKind
	Detail string
}

func (f CookieGuardFinding) String() string {
	return fmt.Sprintf("%s:%d: %s (%s)", f.File, f.Line, f.Kind, f.Detail)
}

// CookieGuardBaseline is the on-disk shrink-only baseline format.
type CookieGuardBaseline struct {
	Description string         `json:"description"`
	Files       map[string]int `json:"files"`
}

var cookieGuardSkipDirs = map[string]bool{
	".git":         true,
	".venv":        true,
	"build":        true,
	"dist":         true,
	"node_modules": true,
	"testdata":     true,
	"vendor":       true,
	"venv":         true,
}

// ScanFile parses one Go source buffer and returns cookie-attribute findings.
func CookieGuardScanFile(relPath string, src []byte) ([]CookieGuardFinding, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, 0)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", relPath, err)
	}
	a := cookieGuardNewAnalyzer(fset, relPath, file)
	a.analyze()
	sort.Slice(a.findings, func(i, j int) bool {
		if a.findings[i].File != a.findings[j].File {
			return a.findings[i].File < a.findings[j].File
		}
		if a.findings[i].Line != a.findings[j].Line {
			return a.findings[i].Line < a.findings[j].Line
		}
		if a.findings[i].Kind != a.findings[j].Kind {
			return a.findings[i].Kind < a.findings[j].Kind
		}
		return a.findings[i].Detail < a.findings[j].Detail
	})
	return a.findings, nil
}

// ScanExtensionsDir walks extensions/ under repoRoot and returns findings for
// every non-test Go file, plus the number of files checked.
func CookieGuardScanExtensionsDir(repoRoot string) ([]CookieGuardFinding, int, error) {
	extRoot := filepath.Join(repoRoot, "extensions")
	var findings []CookieGuardFinding
	checked := 0
	err := filepath.WalkDir(extRoot, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if cookieGuardSkipDirs[d.Name()] {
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
		checked++
		fileFindings, err := CookieGuardScanFile(rel, src)
		if err != nil {
			return err
		}
		findings = append(findings, fileFindings...)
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
		if findings[i].Kind != findings[j].Kind {
			return findings[i].Kind < findings[j].Kind
		}
		return findings[i].Detail < findings[j].Detail
	})
	return findings, checked, nil
}

// CountByFile aggregates findings per repository-relative path.
func CookieGuardCountByFile(findings []CookieGuardFinding) map[string]int {
	counts := make(map[string]int)
	for _, f := range findings {
		counts[f.File]++
	}
	return counts
}

// LoadBaseline reads and validates the baseline JSON.
func CookieGuardLoadBaseline(path string) (CookieGuardBaseline, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return CookieGuardBaseline{}, err
	}
	var b CookieGuardBaseline
	if err := json.Unmarshal(raw, &b); err != nil {
		return CookieGuardBaseline{}, fmt.Errorf("parse baseline %s: %w", path, err)
	}
	if b.Files == nil {
		b.Files = map[string]int{}
	}
	for file, n := range b.Files {
		if n <= 0 {
			return CookieGuardBaseline{}, fmt.Errorf("baseline %s: non-positive count %d for %s (delete clean entries instead)", path, n, file)
		}
	}
	return b, nil
}

// EvaluateBaseline compares actual findings against allowed per-file counts.
// Files above their limit block; files below it produce a tightening notice.
func CookieGuardEvaluateBaseline(findings []CookieGuardFinding, baseline map[string]int) (problems []string, notices []string) {
	actual := CookieGuardCountByFile(findings)
	byFile := make(map[string][]CookieGuardFinding)
	for _, f := range findings {
		byFile[f.File] = append(byFile[f.File], f)
	}
	seen := make(map[string]bool, len(actual)+len(baseline))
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
	slices.Sort(files)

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
				"%s: found %d insecure cookie attribute(s), baseline allows %d (%s); set HttpOnly: true and an explicit SameSite (Lax/Strict; None requires Secure: true), or write Set-Cookie with matching attributes. Tighten tools/httpguard/%s with %s=1 go -C tools test ./httpguard",
				file, got, limit, strings.Join(details, "; "), cookieGuardBaselineFilename, cookieGuardUpdateEnv,
			))
		case got < limit:
			notices = append(notices, fmt.Sprintf(
				"%s: improved below baseline (%d -> %d); tighten tools/httpguard/%s with %s=1 go -C tools test ./httpguard",
				file, limit, got, cookieGuardBaselineFilename, cookieGuardUpdateEnv,
			))
		}
	}
	return problems, notices
}

// BaselineDelta enforces the shrink-only ratchet against a previously committed
// baseline: no new keys may be added and no existing count may rise.
func CookieGuardBaselineDelta(prev, next map[string]int) []string {
	var files []string
	for f := range next {
		files = append(files, f)
	}
	slices.Sort(files)

	var problems []string
	for _, file := range files {
		old, existed := prev[file]
		if !existed {
			problems = append(problems, fmt.Sprintf(
				"%s: new baseline key %q is not allowed in a shrink-only cookie baseline; fix the finding instead of recording it",
				cookieGuardBaselineFilename, file,
			))
			continue
		}
		if next[file] > old {
			problems = append(problems, fmt.Sprintf(
				"%s: shrink-only baseline may not rise for %s (%d -> %d)",
				cookieGuardBaselineFilename, file, old, next[file],
			))
		}
	}
	return problems
}

// ---------------------------------------------------------------------------
// AST analysis
// ---------------------------------------------------------------------------

const (
	cgTriUnknown = iota
	cgTriTrue
	cgTriFalse
)

type cookieGuardSameSite int

const (
	cgSameDefault cookieGuardSameSite = iota // omitted or SameSiteDefaultMode
	cgSameLax
	cgSameStrict
	cgSameNone
	cgSameUnknown // dynamic / not provable
)

// cookieGuardCookie is the flow-sensitive state of one local cookie value.
type cookieGuardCookie struct {
	name        string
	hasName     bool
	httpOnly    int
	secure      int
	sameSite    cookieGuardSameSite
	maxAge      int
	hasMaxAge   bool
	expiresPast bool
	pointer     bool
}

type cookieGuardReceiverKind int

const (
	cgReceiverUnknown cookieGuardReceiverKind = iota
	cgReceiverWriter
	cgReceiverRequest
	cgReceiverCookie
)

type cookieGuardAnalyzer struct {
	file    *ast.File
	fset    *token.FileSet
	relPath string
	// aliases maps the local package name to its import path for net/http.
	aliases map[string]bool
	dotHTTP bool
	// constValues resolves package-local/function-local const expressions by object.
	constValues map[*ast.Object]ast.Expr
	findings    []CookieGuardFinding
}

func cookieGuardNewAnalyzer(fset *token.FileSet, relPath string, file *ast.File) *cookieGuardAnalyzer {
	a := &cookieGuardAnalyzer{
		file:        file,
		fset:        fset,
		relPath:     relPath,
		aliases:     map[string]bool{},
		constValues: map[*ast.Object]ast.Expr{},
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != "net/http" {
			continue
		}
		if spec.Name == nil {
			a.aliases["http"] = true
			continue
		}
		switch spec.Name.Name {
		case "_":
		case ".":
			a.dotHTTP = true
		default:
			a.aliases[spec.Name.Name] = true
		}
	}
	ast.Inspect(file, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, name := range vs.Names {
			if name.Obj == nil {
				continue
			}
			if len(vs.Values) == len(vs.Names) && i < len(vs.Values) {
				a.constValues[name.Obj] = vs.Values[i]
			} else if len(vs.Values) == 1 {
				a.constValues[name.Obj] = vs.Values[0]
			}
		}
		return true
	})
	return a
}

// isHTTPSelector reports whether sel.X is a package qualifier bound to net/http.
// A local identifier that shadows the package name carries a resolved Obj and is
// therefore excluded, which is the local-shadowing requirement.
func (a *cookieGuardAnalyzer) isHTTPSelector(expr ast.Expr, selName string) (*ast.SelectorExpr, bool) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != selName {
		return nil, false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil || !a.aliases[id.Name] {
		return nil, false
	}
	return sel, true
}

func (a *cookieGuardAnalyzer) isHTTPType(expr ast.Expr, typeName string) bool {
	switch t := expr.(type) {
	case *ast.SelectorExpr:
		return t.Sel.Name == typeName && a.isHTTPPkgIdent(t.X)
	case *ast.Ident:
		return a.dotHTTP && t.Name == typeName && t.Obj == nil
	default:
		return false
	}
}

func (a *cookieGuardAnalyzer) isHTTPPkgIdent(expr ast.Expr) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Obj == nil && a.aliases[id.Name]
}

func (a *cookieGuardAnalyzer) analyze() {
	for _, decl := range a.file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		kinds := a.buildReceiverKinds(fn.Recv, fn.Type.Params)
		state := a.seedParams(fn.Type.Params, kinds)
		a.processBlock(fn.Body.List, state, kinds)
	}
}

// buildReceiverKinds classifies function parameters/receiver types for header
// receiver resolution and cookie parameter seeding.
func (a *cookieGuardAnalyzer) buildReceiverKinds(recv, params *ast.FieldList) map[*ast.Object]cookieGuardReceiverKind {
	kinds := map[*ast.Object]cookieGuardReceiverKind{}
	add := func(list *ast.FieldList) {
		if list == nil {
			return
		}
		for _, field := range list.List {
			kind := a.classifyType(field.Type)
			for _, name := range field.Names {
				if name.Obj != nil {
					kinds[name.Obj] = kind
				}
			}
		}
	}
	add(recv)
	add(params)
	return kinds
}

func (a *cookieGuardAnalyzer) classifyType(expr ast.Expr) cookieGuardReceiverKind {
	switch t := expr.(type) {
	case *ast.StarExpr:
		return a.classifyType(t.X)
	case *ast.SelectorExpr:
		if !a.isHTTPPkgIdent(t.X) {
			return cgReceiverUnknown
		}
		switch t.Sel.Name {
		case "ResponseWriter":
			return cgReceiverWriter
		case "Request":
			return cgReceiverRequest
		case "Cookie":
			return cgReceiverCookie
		}
	case *ast.Ident:
		if a.dotHTTP && t.Obj == nil {
			switch t.Name {
			case "ResponseWriter":
				return cgReceiverWriter
			case "Request":
				return cgReceiverRequest
			case "Cookie":
				return cgReceiverCookie
			}
		}
	}
	return cgReceiverUnknown
}

func (a *cookieGuardAnalyzer) seedParams(params *ast.FieldList, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	state := map[*ast.Object]*cookieGuardCookie{}
	if params == nil {
		return state
	}
	for _, field := range params.List {
		if a.classifyType(field.Type) != cgReceiverCookie {
			continue
		}
		for _, name := range field.Names {
			if name.Obj != nil {
				state[name.Obj] = &cookieGuardCookie{}
			}
		}
	}
	return state
}

func (a *cookieGuardAnalyzer) analyzeFuncLit(lit *ast.FuncLit, outer map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	fkinds := a.buildReceiverKinds(nil, lit.Type.Params)
	// Inherit outer receiver kinds for header root resolution in closures.
	for obj, kind := range kinds {
		if _, ok := fkinds[obj]; !ok {
			fkinds[obj] = kind
		}
	}
	state := cloneCookieState(outer)
	state = mergeCookieStates(state, a.seedParams(lit.Type.Params, fkinds))
	a.processBlock(lit.Body.List, state, fkinds)
}

// processBlock walks statements in order and returns the merged state after the
// block. The state map is mutated as statements execute; branching statements
// clone it first and merge conservatively.
func (a *cookieGuardAnalyzer) processBlock(stmts []ast.Stmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	for _, stmt := range stmts {
		state = a.processStmt(stmt, state, kinds)
	}
	return state
}

func (a *cookieGuardAnalyzer) processStmt(stmt ast.Stmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	switch s := stmt.(type) {
	case *ast.BlockStmt:
		return a.processBlock(s.List, state, kinds)
	case *ast.ExprStmt:
		a.scanExpr(s.X, state, kinds)
		return state
	case *ast.AssignStmt:
		a.processAssign(s, state, kinds)
		for _, rhs := range s.Rhs {
			a.scanExpr(rhs, state, kinds)
		}
		return state
	case *ast.DeclStmt:
		if vs, ok := s.Decl.(*ast.GenDecl); ok {
			for _, spec := range vs.Specs {
				if v, ok := spec.(*ast.ValueSpec); ok {
					a.processValueSpec(v, state)
					for _, val := range v.Values {
						a.scanExpr(val, state, kinds)
					}
				}
			}
		}
		return state
	case *ast.ReturnStmt:
		for _, r := range s.Results {
			a.scanExpr(r, state, kinds)
		}
		return state
	case *ast.IfStmt:
		if s.Init != nil {
			state = a.processStmt(s.Init, state, kinds)
		}
		a.scanExpr(s.Cond, state, kinds)
		thenState := a.processBlock(s.Body.List, cloneCookieState(state), kinds)
		if s.Else != nil {
			var elseState map[*ast.Object]*cookieGuardCookie
			if block, ok := s.Else.(*ast.BlockStmt); ok {
				elseState = a.processBlock(block.List, cloneCookieState(state), kinds)
			} else {
				elseState = a.processStmt(s.Else, cloneCookieState(state), kinds)
			}
			// Every path executes one of the two branches, so merge the branches
			// directly; each clone already carries unchanged state from base.
			return mergeCookieStates(thenState, elseState)
		}
		// Without else, falling through the condition leaves the base state.
		return mergeCookieStates(state, thenState)
	case *ast.ForStmt:
		if s.Init != nil {
			state = a.processStmt(s.Init, state, kinds)
		}
		if s.Cond != nil {
			a.scanExpr(s.Cond, state, kinds)
		}
		body := a.processBlock(s.Body.List, cloneCookieState(state), kinds)
		if s.Post != nil {
			body = a.processStmt(s.Post, body, kinds)
		}
		return mergeCookieStates(state, body)
	case *ast.RangeStmt:
		if s.Key != nil {
			a.bindRangeVar(s.Key, state)
		}
		if s.Value != nil {
			a.bindRangeVar(s.Value, state)
		}
		a.scanExpr(s.X, state, kinds)
		body := a.processBlock(s.Body.List, cloneCookieState(state), kinds)
		return mergeCookieStates(state, body)
	case *ast.SwitchStmt:
		if s.Init != nil {
			state = a.processStmt(s.Init, state, kinds)
		}
		if s.Tag != nil {
			a.scanExpr(s.Tag, state, kinds)
		}
		return a.processCaseClauses(s.Body, state, kinds)
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			state = a.processStmt(s.Init, state, kinds)
		}
		if s.Assign != nil {
			state = a.processStmt(s.Assign, state, kinds)
		}
		return a.processCaseClauses(s.Body, state, kinds)
	case *ast.SelectStmt:
		merged := cloneCookieState(state)
		for _, comm := range s.Body.List {
			clause, ok := comm.(*ast.CommClause)
			if !ok {
				continue
			}
			branch := cloneCookieState(state)
			if clause.Comm != nil {
				branch = a.processStmt(clause.Comm, branch, kinds)
			}
			branch = a.processBlock(clause.Body, branch, kinds)
			merged = mergeCookieStates(merged, branch)
		}
		return merged
	case *ast.GoStmt:
		a.scanExpr(s.Call, state, kinds)
		return state
	case *ast.DeferStmt:
		a.scanExpr(s.Call, state, kinds)
		return state
	case *ast.SendStmt:
		a.scanExpr(s.Chan, state, kinds)
		a.scanExpr(s.Value, state, kinds)
		return state
	case *ast.IncDecStmt:
		a.scanExpr(s.X, state, kinds)
		return state
	case *ast.LabeledStmt:
		return a.processStmt(s.Stmt, state, kinds)
	case *ast.BranchStmt:
		return state
	default:
		// Fallback: still inspect expressions in any unhandled statement type.
		ast.Inspect(stmt, func(n ast.Node) bool {
			if lit, ok := n.(*ast.FuncLit); ok {
				a.analyzeFuncLit(lit, state, kinds)
				return false
			}
			if call, ok := n.(*ast.CallExpr); ok {
				a.handleCall(call, state, kinds)
			}
			return true
		})
		return state
	}
}

func (a *cookieGuardAnalyzer) processCaseClauses(body *ast.BlockStmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) map[*ast.Object]*cookieGuardCookie {
	if body == nil {
		return state
	}
	merged := cloneCookieState(state)
	for _, item := range body.List {
		clause, ok := item.(*ast.CaseClause)
		if !ok {
			continue
		}
		branch := cloneCookieState(state)
		for _, expr := range clause.List {
			a.scanExpr(expr, branch, kinds)
		}
		branch = a.processBlock(clause.Body, branch, kinds)
		merged = mergeCookieStates(merged, branch)
	}
	return merged
}

func (a *cookieGuardAnalyzer) bindRangeVar(expr ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	id, ok := expr.(*ast.Ident)
	if !ok || id.Obj == nil {
		return
	}
	if _, exists := state[id.Obj]; !exists {
		state[id.Obj] = &cookieGuardCookie{}
	}
}

func (a *cookieGuardAnalyzer) processAssign(s *ast.AssignStmt, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	// Multi-value RHS assignments cannot be a cookie literal; reset targets.
	if len(s.Rhs) != 1 || len(s.Lhs) > 1 {
		if len(s.Rhs) == 1 {
			// `c1, c2 = f()`: keep field writes if any, but drop provable identity.
			for _, lhs := range s.Lhs {
				a.invalidateCookieTarget(lhs, state)
			}
		}
		return
	}
	rhs := s.Rhs[0]
	for _, lhs := range s.Lhs {
		switch target := lhs.(type) {
		case *ast.Ident:
			if target.Obj == nil {
				continue
			}
			cookie, known := a.cookieFromRHS(rhs, state)
			if known {
				state[target.Obj] = cookie
			} else if existing, ok := state[target.Obj]; ok {
				// Reassignment to an unknown value clears name/fields but keeps object.
				*existing = cookieGuardCookie{pointer: existing.pointer}
			}
		case *ast.SelectorExpr:
			a.assignCookieField(target, rhs, state)
		}
	}
}

func (a *cookieGuardAnalyzer) invalidateCookieTarget(expr ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		a.assignCookieField(sel, nil, state)
		return
	}
	if id, ok := expr.(*ast.Ident); ok && id.Obj != nil {
		if existing, ok := state[id.Obj]; ok {
			*existing = cookieGuardCookie{pointer: existing.pointer}
		}
	}
}

// cookieFromRHS builds cookie state from a literal, new(), or an alias.
func (a *cookieGuardAnalyzer) cookieFromRHS(rhs ast.Expr, state map[*ast.Object]*cookieGuardCookie) (*cookieGuardCookie, bool) {
	switch v := rhs.(type) {
	case *ast.CompositeLit:
		if a.isHTTPType(v.Type, "Cookie") {
			return a.cookieFromLit(v), true
		}
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			if lit, ok := v.X.(*ast.CompositeLit); ok && a.isHTTPType(lit.Type, "Cookie") {
				c := a.cookieFromLit(lit)
				c.pointer = true
				return c, true
			}
		}
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 && a.isHTTPType(v.Args[0], "Cookie") {
			return &cookieGuardCookie{pointer: true}, true
		}
	case *ast.Ident:
		if v.Obj != nil {
			if src, ok := state[v.Obj]; ok {
				clone := *src
				return &clone, true
			}
		}
	}
	return nil, false
}

func (a *cookieGuardAnalyzer) processValueSpec(vs *ast.ValueSpec, state map[*ast.Object]*cookieGuardCookie) {
	typeIsCookie := a.isHTTPType(vs.Type, "Cookie")
	for i, name := range vs.Names {
		if name.Obj == nil {
			continue
		}
		if len(vs.Values) == len(vs.Names) && i < len(vs.Values) {
			if cookie, ok := a.cookieFromRHS(vs.Values[i], state); ok {
				state[name.Obj] = cookie
				continue
			}
		} else if len(vs.Values) == 1 {
			if cookie, ok := a.cookieFromRHS(vs.Values[0], state); ok {
				state[name.Obj] = cookie
				continue
			}
		}
		if typeIsCookie {
			state[name.Obj] = &cookieGuardCookie{}
		}
	}
}

func (a *cookieGuardAnalyzer) assignCookieField(sel *ast.SelectorExpr, rhs ast.Expr, state map[*ast.Object]*cookieGuardCookie) {
	root, ok := sel.X.(*ast.Ident)
	if !ok || root.Obj == nil {
		return
	}
	c, exists := state[root.Obj]
	if !exists {
		// Lazily track field writes on anything that looks like a Cookie field.
		if !cookieGuardIsCookieField(sel.Sel.Name) {
			return
		}
		c = &cookieGuardCookie{}
		state[root.Obj] = c
	}
	if rhs == nil {
		// Multi-value reset: field unknown.
		switch sel.Sel.Name {
		case "HttpOnly":
			c.httpOnly = cgTriUnknown
		case "Secure":
			c.secure = cgTriUnknown
		case "SameSite":
			c.sameSite = cgSameUnknown
		case "Name":
			c.hasName = false
		case "MaxAge":
			c.hasMaxAge = false
		}
		return
	}
	switch sel.Sel.Name {
	case "Name":
		if s, ok := a.evalString(rhs); ok {
			c.name = s
			c.hasName = true
		} else {
			c.hasName = false
		}
	case "HttpOnly":
		if b, ok := a.evalBool(rhs); ok {
			if b {
				c.httpOnly = cgTriTrue
			} else {
				c.httpOnly = cgTriFalse
			}
		} else {
			c.httpOnly = cgTriUnknown
		}
	case "Secure":
		if b, ok := a.evalBool(rhs); ok {
			if b {
				c.secure = cgTriTrue
			} else {
				c.secure = cgTriFalse
			}
		} else {
			c.secure = cgTriUnknown
		}
	case "SameSite":
		c.sameSite = a.evalSameSite(rhs)
	case "MaxAge":
		if n, ok := a.evalInt(rhs); ok {
			c.maxAge = int(n)
			c.hasMaxAge = true
			if n < 0 {
				c.expiresPast = true
			}
		} else {
			c.hasMaxAge = false
		}
	case "Expires":
		if past, ok := a.evalExpiresPast(rhs); ok {
			c.expiresPast = past
		}
	}
}

func cookieGuardIsCookieField(name string) bool {
	switch name {
	case "Name", "Value", "Path", "Domain", "Expires", "MaxAge", "Secure", "HttpOnly", "SameSite", "Partitioned", "Raw":
		return true
	}
	return false
}

// scanExpr walks an expression for sink calls. It does not descend into nested
// function literals; those are analyzed as separate function scopes.
func (a *cookieGuardAnalyzer) scanExpr(expr ast.Expr, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	if expr == nil {
		return
	}
	ast.Inspect(expr, func(n ast.Node) bool {
		if lit, ok := n.(*ast.FuncLit); ok {
			a.analyzeFuncLit(lit, state, kinds)
			return false
		}
		if call, ok := n.(*ast.CallExpr); ok {
			a.handleCall(call, state, kinds)
		}
		return true
	})
}

func (a *cookieGuardAnalyzer) handleCall(call *ast.CallExpr, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		if sel, ok := a.isHTTPSelector(fun, "SetCookie"); ok {
			_ = sel
			a.handleSetCookie(call, state)
			return
		}
		a.handleHeaderWrite(call, fun, state, kinds)
	case *ast.Ident:
		if a.dotHTTP && fun.Name == "SetCookie" && fun.Obj == nil {
			a.handleSetCookie(call, state)
		}
	}
}

func (a *cookieGuardAnalyzer) handleSetCookie(call *ast.CallExpr, state map[*ast.Object]*cookieGuardCookie) {
	if len(call.Args) < 2 {
		return
	}
	cookie := a.resolveCookieArg(call.Args[1], state)
	if cookie == nil {
		return
	}
	line := a.fset.Position(call.Pos()).Line
	if cookieGuardIsDeletion(cookie) {
		return
	}
	cls := cookieGuardClassifyName(cookie)
	a.checkHttpOnly(cookie, cls, line)
	a.checkSameSite(cookie, line)
}

func (a *cookieGuardAnalyzer) resolveCookieArg(arg ast.Expr, state map[*ast.Object]*cookieGuardCookie) *cookieGuardCookie {
	switch v := arg.(type) {
	case *ast.UnaryExpr:
		if v.Op == token.AND {
			return a.resolveCookieArg(v.X, state)
		}
	case *ast.Ident:
		if v.Obj == nil {
			return nil
		}
		if c, ok := state[v.Obj]; ok {
			return c
		}
	case *ast.CompositeLit:
		if a.isHTTPType(v.Type, "Cookie") {
			return a.cookieFromLit(v)
		}
	case *ast.CallExpr:
		if id, ok := v.Fun.(*ast.Ident); ok && id.Name == "new" && len(v.Args) == 1 && a.isHTTPType(v.Args[0], "Cookie") {
			return &cookieGuardCookie{pointer: true}
		}
	}
	return nil
}

func (a *cookieGuardAnalyzer) checkHttpOnly(c *cookieGuardCookie, cls cookieGuardNameClass, line int) {
	if cls.csrf || cls.ui {
		return
	}
	if c.httpOnly == cgTriTrue {
		return
	}
	explicitFalse := c.httpOnly == cgTriFalse
	if !explicitFalse && !cls.sensitive {
		// Unknown / non-sensitive name and no explicit opt-out: avoid false positives.
		return
	}
	name := c.name
	if !c.hasName {
		name = "<dynamic>"
	}
	reason := "HttpOnly is not provably true"
	if explicitFalse {
		reason = "HttpOnly is explicitly set to false"
	}
	a.findings = append(a.findings, CookieGuardFinding{
		File:   a.relPath,
		Line:   line,
		Kind:   CookieGuardMissingHttpOnly,
		Detail: fmt.Sprintf("cookie %q for %s; %s; add HttpOnly: true", name, cls.label(), reason),
	})
}

func (a *cookieGuardAnalyzer) checkSameSite(c *cookieGuardCookie, line int) {
	switch c.sameSite {
	case cgSameLax, cgSameStrict:
		return
	case cgSameNone:
		if c.secure != cgTriTrue {
			a.findings = append(a.findings, CookieGuardFinding{
				File:   a.relPath,
				Line:   line,
				Kind:   CookieGuardMissingSameSite,
				Detail: fmt.Sprintf("SameSite=None requires Secure: true (cookie %q); Secure is not provably true", cookieGuardDisplayName(c)),
			})
		}
	default:
		a.findings = append(a.findings, CookieGuardFinding{
			File:   a.relPath,
			Line:   line,
			Kind:   CookieGuardMissingSameSite,
			Detail: fmt.Sprintf("cookie %q does not set an explicit SameSite=Lax or SameSite=Strict (unset/DefaultMode/dynamic); set SameSite explicitly", cookieGuardDisplayName(c)),
		})
	}
}

// handleHeaderWrite detects w.Header().Add/Set("Set-Cookie", value).
func (a *cookieGuardAnalyzer) handleHeaderWrite(call *ast.CallExpr, fun *ast.SelectorExpr, state map[*ast.Object]*cookieGuardCookie, kinds map[*ast.Object]cookieGuardReceiverKind) {
	if fun.Sel.Name != "Add" && fun.Sel.Name != "Set" {
		return
	}
	hdrCall, ok := fun.X.(*ast.CallExpr)
	if !ok {
		return
	}
	hdrSel, ok := hdrCall.Fun.(*ast.SelectorExpr)
	if !ok || hdrSel.Sel.Name != "Header" {
		return
	}
	// Exclude request headers: r.Header() must never be treated as a response.
	if a.headerReceiverIsRequest(hdrSel.X, kinds) {
		return
	}
	if len(call.Args) < 2 {
		return
	}
	key, ok := a.evalString(call.Args[0])
	if !ok || !strings.EqualFold(strings.TrimSpace(key), "Set-Cookie") {
		return
	}
	valueExpr := call.Args[1]
	line := a.fset.Position(call.Pos()).Line

	// Form 1: direct cookie variable / c.String().
	if id, sel, ok := cookieGuardStringerCookie(valueExpr); ok {
		if id.Obj == nil {
			return
		}
		c, tracked := state[id.Obj]
		if !tracked {
			return
		}
		_ = sel
		if cookieGuardIsDeletion(c) {
			return
		}
		cls := cookieGuardClassifyName(c)
		if !cls.sensitive || cls.csrf || cls.ui {
			return
		}
		a.checkHeaderCookieState(c, line)
		return
	}

	// Form 2: static or concatenated header string.
	skeleton := cookieGuardConcatString(valueExpr, a.evalString)
	if skeleton == "" {
		return
	}
	name, attrs, present, deletion := cookieGuardParseSetCookie(skeleton)
	if deletion {
		return
	}
	cls := cookieGuardClassifyName(&cookieGuardCookie{name: name, hasName: name != ""})
	if !cls.sensitive || cls.csrf || cls.ui {
		return
	}
	a.checkHeaderAttributes(name, attrs, present, line)
}

func cookieGuardStringerCookie(expr ast.Expr) (*ast.Ident, *ast.SelectorExpr, bool) {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return nil, nil, false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "String" {
		return nil, nil, false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return nil, nil, false
	}
	return id, sel, true
}

func (a *cookieGuardAnalyzer) headerReceiverIsRequest(root ast.Expr, kinds map[*ast.Object]cookieGuardReceiverKind) bool {
	id, ok := root.(*ast.Ident)
	if !ok {
		// Selector receivers such as resp.Header() are response-side; only named
		// request roots are excluded.
		return false
	}
	if id.Obj != nil {
		if kind, ok := kinds[id.Obj]; ok && kind == cgReceiverRequest {
			return true
		}
	}
	name := strings.ToLower(id.Name)
	switch {
	case name == "r" || name == "req" || name == "request" || name == "httpreq" || strings.HasPrefix(name, "req") || strings.Contains(name, "request"):
		// A writer named like a request is disambiguated by its explicit type above.
		return true
	}
	return false
}

func (a *cookieGuardAnalyzer) checkHeaderCookieState(c *cookieGuardCookie, line int) {
	var missing []string
	if c.httpOnly != cgTriTrue {
		cls := cookieGuardClassifyName(c)
		if !cls.csrf && !cls.ui && (c.httpOnly == cgTriFalse || cls.sensitive) {
			missing = append(missing, "HttpOnly")
		}
	}
	switch c.sameSite {
	case cgSameLax, cgSameStrict:
	case cgSameNone:
		if c.secure != cgTriTrue {
			missing = append(missing, "SameSite=None needs Secure")
		}
	default:
		missing = append(missing, "SameSite")
	}
	if len(missing) > 0 {
		a.findings = append(a.findings, CookieGuardFinding{
			File:   a.relPath,
			Line:   line,
			Kind:   CookieGuardHeaderMissingFlags,
			Detail: fmt.Sprintf("Set-Cookie header for %q is missing %s", cookieGuardDisplayName(c), strings.Join(missing, ", ")),
		})
	}
}

func (a *cookieGuardAnalyzer) checkHeaderAttributes(name string, attrs map[string]string, present map[string]bool, line int) {
	var missing []string
	if !present["httponly"] {
		missing = append(missing, "HttpOnly")
	}
	switch {
	case !present["samesite"]:
		missing = append(missing, "SameSite")
	case strings.EqualFold(attrs["samesite"], "none"):
		if !present["secure"] {
			missing = append(missing, "Secure (required for SameSite=None)")
		}
	}
	if len(missing) > 0 {
		a.findings = append(a.findings, CookieGuardFinding{
			File:   a.relPath,
			Line:   line,
			Kind:   CookieGuardHeaderMissingFlags,
			Detail: fmt.Sprintf("Set-Cookie header for %q is missing %s", name, strings.Join(missing, ", ")),
		})
	}
}

// ---------------------------------------------------------------------------
// Constant / literal evaluation
// ---------------------------------------------------------------------------

func (a *cookieGuardAnalyzer) evalString(expr ast.Expr) (string, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			s, err := strconv.Unquote(v.Value)
			if err == nil {
				return s, true
			}
		}
	case *ast.Ident:
		if v.Obj != nil {
			if decl, ok := a.constValues[v.Obj]; ok {
				return a.evalString(decl)
			}
		}
	}
	return "", false
}

func (a *cookieGuardAnalyzer) evalBool(expr ast.Expr) (bool, bool) {
	switch v := expr.(type) {
	case *ast.Ident:
		if v.Name == "true" {
			return true, true
		}
		if v.Name == "false" {
			return false, true
		}
		if v.Obj != nil {
			if decl, ok := a.constValues[v.Obj]; ok {
				return a.evalBool(decl)
			}
		}
	case *ast.UnaryExpr:
		if v.Op == token.NOT {
			if b, ok := a.evalBool(v.X); ok {
				return !b, true
			}
		}
	case *ast.BinaryExpr:
		switch v.Op {
		case token.LAND, token.LOR:
			lb, lok := a.evalBool(v.X)
			rb, rok := a.evalBool(v.Y)
			if lok && rok {
				if v.Op == token.LAND {
					return lb && rb, true
				}
				return lb || rb, true
			}
		}
	}
	return false, false
}

func (a *cookieGuardAnalyzer) evalInt(expr ast.Expr) (int64, bool) {
	switch v := expr.(type) {
	case *ast.BasicLit:
		if v.Kind == token.INT {
			n, err := strconv.ParseInt(v.Value, 0, 64)
			if err == nil {
				return n, true
			}
		}
	case *ast.Ident:
		if v.Obj != nil {
			if decl, ok := a.constValues[v.Obj]; ok {
				return a.evalInt(decl)
			}
		}
	case *ast.UnaryExpr:
		if n, ok := a.evalInt(v.X); ok {
			switch v.Op {
			case token.SUB:
				return -n, true
			case token.ADD:
				return n, true
			}
		}
	case *ast.BinaryExpr:
		// Only the simple arithmetic needed for MaxAge constants.
		ln, lok := a.evalInt(v.X)
		rn, rok := a.evalInt(v.Y)
		if lok && rok {
			switch v.Op {
			case token.ADD:
				return ln + rn, true
			case token.SUB:
				return ln - rn, true
			case token.MUL:
				return ln * rn, true
			}
		}
	}
	return 0, false
}

func (a *cookieGuardAnalyzer) evalSameSite(expr ast.Expr) cookieGuardSameSite {
	switch v := expr.(type) {
	case *ast.SelectorExpr:
		if a.isHTTPPkgIdent(v.X) {
			switch v.Sel.Name {
			case "SameSiteDefaultMode":
				return cgSameDefault
			case "SameSiteLaxMode":
				return cgSameLax
			case "SameSiteStrictMode":
				return cgSameStrict
			case "SameSiteNoneMode":
				return cgSameNone
			}
		}
	case *ast.Ident:
		if a.dotHTTP {
			switch v.Name {
			case "SameSiteDefaultMode":
				return cgSameDefault
			case "SameSiteLaxMode":
				return cgSameLax
			case "SameSiteStrictMode":
				return cgSameStrict
			case "SameSiteNoneMode":
				return cgSameNone
			}
		}
		if v.Obj != nil {
			if decl, ok := a.constValues[v.Obj]; ok {
				return a.evalSameSite(decl)
			}
		}
	}
	return cgSameUnknown
}

func (a *cookieGuardAnalyzer) evalExpiresPast(expr ast.Expr) (bool, bool) {
	// time.Time{} is the zero value (year 1), always in the past. The Expires
	// field context makes the selector name sufficient; the time package is not
	// part of the net/http import alias set.
	if lit, ok := expr.(*ast.CompositeLit); ok {
		switch t := lit.Type.(type) {
		case *ast.SelectorExpr:
			if t.Sel.Name == "Time" {
				return true, true
			}
		case *ast.Ident:
			if t.Name == "Time" {
				return true, true
			}
		}
	}
	// time.Unix(sec, nsec) with a constant second in the past.
	if call, ok := expr.(*ast.CallExpr); ok {
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Unix" {
			if len(call.Args) >= 1 {
				if sec, ok := a.evalInt(call.Args[0]); ok {
					return sec < time.Now().Unix(), true
				}
			}
		}
	}
	return false, false
}

// cookieFromLit evaluates a keyed (or positional) http.Cookie composite literal.
func (a *cookieGuardAnalyzer) cookieFromLit(lit *ast.CompositeLit) *cookieGuardCookie {
	c := &cookieGuardCookie{}
	fieldOrder := []string{
		"Name", "Value", "Quoted", "Path", "Domain", "Expires", "RawExpires",
		"MaxAge", "Secure", "HttpOnly", "SameSite", "Partitioned", "Raw", "Unparsed",
	}
	keyed := false
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		keyed = true
		key, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		a.applyLiteralField(c, key.Name, kv.Value)
	}
	if keyed {
		return c
	}
	for i, elt := range lit.Elts {
		if i >= len(fieldOrder) {
			break
		}
		a.applyLiteralField(c, fieldOrder[i], elt)
	}
	return c
}

func (a *cookieGuardAnalyzer) applyLiteralField(c *cookieGuardCookie, name string, expr ast.Expr) {
	switch name {
	case "Name":
		if s, ok := a.evalString(expr); ok {
			c.name = s
			c.hasName = true
		}
	case "HttpOnly":
		if b, ok := a.evalBool(expr); ok {
			if b {
				c.httpOnly = cgTriTrue
			} else {
				c.httpOnly = cgTriFalse
			}
		}
	case "Secure":
		if b, ok := a.evalBool(expr); ok {
			if b {
				c.secure = cgTriTrue
			} else {
				c.secure = cgTriFalse
			}
		}
	case "SameSite":
		c.sameSite = a.evalSameSite(expr)
	case "MaxAge":
		if n, ok := a.evalInt(expr); ok {
			c.maxAge = int(n)
			c.hasMaxAge = true
			if n < 0 {
				c.expiresPast = true
			}
		}
	case "Expires":
		if past, ok := a.evalExpiresPast(expr); ok {
			c.expiresPast = past
		}
	}
}

func cookieGuardIsDeletion(c *cookieGuardCookie) bool {
	if c == nil {
		return false
	}
	if c.hasMaxAge && c.maxAge < 0 {
		return true
	}
	if c.expiresPast {
		return true
	}
	return false
}

func cookieGuardDisplayName(c *cookieGuardCookie) string {
	if c == nil || !c.hasName || c.name == "" {
		return "<dynamic>"
	}
	return c.name
}

// ---------------------------------------------------------------------------
// Name classification
// ---------------------------------------------------------------------------

type cookieGuardNameClass struct {
	sensitive bool
	csrf      bool
	ui        bool
}

func (c cookieGuardNameClass) label() string {
	switch {
	case c.csrf:
		return "CSRF double-submit cookie"
	case c.ui:
		return "UI preference cookie"
	case c.sensitive:
		return "credential/session cookie"
	default:
		return "cookie"
	}
}

var cookieGuardSensitiveKeywords = []string{
	"session", "sess", "sid", "auth", "token", "jwt", "oauth", "state",
	"nonce", "login", "refresh", "credential", "password", "passwd", "pwd",
	"secret", "apikey", "ticket", "sessionid",
}

var cookieGuardUIKeywords = []string{
	"theme", "appearance", "colorscheme", "color_scheme", "locale", "language",
	"lang", "preference", "pref", "ui", "display", "layout", "sidebar",
	"collapsed", "font", "view", "dismissed", "onboarding",
}

func cookieGuardClassifyName(c *cookieGuardCookie) cookieGuardNameClass {
	var cls cookieGuardNameClass
	if c == nil || !c.hasName {
		return cls
	}
	name := strings.ToLower(c.name)
	if strings.Contains(name, "csrf") || strings.Contains(name, "xsrf") {
		cls.csrf = true
	}
	for _, kw := range cookieGuardUIKeywords {
		if cookieGuardKeywordMatch(name, kw) {
			cls.ui = true
			break
		}
	}
	if cls.csrf {
		// A double-submit CSRF cookie is intentionally JavaScript-readable;
		// it is exempt from the HttpOnly rule but still covered by SameSite.
		return cls
	}
	for _, kw := range cookieGuardSensitiveKeywords {
		if cookieGuardKeywordMatch(name, kw) {
			cls.sensitive = true
			break
		}
	}
	return cls
}

// cookieGuardKeywordMatch is a boundary-aware substring test. Short tokens such
// as "sid" or "auth" must be bounded by non-alphanumerics (so "author" does not
// match "auth"); longer session-style tokens may be followed by common suffixes
// such as "id"/"token" (so "sessionid" matches "session").
func cookieGuardKeywordMatch(name, kw string) bool {
	if kw == "sid" {
		return cookieGuardBoundedMatch(name, "sid")
	}
	for start := 0; ; {
		rel := strings.Index(name[start:], kw)
		if rel < 0 {
			return false
		}
		idx := start + rel
		if idx == 0 || !cookieGuardIsAlnum(name[idx-1]) {
			after := idx + len(kw)
			if after == len(name) || !cookieGuardIsAlnum(name[after]) {
				return true
			}
			rest := name[after:]
			for _, suffix := range []string{"id", "ids", "token", "tokens", "key", "keys", "secret", "hash", "value", "data", "auth", "code", "cookie"} {
				if strings.HasPrefix(rest, suffix) {
					return true
				}
			}
		}
		start = idx + len(kw)
	}
}

func cookieGuardBoundedMatch(name, kw string) bool {
	for start := 0; ; {
		rel := strings.Index(name[start:], kw)
		if rel < 0 {
			return false
		}
		idx := start + rel
		beforeOK := idx == 0 || !cookieGuardIsAlnum(name[idx-1])
		after := idx + len(kw)
		afterOK := after == len(name) || !cookieGuardIsAlnum(name[after])
		if beforeOK && afterOK {
			return true
		}
		start = idx + len(kw)
	}
}

func cookieGuardIsAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

// ---------------------------------------------------------------------------
// Set-Cookie header string parsing
// ---------------------------------------------------------------------------

// cookieGuardConcatString reconstructs the literal skeleton of a string
// expression built with +. Dynamic operands are replaced with empty text so the
// static cookie name/attributes around them remain visible.
func cookieGuardConcatString(expr ast.Expr, eval func(ast.Expr) (string, bool)) string {
	var b strings.Builder
	var walk func(ast.Expr)
	walk = func(e ast.Expr) {
		switch v := e.(type) {
		case *ast.BasicLit:
			if v.Kind == token.STRING {
				if s, err := strconv.Unquote(v.Value); err == nil {
					b.WriteString(s)
				}
			}
		case *ast.Ident:
			if s, ok := eval(v); ok {
				b.WriteString(s)
			}
		case *ast.BinaryExpr:
			if v.Op == token.ADD {
				walk(v.X)
				walk(v.Y)
			}
		case *ast.CallExpr:
			// const string call? not supported; leave dynamic fragment out.
			_ = v
		}
	}
	walk(expr)
	return b.String()
}

func cookieGuardParseSetCookie(header string) (name string, attrs map[string]string, present map[string]bool, deletion bool) {
	attrs = map[string]string{}
	present = map[string]bool{}
	header = strings.TrimSpace(header)
	if header == "" {
		return
	}
	parts := strings.Split(header, ";")
	first := strings.TrimSpace(parts[0])
	if eq := strings.IndexByte(first, '='); eq >= 0 {
		name = strings.TrimSpace(first[:eq])
	} else {
		name = first
	}
	for _, raw := range parts[1:] {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		key := raw
		val := ""
		if eq := strings.IndexByte(raw, '='); eq >= 0 {
			key = strings.TrimSpace(raw[:eq])
			val = strings.TrimSpace(raw[eq+1:])
		}
		lkey := strings.ToLower(key)
		present[lkey] = true
		// Keep the original value case: Expires is parsed with exact layouts.
		attrs[lkey] = val
	}
	if mc, ok := attrs["max-age"]; ok {
		if n, err := strconv.Atoi(strings.TrimSpace(mc)); err == nil && n <= 0 {
			deletion = true
		}
	}
	if exp, ok := attrs["expires"]; ok && cookieGuardExpiresIsPast(exp) {
		deletion = true
	}
	return
}

func cookieGuardExpiresIsPast(value string) bool {
	layouts := []string{
		time.RFC1123,
		time.RFC1123Z,
		"Mon, 02-Jan-2006 15:04:05 MST",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05Z",
		time.RFC3339,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, value); err == nil {
			return t.Before(time.Now())
		}
	}
	if n, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Unix(n, 0).Before(time.Now())
	}
	return false
}

// ---------------------------------------------------------------------------
// State cloning / merging
// ---------------------------------------------------------------------------

func cloneCookieState(in map[*ast.Object]*cookieGuardCookie) map[*ast.Object]*cookieGuardCookie {
	out := make(map[*ast.Object]*cookieGuardCookie, len(in))
	for obj, c := range in {
		cp := *c
		out[obj] = &cp
	}
	return out
}

// mergeCookieStates conservatively merges alternative paths. A field is only
// "provably set" when every path agrees; otherwise it becomes unknown so a
// conditional branch that leaves a cookie unprotected is still reported.
func mergeCookieStates(base map[*ast.Object]*cookieGuardCookie, branches ...map[*ast.Object]*cookieGuardCookie) map[*ast.Object]*cookieGuardCookie {
	merged := cloneCookieState(base)
	objects := map[*ast.Object]bool{}
	for obj := range base {
		objects[obj] = true
	}
	for _, br := range branches {
		for obj := range br {
			objects[obj] = true
		}
	}
	for obj := range objects {
		var cur *cookieGuardCookie
		if b, ok := base[obj]; ok {
			cp := *b
			cur = &cp
		} else {
			cur = &cookieGuardCookie{}
		}
		for _, br := range branches {
			other, ok := br[obj]
			if !ok {
				// Path did not see the object; treat fields as unknown.
				cur.httpOnly = cgTriUnknown
				cur.secure = cgTriUnknown
				cur.sameSite = cgSameUnknown
				cur.hasName = false
				cur.hasMaxAge = false
				continue
			}
			cur.httpOnly = cookieGuardMergeTri(cur.httpOnly, other.httpOnly)
			cur.secure = cookieGuardMergeTri(cur.secure, other.secure)
			if cur.sameSite == cgSameUnknown || other.sameSite == cgSameUnknown {
				cur.sameSite = cgSameUnknown
			} else if cur.sameSite == other.sameSite {
				// keep
			} else {
				cur.sameSite = cgSameUnknown
			}
			if cur.hasName && other.hasName && cur.name == other.name {
				// same name
			} else {
				cur.hasName = false
			}
			if cur.hasMaxAge && other.hasMaxAge && cur.maxAge == other.maxAge {
				// same
			} else {
				cur.hasMaxAge = false
			}
			if other.pointer {
				cur.pointer = true
			}
		}
		merged[obj] = cur
	}
	return merged
}

func cookieGuardMergeTri(a, b int) int {
	if a == b {
		return a
	}
	if a == cgTriTrue && b == cgTriTrue {
		return cgTriTrue
	}
	if a == cgTriFalse && b == cgTriFalse {
		return cgTriFalse
	}
	return cgTriUnknown
}
