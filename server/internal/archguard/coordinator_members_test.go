package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The updater's state, its lock and its work belong to hub/updateprogram's coordinator (#42316). Many of its members are
// exported only because the Hub root's tests, which need a whole Hub, look at them. The root's own code may use the ones
// below: what starts, asks and stops the coordinator, and the hooks it is given when it is made. The state is never one.
var coordinatorMembers = []string{
	"CanHandoverIdle", "ConfirmedDevelopment", "Connect", "ExecuteControlled", "FinishControlledShutdown", "ForceRequested",
	"FreshRelease", "IsConfirmed", "LogSource", "NodesEnabled", "Offered", "PackageStore", "PublishedBuild", "RollbackDeps",
	"RoutesDeps", "SelectedBeta", "SetConfirmed", "Start",
	"EdgeConfirmed", "EdgeRefresh", "Exec", "FrontWait", "Handover",
}

// coordinatorUses lists the members of owner's coordinator and updateState that files use, as "<function> <member>", by
// their type and not by their spelling.
func coordinatorUses(owner *types.Package, info *types.Info, files []*ast.File) (uses []string, state []string, err error) {
	members := map[types.Object]bool{}
	for _, name := range []string{"coordinator", "updateState"} {
		obj := owner.Scope().Lookup(name)
		if obj == nil {
			return nil, nil, fmt.Errorf("%s has no type %s", owner.Path(), name)
		}
		named := obj.Type().(*types.Named)
		for f := range named.Underlying().(*types.Struct).Fields() {
			members[f] = true
			if name == "updateState" {
				state = append(state, f.Name())
			}
		}
		for m := range named.Methods() {
			members[m] = true
		}
	}
	found := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && members[info.Uses[id]] {
					found[relayAccessor(d)+" "+id.Name] = true
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found)), state, nil
}

// unlistedMembers are the uses of members that are not in listed.
func unlistedMembers(uses, listed []string) []string {
	return slices.DeleteFunc(slices.Clone(uses), func(use string) bool {
		return slices.Contains(listed, use[strings.LastIndex(use, " ")+1:])
	})
}

func TestHubRootUsesListedCoordinatorMembers(t *testing.T) {
	path, owner := serverModule+"/internal/hub", serverModule+"/internal/hub/updateprogram"
	listed, err := listPackages(serverDir, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	root := listed[path]
	imports := maps.Clone(listed)
	delete(imports, path)
	// The hub root is parsed and checked below; its dependencies only need types.
	imp, err := sourceTypes.load(imports, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	all, err := filepath.Glob(filepath.Join(root.Dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, file := range all {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(root.GoFiles, filepath.Base(file)) {
			files = append(files, f)
			continue
		}
		// Another build's file has no types here, so it may not reach the updater at all.
		ast.Inspect(f, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "upd" {
				t.Errorf("%s reaches the updater in another build", fset.Position(s.Pos()))
			}
			return true
		})
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{Importer: imp, GoVersion: "go" + root.Module.GoVersion}).Check(path, fset, files, info)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(pkg.Imports(), func(p *types.Package) bool { return p.Path() == owner })
	if at < 0 {
		t.Fatalf("%s does not import %s", path, owner)
	}
	uses, state, err := coordinatorUses(pkg.Imports()[at], info, files)
	if err != nil {
		t.Fatal(err)
	}
	for _, use := range unlistedMembers(uses, coordinatorMembers) {
		t.Error(guardDiagnostic(t.Name(), "the Hub root's own code uses a coordinator member that is not listed: "+use, "make it an operation of server/internal/hub/updateprogram; the state and its lock stay there"))
	}
	for _, name := range coordinatorMembers {
		if slices.Contains(state, name) {
			t.Errorf("%s is the coordinator's state and may not be listed", name)
		}
		if !slices.ContainsFunc(uses, func(use string) bool { return strings.HasSuffix(use, " "+name) }) {
			t.Errorf("%s is listed and not used, take it off", name)
		}
	}
}

func TestUnlistedCoordinatorMembersAreFound(t *testing.T) {
	const hub = `package hub
type lock struct{}
func (*lock) Lock() {}
type updateState struct { Mu lock; Running bool }
type coordinator struct { updateState; Exec func() }
func (*coordinator) Start() {}
func (*updateState) Offered() int { return 0 }
type Coordinator = coordinator
type updater struct { Coordinator }
type other struct { Mu lock; Running bool }
type Hub struct { upd *updater; other other }
`
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"listed", `func (h *Hub) f() { h.upd.Exec = nil; h.upd.Start(); _ = h.upd.Offered() }`, nil},
		{"the lock", `func (h *Hub) f() { h.upd.Mu.Lock() }`, []string{"(*Hub).f Mu"}},
		{"a state field through a local", `func f(h *Hub) { c := &h.upd.Coordinator; c.Running = true }`, []string{"f Running"}},
		{"another type's field", `func f(h *Hub) { h.other.Mu.Lock(); h.other.Running = true }`, nil},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "planted.go", hub+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		pkg, err := new(types.Config).Check("hub", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		uses, _, err := coordinatorUses(pkg, info, []*ast.File{f})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := unlistedMembers(uses, []string{"Exec", "Start", "Offered"}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %q, want %q", tc.name, got, tc.want)
		}
	}
}
