package archguard

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Starting, sending to, interrupting and closing a session each go through the driver of whatever runs it
// (docs/server/architecture.md "The node root package", #33387). What still branches on one CLI, launcher or terminal
// host on the way is counted here, and the count only falls: testdata/session_op_branches.txt holds, for each operation,
// how often it compares something with one name ("judges codex") and calls into one CLI's packages ("calls
// agentexec/codex"). One more fails, and one fewer fails until the list says so too.
//
// The places are those of Node.handleMethod's branches on the operation's method, and of the root functions they call
// directly. What handleMethod does for every method is counted once more, as "any". The functions that handleMethod's own
// code was split into (dispatchParts) are read as if they still stood in it. The counts name no function or file, so a
// rename or a move changes none; only a part under a new name has to be named here again, and the check says so.
//
// sessionexec holds what an operation does for every CLI, so its places are counted too, as "sessionexec": the ones it has
// name a history's source in a request. Its assistant package is the assistant's own Claude Code and Codex processes and
// is left out.
//
// It reads one level of calls and no more, so it does not see: a branch two calls down (a helper of a helper), behind an
// interface or a function value, or in another dispatcher that handleMethod hands every method to (runtimeHandle,
// workAgentCalls, terminalOnlyCalls, ompOfflineCalls); a name in a map key, a prefix or a call's argument; and a
// predicate such as externalCodex, whose own body is read only when the operation calls it directly.

const (
	sessionOpList   = "testdata/session_op_branches.txt"
	nodePackage     = serverModule + "/internal/node"
	agentexecPrefix = nodePackage + "/agentexec/"
	anyMethod       = "any"
	generalPart     = "sessionexec"
)

// sessionOpDrivers are the counted operations, each with the interface a CLI implements for it.
var sessionOpDrivers = map[string]string{
	"session.start":     "agentexec.Starter",
	"session.send":      "agentexec.Sender",
	"session.interrupt": "agentexec.Interrupter",
	"session.close":     "agentexec.Closer",
	anyMethod:           "agentexec's interface for the operation (Starter, Sender, Interrupter, Closer)",
	generalPart:         "agentexec's interface for the operation, and give sessionexec its outcome, as InterruptReply takes one,",
}

// dispatchParts are the functions that handleMethod's own code was split into, each with what its code counts as: what it
// counted as in handleMethod. A start's branch became startSession, so the root functions startSession calls are read
// too, as they were. The steps before it were code that every method passed, "any", whose calls were never read; a start
// has a copy of some of them now, which counts beside the original.
var dispatchParts = map[string]string{
	"startSession":        "session.start",
	"prepareSessionStart": anyMethod,
	"admitCall":           anyMethod,
	"settleSessionStart":  anyMethod,
	"startOwnerRefusal":   anyMethod,
	"pinBackend":          anyMethod,
	"resolveCallAliases":  anyMethod,
	"identityConflict":    anyMethod,
	"callRoute":           anyMethod,
}

// cliDirs are the directories of agentexec that hold one CLI, and sharedDirs those that hold none.
var (
	cliDirs    = []string{"agy", "cindy", "claude", "codex", "cursor", "omp", "t3code"}
	sharedDirs = []string{"agentutil", "bridgehub", "catalogsupport", "light", "modelpool", "modelswitch", "remotedriver", "runtimereg",
		"termhost", "terminaldetectors", "usageledger", "usagequota"}
)

// branchNames are the CLIs and launchers a comparison may name; the terminal hosts are proto.PaneHostKind's.
var branchNames = append([]string{"antigravity", "codex-app", "codex_app", "cursor-agent", "grok", "opencode", "pi", "pi-web", "traex"}, cliDirs...)

// agentWord is a variable, field or function that holds a CLI or launcher: what it is compared with is a name, also one
// that branchNames does not have yet.
var agentWord = regexp.MustCompile(`^(?i:agent|agentType|family|launcher)$`)

// A sessionOpSite is one place: "<operation> judges <name>" or "<operation> calls agentexec/<cli>".
type sessionOpSite struct {
	key, at string
}

// typedFiles are one package's files with their types.
type typedFiles struct {
	fset  *token.FileSet
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
	hosts []string // the terminal hosts' names
}

func checkFiles(path string, files map[string]any, imp types.Importer) (*typedFiles, error) {
	c := &typedFiles{fset: token.NewFileSet(), info: &types.Info{Types: map[ast.Expr]types.TypeAndValue{},
		Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}}}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := parser.ParseFile(c.fset, name, files[name], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		c.files = append(c.files, f)
	}
	var err error
	if c.pkg, err = (&types.Config{Importer: imp}).Check(path, c.fset, c.files, c.info); err != nil {
		return nil, err
	}
	hosts, err := imp.Import(serverModule + "/internal/proto")
	if err != nil {
		return nil, err
	}
	for _, name := range hosts.Scope().Names() {
		if k, ok := hosts.Scope().Lookup(name).(*types.Const); ok && strings.HasSuffix(k.Type().String(), "/proto.PaneHostKind") {
			c.hosts = append(c.hosts, constant.StringVal(k.Val()))
		}
	}
	if len(c.hosts) == 0 {
		return nil, fmt.Errorf("proto declares no PaneHostKind: read the terminal hosts' names from where they are now")
	}
	return c, nil
}

// text is the value of a constant string.
func (c *typedFiles) text(e ast.Expr) (string, bool) {
	v := c.info.Types[e].Value
	if v == nil || v.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(v), true
}

// judged is the name that comparing x with y decides on, "" when it is not a CLI's, a launcher's or a host's.
func (c *typedFiles) judged(x, y ast.Expr) string {
	name, ok := c.text(y)
	if !ok {
		if name, ok = c.text(x); !ok {
			return ""
		}
		x = y
	} else if _, both := c.text(x); both {
		return ""
	}
	if name == "" || slices.Contains(branchNames, name) || slices.Contains(c.hosts, name) {
		return name
	}
	if call, ok := ast.Unparen(x).(*ast.CallExpr); ok {
		x = call.Fun
	}
	word := ""
	switch x := ast.Unparen(x).(type) {
	case *ast.Ident:
		word = x.Name
	case *ast.SelectorExpr:
		word = x.Sel.Name
	}
	if agentWord.MatchString(word) {
		return name
	}
	return ""
}

// callee is the declared function or method a call names, nil for a function value.
func (c *typedFiles) callee(call *ast.CallExpr) *types.Func {
	fun := ast.Unparen(call.Fun)
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	var id *ast.Ident
	switch f := fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return nil
	}
	if f, ok := c.info.Uses[id].(*types.Func); ok {
		return f.Origin()
	}
	return nil
}

// branches are what one node itself decides on or calls, without the nodes inside it.
func (c *typedFiles) branches(n ast.Node) []string {
	var out []string
	judge := func(x, y ast.Expr) {
		if name := c.judged(x, y); name != "" {
			out = append(out, "judges "+name)
		}
	}
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if n.Op == token.EQL || n.Op == token.NEQ {
			judge(n.X, n.Y)
		}
	case *ast.SwitchStmt:
		if n.Tag != nil {
			for _, clause := range n.Body.List {
				for _, e := range clause.(*ast.CaseClause).List {
					judge(n.Tag, e)
				}
			}
		}
	case *ast.CallExpr:
		if f := c.callee(n); f != nil && f.Pkg() != nil {
			if rest, ok := strings.CutPrefix(f.Pkg().Path(), agentexecPrefix); ok {
				if dir, _, _ := strings.Cut(rest, "/"); slices.Contains(cliDirs, dir) {
					out = append(out, "calls agentexec/"+dir)
				}
			}
		}
	}
	return out
}

// methods are the methods a condition on handleMethod's method lets through, nil when it lets through others too.
func (c *typedFiles) methods(cond ast.Expr) []string {
	if call, ok := ast.Unparen(cond).(*ast.CallExpr); ok {
		if f := c.callee(call); f != nil && f.FullName() == serverModule+"/internal/devicewire.IsSessionStart" {
			return []string{"session.start"}
		}
	}
	b, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok {
		return nil
	}
	switch b.Op {
	case token.EQL:
		if id, ok := b.X.(*ast.Ident); ok && id.Name == "method" {
			if m, ok := c.text(b.Y); ok {
				return []string{m}
			}
		}
	case token.LAND:
		if m := c.methods(b.X); m != nil {
			return m
		}
		return c.methods(b.Y)
	case token.LOR:
		if x, y := c.methods(b.X), c.methods(b.Y); x != nil && y != nil {
			return append(x, y...)
		}
	}
	return nil
}

// sessionOpSites are the counted places of a root package whose handleMethod was split into parts.
func (c *typedFiles) sessionOpSites(parts map[string]string) ([]sessionOpSite, error) {
	decls := map[*types.Func]*ast.FuncDecl{}
	var dispatch *ast.FuncDecl
	for _, file := range c.files {
		for _, d := range file.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Body != nil {
				if f, ok := c.info.Defs[fn.Name].(*types.Func); ok {
					decls[f] = fn
				}
				if fn.Recv != nil && fn.Name.Name == "handleMethod" {
					dispatch = fn
				}
			}
		}
	}
	if dispatch == nil {
		return nil, fmt.Errorf("the node has no handleMethod: point this check at what dispatches its methods now")
	}
	var sites []sessionOpSite
	note := func(op, fn string, n ast.Node) {
		for _, b := range c.branches(n) {
			p := c.fset.Position(n.Pos())
			sites = append(sites, sessionOpSite{op + " " + b, fmt.Sprintf("%s (%s:%d)", fn, filepath.Base(p.Filename), p.Line)})
		}
	}
	called := map[string]map[*types.Func]bool{}
	for op := range sessionOpDrivers {
		called[op] = map[*types.Func]bool{}
	}
	counted := func(methods []string) bool {
		return slices.ContainsFunc(methods, func(m string) bool { return sessionOpDrivers[m] != "" })
	}
	read := map[string]bool{} // the parts read so far
	// methods nil: every method. Inside an operation's branch, and inside a part, they stay.
	var walk func(fn string, n ast.Node, methods []string)
	walk = func(fn string, n ast.Node, methods []string) {
		ast.Inspect(n, func(m ast.Node) bool {
			if m == nil {
				return true
			}
			switch m := m.(type) {
			case *ast.IfStmt:
				if only := c.methods(m.Cond); only != nil && !counted(methods) {
					if m.Init != nil {
						walk(fn, m.Init, methods)
					}
					walk(fn, m.Cond, only)
					walk(fn, m.Body, only)
					if m.Else != nil {
						walk(fn, m.Else, methods)
					}
					return false
				}
			case *ast.SwitchStmt:
				if tag, ok := m.Tag.(*ast.Ident); ok && tag.Name == "method" && !counted(methods) {
					for _, clause := range m.Body.List {
						clause, only := clause.(*ast.CaseClause), []string(nil)
						for _, e := range clause.List {
							if name, ok := c.text(e); ok {
								only = append(only, name)
							}
						}
						for _, s := range clause.Body {
							walk(fn, s, only)
						}
					}
					return false
				}
			}
			var callee *types.Func // a root function m calls
			if call, ok := m.(*ast.CallExpr); ok {
				if f := c.callee(call); decls[f] != nil {
					callee = f
				}
			}
			if callee != nil && parts[callee.Name()] != "" {
				if part := callee.Name(); !read[part] {
					read[part] = true
					walk(part, decls[callee].Body, []string{parts[part]})
				}
				return true
			}
			if methods == nil {
				note(anyMethod, fn, m)
				return true
			}
			for op := range sessionOpDrivers {
				if slices.Contains(methods, op) {
					note(op, fn, m)
					if callee != nil && op != anyMethod {
						called[op][callee] = true
					}
				}
			}
			return true
		})
	}
	walk("handleMethod", dispatch.Body, nil)
	for _, part := range slices.Sorted(maps.Keys(parts)) {
		if !read[part] {
			return nil, fmt.Errorf("handleMethod no longer calls %s, which held a part of its code: name in dispatchParts where that code is now", part)
		}
	}
	for op, fns := range called {
		if strings.HasPrefix(op, "session.") && len(fns) == 0 {
			return nil, fmt.Errorf("handleMethod has no branch on %q: point this check at where the operation is dispatched now", op)
		}
		for f := range fns {
			ast.Inspect(decls[f].Body, func(n ast.Node) bool {
				if n != nil {
					note(op, f.Name(), n)
				}
				return true
			})
		}
	}
	return sites, nil
}

var sessionOpLine = regexp.MustCompile(`^(\S+ (?:judges|calls) \S+) ([1-9][0-9]*)$`)

// sessionOpProblems compares the places with the list's text.
func sessionOpProblems(sites []sessionOpSite, list string) []string {
	var problems []string
	allowed, last := map[string]int{}, ""
	for i, line := range strings.Split(list, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		m := sessionOpLine.FindStringSubmatch(line)
		if m == nil || m[1] <= last {
			problems = append(problems, fmt.Sprintf("%s line %d (%s): want `<operation> judges|calls <name> <count>`, sorted, each once", sessionOpList, i+1, line))
			continue
		}
		last = m[1]
		allowed[last], _ = strconv.Atoi(m[2])
	}
	at := map[string][]string{}
	for _, s := range sites {
		at[s.key] = append(at[s.key], s.at)
	}
	keys := maps.Clone(allowed)
	for key := range at {
		keys[key] += 0
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		have, may := len(at[key]), allowed[key]
		op, what, _ := strings.Cut(key, " ")
		switch {
		case have > may:
			slices.Sort(at[key])
			problems = append(problems, fmt.Sprintf("%s %s: %d of them, and %s allows %d. WHY a session operation asks the driver of whatever "+
				"runs the session, so that a new CLI needs no branch here. FIX in the CLI's own package under internal/node/agentexec "+
				"implement %s and hold it on the connection, where the lookup of the session's owner finds it, as turnOwner does for "+
				"an interrupt. The places now: %s. see docs/server/architecture.md \"The node root package\"",
				op, what, have, sessionOpList, may, sessionOpDrivers[op], strings.Join(at[key], ", ")))
		case have == 0:
			problems = append(problems, fmt.Sprintf("%s %s: none any more, so delete its line from %s", op, what, sessionOpList))
		case have < may:
			problems = append(problems, fmt.Sprintf("%s %s: %d of them now, so lower its line in %s from %d", op, what, have, sessionOpList, may))
		}
	}
	return problems
}

// generalSites are the places in a package of sessionexec.
func (c *typedFiles) generalSites() []sessionOpSite {
	var sites []sessionOpSite
	for _, f := range c.files {
		ast.Inspect(f, func(n ast.Node) bool {
			if n != nil {
				for _, b := range c.branches(n) {
					p := c.fset.Position(n.Pos())
					sites = append(sites, sessionOpSite{generalPart + " " + b, fmt.Sprintf("%s:%d", filepath.Base(p.Filename), p.Line)})
				}
			}
			return true
		})
	}
	return sites
}

// sessionPackages are the node root and what sessionexec holds for every CLI, by import path, with their types. They are
// loaded once, for each check that reads the root.
var sessionPackages = sync.OnceValues(func() (map[string]*typedFiles, error) {
	const general = nodePackage + "/sessionexec"
	listed, err := listPackages(serverDir, []string{nodePackage, general + "/..."})
	if err != nil {
		return nil, err
	}
	// Nothing loaded here imports the root, and it takes the longest: it is checked once, below.
	root := listed[nodePackage]
	delete(listed, nodePackage)
	// checkFiles parses the syntax itself; the shared cache only supplies types here.
	imp, err := sourceTypes.load(listed, map[string]bool{})
	if err != nil {
		return nil, err
	}
	listed[nodePackage] = root
	out := map[string]*typedFiles{}
	for _, path := range slices.Sorted(maps.Keys(listed)) {
		if path != nodePackage && path != general && !strings.HasPrefix(path, general+"/") || path == general+"/assistant" {
			continue
		}
		files := map[string]any{}
		for _, name := range listed[path].GoFiles {
			files[filepath.Join(listed[path].Dir, name)] = nil
		}
		if out[path], err = checkFiles(path, files, imp); err != nil {
			return nil, err
		}
	}
	return out, nil
})

func TestSessionOperationBranchesOnlyShrink(t *testing.T) {
	list, err := os.ReadFile(sessionOpList)
	if err != nil {
		t.Fatal(err)
	}
	packages, err := sessionPackages()
	if err != nil {
		t.Fatal(err)
	}
	var sites []sessionOpSite
	for _, path := range slices.Sorted(maps.Keys(packages)) {
		c := packages[path]
		if path != nodePackage {
			sites = append(sites, c.generalSites()...)
			continue
		}
		own, err := c.sessionOpSites(dispatchParts)
		if err != nil {
			t.Fatal(err)
		}
		sites = append(sites, own...)
	}
	for _, p := range sessionOpProblems(sites, string(list)) {
		t.Error(p)
	}
}

// A new directory under agentexec is either a CLI's, whose calls are counted, or shared.
func TestAgentexecDirectoriesAreKnown(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(serverDir, "internal/node/agentexec"))
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if known := slices.Sorted(slices.Values(slices.Concat(cliDirs, sharedDirs))); !slices.Equal(dirs, known) {
		t.Errorf("internal/node/agentexec holds %v, and cliDirs and sharedDirs name %v: put each directory in one of them", dirs, known)
	}
}

// plantedImporter type-checks the packages a planted node imports, from source.
type plantedImporter map[string]string

func (p plantedImporter) Import(path string) (*types.Package, error) {
	src, ok := p[path]
	if !ok {
		return nil, fmt.Errorf("no planted package %s", path)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		return nil, err
	}
	return new(types.Config).Check(path, fset, []*ast.File{f}, nil)
}

// The guard on a planted node: each new branch fails and names the operation's interface, a removed one fails until the
// list follows, and a rename or a move changes nothing. The last cases are what it is known not to see.
func TestSessionOperationBranchesPlanted(t *testing.T) {
	imp := plantedImporter{
		serverModule + "/internal/proto":      "package proto; type PaneHostKind string; const PaneHostKindOrca PaneHostKind = \"orca\"",
		agentexecPrefix + "codex/codexask":    "package codexask; func Answer() {}",
		agentexecPrefix + "termhost":          "package termhost; func Open() {}",
		serverModule + "/internal/devicewire": "package devicewire; func IsSessionStart(m string) bool { return m == \"session.start\" }",
	}
	parts := map[string]string{"startSession": "session.start", "prepareSessionStart": anyMethod}
	const list = "any judges agy 1\nany judges codex-app 1\nsession.close judges codex 1\nsession.interrupt calls agentexec/codex 1\nsession.send judges codex 1\nsession.start judges orca 1\n"
	const src = `package node

import (
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
)

const agyAgent = "agy"

type row struct{ Agent, Title string }

type Node struct{ rows map[string]row }

func (n *Node) agent(id string) row { return n.rows[id] }

func (n *Node) handleMethod(method, id string) {
	if n.agent(id).Agent == agyAgent {
		return
	}
	if devicewire.IsSessionStart(method) {
		n.prepareSessionStart(id)
		n.startSession(id)
		return
	}
	switch method {
	case "session.items":
		if n.agent(id).Agent == "claude" { // another operation's
			return
		}
	case "session.a2a.wake": // starts too: what startSession holds counts once
		n.prepareSessionStart(id)
		n.startSession(id)
	case "session.send":
		n.send(id)
	case "session.close":
		n.closeSession(id)
		termhost.Open()
	}
	if method == "session.interrupt" && id != "" {
		codexask.Answer()
		n.stop(id)
	}
}

func (n *Node) start(host string) bool { return host == "orca" }

func (n *Node) prepareSessionStart(id string) {
	if n.agent(id).Agent == "codex-app" {
		n.settle(id)
	}
}

func (n *Node) settle(id string) {}

func (n *Node) startSession(id string) {
	n.start("orca")
}

func (n *Node) send(id string) {
	if a := n.agent(id); a.Agent == "codex" && a.Title != "claude's" {
		n.deliver(id)
	}
}

func (n *Node) deliver(id string) {}

func (n *Node) stop(id string) {}

func (n *Node) closeSession(id string) {
	switch n.agent(id).Agent {
	case "codex":
	}
}
`
	check := func(files map[string]any) []string {
		t.Helper()
		c, err := checkFiles(nodePackage, files, imp)
		if err != nil {
			t.Fatal(err)
		}
		sites, err := c.sessionOpSites(parts)
		if err != nil {
			t.Fatal(err)
		}
		return sessionOpProblems(sites, list)
	}
	if got := check(map[string]any{"node.go": src}); len(got) != 0 {
		t.Fatalf("the node as it is listed reports %q", got)
	}
	for _, c := range []struct {
		name, old, new string
		want           []string // what the one failure says, none when there is no failure
	}{
		{"a comparison in the operation's branch", "\t\tn.send(id)\n", "\t\tif n.agent(id).Agent == \"cursor\" {\n\t\t\treturn\n\t\t}\n\t\tn.send(id)\n",
			[]string{"session.send judges cursor: 1 of them", "agentexec.Sender", "handleMethod (node.go:"}},
		{"one more of a name that is listed", "n.deliver(id)\n", "_ = n.agent(id).Agent != \"codex\"\n",
			[]string{"session.send judges codex: 2 of them", "allows 1", "send (node.go:"}},
		{"a case in a function the branch calls", "\tcase \"codex\":\n", "\tcase \"codex\", \"pi\":\n", []string{"session.close judges pi: 1", "agentexec.Closer"}},
		{"a CLI nobody knows yet", "func (n *Node) stop(id string) {}", "func (n *Node) stop(id string) { _ = n.agent(id).Agent == \"newcomer\" }",
			[]string{"session.interrupt judges newcomer: 1", "agentexec.Interrupter"}},
		{"a call into a CLI's package from the branch", "\tn.start(\"orca\")\n", "\tn.start(\"orca\")\n\tcodexask.Answer()\n",
			[]string{"session.start calls agentexec/codex: 1", "agentexec.Starter"}},
		{"a comparison in a function startSession calls", "return host == \"orca\" }", "return host == \"orca\" || host == \"cursor\" }",
			[]string{"session.start judges cursor: 1", "agentexec.Starter", ": start (node.go:"}},
		{"a comparison in startSession", "\tn.start(\"orca\")\n", "\tn.start(\"orca\")\n\t_ = n.agent(id).Agent == \"cursor\"\n",
			[]string{"session.start judges cursor: 1", "agentexec.Starter", ": startSession (node.go:"}},
		{"a comparison beside the start's calls", "\tif devicewire.IsSessionStart(method) {\n", "\tif devicewire.IsSessionStart(method) {\n\t\t_ = n.agent(id).Agent == \"cursor\"\n",
			[]string{"session.start judges cursor: 1", ": handleMethod (node.go:"}},
		{"a comparison in a step before the start", "\t\tn.settle(id)\n", "\t\t_ = n.agent(id).Agent == \"cursor\"\n",
			[]string{"any judges cursor: 1", ": prepareSessionStart (node.go:"}},
		{"a terminal host", "\t\tn.closeSession(id)\n", "\t\tn.closeSession(id)\n\t\t_ = id == \"orca\"\n", []string{"session.close judges orca: 1", "agentexec.Closer"}},
		{"a branch every method passes", "\tswitch method {\n", "\tif n.agent(id).Agent == \"cursor\" {\n\t\treturn\n\t}\n\tswitch method {\n",
			[]string{"any judges cursor: 1", "agentexec's interface"}},
		{"a comparison gone", "return host == \"orca\"", "return host != \"\"", []string{"session.start judges orca: none any more", "delete its line"}},
		{"another operation's branch", "== \"claude\"", "== \"cursor\"", nil},
		{"not seen: two calls down", "func (n *Node) deliver(id string) {}", "func (n *Node) deliver(id string) { _ = n.agent(id).Agent == \"cursor\" }", nil},
		{"not seen: a call of a step", "func (n *Node) settle(id string) {}", "func (n *Node) settle(id string) { _ = n.agent(id).Agent == \"cursor\" }", nil},
		{"not seen: a map's key", "\t\tn.send(id)\n", "\t\tn.send(id)\n\t\t_ = map[string]bool{\"cursor\": true}[n.agent(id).Agent]\n", nil},
	} {
		got := check(map[string]any{"node.go": strings.ReplaceAll(src, c.old, c.new)})
		if c.want == nil {
			if len(got) != 0 {
				t.Errorf("%s: reports %q", c.name, got)
			}
			continue
		}
		if len(got) != 1 || slices.ContainsFunc(c.want, func(w string) bool { return !strings.Contains(got[0], w) }) {
			t.Errorf("%s: reports %q, want one problem with %q", c.name, got, c.want)
		}
	}

	// Every function, constant and receiver under another name, and the functions in another file.
	renamed := src
	for _, r := range [][2]string{{"closeSession(", "endSession("}, {"send(", "deliverTo("}, {"stop(", "halt("}, {"agyAgent", "agyName"},
		{"n *Node", "nd *Node"}, {"n.", "nd."}} {
		renamed = strings.ReplaceAll(renamed, r[0], r[1])
	}
	renamed = strings.ReplaceAll(renamed, "sessiond.", "session.") // the methods' names are the wire's
	at := strings.Index(renamed, "func (nd *Node) start(")
	if got := check(map[string]any{"node.go": renamed[:at], "session_ops.go": "package node\n\n" + renamed[at:]}); len(got) != 0 {
		t.Errorf("a rename and a move report %q", got)
	}

	for _, broken := range []string{"session.send judges codex\n", "session.send judges codex 0\n", "session.send judges codex 1\nany judges agy 1\n", "any judges agy 1\nany judges agy 1\n"} {
		if got := sessionOpProblems(nil, broken); !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, "want `<operation>") }) {
			t.Errorf("the list %q reports %q, want its format", broken, got)
		}
	}
	for _, gone := range []string{"handleMethod", "\"session.close\"", "startSession", "prepareSessionStart"} {
		c, err := checkFiles(nodePackage, map[string]any{"node.go": strings.ReplaceAll(src, gone, map[bool]string{true: "\"x\"", false: "other"}[gone[0] == '"'])}, imp)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.sessionOpSites(parts); err == nil {
			t.Errorf("without %s the check misses what it held and says nothing", gone)
		}
	}
}
