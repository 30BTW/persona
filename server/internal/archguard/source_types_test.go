package archguard

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// The guards that need types (domain_typed_test.go, domain_cases_test.go) get them here, from source: go list names the
// packages and go/types checks them, the standard library only. Nothing is compiled. go list -export gives the same
// types, but has Go generate the code of every package on the way: about half of the time this package took.

// repoModules is what the import paths of this repository's own Go modules begin with. The function bodies of those the
// guards load are checked as well, so one that does not compile fails here; those of the packages they use are left out.
const repoModules = "github.com/nwverse/persona/"

// listedPkg is what go list says of a package.
type listedPkg struct {
	ImportPath, Dir  string
	GoFiles, Imports []string
	ImportMap        map[string]string
	Module           *struct{ GoVersion string }
}

// listPackages is go list -deps over pkgs, from dir: every package they reach. Without cgo, a package's Go files are all
// there is to it.
func listPackages(dir string, pkgs []string) (map[string]listedPkg, error) {
	cmd := exec.Command("go", append([]string{"list", "-deps", "-json=ImportPath,Dir,GoFiles,Imports,ImportMap,Module"}, pkgs...)...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %v: %s", err, stderr.String())
	}
	listed := map[string]listedPkg{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var p listedPkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		listed[p.ImportPath] = p
	}
	return listed, nil
}

// sourceTypes are the packages this process has type-checked so far. The type-only map keeps stable package
// objects for callers that do not read syntax. A separate map holds complete syntax checks for dependency
// closures, so upgrading one package never mixes two generations of the same package in one importer.
var sourceTypes = sourceLoader{}

type sourceLoader struct {
	mu         sync.Mutex
	fset       *token.FileSet
	pkgs       map[string]*sourcePkg
	syntaxPkgs map[string]*sourcePkg
}

type sourcePkg struct {
	done  chan struct{} // closed once types or err is set
	types *types.Package
	err   error
	// The syntax of one of this repository's own packages and what go/types says of it, for the rules that read code
	// (typedCheck); nil when load was told to leave them out.
	files []*ast.File
	info  *types.Info
}

// errImportsBroken is the error of a package that is fine itself, as far as anybody can tell.
var errImportsBroken = errors.New("it imports a package that does not type-check")

// load type-checks the listed packages and returns an importer of them. It fails, naming the packages, when any of them
// does not type-check: a guard must not judge by half the types.
//
// It keeps the syntax of this repository's packages too, of all of them when judged is nil. Those of the whole server
// take gigabytes, so the one caller that loads it (TestDomainTyped) names in judged the packages it reads. Syntax is
// checked in its own generation and includes the requested packages' repository dependency closure; callers that do
// not request syntax keep using the stable type-only generation.
func (l *sourceLoader) load(listed map[string]listedPkg, judged map[string]bool) (sourceImporter, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fset == nil {
		l.fset = token.NewFileSet()
	}
	base := maps.Clone(l.pkgs)
	if base == nil {
		base = map[string]*sourcePkg{"unsafe": {done: make(chan struct{}), types: types.Unsafe}}
		close(base["unsafe"].done)
	}
	syntaxPkgs := maps.Clone(l.syntaxPkgs)
	if syntaxPkgs == nil {
		syntaxPkgs = map[string]*sourcePkg{}
	}

	var basePending []string
	for path := range listed {
		if base[path] == nil {
			base[path] = &sourcePkg{done: make(chan struct{})}
			basePending = append(basePending, path)
		}
	}

	wanted := map[string]bool{}
	for path := range listed {
		if wantsSyntax(path, judged) {
			wanted[path] = true
		}
	}
	syntaxClosure := syntaxDependencyClosure(listed, wanted)
	var syntaxPending []string
	for path := range syntaxClosure {
		if syntaxPkgs[path] == nil {
			syntaxPkgs[path] = &sourcePkg{done: make(chan struct{})}
			syntaxPending = append(syntaxPending, path)
		}
	}

	slots := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	for _, path := range basePending {
		wg.Go(func() {
			p, imp := base[path], sourceImporter{pkgs: base, renamed: listed[path].ImportMap}
			defer close(p.done)
			for _, name := range listed[path].Imports {
				if dep := imp.find(name); dep != nil {
					<-dep.done
					if dep.err != nil {
						p.err = errImportsBroken
						return
					}
				}
			}
			slots <- struct{}{}
			defer func() { <-slots }()
			p.types, p.files, p.err = checkSource(l.fset, listed[path], imp, nil)
			p.files = nil
		})
	}
	for _, path := range syntaxPending {
		wg.Go(func() {
			p, imp := syntaxPkgs[path], sourceImporter{
				pkgs:     syntaxPkgs,
				fallback: base,
				renamed:  listed[path].ImportMap,
			}
			defer close(p.done)
			for _, name := range listed[path].Imports {
				if dep := imp.find(name); dep != nil {
					<-dep.done
					if dep.err != nil {
						p.err = errImportsBroken
						return
					}
				}
			}
			slots <- struct{}{}
			defer func() { <-slots }()
			p.info = newTypesInfo()
			p.types, p.files, p.err = checkSource(l.fset, listed[path], imp, p.info)
		})
	}
	wg.Wait()

	l.pkgs = base
	if len(wanted) > 0 {
		l.syntaxPkgs = syntaxPkgs
	}

	view := base
	if len(wanted) > 0 {
		view = maps.Clone(base)
		for path := range syntaxClosure {
			view[path] = syntaxPkgs[path]
		}
	}
	var broken []error
	importers := 0
	for _, path := range slices.Sorted(maps.Keys(listed)) {
		if err := view[path].err; errors.Is(err, errImportsBroken) {
			importers++
		} else if err != nil {
			broken = append(broken, fmt.Errorf("%s does not type-check: %w", path, err))
		}
	}
	if len(broken) > 0 {
		return sourceImporter{}, fmt.Errorf("%w\n(%d packages import them)", errors.Join(broken...), importers)
	}
	return sourceImporter{pkgs: view}, nil
}

// syntaxDependencyClosure returns the repository packages reached from the packages whose syntax was requested.
func syntaxDependencyClosure(listed map[string]listedPkg, wanted map[string]bool) map[string]bool {
	closure := map[string]bool{}
	var walk func(string)
	walk = func(path string) {
		if closure[path] || !strings.HasPrefix(path, repoModules) {
			return
		}
		p, ok := listed[path]
		if !ok {
			return
		}
		closure[path] = true
		for _, name := range p.Imports {
			if to, ok := p.ImportMap[name]; ok {
				name = to
			}
			walk(name)
		}
	}
	for path := range wanted {
		walk(path)
	}
	return closure
}

// wantsSyntax reports whether the current request keeps the parsed syntax of a repository package.
func wantsSyntax(path string, judged map[string]bool) bool {
	return strings.HasPrefix(path, repoModules) && (judged == nil || judged[path])
}

// newTypesInfo is what the typed rules read of a package's code.
func newTypesInfo() *types.Info {
	return &types.Info{
		Types:     map[ast.Expr]types.TypeAndValue{},
		Defs:      map[*ast.Ident]types.Object{},
		Uses:      map[*ast.Ident]types.Object{},
		Instances: map[*ast.Ident]types.Instance{},
	}
}

// checkSource type-checks one package, filling info unless it is nil, and returns its syntax as well. Its error holds
// everything found wrong.
func checkSource(fset *token.FileSet, p listedPkg, imp types.Importer, info *types.Info) (*types.Package, []*ast.File, error) {
	var files []*ast.File
	var wrong []error
	for _, name := range p.GoFiles {
		f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			wrong = append(wrong, err)
			continue
		}
		files = append(files, f)
	}
	conf := types.Config{
		Importer:         imp,
		IgnoreFuncBodies: info == nil && !strings.HasPrefix(p.ImportPath, repoModules),
		Sizes:            types.SizesFor("gc", runtime.GOARCH),
		Error:            func(err error) { wrong = append(wrong, err) },
	}
	if p.Module != nil && p.Module.GoVersion != "" {
		conf.GoVersion = "go" + p.Module.GoVersion
	}
	pkg, err := conf.Check(p.ImportPath, fset, files, info)
	if err != nil && len(wrong) == 0 {
		wrong = append(wrong, err)
	}
	return pkg, files, errors.Join(wrong...)
}

// sourceImporter imports what a sourceLoader has loaded. renamed is go list's ImportMap of the importing package.
type sourceImporter struct {
	pkgs     map[string]*sourcePkg
	fallback map[string]*sourcePkg
	renamed  map[string]string
}

func (i sourceImporter) find(path string) *sourcePkg {
	if to, ok := i.renamed[path]; ok {
		path = to
	}
	if p := i.pkgs[path]; p != nil {
		return p
	}
	return i.fallback[path]
}

func (i sourceImporter) Import(path string) (*types.Package, error) {
	p := i.find(path)
	if p == nil || p.types == nil || p.err != nil {
		return nil, fmt.Errorf("no types for %s", path)
	}
	return p.types, nil
}

// TestSourceTypesRefuseWhatDoesNotCompile plants what the compiler refuses: load must fail and name it, each time it is
// asked, and hand out no types.
func TestSourceTypesRefuseWhatDoesNotCompile(t *testing.T) {
	const own, other = repoModules + "planted", "example.com/planted"
	plant := func(path, src string, imports ...string) listedPkg {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "p.go"), []byte("package p\n"+src), 0o644); err != nil {
			t.Fatal(err)
		}
		return listedPkg{ImportPath: path, Dir: dir, GoFiles: []string{"p.go"}, Imports: imports}
	}
	for _, c := range []struct {
		name string
		pkgs []listedPkg
		want string // in the error; "" when it loads
	}{
		{"nothing wrong", []listedPkg{plant(own, "func F() int { return 1 }")}, ""},
		{"a name missing in a body", []listedPkg{plant(own, "func F() int { return missing }")}, "undefined: missing"},
		{"a variable unused in a body", []listedPkg{plant(own, "func F() { x := 1 }")}, "declared and not used: x"},
		{"a type missing in a declaration", []listedPkg{plant(own, "type T struct{ F missing }")}, "undefined: missing"},
		{"a file that does not parse", []listedPkg{plant(own, "func {")}, "p.go:2:"},
		{"a file that is not there", []listedPkg{{ImportPath: own, Dir: t.TempDir(), GoFiles: []string{"p.go"}}}, "p.go: "},
		{"an import go list did not name", []listedPkg{plant(own, "import \"example.com/none\"\nvar _ = none.X", "example.com/none")}, "no types for example.com/none"},
		{"a package that another imports", []listedPkg{plant(own, "var V missing"),
			plant(own+"/user", "import p \""+own+"\"\nvar _ = p.V", own)}, own + " does not type-check"},
		{"a declaration of another module", []listedPkg{plant(other, "var V missing")}, "undefined: missing"},
		{"a body of another module, which nobody here changes", []listedPkg{plant(other, "func F() int { return missing }")}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			listed := map[string]listedPkg{}
			for _, p := range c.pkgs {
				listed[p.ImportPath] = p
			}
			var l sourceLoader
			for range 2 {
				imp, err := l.load(listed, nil)
				if c.want == "" {
					if err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err == nil || !strings.Contains(err.Error(), c.want) || imp.pkgs != nil {
					t.Fatalf("load = %v, %v; want an error with %q and no types", imp, err, c.want)
				}
			}
		})
	}
}
