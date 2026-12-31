package archguard

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A session's record is owned by server/internal/node/sessionexec/record (#33387). Outside it the compiler refuses to
// name a field, to make a record or to pass a function that changes one, which TestRecordsCannotBeWrittenFromOutside
// shows. Inside, TestSessionRecordGroups keeps the record's groups apart: only the file that declares a group's fields
// writes them, and no exported name hands out a whole record or takes a change of one.
const (
	recordPackage = nodePackage + "/sessionexec/record"
	recordRow     = "row"    // the record: one field for each group
	recordRowFile = "row.go" // copies whole groups
)

func TestSessionRecordGroups(t *testing.T) {
	packages, err := sessionPackages()
	if err != nil {
		t.Fatal(err)
	}
	c, ok := packages[recordPackage]
	if !ok {
		t.Fatalf("no package %s: name in recordPackage where the session records are now", recordPackage)
	}
	findings, groups, err := recordGroupFindings(c)
	if err != nil {
		t.Fatal(err)
	}
	if groups != 11 {
		t.Errorf("the record has %d groups, want 11: a new stored field belongs to the group whose rules it follows", groups)
	}
	for _, f := range findings {
		t.Error(guardDiagnostic(t.Name(), f+". WHY a restriction holds, and a restart restores what was, only while each field has one place with its rules",
			"add a method to the group in the file that declares it, and an operation of Store that says what happened"))
	}
}

// recordGroupFindings are the writes to a group's fields outside the file that declares them, and the exported names of
// the package that give away a whole record.
func recordGroupFindings(c *typedFiles) (findings []string, groups int, err error) {
	obj := c.pkg.Scope().Lookup(recordRow)
	if obj == nil {
		return nil, 0, fmt.Errorf("%s has no type %s", c.pkg.Path(), recordRow)
	}
	whole, ok := obj.Type().Underlying().(*types.Struct)
	if !ok {
		return nil, 0, fmt.Errorf("%s is no struct any more", recordRow)
	}
	fileOf := func(pos token.Pos) string { return filepath.Base(c.fset.Position(pos).Filename) }
	home, held := map[types.Object]string{}, map[types.Type]string{obj.Type(): fileOf(obj.Pos())}
	whose := map[types.Object]string{} // the file of the group a field of the record holds
	for group := range whole.Fields() {
		fields, ok := group.Type().Underlying().(*types.Struct)
		named, isNamed := group.Type().(*types.Named)
		if !ok || !isNamed || group.Exported() || group.Embedded() {
			return nil, 0, fmt.Errorf("%s.%s is no unexported group of fields", recordRow, group.Name())
		}
		groups++
		held[named] = fileOf(named.Obj().Pos())
		whose[group] = held[named]
		for f := range fields.Fields() {
			home[f] = held[named]
		}
	}
	report := func(pos token.Pos, format string, args ...any) {
		p := c.fset.Position(pos)
		findings = append(findings, fmt.Sprintf("%s:%d ", filepath.Base(p.Filename), p.Line)+fmt.Sprintf(format, args...))
	}
	// written reports the group fields on the way to what is written or has its address taken. A group as a whole is its
	// own file's too, and row.go's, which copies it.
	written := func(e ast.Expr, how string) {
		switch x := ast.Unparen(e).(type) {
		case *ast.Ident: // a variable of its own, or a field promoted to one
		case *ast.SelectorExpr:
			if own, at := whose[c.info.Uses[x.Sel]], fileOf(x.Pos()); own != "" && at != own && at != recordRowFile {
				report(x.Pos(), "%s %s, which only %s may", how, types.ExprString(x), own)
			}
		default: // a group reached through a pointer, a slice or a map
			made := types.Unalias(c.info.Types[x].Type)
			if own, at := held[made], fileOf(x.Pos()); own != "" && made != obj.Type() && at != own && at != recordRowFile {
				report(x.Pos(), "%s %s, which only %s may", how, types.ExprString(x), own)
			}
		}
		for {
			switch x := ast.Unparen(e).(type) {
			case *ast.SelectorExpr:
				if file := home[c.info.Uses[x.Sel]]; file != "" && file != fileOf(x.Pos()) {
					report(x.Pos(), "%s %s, which only %s may", how, types.ExprString(x), file)
				}
				e = x.X
			case *ast.IndexExpr:
				e = x.X
			case *ast.SliceExpr:
				e = x.X
			case *ast.StarExpr:
				e = x.X
			default:
				return
			}
		}
	}
	for _, f := range c.files {
		for _, im := range f.Imports {
			if path := strings.Trim(im.Path.Value, `"`); path == "unsafe" {
				report(im.Pos(), "imports unsafe, which writes fields unseen")
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				if x.Tok != token.DEFINE {
					for _, to := range x.Lhs {
						written(to, "writes")
					}
				}
			case *ast.IncDecStmt:
				written(x.X, "writes")
			case *ast.RangeStmt:
				if x.Tok == token.ASSIGN {
					written(x.Key, "writes")
					if x.Value != nil {
						written(x.Value, "writes")
					}
				}
			case *ast.UnaryExpr:
				if x.Op == token.AND {
					written(x.X, "takes the address of")
				}
			case *ast.CallExpr:
				id, ok := ast.Unparen(x.Fun).(*ast.Ident)
				if !ok || len(x.Args) == 0 {
					return true
				}
				if fn, ok := c.info.Uses[id].(*types.Builtin); ok && slices.Contains([]string{"copy", "clear", "delete"}, fn.Name()) {
					written(x.Args[0], "writes")
				}
			case *ast.CompositeLit:
				made := types.Unalias(c.info.Types[x].Type)
				if file := held[made]; file != "" && made != obj.Type() && len(x.Elts) > 0 && file != fileOf(x.Pos()) {
					report(x.Pos(), "builds %s, which only %s may", types.TypeString(made, types.RelativeTo(c.pkg)), file)
				}
			}
			return true
		})
	}
	findings = append(findings, recordExposures(c, held)...)
	slices.Sort(findings)
	return findings, groups, nil
}

// recordExposures are the exported names that would let another package read, replace or change a whole record.
func recordExposures(c *typedFiles, held map[types.Type]string) (findings []string) {
	var exposes func(t types.Type, seen map[types.Type]bool) bool
	exposes = func(t types.Type, seen map[types.Type]bool) bool {
		if t = types.Unalias(t); seen[t] {
			return false
		}
		seen[t] = true
		if held[t] != "" {
			return true
		}
		switch x := t.(type) {
		case *types.Pointer:
			return exposes(x.Elem(), seen)
		case *types.Slice:
			return exposes(x.Elem(), seen)
		case *types.Array:
			return exposes(x.Elem(), seen)
		case *types.Chan:
			return exposes(x.Elem(), seen)
		case *types.Map:
			return exposes(x.Key(), seen) || exposes(x.Elem(), seen)
		case *types.Signature:
			for v := range x.Params().Variables() {
				if exposes(v.Type(), seen) {
					return true
				}
			}
			for v := range x.Results().Variables() {
				if exposes(v.Type(), seen) {
					return true
				}
			}
		case *types.Named:
			for arg := range x.TypeArgs().Types() {
				if exposes(arg, seen) {
					return true
				}
			}
		}
		return false
	}
	signature := func(name string, t types.Type) {
		if exposes(t, map[types.Type]bool{}) {
			findings = append(findings, name+" takes or gives a whole record or group")
		}
	}
	var holders []*types.Named // of a record, each of which must be of a shape of its own
	for _, name := range c.pkg.Scope().Names() {
		obj := c.pkg.Scope().Lookup(name)
		if !obj.Exported() {
			continue
		}
		tn, isType := obj.(*types.TypeName)
		if !isType {
			signature(name, obj.Type())
			continue
		}
		if tn.IsAlias() {
			signature(name, obj.Type())
			continue
		}
		named := obj.Type().(*types.Named)
		if s, ok := named.Underlying().(*types.Struct); ok {
			holds := name == "Store"
			for f := range s.Fields() {
				holds = holds || exposes(f.Type(), map[types.Type]bool{})
			}
			if holds {
				for _, other := range holders {
					if types.ConvertibleTo(other, named) {
						findings = append(findings, fmt.Sprintf("%s converts to %s, so one passes for the other", other.Obj().Name(), name))
					}
				}
				holders = append(holders, named)
			}
			for f := range s.Fields() {
				if holds && (f.Exported() || f.Embedded()) {
					findings = append(findings, fmt.Sprintf("%s.%s lets others at the record it holds", name, f.Name()))
				}
			}
		} else {
			signature(name, named.Underlying())
		}
		for m := range named.Methods() {
			if m.Exported() {
				signature(name+"."+m.Name(), m.Type())
			}
		}
	}
	return findings
}

const plantedRecordRow = `package record

type row struct {
	launch launchFields
	mode   modeFields
}

func (v row) clone() row {
	v.launch = v.launch.clone()
	return v
}

type View struct{ row row }

func (v View) Launcher() string { return v.row.launch.launcher }

type Store struct{ rows map[string]row }

func (s *Store) SetMode(id, mode string) {
	v := s.rows[id]
	v.mode.set(mode)
	s.rows[id] = v
}

func (s *Store) Start(id, launcher string) { s.rows[id] = row{launch: launched(launcher), mode: modeFields{}} }
`

const plantedRecordLaunch = `package record

type launchFields struct {
	launcher string
	tools    []string
	at       struct{ n int }
}

func launched(launcher string) launchFields { return launchFields{launcher: launcher} }

func (f launchFields) clone() launchFields { return f }

func (f *launchFields) keep(prev launchFields) { f.launcher, f.tools = prev.launcher, prev.tools }
`

const plantedRecordMode = `package record

type modeFields struct{ mode string }

func (f *modeFields) set(mode string) { f.mode = mode }
`

func TestSessionRecordGroupsPlanted(t *testing.T) {
	proto := types.NewPackage(serverModule+"/internal/proto", "proto")
	check := func(t *testing.T, extra string) []string {
		t.Helper()
		c, err := typeCheckRecord(map[string]string{"row.go": plantedRecordRow, "launch.go": plantedRecordLaunch, "mode.go": plantedRecordMode, "store.go": "package record\n" + extra}, proto)
		if err != nil {
			t.Fatal(err)
		}
		findings, _, err := recordGroupFindings(c)
		if err != nil {
			t.Fatal(err)
		}
		return findings
	}
	if found := check(t, `
func (s *Store) Follow(id string) {
	v := s.rows[id]
	launcher := v.launch.launcher
	own := v.launch
	own = own.clone()
	names := make([]string, 1)
	copy(names, own.tools)
	v.launch.keep(launchFields{})
	v.mode.set(launcher)
	s.rows[id] = v
}`); len(found) != 0 {
		t.Errorf("legal writes were reported: %q", found)
	}
	for name, tc := range map[string]struct{ src, want string }{
		"a field":                          {`func (v *row) move() { v.launch.launcher = "x" }`, "writes v.launch.launcher, which only launch.go may"},
		"an element":                       {`func (v *row) move() { v.launch.tools[0] = "x" }`, "writes v.launch.tools, which only launch.go may"},
		"a part of a field":                {`func (v *row) move() { v.launch.at.n++ }`, "writes v.launch.at, which only launch.go may"},
		"through the group":                {`func (f *launchFields) move() { f.launcher = "x" }`, "writes f.launcher, which only launch.go may"},
		"an address":                       {`func (v *row) move() { p := &v.launch.launcher; *p = "x" }`, "takes the address of v.launch.launcher"},
		"a group's address":                {`func (v *row) move() { p := &v.launch; p.keep(launchFields{}) }`, "takes the address of v.launch, which only launch.go may"},
		"a whole group, through a pointer": {`func (f *launchFields) move(o launchFields) { *f = o }`, "writes *f, which only launch.go may"},
		"a copy into":                      {`func (v *row) move() { copy(v.launch.tools, []string{"x"}) }`, "writes v.launch.tools, which only launch.go may"},
		"a clear":                          {`func (v *row) move() { clear(v.launch.tools[1:]) }`, "writes v.launch.tools, which only launch.go may"},
		"a range":                          {`func (v *row) move() { for _, v.mode.mode = range []string{"x"} { } }`, "writes v.mode.mode, which only mode.go may"},
		"a whole group":                    {`func (v *row) move(o row) { v.mode = o.mode }`, "writes v.mode, which only mode.go may"},
		"a group built":                    {`func made() launchFields { return launchFields{launcher: "x"} }`, "builds launchFields, which only launch.go may"},
		"unsafe":                           {`import "unsafe"; var _ unsafe.Pointer`, "imports unsafe"},
		"a general change":                 {`func (s *Store) Update(id string, change func(v *row) bool) {}`, "Store.Update takes or gives a whole record"},
		"a whole read":                     {`func (s *Store) Row(id string) (row, bool) { return s.rows[id], true }`, "Store.Row takes or gives a whole record"},
		"a public field":                   {`type Saved struct{ Row row }`, "Saved.Row lets others at the record"},
		"a public field aside":             {`type Saved struct{ ID string; row row }`, "Saved.ID lets others at the record"},
		"two of one shape":                 {`type Saved struct{ row row }`, "Saved converts to View"},
		"an alias":                         {`type Row = row`, "Row takes or gives a whole record"},
	} {
		t.Run(name, func(t *testing.T) {
			if found := strings.Join(check(t, tc.src), "\n"); !strings.Contains(found, tc.want) {
				t.Errorf("found %q, want %q", found, tc.want)
			}
		})
	}
}

// packagesByPath imports what has been type-checked already.
type packagesByPath map[string]*types.Package

func (p packagesByPath) Import(path string) (*types.Package, error) {
	if path == "unsafe" {
		return types.Unsafe, nil
	}
	if pkg := p[path]; pkg != nil {
		return pkg, nil
	}
	return nil, fmt.Errorf("%s is not loaded", path)
}

// add adds pkg with all that it imports.
func (p packagesByPath) add(pkg *types.Package) {
	if p[pkg.Path()] == nil {
		p[pkg.Path()] = pkg
		for _, im := range pkg.Imports() {
			p.add(im)
		}
	}
}

func typeCheckRecord(files map[string]string, proto *types.Package) (*typedFiles, error) {
	kind := types.NewNamed(types.NewTypeName(token.NoPos, proto, "PaneHostKind", nil), types.Typ[types.String], nil)
	proto.Scope().Insert(types.NewConst(token.NoPos, proto, "Herdr", kind, constant.MakeString("herdr"))) // checkFiles reads the hosts
	src := map[string]any{}
	for name, text := range files {
		src[name] = text
	}
	return checkFiles(recordPackage, src, packagesByPath{proto.Path(): proto})
}

// What another package may not do to a session's record does not compile. Each line stands alone in a function that has
// the store and all it hands out.
func TestRecordsCannotBeWrittenFromOutside(t *testing.T) {
	packages, err := sessionPackages()
	if err != nil {
		t.Fatal(err)
	}
	loaded := packagesByPath{}
	loaded.add(packages[recordPackage].pkg)
	for _, tc := range []struct{ line, refusal string }{
		{`s.SetAutoDegraded("id", true); _ = v.Launcher()`, ""},
		{`s.AdoptSwitch(w)`, ""},

		{`v.Launcher = "x"`, "cannot assign to v.Launcher"},
		{`v.launcher = "x"`, "undefined"},
		{`v.row.launch.launcher = "x"`, "undefined"},
		{`w.row.access.dispatchReadonly = false`, "undefined"},
		{`_ = record.View{Launcher: "x"}`, "unknown field Launcher"},
		{`_ = record.Saved{session: "id"}`, "unexported field"},
		{`_ = record.Saved{"id", w}`, "implicit assignment to unexported field"},
		{`_ = record.row{}`, "not exported"},
		{`s.rows["id"] = v`, "undefined"},
		{`s.mu.Lock()`, "undefined"},
		{`s.update("id", nil)`, "undefined"},
		{`s.updateOrCreate("id", v, nil)`, "undefined"},
		{`s.put("id", v)`, "undefined"},
		{`s.Update("id", func(v *record.View) bool { return true })`, "undefined"},
		{`s.CommitProcessTasks("id", func(v *record.View) {})`, "cannot use"},
		{`s.AdoptSwitch(v)`, "cannot use v"},
		{`_ = w.UnmarshalJSON(nil)`, "undefined"},

		{`_ = record.View(w)`, "cannot convert"},
		{`_ = record.View(*b)`, "cannot convert"},
		{`_ = record.Saved(v)`, "cannot convert"},
		{`_ = record.Saved(*b)`, "cannot convert"},
		{`_ = record.Snapshot(v)`, "cannot convert"},
		{`_ = record.Snapshot(w)`, "cannot convert"},
		{`_ = (*record.View)(b)`, "cannot convert"},
		{`_ = (*record.View)(&w)`, "cannot convert"},
		{`_ = (*record.Saved)(b)`, "cannot convert"},
		{`_ = (*record.Saved)(&v)`, "cannot convert"},
		{`_ = (*record.Snapshot)(&v)`, "cannot convert"},
		{`_ = (*record.Snapshot)(&w)`, "cannot convert"},
	} {
		src := "package outside\n\nimport \"" + recordPackage + "\"\n\nfunc _(s *record.Store, v record.View, w record.Saved, b *record.Snapshot) {\n\t" + tc.line + "\n}\n"
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "outside.go", src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("%s: %v", tc.line, err)
		}
		_, err = (&types.Config{Importer: loaded}).Check("outside", fset, []*ast.File{f}, nil)
		switch {
		case tc.refusal == "" && err != nil:
			t.Errorf("%s does not compile: %v", tc.line, err)
		case tc.refusal != "" && err == nil:
			t.Errorf("%s compiles outside the record package", tc.line)
		case err != nil && !strings.Contains(err.Error(), tc.refusal):
			t.Errorf("%s is refused for another reason than %q: %v", tc.line, tc.refusal, err)
		}
	}
}
