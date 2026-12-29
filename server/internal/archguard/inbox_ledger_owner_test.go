package archguard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The Inbox's items, their lock, the saves, the filings, the running round and the user's rules are package
// assistant/inbox/ledger's (#43790, step 2). The compiler keeps the fields and the locks there. These checks keep a
// second copy out of the assistant root, keep the ledger from handing out its lock or its items, and keep what a flow or a
// source is called out of it.

const (
	inboxLedgerDir  = "inbox/ledger"
	inboxLedgerPath = "github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
)

// inboxLedgerState are the ledger's fields under the names they had in the root's book.
var inboxLedgerState = []string{"items", "mark", "filing", "cardFiling", "closing", "autoStarting", "acting", "purgedAt", "listMemo", "batch",
	"loadMu", "loaded", "saving", "running", "epoch", "seq", "mutes", "mutesMu", "policies", "policiesMu", "extRuleVis", "snapshots", "mainHandoff",
	"needsYou", "needsYouMu", "mu", "once", "lang"}

// inboxLedgerTypes are the ledger's types under the names they had in the root.
var inboxLedgerTypes = []string{"inboxWrite", "inboxFiling", "inboxBatch", "inboxListMemo", "inboxStore", "inboxTeller", "threadIndex",
	"doneState", "InboxMute", "InboxPolicy"}

// inboxHolds are methods the ledger had while flows of the root worked under its lock: they handed out the items, or kept
// other saves, rounds and rule changes out. It gives none of them again.
var inboxHolds = map[string]bool{"Hold": true, "TryHold": true, "Held": true, "HoldSaves": true, "HoldRounds": true, "HoldMutes": true, "HoldPolicies": true, "Release": true, "Lock": true, "Unlock": true}

// inboxLedgerFindings lists what a file of the assistant root declares or does that is the ledger's alone.
func inboxLedgerFindings(name string, f *ast.File) []string {
	var out []string
	if strings.HasPrefix(name, "inbox_ledger_") {
		out = append(out, name+" is a file of the ledger")
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.TypeSpec:
			if slices.Contains(inboxLedgerTypes, x.Name.Name) && !x.Assign.IsValid() {
				out = append(out, fmt.Sprintf("%s declares the type %s", name, x.Name.Name))
			}
			if st, ok := x.Type.(*ast.StructType); ok && x.Name.Name == "inboxBook" {
				for _, fl := range st.Fields.List {
					for _, id := range fl.Names {
						if slices.Contains(inboxLedgerState, id.Name) {
							out = append(out, fmt.Sprintf("%s declares inboxBook.%s", name, id.Name))
						}
					}
				}
			}
		}
		return true
	})
	return out
}

// inboxStepPackages are the packages that decide and change items in a step of the ledger (Book.Step): what the sources
// hand over, what the models answer, and what the tasks take and give. A step is one hold of the items; the root opens none.
var inboxStepPackages = []string{"inbox/assist", "inbox/source", "task/inboxlink"}

// inboxStepUses are the places in f that open a step of the ledger or name its type.
func inboxStepUses(f *ast.File) (uses []ast.Node) {
	ledger := ""
	for _, im := range f.Imports {
		if path, _ := strconv.Unquote(im.Path.Value); path == inboxLedgerPath {
			ledger = "ledger"
			if im.Name != nil {
				ledger = im.Name.Name
			}
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr: // book.Step(func(b *ledger.Step) {…}): the only method Step that takes a function
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Step" && len(x.Args) == 1 {
				if fn, ok := x.Args[0].(*ast.FuncLit); ok && len(fn.Type.Params.List) == 1 {
					uses = append(uses, x)
				}
			}
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && ledger != "" && id.Name == ledger && x.Sel.Name == "Step" {
				uses = append(uses, x)
			}
		}
		return true
	})
	return uses
}

// Only the packages that decide about items open a step: every other flow asks one of them, or the ledger, for the
// operation it needs.
func TestInboxStepsAreTheSources(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	for name, f := range assistantFiles(t, fset) {
		for _, n := range inboxStepUses(f) {
			t.Errorf("%s opens a step of the ledger (%s): give %s the operation it needs instead", pos(fset, n), name, strings.Join(inboxStepPackages, ", "))
		}
	}
	for _, dir := range inboxStepPackages {
		found := false
		inboxOwnerFiles(t, dir, func(_ string, f *ast.File) { found = found || len(inboxStepUses(f)) > 0 })
		if !found {
			t.Errorf("inboxStepPackages names %s, which opens no step: drop it", dir)
		}
	}
}

// takesInboxItem reports whether a parameter of fn is an item.
func takesInboxItem(fn *ast.FuncType) bool {
	return slices.ContainsFunc(fn.Params.List, func(p *ast.Field) bool {
		star, ok := p.Type.(*ast.StarExpr)
		if !ok {
			return false
		}
		sel, ok := star.X.(*ast.SelectorExpr)
		return ok && sel.Sel.Name == "InboxItem"
	})
}

// inboxItemCallbacks are the exported functions of f that run a function they are given on items, and the methods of its
// ports that are given one. Deliver is asked for after a save, without the lock.
func inboxItemCallbacks(f *ast.File) (callbacks, ports []string) {
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Name.IsExported() && slices.ContainsFunc(x.Type.Params.List, func(p *ast.Field) bool {
				fn, ok := p.Type.(*ast.FuncType)
				return ok && takesInboxItem(fn)
			}) {
				callbacks = append(callbacks, x.Name.Name)
			}
		case *ast.InterfaceType:
			for _, m := range x.Methods.List {
				if fn, ok := m.Type.(*ast.FuncType); ok && len(m.Names) == 1 && m.Names[0].Name != "Deliver" && takesInboxItem(fn) {
					ports = append(ports, m.Names[0].Name)
				}
			}
		}
		return true
	})
	return callbacks, ports
}

// inboxItemCallbackUses are the calls of one of callbacks in f that hand it a function of an item: written there, or one of
// own, the root's functions of an item.
func inboxItemCallbackUses(callbacks, own []string, f *ast.File) (uses []ast.Node) {
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && slices.Contains(callbacks, sel.Sel.Name) && slices.ContainsFunc(call.Args, func(arg ast.Expr) bool {
			switch x := arg.(type) {
			case *ast.FuncLit:
				return takesInboxItem(x.Type)
			case *ast.Ident:
				return slices.Contains(own, x.Name)
			case *ast.SelectorExpr:
				return slices.Contains(own, x.Sel.Name)
			}
			return false
		}) {
			uses = append(uses, call)
		}
		return true
	})
	return uses
}

// The root decides on copies: no function of its runs on an item while the items are held. What only the root knows goes in
// as a value, or is asked for with one (inboxlink.Subject).
func TestInboxItemsStayOutOfTheRootsFunctions(t *testing.T) {
	t.Parallel()
	var callbacks, own []string
	for _, dir := range append([]string{inboxLedgerDir}, inboxStepPackages...) {
		inboxOwnerFiles(t, dir, func(name string, f *ast.File) {
			found, ports := inboxItemCallbacks(f)
			callbacks = append(callbacks, found...)
			for _, port := range ports {
				t.Errorf("%s/%s: the port %s is given an item: ask it with the values it needs", dir, name, port)
			}
		})
	}
	if !slices.Contains(callbacks, "AnyRelated") || !slices.Contains(callbacks, "Kept") {
		t.Fatalf("the ledger's own callbacks are not found: %q", callbacks)
	}
	fset := token.NewFileSet()
	files := assistantFiles(t, fset)
	for _, f := range files {
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && takesInboxItem(fn.Type) {
				own = append(own, fn.Name.Name)
			}
		}
	}
	for _, f := range files {
		for _, n := range inboxItemCallbackUses(callbacks, own, f) {
			t.Errorf("%s has a function of the root look at live items: give %s, %s the operation instead", pos(fset, n), inboxLedgerDir, strings.Join(inboxStepPackages, ", "))
		}
	}
}

func TestInboxLedgerStaysWithItsOwner(t *testing.T) {
	const fix = "the ledger decides what of an item is kept: call it, or give it the operation (docs/plans/plan-inbox-vertical-slice.md)"
	inboxOwnerFiles(t, "", func(name string, f *ast.File) {
		for _, finding := range inboxLedgerFindings(name, f) {
			t.Errorf("%s, which is package %s's: %s", finding, inboxLedgerDir, fix)
		}
	})
	inboxOwnerFiles(t, inboxLedgerDir, func(name string, f *ast.File) {
		for _, finding := range inboxLedgerOwnFindings(name, f) {
			t.Errorf("%s: %s", finding, "the ledger names no source and no flow, and calls none: a flow asks it, or it asks through a port (ports.go)")
		}
	})
}

// inboxLedgerForeign are packages the ledger does without: the flows', and those that wait for a model or a machine.
var inboxLedgerForeign = regexp.MustCompile(`/internal/(assistant|assistant/(models|task|taskapp|conversation|inboxtranslate|outbound[a-z]*|knowledge|supervis[a-z]*|triagepace|ownerstyle)(/.*)?|connector[a-z]*|devices|hub|agentexec|node|prompts)$`)

// inboxLedgerWords are the sources, vendors and flows the ledger's own names, texts and comments leave out. The stored
// fields it copies are the record's and are not named here.
var inboxLedgerWords = regexp.MustCompile(`(?i)lark|feishu|gmail|imap|e-?mail|\bmail\b|github|gitlab|slack|wechat|telegram|codex|claude|openai|gemini|` +
	`triag|translat|classif|folder|grouping|ownerstyle|supervis`)

// inboxLedgerOwnFindings lists what a file of the ledger names that a flow or a source owns.
func inboxLedgerOwnFindings(name string, f *ast.File) []string {
	var out []string
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); inboxLedgerForeign.MatchString(path) {
			out = append(out, inboxLedgerDir+"/"+name+" imports "+path)
		}
	}
	word := func(where, s string) {
		if w := inboxLedgerWords.FindString(s); w != "" {
			out = append(out, fmt.Sprintf("%s/%s says %q in %s", inboxLedgerDir, name, w, where))
		}
	}
	for _, g := range f.Comments {
		word("a comment", g.Text())
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				word("a text", x.Value)
			}
		case *ast.Ident:
			word("the name "+x.Name, x.Name)
		case *ast.FuncDecl:
			if x.Recv != nil && len(x.Recv.List) == 1 && inboxHolds[x.Name.Name] {
				if to, ok := x.Recv.List[0].Type.(*ast.StarExpr); ok {
					if id, ok := to.X.(*ast.Ident); ok && id.Name == "Book" {
						out = append(out, fmt.Sprintf("%s/%s hands out its lock: %s", inboxLedgerDir, name, x.Name.Name))
					}
				}
			}
		case *ast.TypeSpec:
			st, ok := x.Type.(*ast.StructType)
			if !ok || !x.Name.IsExported() {
				return true
			}
			for _, fl := range st.Fields.List {
				for _, id := range fl.Names {
					if fl.Tag == nil && id.IsExported() { // a tagged one is a stored rule's
						out = append(out, fmt.Sprintf("%s/%s exports the field %s.%s", inboxLedgerDir, name, x.Name.Name, id.Name))
					}
				}
			}
		}
		return true
	})
	return out
}

// inboxLedgerImportAllowed lists the product packages that may import the ledger. The root shell and the ledger
// itself are unrestricted; the later inbox slices (sending, assist, source) and the task bridge call its named
// operations or snapshot queries. Every other package is refused: a subpackage that reaches Hold/Held could mutate
// the items without the root's operation boundary.
func inboxLedgerImportAllowed(rel string) bool {
	rel = filepath.ToSlash(rel)
	// The assistant root package: files directly in internal/assistant, not deeper.
	if strings.HasPrefix(rel, "internal/assistant/") && !strings.Contains(strings.TrimPrefix(rel, "internal/assistant/"), "/") {
		return true
	}
	for _, prefix := range inboxLedgerAllowedPackages {
		if rel == prefix || strings.HasPrefix(rel, prefix+"/") {
			return true
		}
	}
	return false
}

// inboxLedgerAllowedPackages are the packages beyond the root and the ledger that may import the ledger. They may only
// call self-locking named operations and value-snapshot queries (see inboxLedgerHoldEntry); the transitional lock
// entries are reserved for the root shell and the ledger itself.
var inboxLedgerAllowedPackages = []string{
	"internal/assistant/inbox/bulkretry",
	"internal/assistant/inbox/ledger",
	"internal/assistant/inbox/sending",
	"internal/assistant/inbox/assist",
	"internal/assistant/inbox/source",
	"internal/assistant/task/inboxlink",
}

// inboxLedgerHoldEntry reports a method name that takes the items' lock, hands out the held book, or requires the
// caller to already hold it. The root and the ledger itself use these until their flows move; allowed importers must
// not. It matches the transitional names and the Lock*/ *Locked convention the ledger exposes.
func inboxLedgerHoldEntry(name string) bool {
	switch name {
	case "Hold", "TryHold", "Held", "Release", "Lock", "Unlock":
		return true
	}
	return strings.HasPrefix(name, "Lock") || strings.HasSuffix(name, "Locked")
}

// inboxLedgerSubpackageImports reports whether f imports the ledger from a package the boundary does not allow.
func inboxLedgerSubpackageImports(rel string, f *ast.File) bool {
	if inboxLedgerImportAllowed(rel) {
		return false
	}
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == inboxLedgerPath {
			return true
		}
	}
	return false
}

// inboxLedgerImportAlias returns the alias the file binds the ledger package to ("ledger" when imported unaliased).
func inboxLedgerImportAlias(f *ast.File) (string, bool) {
	for _, imp := range f.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path == inboxLedgerPath {
			name := "ledger"
			if imp.Name != nil && imp.Name.Name != "" && imp.Name.Name != "_" {
				name = imp.Name.Name
			}
			return name, imp.Name == nil || imp.Name.Name != "_"
		}
	}
	return "", false
}

// inboxLedgerBookVar reports whether e is a variable the file binds to the ledger's Book type or to a holder's Book
// field. It only follows declarations in this file: aliases, parameter passing and reflection are intentionally not
// tracked; the transitional entries disappear with the last root flow.
func inboxLedgerBookVar(f *ast.File, alias string) map[string]bool {
	books := map[string]bool{}
	mark := func(name string) { books[name] = true }
	typeOf := func(e ast.Expr) bool {
		if star, ok := ast.Unparen(e).(*ast.StarExpr); ok {
			e = star.X
		}
		sel, ok := e.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Book" {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == alias
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		// Parameters and receivers typed as the ledger Book.
		for _, fl := range []*ast.FieldList{fn.Recv, fn.Type.Params} {
			if fl == nil {
				continue
			}
			for _, p := range fl.List {
				if typeOf(p.Type) {
					for _, id := range p.Names {
						mark(id.Name)
					}
				}
			}
		}
		if fn.Body == nil {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				if typeOf(x.Type) {
					for _, id := range x.Names {
						mark(id.Name)
					}
				}
			case *ast.AssignStmt:
				// x := ledger.New(...)
				for i, rhs := range x.Rhs {
					call, ok := ast.Unparen(rhs).(*ast.CallExpr)
					if !ok || i >= len(x.Lhs) {
						continue
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "New" {
						continue
					}
					if id, ok := sel.X.(*ast.Ident); ok && id.Name == alias {
						if lhs, ok := x.Lhs[i].(*ast.Ident); ok {
							mark(lhs.Name)
						}
					}
				}
			}
			return true
		})
	}
	return books
}

// inboxLedgerHoldCalls reports the hold entries an allowed importing package calls on the ledger's book. The root
// package and the ledger itself are exempt: they own the transitional locks.
func inboxLedgerHoldCalls(rel string, f *ast.File) []string {
	if !inboxLedgerAllowedToUse(rel) {
		return nil
	}
	alias, ok := inboxLedgerImportAlias(f)
	if !ok {
		return nil
	}
	books := inboxLedgerBookVar(f, alias)
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !inboxLedgerHoldEntry(sel.Sel.Name) {
			return true
		}
		x := ast.Unparen(sel.X)
		if u, ok := x.(*ast.UnaryExpr); ok && u.Op == token.AND {
			x = u.X
		}
		held := false
		switch x := x.(type) {
		case *ast.Ident:
			held = books[x.Name]
		case *ast.SelectorExpr:
			// a holder's Book field, e.g. h.Book.Hold()
			held = x.Sel.Name == "Book"
		}
		if held {
			out = append(out, sel.Sel.Name)
		}
		return true
	})
	slices.Sort(out)
	return slices.Compact(out)
}

// inboxLedgerAllowedToUse says whether rel is an importer allowed to call named operations but not the lock entries:
// every allowed package except the root and the ledger package itself with its subpackages.
func inboxLedgerAllowedToUse(rel string) bool {
	rel = filepath.ToSlash(rel)
	if rel == "internal/assistant/inbox/ledger" || strings.HasPrefix(rel, "internal/assistant/inbox/ledger/") {
		return false
	}
	if strings.HasPrefix(rel, "internal/assistant/") && !strings.Contains(strings.TrimPrefix(rel, "internal/assistant/"), "/") {
		return false
	}
	return inboxLedgerImportAllowed(rel)
}

// TestInboxLedgerStaysOutOfSubpackages keeps packages outside the allowlist from importing the ledger, and keeps
// allowlisted importers from reaching its transitional lock entries. They call self-locking named operations or
// value-snapshot queries instead.
func TestInboxLedgerStaysOutOfSubpackages(t *testing.T) {
	root := filepath.Join(serverDir, "internal")
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(serverDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if inboxLedgerSubpackageImports(rel, f) {
			t.Errorf("%s imports %s: only the root shell and %s's named operations may be reached; add the package to the allowlist only after its flow uses operations, not holds", rel, inboxLedgerPath, strings.Join(inboxLedgerAllowedPackages, ", "))
		}
		for _, entry := range inboxLedgerHoldCalls(rel, f) {
			t.Errorf("%s calls ledger entry %s: call a named operation that locks, checks and saves itself, or a value-snapshot query; the transitional hold entries stay in the root and the ledger", rel, entry)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInboxLedgerComingBackIsFound(t *testing.T) {
	parse := func(name, src string) *ast.File {
		t.Helper()
		f, err := parser.ParseFile(token.NewFileSet(), name, "package p\n"+src, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	for _, tc := range []struct{ name, src, want string }{
		{"inbox_book.go", "type inboxBook struct {\n\t*ledger.Book\n\titems map[string]*InboxItem\n}", "declares inboxBook.items"},
		{"inbox_book.go", "type inboxBook struct { mu sync.Mutex }", "declares inboxBook.mu"},
		{"another.go", "type inboxWrite struct{ it *InboxItem }", "declares the type inboxWrite"},
		{"inbox_ledger_save.go", "func save() {}", "is a file of the ledger"},
	} {
		if got := inboxLedgerFindings(tc.name, parse(tc.name, tc.src)); !strings.Contains(strings.Join(got, "\n"), tc.want) {
			t.Errorf("%s with %q: found %q, want %q", tc.name, tc.src, got, tc.want)
		}
	}
	if got := inboxLedgerFindings("inbox_book.go", parse("inbox_book.go", "type inboxBook struct {\n\t*ledger.Book\n\tpace triagepace.Book\n}\ntype InboxMute = ledger.InboxMute\n"+
		"func (b *inboxBook) f(id string) bool { _, ok := b.ItemCopy(id); return ok }")); len(got) != 0 {
		t.Errorf("the book that is left: found %q, want nothing", got)
	}
	for src, want := range map[string]int{
		"func (s *Service) f() { s.inbox.Step(func(b *ledger.Step) { b.Round() }) }": 2,
		"func f(b *ledger.Step) {}": 1,
		"func (s *Service) f() { s.inbox.sources.Things(``, ``, nil, nil, s.now()) }": 0,
		"func f(m *model) { m.Step(1) }":                                              0,
	} {
		if got := inboxStepUses(parse("x.go", "import \""+inboxLedgerPath+"\"\n"+src)); len(got) != want {
			t.Errorf("%s: %d uses of a step, want %d", src, len(got), want)
		}
	}
	for src, want := range map[string]int{
		"func (s *Service) f() { s.inbox.sources.Pick(func(it *record.InboxItem) bool { return it.Open() }) }": 1,
		"func (s *Service) f() { s.inbox.Pick(mine) }":                                                         1,
		"func (s *Service) f() { s.inbox.Pick(s.mine) }":                                                       1,
		"func (s *Service) f() { s.inbox.Pick(func(id string) bool { return id != `` }) }":                     0,
		"func (s *Service) f() { slices.IndexFunc(copies, func(it *record.InboxItem) bool { return true }) }":  0,
	} {
		if got := inboxItemCallbackUses([]string{"Pick"}, []string{"mine"}, parse("x.go", src)); len(got) != want {
			t.Errorf("%s: %d functions on live items, want %d", src, len(got), want)
		}
	}
	callbacks, ports := inboxItemCallbacks(parse("ports.go", "func (d *Desk) Pick(f func(*record.InboxItem) bool) {}\nfunc (d *Desk) Ask(f func(string) bool) {}\n"+
		"type Flows interface { Adopt(it *record.InboxItem); Account() int; Deliver(ctx context.Context, it *record.InboxItem) }"))
	if !slices.Equal(callbacks, []string{"Pick"}) || !slices.Equal(ports, []string{"Adopt"}) {
		t.Errorf("callbacks %q and ports %q, want Pick and Adopt", callbacks, ports)
	}
	for src, want := range map[string]string{
		"import \"" + strings.TrimSuffix(inboxLedgerPath, "/inbox/ledger") + "/models\"": "imports ",
		"import \"" + strings.TrimSuffix(inboxLedgerPath, "/inbox/ledger") + "\"":        "imports ",
		"func (b *Book) triageAgain() {}":                                                `says "triag"`,
		"const source = \"lark\"":                                                        `says "lark"`,
		"// after the mail round\nfunc f() {}":                                           `says "mail"`,
		"type Book struct{ Items map[string]int }":                                       "exports the field Book.Items",
		"func (b *Book) Hold() { b.mu.Lock() }":                                          "hands out its lock: Hold",
	} {
		if got := inboxLedgerOwnFindings("book.go", parse("book.go", src)); !strings.Contains(strings.Join(got, "\n"), want) {
			t.Errorf("ledger with %q: found %q, want %q", src, got, want)
		}
	}
	if got := inboxLedgerOwnFindings("book.go", parse("book.go", "import \""+strings.TrimSuffix(inboxLedgerPath, "ledger")+"record\"\ntype Book struct{ items map[string]*record.InboxItem }\n"+
		"type InboxMute struct{ ID string `json:\"id\"` }")); len(got) != 0 {
		t.Errorf("the ledger's own code: found %q, want nothing", got)
	}
	// The import boundary: the root, the ledger and the later inbox slices/task bridge may import; other packages may
	// not. Allowlisted importers may call named operations only, never the transitional lock entries.
	importFile := parse("x.go", "import \""+inboxLedgerPath+"\"\n")
	for rel, want := range map[string]bool{
		"internal/assistant/inbox_book.go":                false,
		"internal/assistant/inbox/ledger/book.go":         false,
		"internal/assistant/inbox/ledger/ledgertest/x.go": false,
		"internal/assistant/inbox/sending/x.go":           false,
		"internal/assistant/inbox/assist/x.go":            false,
		"internal/assistant/inbox/source/x.go":            false,
		"internal/assistant/inbox/source/sub/x.go":        false,
		"internal/assistant/task/inboxlink/x.go":          false,
		"internal/assistant/inboxread/clone.go":           true,
		"internal/assistant/task/taskapp/x.go":            true,
		"internal/hub/x.go":                               true,
	} {
		if got := inboxLedgerSubpackageImports(rel, importFile); got != want {
			t.Errorf("import boundary for %s: reported %v, want %v", rel, got, want)
		}
	}
	// An allowlisted importer calling Hold/Held/Lock*/ *Locked is reported; a named operation is not.
	for _, tc := range []struct {
		rel  string
		src  string
		want []string
	}{
		{
			rel: "internal/assistant/inbox/sending/x.go",
			src: `import ledger "` + inboxLedgerPath + `"
func f(b *ledger.Book) { b.Hold(); b.Held().Items() }`,
			want: []string{"Held", "Hold"},
		},
		{
			rel: "internal/assistant/task/inboxlink/x.go",
			src: `import "` + inboxLedgerPath + `"
func f(b *ledger.Book) { b.Lock(); defer b.Unlock() }`,
			want: []string{"Lock", "Unlock"},
		},
		{
			rel: "internal/assistant/inbox/assist/x.go",
			src: `import "` + inboxLedgerPath + `"
func f(b *ledger.Book) { b.DoLocked() }`,
			want: []string{"DoLocked"},
		},
		{
			rel: "internal/assistant/inbox/source/x.go",
			src: `import "` + inboxLedgerPath + `"
func f(b *ledger.Book) { _ = b.SavedItems() }`,
			want: nil,
		},
	} {
		file := parse("x.go", tc.src)
		if got := inboxLedgerHoldCalls(tc.rel, file); !slices.Equal(got, tc.want) {
			t.Errorf("hold entries for %s: %v, want %v", tc.rel, got, tc.want)
		}
	}
	// The root and the ledger itself stay exempt even when they call the entries.
	rootSrc := `import "` + inboxLedgerPath + `"
func f(s *Service) { s.inbox.Hold() }`
	if got := inboxLedgerHoldCalls("internal/assistant/inbox_book.go", parse("inbox_book.go", rootSrc)); len(got) != 0 {
		t.Errorf("root must keep the transitional holds: %v", got)
	}
}
