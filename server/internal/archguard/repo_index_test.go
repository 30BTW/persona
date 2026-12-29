package archguard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// repoListOnce is the one `go list -deps` result the guards share for the server tree. It lists every package in the
// server module (./..., which skips the nested extension modules and testdata) together with the contracts and
// libraries testdata names, with the import metadata the type guards read. No build tag is passed: the guards judge
// the source the same way whatever tag the test binary was built with (the CI core-only run compiles its tests with
// a tag, but its guard scans stay tag-free), and CGO is off so the selected files are the same on every machine. A
// guard that needs another root set filters this map; it never runs a second go list for the same tree. Out-of-tree
// roots (a planted module in a temporary directory) use listPackages' own command instead, keyed by their directory,
// so they can never read the shared tree.
var repoListOnce = sync.OnceValues(func() (map[string]listedPkg, error) {
	args := []string{"list", "-deps", "-json=ImportPath,Standard,Dir,GoFiles,Imports,ImportMap,Module", "./..."}
	for _, name := range []string{"contracts.txt", "libraries.txt"} {
		text, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			return nil, err
		}
		for _, p := range listLines(string(text)) {
			args = append(args, importPath(p))
		}
	}
	var stderr bytes.Buffer
	cmd := exec.Command("go", args...)
	cmd.Dir = serverDir
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, stderr.String())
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
})

// listedClosure is the package closure of patterns (exact import paths or an import path prefix ending in /...), read
// from the shared repo list. A pattern the list does not name fails: a guard must not pass because it looked at nothing.
func listedClosure(patterns []string) (map[string]listedPkg, error) {
	all, err := repoListOnce()
	if err != nil {
		return nil, err
	}
	out := map[string]listedPkg{}
	var add func(path string)
	add = func(path string) {
		if _, seen := out[path]; seen {
			return
		}
		p, ok := all[path]
		if !ok {
			return
		}
		out[path] = p
		for _, imp := range p.Imports {
			if to, ok := p.ImportMap[imp]; ok {
				imp = to
			}
			add(imp)
		}
	}
	for _, pattern := range patterns {
		var roots []string
		if strings.HasSuffix(pattern, "/...") {
			prefix := strings.TrimSuffix(pattern, "/...")
			for path := range all {
				if path == prefix || strings.HasPrefix(path, prefix+"/") {
					roots = append(roots, path)
				}
			}
			slices.Sort(roots)
		} else if _, ok := all[pattern]; ok {
			roots = []string{pattern}
		}
		if len(roots) == 0 {
			return nil, fmt.Errorf("go list names no package %s", pattern)
		}
		for _, root := range roots {
			add(root)
		}
	}
	return out, nil
}

// sharedDir is the production (non-_test.go) files of one directory, parsed once with the full comment-aware mode.
// Every guard that reads the same directory shares the map and its file set; the ASTs are read-only. Test files are a
// different scope and would be a separate key if a guard ever needs them.
type sharedDir struct {
	dir   string
	fset  *token.FileSet
	order []string // basenames in walk order
	files map[string]*ast.File
	err   error
}

type sharedDirEntry struct {
	once sync.Once
	dir  *sharedDir
}

var sharedDirCache sync.Map // key: absolute directory

// productionDir parses the production Go files of dir once. The directory is expected to exist; a missing or
// unreadable directory is stored as an error and reported by the caller.
func productionDir(dir string) *sharedDir {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	entry, _ := sharedDirCache.LoadOrStore(abs, &sharedDirEntry{})
	e := entry.(*sharedDirEntry)
	e.once.Do(func() {
		d := &sharedDir{dir: abs, fset: token.NewFileSet(), files: map[string]*ast.File{}}
		paths, err := filepath.Glob(filepath.Join(abs, "*.go"))
		if err != nil {
			d.err = err
			e.dir = d
			return
		}
		for _, path := range paths {
			if strings.HasSuffix(path, "_test.go") {
				continue
			}
			src, err := os.ReadFile(path)
			if err != nil {
				d.err = err
				e.dir = d
				return
			}
			f, err := parser.ParseFile(d.fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				d.err = err
				e.dir = d
				return
			}
			name := filepath.Base(path)
			d.files[name] = f
			d.order = append(d.order, name)
		}
		e.dir = d
	})
	return e.dir
}

// checkedRootPackage is a package directory the guards type-check as the root itself: the files go list selects are
// checked once with the shared dependency types, and the other production files (excluded by build constraints or
// GOOS) stay parsed for the textual "another build" checks.
type checkedRootPackage struct {
	listed listedPkg
	dir    *sharedDir
	info   *types.Info
	pkg    *types.Package
	active []*ast.File // the files go list selects, in directory order
	other  []*ast.File // production files go list does not select
	err    error
}

type checkedRootEntry struct {
	once sync.Once
	pkg  *checkedRootPackage
}

var checkedRootCache sync.Map // key: import path

// checkedServerPackage reads one root package from the shared go list and type-checks it once per test binary. The
// dependency packages come from the shared sourceTypes cache, so guards that need the same root (the assistant root
// feeds the relay and todo-lock guards) share its syntax, info and types.
func checkedServerPackage(path string) *checkedRootPackage {
	entry, _ := checkedRootCache.LoadOrStore(path, &checkedRootEntry{})
	e := entry.(*checkedRootEntry)
	e.once.Do(func() {
		root := &checkedRootPackage{}
		all, err := repoListOnce()
		if err != nil {
			root.err = err
			e.pkg = root
			return
		}
		listed, ok := all[path]
		if !ok {
			root.err = fmt.Errorf("go list names no package %s", path)
			e.pkg = root
			return
		}
		root.listed = listed
		root.dir = productionDir(listed.Dir)
		if root.dir.err != nil {
			root.err = root.dir.err
			e.pkg = root
			return
		}
		selected := map[string]bool{}
		for _, name := range listed.GoFiles {
			selected[name] = true
		}
		for _, name := range root.dir.order {
			f := root.dir.files[name]
			if selected[name] {
				root.active = append(root.active, f)
			} else {
				root.other = append(root.other, f)
			}
		}
		deps, err := listedClosure([]string{path})
		if err != nil {
			root.err = err
			e.pkg = root
			return
		}
		delete(deps, path)
		imp, err := sourceTypes.load(deps, map[string]bool{})
		if err != nil {
			root.err = err
			e.pkg = root
			return
		}
		root.info = &types.Info{Uses: map[*ast.Ident]types.Object{}}
		conf := types.Config{Importer: imp, GoVersion: "go" + listed.Module.GoVersion}
		root.pkg, root.err = conf.Check(path, root.dir.fset, root.active, root.info)
		e.pkg = root
	})
	return e.pkg
}
