package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The relay's saved state and its lock are moving to assistant/conversation/relay one operation at a time (#43445). Until
// they are there, testdata/relay_access.txt lists each function of the assistant root package that touches them, with the
// fields it touches, the step that takes it away and why it is still there. The list is exact, and the accesses on it only
// get fewer: a new writer of the relay's state is an operation in that package.
//
// An access is a use of a field of relayState or relayBook as the type checker sees it, never a spelling: the code nearly
// always goes through a local (b := &s.relays, b, r := &s.supervise, &s.relays), a parameter (rs *relayState) or a
// closure's variable, and a search for s.relays finds a tenth of it.
//
// RELAY_ACCESS_UPDATE=1 takes the accesses that are gone off the list. It adds none.
const (
	relayAccessList   = "relay_access.txt"
	relayAccessUpdate = "RELAY_ACCESS_UPDATE"
	relayAccessWhy    = "the relay's queue, its lock and what is saved with them get one owner, and a write from anywhere else is one it cannot order or undo"
)

var relayStateTypes = []string{"relayBook", "relayState"}

// structAccesses lists the uses in files of the fields of the package's structs called names, "<function> <field>" once
// each, sorted.
func structAccesses(pkg *types.Package, info *types.Info, files []*ast.File, names ...string) ([]string, error) {
	fields := map[types.Object]bool{}
	for _, name := range names {
		obj := pkg.Scope().Lookup(name)
		if obj == nil {
			return nil, fmt.Errorf("%s has no type %s: when it has moved, point this check at it", pkg.Path(), name)
		}
		s, ok := obj.Type().Underlying().(*types.Struct)
		if !ok {
			return nil, fmt.Errorf("%s is no struct any more", name)
		}
		for f := range s.Fields() {
			fields[f] = true
		}
	}
	found := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && fields[info.Uses[id]] {
					found[relayAccessor(d)+" "+id.Name] = true
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// relayAccessor names a declaration: a method with its receiver's type, or the first name a var declares.
func relayAccessor(d ast.Decl) string {
	switch d := d.(type) {
	case *ast.FuncDecl:
		if d.Recv == nil {
			return d.Name.Name
		}
		return "(" + types.ExprString(d.Recv.List[0].Type) + ")." + d.Name.Name
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			if v, ok := spec.(*ast.ValueSpec); ok {
				return "var " + v.Names[0].Name
			}
		}
	}
	return "a declaration"
}

// parseAccessList reads testdata/<name>, "<function>: <field> <field> ..." per line, as structAccesses gives it.
func parseAccessList(name, text string) (listed []string, problems []string) {
	for n, line := range strings.Split(text, "\n") {
		if line = listLine(line); line == "" {
			continue
		}
		function, fields, ok := strings.Cut(line, ": ")
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"<function>: <field> ...\"", name, n+1))
			continue
		}
		for field := range strings.FieldsSeq(fields) {
			listed = append(listed, function+" "+field)
		}
	}
	slices.Sort(listed)
	return listed, problems
}

// judgeAccessList holds the accesses of what there are to testdata/<name>, and that list to the one at the merge base (nil
// without one).
func judgeAccessList(name, what string, now, listed, base []string) (failures []string) {
	for _, access := range now {
		if _, ok := slices.BinarySearch(listed, access); !ok {
			failures = append(failures, "touches "+what+" and is not listed: "+access)
		}
	}
	for _, access := range listed {
		if _, ok := slices.BinarySearch(now, access); !ok {
			failures = append(failures, "is listed and touches it no more, take it off: "+access)
		}
	}
	if base != nil && len(listed) > len(base) {
		failures = append(failures, fmt.Sprintf("testdata/%s lists %d accesses, %d at the merge base: they only get fewer", name, len(listed), len(base)))
	}
	return failures
}

func TestRelayStateAccess(t *testing.T) {
	path := serverModule + "/" + assistantRootPkg
	root := checkedServerPackage(path)
	if root.err != nil {
		t.Fatal(root.err)
	}
	// Another build's file has no types here, so it may not name the state at all.
	for _, f := range root.other {
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && (id.Name == "relays" || slices.Contains(relayStateTypes, id.Name)) {
				t.Errorf("%s touches the relay's state in another build", root.dir.fset.Position(id.Pos()))
			}
			return true
		})
	}
	now, err := structAccesses(root.pkg, root.info, root.active, relayStateTypes...)
	if err != nil {
		t.Fatal(err)
	}
	if len(now) == 0 {
		t.Fatal("found no access at all")
	}
	text := readTestdata(t, relayAccessList)
	allowed, problems := parseAccessList(relayAccessList, text)
	if os.Getenv(relayAccessUpdate) != "" && len(problems) == 0 {
		text = pruneAccessList(text, now)
		if err := os.WriteFile(filepath.Join("testdata", relayAccessList), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		allowed, _ = parseAccessList(relayAccessList, text)
	}
	problems = append(problems, accessesWithoutStep(relayAccessList, text)...)
	var base []string
	if text, ok := testdataAtBase(t, domainMergeBase(t), relayAccessList); ok {
		base, _ = parseAccessList(relayAccessList, text)
	}
	for _, failure := range slices.Concat(problems, judgeAccessList(relayAccessList, "the relay's state", now, allowed, base)) {
		t.Error(guardDiagnostic(t.Name(), failure+". WHY "+relayAccessWhy, "make it an operation of server/internal/assistant/conversation/relay"))
	}
	t.Logf("%d functions touch the relay's state, %d accesses", strings.Count(formatRelayAccess(now), "\n"), len(now))
}

// pruneAccessList takes the accesses that are not in now off the list in text and leaves its comments as they are.
func pruneAccessList(text string, now []string) string {
	var kept []string
	for line := range strings.SplitSeq(text, "\n") {
		function, fields, ok := strings.Cut(listLine(line), ": ")
		if !ok {
			kept = append(kept, line)
			continue
		}
		left := slices.DeleteFunc(strings.Fields(fields), func(field string) bool { return !slices.Contains(now, function+" "+field) })
		if len(left) == 0 {
			continue
		}
		line, why, commented := strings.Cut(line, " # ")
		line = function + ": " + strings.Join(left, " ")
		if commented {
			line += " # " + why
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// accessesWithoutStep names the functions of the list in text that do not say "# <step>: <why>", with a step the head of the
// list explains ("#   <step>: ...").
func accessesWithoutStep(name, text string) (problems []string) {
	steps := map[string]bool{}
	for n, line := range strings.Split(text, "\n") {
		if step, ok := strings.CutPrefix(line, "#   "); ok {
			step, _, _ = strings.Cut(step, ":")
			steps[step] = true
			continue
		}
		if listLine(line) == "" {
			continue
		}
		_, comment, _ := strings.Cut(line, " # ")
		if step, why, _ := strings.Cut(comment, ": "); !steps[step] || why == "" {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"# <step>: <why>\" with a step the head of the list explains", name, n+1))
		}
	}
	return problems
}

// formatRelayAccess writes accesses as the list has them, a line for each function.
func formatRelayAccess(accesses []string) string {
	var b strings.Builder
	last := ""
	for _, access := range accesses {
		at := strings.LastIndex(access, " ")
		if function := access[:at]; function != last {
			if last != "" {
				b.WriteString("\n")
			}
			b.WriteString(function + ":")
			last = function
		}
		b.WriteString(access[at:])
	}
	return b.String() + "\n"
}

func TestRelayAccessesAreFound(t *testing.T) {
	const state = `package assistant
type lock struct{}
func (*lock) Lock() {}
type relayState struct { DeploymentFailures, Queue map[string]int }
type relayBook struct { mu lock; st relayState; draining map[string]bool }
func (b *relayBook) clock() int { return 0 }
type other struct { mu lock; Queue map[string]int; st struct{ Queue int } }
type Service struct { relays relayBook; supervise other }
`
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"the field itself", `func f(s *Service) { s.relays.mu.Lock() }`, []string{"f mu"}},
		{"a local for the book", `func (s *Service) f() { b := &s.relays; b.st.DeploymentFailures = nil }`, []string{"(*Service).f DeploymentFailures", "(*Service).f st"}},
		{"two locals at once", `func f(s *Service) { b, r := &s.supervise, &s.relays; b.mu.Lock(); _ = r.draining }`, []string{"f draining"}},
		{"a local for the state", `func f(s *Service) { st := &s.relays.st; delete(st.Queue, "") }`, []string{"f Queue", "f st"}},
		{"a copy", `func f(s *Service) { next := s.relays.st; next.Queue = nil }`, []string{"f Queue", "f st"}},
		{"a parameter", `func f(rs *relayState) { rs.Queue["a"] = 1 }`, []string{"f Queue"}},
		{"a closure's variable", `func f(s *Service) { b := &s.relays; func() { b.mu.Lock() }() }`, []string{"f mu"}},
		{"another function's result", `func g(s *Service) *relayBook { return &s.relays }
func f(s *Service) { g(s).mu.Lock() }`, []string{"f mu"}},
		{"a literal", `func f() any { return relayState{Queue: nil} }`, []string{"f Queue"}},
		{"another name for the type", `type again = relayState
type shape relayState
func f(a again, b shape) { a.Queue, b.DeploymentFailures = nil, nil }`, []string{"f DeploymentFailures", "f Queue"}},
		{"a package variable", `var kept = func(b *relayBook) { b.mu.Lock() }`, []string{"var kept mu"}},
		{"the book's own methods", `func f(s *Service) int { return s.relays.clock() }`, nil},
		{"other types with the same names", `func f(s *Service) { b := &s.supervise; b.mu.Lock(); b.Queue = nil; b.st.Queue++ }`, nil},
		{"words", `func f() string { return "s.relays.mu" } // s.relays.st.Queue`, nil},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "planted.go", state+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		pkg, err := new(types.Config).Check("assistant", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got, err := structAccesses(pkg, info, []*ast.File{f}, relayStateTypes...); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestRelayAccessListOnlyShrinks(t *testing.T) {
	list := func(text string) []string {
		listed, problems := parseAccessList(relayAccessList, text)
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return listed
	}
	base := list("f: Queue mu # why\n\n# a comment\ng: mu")
	if text := formatRelayAccess(base); !slices.Equal(list(text), base) {
		t.Fatalf("written and read again: %q", text)
	}
	for _, tc := range []struct {
		name        string
		now, listed string
		failures    int
	}{
		{"as listed", "f: Queue mu\ng: mu", "f: Queue mu\ng: mu", 0},
		{"one gone", "g: mu", "g: mu", 0},
		{"one gone, still listed", "g: mu", "f: Queue mu\ng: mu", 2},
		{"another function", "f: Queue mu\ng: mu\nh: mu", "f: Queue mu\ng: mu", 1},
		{"another field of a listed function", "f: DeploymentFailures Queue mu\ng: mu", "f: Queue mu\ng: mu", 1},
		{"a longer list", "f: Queue mu\ng: mu\nh: mu", "f: Queue mu\ng: mu\nh: mu", 1},
	} {
		if got := judgeAccessList(relayAccessList, "the relay's state", list(tc.now), list(tc.listed), base); len(got) != tc.failures {
			t.Errorf("%s: %q, want %d failures", tc.name, got, tc.failures)
		}
	}
	if _, problems := parseAccessList(relayAccessList, "f Queue"); len(problems) != 1 {
		t.Errorf("problems = %q", problems)
	}
	const steps = "# Head\n#   state: goes last\n\nf: Queue mu # state: saves\ng: mu # state: loads\n"
	if got, want := pruneAccessList(steps, []string{"f mu"}), "# Head\n#   state: goes last\n\nf: mu # state: saves\n"; got != want {
		t.Errorf("pruned: %q, want %q", got, want)
	}
	if problems := accessesWithoutStep(relayAccessList, steps); len(problems) > 0 {
		t.Errorf("problems = %q", problems)
	}
	if problems := accessesWithoutStep(relayAccessList, steps+"h: mu\ni: mu # state\nj: mu # later: loads\n"); len(problems) != 3 {
		t.Errorf("problems = %q, want one for each of h, i and j", problems)
	}
}
