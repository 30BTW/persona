package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Two only-fall ratchets over the node root package (internal/node):
//
//   - cli_judgements: every ==, != and switch-case comparison with one CLI's name, resolved to the constant value,
//     totalled per CLI family (not per file);
//   - node_glue: one-statement forwarding functions, aliases to packages under internal/node, and package-level
//     variables only test files assign, in three totals.
//
// Each registered total gets the same three rules: a count above the registry fails; a count above the merge-base count
// fails; a registry row raised above its merge-base row fails (only when that row existed at the base). A count below
// the registry is only a t.Log notice saying how to lower the line, so parallel batches editing the same single row do
// not conflict. Files are read directly under the package and build tags are ignored.
//
// What the scans do not see: a predicate or helper whose body compares the name (two calls down), a name used as a map
// key, a prefix/contains match, a selector assignment (obj.field = x), and a constant whose value the small evaluator
// cannot follow (non-string arithmetic, iota, an unknown conversion). Only the exact CLI names and aliases in
// cliNameAliases count; launcher or app identifiers outside that table are not CLI-family comparisons here.

const (
	cliJudgementsFile = "cli_judgements.txt"
	nodeGlueFile      = "node_glue.txt"

	cliListPath  = "testdata/" + cliJudgementsFile
	glueListPath = "testdata/" + nodeGlueFile

	cliRule  = "node-cli-name-judgements-only-shrink"
	glueRule = "node-glue-only-shrink"
)

// cliNameAliases maps every CLI name or alias a comparison may use to the CLI family it belongs to.
var cliNameAliases = map[string]string{
	"agy": "agy", "antigravity": "agy",
	"claude": "claude",
	"codex":  "codex", "codex-app": "codex", "codex_app": "codex",
	"cursor": "cursor", "cursor-agent": "cursor",
	"traex":    "traex",
	"pi":       "pi",
	"omp":      "omp",
	"opencode": "opencode",
	"kiro":     "kiro",
	"kimi":     "kimi",
}

const (
	glueForwardersKey = "forwarders"
	glueAliasesKey    = "subpackage_aliases"
	glueHooksKey      = "test_assigned_vars"
)

// ratchetKey is one registered total: its testdata file, rule name, and the WHY/FIX text shared by its rows.
type ratchetKey struct {
	key, file, rule, why, fix string
}

const cliWhy = "WHY the node root must not know one CLI's name: the difference belongs in that CLI's description or agentexec driver, so a new CLI needs no branch in the root."
const cliFix = "FIX move the difference into the CLI's own package under internal/node/agentexec and the interface the session driver looks up, or remove the branch."
const glueWhy = "WHY migration leaves no transitional wrapper, alias or test-only writable state in the node root: each keeps the coupling alive."

// ratchetKeys is the single table of registered keys and their rule/reason/fix text. Every CLI family has one, also a
// family the registry has no row for: its first comparison fails.
var ratchetKeys = append(cliRatchetKeys(), []ratchetKey{
	{key: glueForwardersKey, file: glueListPath, rule: glueRule, why: glueWhy,
		fix: "FIX move the call into the owning package and let the root use the domain operation directly; a one-line wrapper is transitional glue."},
	{key: glueAliasesKey, file: glueListPath, rule: glueRule, why: glueWhy,
		fix: "FIX import the owning node subpackage where the type is used instead of re-exporting it through a root alias."},
	{key: glueHooksKey, file: glueListPath, rule: glueRule, why: glueWhy,
		fix: "FIX declare the seam in production behind a real operation, or move the test-only helper into the test package; tests must not own writable root state."},
}...)

func cliRatchetKeys() []ratchetKey {
	var keys []ratchetKey
	for _, cli := range slices.Compact(slices.Sorted(maps.Values(cliNameAliases))) {
		keys = append(keys, ratchetKey{key: cli, file: cliListPath, rule: cliRule, why: cliWhy, fix: cliFix})
	}
	return keys
}

var ratchetKeyByName = func() map[string]ratchetKey {
	m := map[string]ratchetKey{}
	for _, k := range ratchetKeys {
		m[k.key] = k
	}
	return m
}()

// nodeRootCounts are the totals one scan of the root package produces.
type nodeRootCounts struct {
	cli     map[string]int
	forward int
	aliases int
	hooks   int
}

// of is the total registered under key.
func (c nodeRootCounts) of(key string) int {
	switch key {
	case glueForwardersKey:
		return c.forward
	case glueAliasesKey:
		return c.aliases
	case glueHooksKey:
		return c.hooks
	}
	return c.cli[key]
}

// parsedNodeFile is one parsed root file with its import aliases.
type parsedNodeFile struct {
	name    string
	file    *ast.File
	isTest  bool
	imports map[string]string
}

// constValue is a package-level constant expression and the imports of its file.
type constValue struct {
	expr    ast.Expr
	imports map[string]string
}

// nodeRootIndex holds the shared parse of every root file and the indexes the counters need.
type nodeRootIndex struct {
	sources    map[string][]byte
	files      []parsedNodeFile
	consts     map[string]constValue
	prodVars   map[string]bool
	assignProd map[string]int
	assignTest map[string]int
}

var nodeRootSourcesOnce = sync.OnceValues(func() (map[string][]byte, error) {
	return rootGoFiles(filepath.Join(serverDir, "internal", "node"))
})

var nodeRootIndexOnce = sync.OnceValues(func() (*nodeRootIndex, error) {
	sources, err := nodeRootSourcesOnce()
	if err != nil {
		return nil, err
	}
	return parseNodeRoot(sources)
})

// parseNodeRoot parses every non-test and test file once and builds the shared indexes.
func parseNodeRoot(sources map[string][]byte) (*nodeRootIndex, error) {
	idx := &nodeRootIndex{
		sources:    sources,
		consts:     map[string]constValue{},
		prodVars:   map[string]bool{},
		assignProd: map[string]int{},
		assignTest: map[string]int{},
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		isTest := strings.HasSuffix(name, "_test.go")
		f, err := parser.ParseFile(token.NewFileSet(), name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		imports := map[string]string{}
		for _, im := range f.Imports {
			path := strings.Trim(im.Path.Value, `"`)
			alias := filepath.Base(path)
			if im.Name != nil {
				alias = im.Name.Name
			}
			imports[alias] = path
		}
		idx.files = append(idx.files, parsedNodeFile{name: name, file: f, isTest: isTest, imports: imports})
		if isTest {
			idx.countTestAssignments(f)
			continue
		}
		idx.collectProduction(f, imports)
	}
	return idx, nil
}

func (idx *nodeRootIndex) collectProduction(f *ast.File, imports map[string]string) {
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			switch d.Tok {
			case token.CONST:
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							idx.consts[n.Name] = constValue{expr: vs.Values[i], imports: imports}
						}
					}
				}
			case token.VAR:
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for _, n := range vs.Names {
						if n.Name != "_" {
							idx.prodVars[n.Name] = true
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Body != nil {
				ast.Inspect(d.Body, func(n ast.Node) bool {
					if a, ok := n.(*ast.AssignStmt); ok && a.Tok == token.ASSIGN {
						for _, lhs := range a.Lhs {
							if id, ok := lhs.(*ast.Ident); ok && id.Name != "_" {
								idx.assignProd[id.Name]++
							}
						}
					}
					return true
				})
			}
		}
	}
}

// countTestAssignments counts package-level assignments in test functions, excluding names declared locally by
// parameters, a := short declaration or a local var, which belong to the function rather than the package.
func (idx *nodeRootIndex) countTestAssignments(f *ast.File) {
	for _, decl := range f.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		locals := map[string]bool{}
		addFieldNames := func(fl *ast.FieldList) {
			if fl == nil {
				return
			}
			for _, field := range fl.List {
				for _, n := range field.Names {
					locals[n.Name] = true
				}
			}
		}
		addFieldNames(fd.Type.Params)
		addFieldNames(fd.Type.Results)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if x.Tok == token.DEFINE {
					for _, lhs := range x.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							locals[id.Name] = true
						}
					}
				}
			case *ast.GenDecl:
				if x.Tok == token.VAR {
					for _, spec := range x.Specs {
						for _, n := range spec.(*ast.ValueSpec).Names {
							locals[n.Name] = true
						}
					}
				}
			}
			return true
		})
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			a, ok := n.(*ast.AssignStmt)
			if !ok || a.Tok != token.ASSIGN {
				return true
			}
			for _, lhs := range a.Lhs {
				id, ok := lhs.(*ast.Ident)
				if !ok || id.Name == "_" || locals[id.Name] {
					continue
				}
				idx.assignTest[id.Name]++
			}
			return true
		})
	}
}

// counts computes every total from the shared parse.
func (idx *nodeRootIndex) counts() nodeRootCounts {
	out := nodeRootCounts{cli: map[string]int{}}
	for _, pf := range idx.files {
		if pf.isTest {
			continue
		}
		for _, decl := range pf.file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body != nil {
					ast.Inspect(d.Body, func(n ast.Node) bool {
						if n != nil {
							idx.visitComparison(pf, n, &out)
						}
						return true
					})
				}
				out.forward += countForwarders(pf, d)
			case *ast.GenDecl:
				ast.Inspect(d, func(n ast.Node) bool {
					if n != nil {
						idx.visitComparison(pf, n, &out)
					}
					return true
				})
				out.aliases += countAliases(pf, d)
			}
		}
	}

	for name, n := range idx.assignTest {
		if n > 0 && idx.assignProd[name] == 0 && idx.prodVars[name] {
			out.hooks++
		}
	}
	return out
}

func (idx *nodeRootIndex) visitComparison(pf parsedNodeFile, n ast.Node, out *nodeRootCounts) {
	switch x := n.(type) {
	case *ast.BinaryExpr:
		if x.Op != token.EQL && x.Op != token.NEQ {
			return
		}
		if name, ok := idx.cliName(pf, x.X); ok {
			out.cli[name]++
		} else if name, ok := idx.cliName(pf, x.Y); ok {
			out.cli[name]++
		}
	case *ast.CaseClause:
		for _, e := range x.List {
			if name, ok := idx.cliName(pf, e); ok {
				out.cli[name]++
			}
		}
	}
}

// countForwarders counts a one-statement function that only forwards a call.
func countForwarders(pf parsedNodeFile, decl ast.Decl) int {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || fn.Body == nil || len(fn.Body.List) != 1 {
		return 0
	}
	var call ast.Expr
	switch s := fn.Body.List[0].(type) {
	case *ast.ReturnStmt:
		if len(s.Results) == 1 {
			call = s.Results[0]
		}
	case *ast.ExprStmt:
		call = s.X
	}
	c, ok := call.(*ast.CallExpr)
	if !ok {
		return 0
	}
	simple := true
	for _, arg := range c.Args {
		switch arg.(type) {
		case *ast.Ident, *ast.SelectorExpr, *ast.BasicLit:
		default:
			simple = false
		}
	}
	forwarded := false
	if fn.Recv != nil && simple && len(fn.Recv.List) == 1 && len(fn.Recv.List[0].Names) == 1 {
		receiver := fn.Recv.List[0].Names[0].Name
		if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
			var e ast.Expr = sel.X
			depth := 0
			for {
				se, ok := e.(*ast.SelectorExpr)
				if !ok {
					break
				}
				e = se.X
				depth++
			}
			if id, ok := e.(*ast.Ident); ok && id.Name == receiver && depth > 0 {
				forwarded = true
			}
		}
	}
	if strings.HasPrefix(glueExprPackage(c.Fun, pf.imports), "node/") {
		forwarded = true
	}
	if forwarded {
		return 1
	}
	return 0
}

// countAliases counts type/var/const aliases targeting a package under internal/node.
func countAliases(pf parsedNodeFile, decl ast.Decl) int {
	gen, ok := decl.(*ast.GenDecl)
	if !ok {
		return 0
	}
	total := 0
	for _, spec := range gen.Specs {
		switch s := spec.(type) {
		case *ast.TypeSpec:
			if s.Assign.IsValid() && strings.HasPrefix(glueExprPackage(s.Type, pf.imports), "node/") {
				total++
			}
		case *ast.ValueSpec:
			for i, name := range s.Names {
				if name.Name == "_" || i >= len(s.Values) {
					continue
				}
				switch s.Values[i].(type) {
				case *ast.CallExpr, *ast.FuncLit:
					continue
				}
				if strings.HasPrefix(glueExprPackage(s.Values[i], pf.imports), "node/") {
					total++
				}
			}
		}
	}
	return total
}

func (idx *nodeRootIndex) cliName(pf parsedNodeFile, e ast.Expr) (string, bool) {
	value, ok := idx.evalString(pf.imports, e, 0)
	if !ok {
		return "", false
	}
	name, ok := cliNameAliases[value]
	return name, ok
}

func (idx *nodeRootIndex) evalString(imports map[string]string, e ast.Expr, depth int) (string, bool) {
	if depth > 12 {
		return "", false
	}
	switch x := ast.Unparen(e).(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		v, err := strconv.Unquote(x.Value)
		if err != nil {
			return "", false
		}
		return v, true
	case *ast.Ident:
		if c, ok := idx.consts[x.Name]; ok {
			return idx.evalString(c.imports, c.expr, depth+1)
		}
	case *ast.SelectorExpr:
		pkgName, ok := x.X.(*ast.Ident)
		if !ok {
			return "", false // a field access such as m.Codex, not a package constant
		}
		path, ok := imports[pkgName.Name]
		if !ok {
			return "", false
		}
		pkg, ok := idx.packageConsts(path)
		if !ok {
			return "", false
		}
		c, ok := pkg[x.Sel.Name]
		if !ok {
			return "", false
		}
		return idx.evalString(c.imports, c.expr, depth+1)
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "string" && len(x.Args) == 1 {
			return idx.evalString(imports, x.Args[0], depth+1)
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, oka := idx.evalString(imports, x.X, depth+1)
			b, okb := idx.evalString(imports, x.Y, depth+1)
			if oka && okb {
				return a + b, true
			}
		}
	}
	return "", false
}

var pkgConstsCache sync.Map

func (idx *nodeRootIndex) packageConsts(path string) (map[string]constValue, bool) {
	if v, ok := pkgConstsCache.Load(path); ok {
		m := v.(map[string]constValue)
		return m, len(m) > 0
	}
	const prefix = serverModule + "/"
	if !strings.HasPrefix(path, prefix) {
		pkgConstsCache.Store(path, map[string]constValue{})
		return nil, false
	}
	dir := filepath.Join(serverDir, strings.TrimPrefix(path, prefix))
	entries, err := os.ReadDir(dir)
	if err != nil {
		pkgConstsCache.Store(path, map[string]constValue{})
		return nil, false
	}
	out := map[string]constValue{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		imports := map[string]string{}
		for _, im := range f.Imports {
			p := strings.Trim(im.Path.Value, `"`)
			alias := filepath.Base(p)
			if im.Name != nil {
				alias = im.Name.Name
			}
			imports[alias] = p
		}
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						out[n.Name] = constValue{expr: vs.Values[i], imports: imports}
					}
				}
			}
		}
	}
	pkgConstsCache.Store(path, out)
	return out, len(out) > 0
}

// glueExprPackage follows selector/index/star chains to the import alias and returns its internal/ suffix.
func glueExprPackage(e ast.Expr, imports map[string]string) string {
	switch x := e.(type) {
	case *ast.SelectorExpr:
		if id, ok := x.X.(*ast.Ident); ok {
			return internalSuffix(imports[id.Name])
		}
		return glueExprPackage(x.X, imports)
	case *ast.IndexExpr:
		return glueExprPackage(x.X, imports)
	case *ast.IndexListExpr:
		return glueExprPackage(x.X, imports)
	case *ast.StarExpr:
		return glueExprPackage(x.X, imports)
	case *ast.ParenExpr:
		return glueExprPackage(x.X, imports)
	}
	return ""
}

func internalSuffix(path string) string {
	if rest, ok := strings.CutPrefix(path, serverModule+"/internal/"); ok {
		return rest
	}
	return ""
}

// countRowsLenient reads "<key> <count>" rows, ignoring malformed lines; used for the merge-base registry.
func countRowsLenient(text string) map[string]int {
	out := map[string]int{}
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(listLine(line))
		if len(fields) != 2 {
			continue
		}
		if n, err := strconv.Atoi(fields[1]); err == nil && n >= 0 {
			out[fields[0]] = n
		}
	}
	return out
}

// cliRows parses the strict per-CLI list: sorted, unique known keys with positive counts.
func cliRows(text string) (map[string]int, []string) {
	allowed := map[string]int{}
	var problems []string
	last := ""
	for i, line := range strings.Split(text, "\n") {
		line = listLine(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 || cliNameAliases[fields[0]] == "" {
			return nil, []string{fmt.Sprintf("%s line %d (%s): want \"<cli> <count>\" with a CLI name, once each, sorted",
				cliListPath, i+1, line)}
		}
		n, err := strconv.Atoi(fields[1])
		if err != nil || n < 1 {
			return nil, []string{fmt.Sprintf("%s line %d (%s): want a positive count", cliListPath, i+1, line)}
		}
		if fields[0] <= last {
			return nil, []string{fmt.Sprintf("%s line %d (%s): CLI rows must be sorted and each appear once", cliListPath, i+1, line)}
		}
		last = fields[0]
		allowed[fields[0]] = n
	}
	return allowed, problems
}

// ratchetInput is one key's current, registry and merge-base totals.
type ratchetInput struct {
	now              int
	allowed          int
	baseNow          int
	baseCountsKnown  bool
	baseAllowed      int
	baseAllowedKnown bool
}

// ratchetFindings applies the same three rules and returns failures and lowering notices.
func ratchetFindings(def ratchetKey, in ratchetInput) (problems, notices []string) {
	if in.now > in.allowed {
		problems = append(problems, fmt.Sprintf(
			"%s %s: %d now, and %s allows %d. %s %s see docs/server/architecture.md \"The node root package\".",
			def.rule, def.key, in.now, def.file, in.allowed, def.why, def.fix))
	}
	if in.baseCountsKnown && in.now > in.baseNow {
		problems = append(problems, fmt.Sprintf(
			"%s %s: %d rose from %d at the merge base. %s %s",
			def.rule, def.key, in.now, in.baseNow, def.why, def.fix))
	}
	if in.baseAllowedKnown && in.allowed > in.baseAllowed {
		problems = append(problems, fmt.Sprintf(
			"%s %s: baseline rose from %d at the merge base to %d. %s %s",
			def.rule, def.key, in.baseAllowed, in.allowed, def.why, def.fix))
	}
	switch {
	case in.now < in.allowed && in.now > 0:
		notices = append(notices, fmt.Sprintf("notice: %s %s is %d, under its baseline %d: lower %s row %s from %d to %d",
			def.rule, def.key, in.now, in.allowed, def.file, def.key, in.allowed, in.now))
	case in.now == 0 && in.allowed > 0:
		notices = append(notices, fmt.Sprintf("notice: %s %s is gone: delete its line from %s", def.rule, def.key, def.file))
	}
	return problems, notices
}

func currentNodeRootCounts(t *testing.T) (*nodeRootIndex, nodeRootCounts) {
	t.Helper()
	idx, err := nodeRootIndexOnce()
	if err != nil {
		t.Fatal(err)
	}
	return idx, idx.counts()
}

func baseNodeRootCounts(t *testing.T, mergeBase string) (*nodeRootIndex, nodeRootCounts) {
	t.Helper()
	sources, err := nodeRootSourcesOnce()
	if err != nil {
		t.Fatal(err)
	}
	files := rootFilesAt(t, mergeBase, "internal/node", maps.Clone(sources))
	idx, err := parseNodeRoot(files)
	if err != nil {
		t.Fatal(err)
	}
	return idx, idx.counts()
}

// runRatchet compares every key's totals with its registry and merge base and reports failures and notices.
func runRatchet(t *testing.T, now nodeRootCounts, mergeBase string) {
	t.Helper()
	files := map[string]string{
		cliJudgementsFile: readTestdata(t, cliJudgementsFile),
		nodeGlueFile:      readTestdata(t, nodeGlueFile),
	}
	cliAllowed, cliProblems := cliRows(files[cliJudgementsFile])
	if len(cliProblems) != 0 {
		t.Fatal(strings.Join(cliProblems, "; "))
	}
	glueAllowed, p := parseRootBaseline(nodeGlueFile, files[nodeGlueFile], []string{glueForwardersKey, glueAliasesKey, glueHooksKey})
	if len(p) != 0 {
		t.Fatal(strings.Join(p, "; "))
	}
	allowed := map[string]int{}
	maps.Copy(allowed, cliAllowed)
	maps.Copy(allowed, glueAllowed)

	var baseNow nodeRootCounts
	var baseAllowed map[string]int
	if mergeBase != "" {
		_, baseNow = baseNodeRootCounts(t, mergeBase)
		baseAllowed = map[string]int{}
		for _, name := range []string{cliJudgementsFile, nodeGlueFile} {
			if text, ok := testdataAtBase(t, mergeBase, name); ok {
				maps.Copy(baseAllowed, countRowsLenient(text))
			}
		}
	}

	for _, def := range ratchetKeys {
		in := ratchetInput{
			now:             now.of(def.key),
			allowed:         allowed[def.key],
			baseNow:         baseNow.of(def.key),
			baseCountsKnown: mergeBase != "",
		}
		if b, ok := baseAllowed[def.key]; ok {
			in.baseAllowed = b
			in.baseAllowedKnown = true
		}
		problems, notices := ratchetFindings(def, in)
		for _, n := range notices {
			t.Log(n)
		}
		for _, p := range problems {
			t.Error(p + " Never raise the baseline; lower the registered count when the coupling is removed.")
		}
	}
}

func TestNodeCouplingRatchetsOnlyShrink(t *testing.T) {
	t.Parallel()
	_, now := currentNodeRootCounts(t)
	runRatchet(t, now, domainMergeBase(t))
	t.Logf("cli=%v glue forward=%d aliases=%d hooks=%d",
		now.cli, now.forward, now.aliases, now.hooks)
}
