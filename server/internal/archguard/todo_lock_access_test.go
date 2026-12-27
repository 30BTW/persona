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

// The assistant root package's Service holds its todos in a todoBook, and todoBook.mu (a sync.RWMutex) orders every
// in-memory read of the todo map against the store writes that put rows back (todos.go). Direct uses of that one lock
// have spread to roughly a hundred and fifty files and nothing watches them. This guard stops the growth:
// testdata/todo_lock_access.txt lists, by function, every declaration in the assistant root package that names
// todoBook.mu as the type checker resolves it. The list is exact and only gets shorter. This step adds no owner and
// moves no code; shrinking the list is the later work of folding each direct lock into a todoBook/todo-owner operation.
//
// An access is the field object todoBook.mu itself, never a spelling. The code reaches it through s.todos.mu, a local
// (b := &s.todos; b.mu.Lock()), a parameter (func f(b *todoBook)), a todoBook method's receiver (func (b *todoBook) ...),
// a closure, a helper's result (book(s).mu), a promoted field of a struct that embeds todoBook, an alias
// (type again = todoBook) or a defined type (type shape todoBook), and through &s.todos.mu passed to a function that
// locks it (records.States). All of those resolve the selector's Sel to the same *types.Var, so the object comparison
// sees them. A search for the text ".todos.mu" misses the local/parameter/receiver forms.
//
// What this does NOT see, stated rather than hidden:
//   - reflection (reflect.Value.FieldByName("mu")) or unsafe pointer arithmetic on the field: no field object is named;
//   - uses of the lock after the pointer has crossed into a subpackage: the root site that takes &s.todos.mu is listed,
//     but the subpackage's own locking is outside the assistant root package this guard scans;
//   - _test.go files, which take the lock as test setup rather than product behavior (the relay guard excludes them too).
//
// TODO_LOCK_ACCESS_UPDATE=1 removes the accesses that are gone from the list. It never adds one: a new locker is a new
// operation to fold away, not a line to bless.
const (
	todoLockList   = "todo_lock_access.txt"
	todoLockUpdate = "TODO_LOCK_ACCESS_UPDATE"
	todoLockWhy    = "todoBook.mu is the one lock that orders the in-memory todo book against its store writes; every direct locker is a site the eventual todo owner must be able to order, and the list only shrinks"
)

// todoLockField resolves the single mu field of the root package's todoBook type. It identifies the field object, not
// its lock methods, so a rename or a change of lock type here is a deliberate guard update rather than a silent miss.
func todoLockField(pkg *types.Package) (*types.Var, error) {
	obj := pkg.Scope().Lookup("todoBook")
	if obj == nil {
		return nil, fmt.Errorf("%s has no type todoBook: when the book has moved, point this guard at its new owner", pkg.Path())
	}
	s, ok := obj.Type().Underlying().(*types.Struct)
	if !ok {
		return nil, fmt.Errorf("%s todoBook is no struct any more", pkg.Path())
	}
	for i := 0; i < s.NumFields(); i++ {
		if f := s.Field(i); f.Name() == "mu" {
			return f, nil
		}
	}
	return nil, fmt.Errorf("%s todoBook has no field mu", pkg.Path())
}

// todoLockAccesses lists the functions that name todoBook.mu, "<function> mu" once each, sorted.
func todoLockAccesses(pkg *types.Package, info *types.Info, files []*ast.File) ([]string, error) {
	field, err := todoLockField(pkg)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			ast.Inspect(d, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && info.Uses[id] == field {
					found[relayAccessor(d)+" mu"] = true
				}
				return true
			})
		}
	}
	return slices.Sorted(maps.Keys(found)), nil
}

// parseTodoLockAccess reads a list, "<function>: mu" per line, as todoLockAccesses gives it.
func parseTodoLockAccess(text string) (listed []string, problems []string) {
	for n, line := range strings.Split(text, "\n") {
		if line = listLine(line); line == "" {
			continue
		}
		function, fields, ok := strings.Cut(line, ": ")
		if !ok {
			problems = append(problems, fmt.Sprintf("testdata/%s:%d: want \"<function>: mu\"", todoLockList, n+1))
			continue
		}
		for field := range strings.FieldsSeq(fields) {
			listed = append(listed, function+" "+field)
		}
	}
	slices.Sort(listed)
	return listed, problems
}

// todoLockGrowth is the listed accesses absent from the merge-base list: the entries the list added.
func todoLockGrowth(listed, base []string) []string {
	var added []string
	for _, access := range listed {
		if _, ok := slices.BinarySearch(base, access); !ok {
			added = append(added, access)
		}
	}
	return added
}

// judgeTodoLockAccess holds the accesses there are to the list, and the list to the one at the merge base (nil without one).
func judgeTodoLockAccess(now, listed, base []string) (failures []string) {
	for _, access := range now {
		if _, ok := slices.BinarySearch(listed, access); !ok {
			failures = append(failures, "takes the todo book's lock and is not listed: "+access)
		}
	}
	for _, access := range listed {
		if _, ok := slices.BinarySearch(now, access); !ok {
			failures = append(failures, "is listed and takes the lock no more, take it off: "+access)
		}
	}
	if base != nil {
		for _, access := range todoLockGrowth(listed, base) {
			failures = append(failures, "adds a todo-lock access the merge base did not list: "+access)
		}
	}
	return failures
}

func TestTodoLockAccess(t *testing.T) {
	path := serverModule + "/" + assistantRootPkg
	listed, err := listPackages(serverDir, []string{path})
	if err != nil {
		t.Fatal(err)
	}
	root := listed[path]
	imports := maps.Clone(listed)
	delete(imports, path)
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
		// Another build's file has no types here, so it may not name the book at all.
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && (id.Name == "todos" || id.Name == "todoBook") {
				t.Errorf("%s reaches the todo book in another build", fset.Position(id.Pos()))
			}
			return true
		})
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	pkg, err := (&types.Config{Importer: imp, GoVersion: "go" + root.Module.GoVersion}).Check(path, fset, files, info)
	if err != nil {
		t.Fatal(err)
	}
	now, err := todoLockAccesses(pkg, info, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(now) == 0 {
		t.Fatal("found no todo book lock access at all")
	}
	text := readTestdata(t, todoLockList)
	allowed, problems := parseTodoLockAccess(text)
	if os.Getenv(todoLockUpdate) != "" && len(problems) == 0 {
		head, _, _ := strings.Cut(text, "\n\n")
		allowed = slices.DeleteFunc(allowed, func(access string) bool { return !slices.Contains(now, access) })
		if err := os.WriteFile(filepath.Join("testdata", todoLockList), []byte(head+"\n\n"+formatRelayAccess(allowed)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var base []string
	if text, ok := testdataAtBase(t, domainMergeBase(t), todoLockList); ok {
		base, _ = parseTodoLockAccess(text)
	}
	for _, failure := range slices.Concat(problems, judgeTodoLockAccess(now, allowed, base)) {
		t.Error(guardDiagnostic(t.Name(), failure+". WHY "+todoLockWhy,
			"fold the lock into a todoBook or todo-owner operation that takes mu itself, then remove the function from testdata/"+todoLockList))
	}
	t.Logf("%d functions take the todo book lock, %d accesses", strings.Count(formatRelayAccess(now), "\n"), len(now))
}

func TestTodoLockAccessesAreFound(t *testing.T) {
	const book = `package assistant
type lock struct{}
func (*lock) Lock() {}
func (*lock) RLock() {}
type todoBook struct { mu lock }
type Service struct { todos todoBook; supervise other }
type other struct { mu lock }
type wrap struct { todoBook }
`
	for _, tc := range []struct {
		name, src string
		want      []string
	}{
		{"the field itself", `func f(s *Service) { s.todos.mu.Lock() }`, []string{"f mu"}},
		{"a local for the book", `func (s *Service) f() { b := &s.todos; b.mu.Lock() }`, []string{"(*Service).f mu"}},
		{"a local for the lock", `func f(s *Service) { m := &s.todos.mu; m.Lock() }`, []string{"f mu"}},
		{"two locals at once", `func f(s *Service) { b, o := &s.todos, &s.supervise; b.mu.Lock(); o.mu.Lock() }`, []string{"f mu"}},
		{"a parameter", `func f(b *todoBook) { b.mu.RLock() }`, []string{"f mu"}},
		{"the book's own method", `func (b *todoBook) m() { b.mu.Lock() }`, []string{"(*todoBook).m mu"}},
		{"a closure's variable", `func f(s *Service) { b := &s.todos; func() { b.mu.Lock() }() }`, []string{"f mu"}},
		{"a helper returning the book", `func g(s *Service) *todoBook { return &s.todos }
func f(s *Service) { g(s).mu.Lock() }`, []string{"f mu"}},
		{"a helper returning the lock", `func g(s *Service) *lock { return &s.todos.mu }
func f(s *Service) { g(s).Lock() }`, []string{"g mu"}},
		{"the lock passed on", `func f(s *Service) { use(&s.todos.mu) }
func use(l *lock) { l.Lock() }`, []string{"f mu"}},
		{"an embedded book", `func f(w *wrap) { w.mu.Lock() }`, []string{"f mu"}},
		{"an alias for the type", `type again = todoBook
func f(b again) { b.mu.Lock() }`, []string{"f mu"}},
		{"a defined type over it", `type shape todoBook
func f(b shape) { b.mu.Lock() }`, []string{"f mu"}},
		{"a package variable closure", `var kept = func(b *todoBook) { b.mu.Lock() }`, []string{"var kept mu"}},
		{"another type's lock", `func f(s *Service) { s.supervise.mu.Lock() }`, nil},
		{"a same-named field elsewhere", `func f(o *other) { o.mu.Lock() }`, nil},
		{"the writing mutex by another name", `func f(s *Service) { _ = s.todos }`, nil},
		{"words", `func f() string { return "s.todos.mu" } // b.mu.Lock()`, nil},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "planted.go", book+tc.src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
		pkg, err := new(types.Config).Check("assistant", fset, []*ast.File{f}, info)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got, err := todoLockAccesses(pkg, info, []*ast.File{f}); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
}

func TestTodoLockAccessListOnlyShrinks(t *testing.T) {
	list := func(text string) []string {
		listed, problems := parseTodoLockAccess(text)
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return listed
	}
	base := list("f: mu # why\n\n# a comment\ng: mu")
	if text := formatRelayAccess(base); !slices.Equal(list(text), base) {
		t.Fatalf("written and read again: %q", text)
	}
	for _, tc := range []struct {
		name        string
		now, listed string
		base        []string
		failures    int
	}{
		{"as listed", "f: mu\ng: mu", "f: mu\ng: mu", base, 0},
		{"one gone", "g: mu", "g: mu", base, 0},
		{"one gone, still listed", "g: mu", "f: mu\ng: mu", base, 1},
		{"another function", "f: mu\ng: mu\nh: mu", "f: mu\ng: mu", base, 1},
		{"listed grows past the merge base", "f: mu\ng: mu\nh: mu", "f: mu\ng: mu\nh: mu", base, 1},
		{"listed replaces a base entry", "f: mu\nh: mu", "f: mu\nh: mu", base, 1},
		{"base absent, exact match", "f: mu", "f: mu", nil, 0},
	} {
		if got := judgeTodoLockAccess(list(tc.now), list(tc.listed), tc.base); len(got) != tc.failures {
			t.Errorf("%s: %q, want %d failures", tc.name, got, tc.failures)
		}
	}
	if _, problems := parseTodoLockAccess("f mu"); len(problems) != 1 {
		t.Errorf("problems = %q", problems)
	}
}
