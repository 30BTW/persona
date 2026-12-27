package domainrules

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

// The layers a package declares (docs/server/architecture.md "Domain model", "Layers").
const (
	layerKit      = "kit"
	layerCore     = "core"
	layerShared   = "core shared"
	layerAdapter  = "adapter"
	layerApp      = "application"
	layerSeam     = "application seam"
	layerLibrary  = "library"
	layerContract = "contract"
	layerTestkit  = "testkit"

	// undeclared is the layer of a package that declares none: it counts as application.
	undeclared = "undeclared"
)

// directivePrefix starts the line that declares a package's layer.
const directivePrefix = "//persona:layer"

// knownLayer says whether s is a layer a package may declare.
func knownLayer(s string) bool {
	switch s {
	case layerKit, layerCore, layerShared, layerAdapter, layerApp, layerSeam, layerLibrary, layerContract, layerTestkit:
		return true
	}
	return false
}

// A Pkg is one package directory under the tree's root, as Load read it.
type Pkg struct {
	Rel   string // the directory under the root, slash-separated ("internal/assistant/todo/timeline")
	Path  string // its import path
	Name  string // its package name ("" when the directory holds only an external test package)
	Layer string // the layer it declares, "" when it declares none
	Files []*File

	declared []directive // every //persona:layer line in its files, in order
	tree     *tree
	decls    *decls // its declarations, once Full has parsed it
}

// A directive is one //persona:layer line: the layer it names, where it is, and whether it is in a package comment.
type directive struct {
	layer  string
	pos    token.Position
	placed bool
}

// A File is one non-generated .go file of a package.
type File struct {
	Rel      string // the file under the root, slash-separated
	Test     bool   // a _test.go file
	External bool   // a test file of package <name>_test
	Imports  []Import
	Doc      string // the package comment's text, directives left out

	wire  bool      // its bytes hold ".Wire"
	visit bool      // its bytes hold ") Visit": it may declare a Visit method
	ast   *ast.File // the whole file, once parsed
	pkg   *Pkg
}

// An Import is one import of a file.
type Import struct {
	Path string // the import path
	Name string // the name it is imported under as written ("", ".", "_" or a name)
	Pos  token.Position
}

// A tree is where Load read the files: a directory on disk or files in memory, under one module path.
type tree struct {
	root   string            // the directory on disk; "" for files in memory
	files  map[string][]byte // the files in memory, by path under the root; on disk, the files that differ from it
	gone   map[string]bool   // on disk, the files to leave out
	module string
	fset   *token.FileSet
	parsed int // files parsed in full

	dirs      map[string]*Pkg      // the packages, by directory
	generated map[string][]*File   // the generated non-test files, which no package holds, by directory
	replaces  map[string]string    // local go.mod replace directives: module path -> cleaned slash target path
	external  map[string][]*File   // non-test .go files of a replaced module's package, by import path
	named     map[string]*typeDecl // what typeNamed found, by "<dir> <name>", nil for a type it did not
}

// Load reads every non-generated .go file under root, skipping testdata, vendor and hidden directories: each file's
// package clause, package comment and imports (parser.ImportsOnly with comments). module is root's import path.
func Load(root, module string) ([]*Pkg, error) { return LoadOver(root, module, nil, nil) }

// LoadOver is Load with some files as they were elsewhere: changed holds the text of each file that differs from the
// disk (or is missing there), by path under the root, and gone the files on disk to leave out. It rebuilds another
// commit's tree from the files a change touched, without reading every file into memory.
func LoadOver(root, module string, changed map[string]string, gone map[string]bool) ([]*Pkg, error) {
	t := &tree{root: root, module: module, fset: token.NewFileSet(), files: map[string][]byte{}, gone: gone,
		generated: map[string][]*File{}, external: map[string][]*File{}, named: map[string]*typeDecl{}}
	for rel, text := range changed {
		t.files[rel] = []byte(text)
	}
	if err := t.loadReplaces(); err != nil {
		return nil, err
	}
	var rels []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") ||
				strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") && !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if _, over := changed[rel]; !over && !gone[rel] {
				rels = append(rels, rel)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for rel := range changed {
		if strings.HasSuffix(rel, ".go") && !skipped(rel) && !gone[rel] {
			rels = append(rels, rel)
		}
	}
	return t.load(rels)
}

// LoadFiles is Load over files in memory: their text by path under the root (slash-separated), under module.
func LoadFiles(module string, files map[string]string) ([]*Pkg, error) {
	t := &tree{module: module, files: map[string][]byte{}, fset: token.NewFileSet(), generated: map[string][]*File{},
		external: map[string][]*File{}, named: map[string]*typeDecl{}}
	var rels []string
	for rel, text := range files {
		t.files[rel] = []byte(text)
		if strings.HasSuffix(rel, ".go") && !skipped(rel) {
			rels = append(rels, rel)
		}
	}
	if err := t.loadReplaces(); err != nil {
		return nil, err
	}
	return t.load(rels)
}

// skipped says whether a path under the root is one Load skips: inside a testdata, vendor or hidden directory, or a
// hidden file.
func skipped(rel string) bool {
	parts := strings.Split(rel, "/")
	for _, d := range parts[:len(parts)-1] {
		if d == "testdata" || d == "vendor" || strings.HasPrefix(d, ".") || strings.HasPrefix(d, "_") {
			return true
		}
	}
	name := parts[len(parts)-1]
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")
}

// Parsed is how many files of pkgs' trees have been parsed in full so far, by the rules and the counts.
func Parsed(pkgs []*Pkg) int {
	n := 0
	seen := map[*tree]bool{}
	for _, p := range pkgs {
		if !seen[p.tree] {
			seen[p.tree] = true
			n += p.tree.parsed
		}
	}
	return n
}

// Undeclared is the directories of pkgs, under the root, whose files carry no //persona:layer line at all: the names
// archguard/testdata/domain_layers/undeclared.txt freezes (scripts/test/name_freezes.py reads them through archguard's
// TestDomainLayerNames).
func Undeclared(pkgs []*Pkg) []string {
	var out []string
	for _, p := range pkgs {
		if len(p.declared) == 0 {
			out = append(out, display(p))
		}
	}
	sortStrings(out)
	return out
}

func (t *tree) diskPath(rel string) string {
	p := filepath.FromSlash(rel)
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(t.root, p)
}

func (t *tree) read(rel string) ([]byte, error) {
	if src, ok := t.files[rel]; ok {
		return src, nil
	}
	if t.root == "" {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(t.diskPath(rel))
}

// loadReplaces reads local replace directives from go.mod under the tree root, if present, so Index.typeNamed can
// read declarations from another module replaced by a local directory (such as ../sdk/go).
func (t *tree) loadReplaces() error {
	if t.gone["go.mod"] {
		return nil
	}
	src, err := t.read("go.mod")
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	t.replaces = parseModReplaces(string(src))
	return nil
}

// parseModReplaces extracts local directory replacements from a go.mod file's replace directives, mapping module path
// to cleaned slash-separated target path. Module-to-module replacements (with a target version) are ignored.
func parseModReplaces(text string) map[string]string {
	var out map[string]string
	versionless := map[string]bool{}
	add := func(line string) {
		tokens := modTokens(line)
		arrow := -1
		for i, tok := range tokens {
			if tok == "=>" {
				arrow = i
				break
			}
		}
		if (arrow != 1 && arrow != 2) || len(tokens)-arrow-1 != 1 {
			return
		}
		oldMod, target := tokens[0], tokens[arrow+1]
		if !isLocalReplace(target) {
			return
		}
		if versionless[oldMod] && arrow == 2 {
			return
		}
		if out == nil {
			out = map[string]string{}
		}
		out[oldMod] = cleanSlash(target)
		if arrow == 1 {
			versionless[oldMod] = true
		}
	}
	inBlock := false
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(stripModComment(raw))
		if line == "" {
			continue
		}
		if !inBlock {
			rest, ok := cutModKeyword(line, "replace")
			if !ok {
				continue
			}
			if strings.HasPrefix(rest, "(") {
				rest = strings.TrimSpace(rest[1:])
				if before, _, closed := strings.Cut(rest, ")"); closed {
					if before = strings.TrimSpace(before); before != "" {
						add(before)
					}
					continue
				}
				inBlock = true
				if rest != "" {
					add(rest)
				}
				continue
			}
			add(rest)
			continue
		}
		if before, _, closed := strings.Cut(line, ")"); closed {
			if before = strings.TrimSpace(before); before != "" {
				add(before)
			}
			inBlock = false
			continue
		}
		add(line)
	}
	return out
}

// stripModComment removes a // comment outside double-quoted or backtick strings.
func stripModComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		if quote != 0 {
			if quote == '"' && c == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '`' {
			quote = c
			continue
		}
		if c == '/' && i+1 < len(line) && line[i+1] == '/' {
			return line[:i]
		}
	}
	return line
}

// cutModKeyword removes a leading go.mod directive keyword followed by whitespace or "(".
func cutModKeyword(line, kw string) (string, bool) {
	if !strings.HasPrefix(line, kw) || len(line) == len(kw) {
		return "", false
	}
	next := line[len(kw)]
	if next != ' ' && next != '\t' && next != '(' {
		return "", false
	}
	return strings.TrimSpace(line[len(kw):]), true
}

// modTokens splits a go.mod directive line into tokens, unquoting double-quoted and backtick tokens.
func modTokens(line string) []string {
	var out []string
	for i := 0; i < len(line); {
		for i < len(line) && (line[i] == ' ' || line[i] == '\t' || line[i] == '\r') {
			i++
		}
		if i >= len(line) {
			break
		}
		switch line[i] {
		case '"':
			i++
			var b strings.Builder
			for i < len(line) && line[i] != '"' {
				if line[i] == '\\' && i+1 < len(line) {
					i++
				}
				b.WriteByte(line[i])
				i++
			}
			if i < len(line) {
				i++
			}
			out = append(out, b.String())
		case '`':
			i++
			start := i
			for i < len(line) && line[i] != '`' {
				i++
			}
			out = append(out, line[start:i])
			if i < len(line) {
				i++
			}
		default:
			start := i
			for i < len(line) && line[i] != ' ' && line[i] != '\t' && line[i] != '\r' {
				i++
			}
			out = append(out, line[start:i])
		}
	}
	return out
}

func isLocalReplace(target string) bool {
	s := filepath.ToSlash(target)
	return s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") ||
		strings.HasPrefix(s, "/") || filepath.IsAbs(target)
}

func cleanSlash(p string) string { return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p))) }

func parentSlash(p string) string {
	if i := strings.LastIndex(p, "/"); i >= 0 {
		if i == 0 {
			return "/"
		}
		return p[:i]
	}
	return "."
}

func joinSlash(dir, name string) string {
	switch dir {
	case "", ".":
		return name
	case "/":
		return "/" + name
	default:
		return dir + "/" + name
	}
}

// replaceDir resolves an import path in another module through go.mod's local replace directives. It returns false
// when no replace directive matches or the replacement target directory does not exist in this tree.
func (t *tree) replaceDir(path string) (string, bool) {
	bestMod, bestTarget := "", ""
	for mod, target := range t.replaces {
		if path == mod || strings.HasPrefix(path, mod+"/") {
			if len(mod) > len(bestMod) {
				bestMod, bestTarget = mod, target
			}
		}
	}
	if bestMod == "" || !t.hasReplaceTarget(bestTarget) {
		return "", false
	}
	sub := strings.TrimPrefix(path, bestMod)
	if sub == "" {
		return bestTarget, true
	}
	if bestTarget == "." {
		return strings.TrimPrefix(sub, "/"), true
	}
	return cleanSlash(bestTarget + sub), true
}

func (t *tree) hasReplaceTarget(target string) bool {
	for rel := range t.files {
		if t.gone[rel] {
			continue
		}
		c := cleanSlash(rel)
		if target == "." {
			if c != ".." && !strings.HasPrefix(c, "../") {
				return true
			}
			continue
		}
		if c == target || strings.HasPrefix(c, target+"/") {
			return true
		}
	}
	if t.root != "" {
		if info, err := os.Stat(t.diskPath(target)); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

// externalFiles lists the non-test .go files of a replaced external module's package, lazily cached by import path.
func (t *tree) externalFiles(path, extDir string) ([]*File, error) {
	if files, ok := t.external[path]; ok {
		return files, nil
	}
	seen := map[string]bool{}
	var rels []string
	for rel := range t.files {
		if t.gone[rel] {
			continue
		}
		c := cleanSlash(rel)
		if parentSlash(c) != extDir {
			continue
		}
		base := c[strings.LastIndex(c, "/")+1:]
		if !strings.HasSuffix(base, ".go") || strings.HasSuffix(base, "_test.go") ||
			strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
			continue
		}
		seen[c] = true
		rels = append(rels, rel)
	}
	if t.root != "" {
		entries, err := os.ReadDir(t.diskPath(extDir))
		if err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				continue
			}
			rel := joinSlash(extDir, name)
			if seen[cleanSlash(rel)] || t.gone[rel] {
				continue
			}
			rels = append(rels, rel)
		}
	}
	sortStrings(rels)
	p := &Pkg{Rel: extDir, Path: path, tree: t}
	files := make([]*File, 0, len(rels))
	for _, rel := range rels {
		files = append(files, &File{Rel: rel, pkg: p})
	}
	t.external[path] = files
	return files, nil
}

// A head is what load reads of a file: its package clause, package comment and imports, and what its text holds.
type head struct {
	ast         *ast.File
	wire, visit bool // File's
	err         error
}

func (t *tree) head(rel string) head {
	src, err := t.read(rel)
	if err != nil {
		return head{err: err}
	}
	f, err := parser.ParseFile(t.fset, rel, src, parser.ImportsOnly|parser.ParseComments|parser.SkipObjectResolution)
	return head{ast: f, err: err, wire: strings.Contains(string(src), ".Wire"), visit: strings.Contains(string(src), ") Visit")}
}

// load reads the files' heads and groups them by directory.
func (t *tree) load(rels []string) ([]*Pkg, error) {
	sortStrings(rels)
	byDir := map[string]*Pkg{}
	var pkgs []*Pkg
	heads := make([]head, len(rels))
	atOnce(len(rels), func(i int) { heads[i] = t.head(rels[i]) })
	for i, rel := range rels {
		f, err := heads[i].ast, heads[i].err
		if err != nil {
			return nil, err
		}
		dir := ""
		if i := strings.LastIndex(rel, "/"); i >= 0 {
			dir = rel[:i]
		}
		if ast.IsGenerated(f) {
			// Left out of the rules, but a contract's types may be declared there (typeNamed).
			if !strings.HasSuffix(rel, "_test.go") {
				t.generated[dir] = append(t.generated[dir], &File{Rel: rel})
			}
			continue
		}
		p := byDir[dir]
		if p == nil {
			p = &Pkg{Rel: dir, Path: t.module, tree: t}
			if dir != "" {
				p.Path = t.module + "/" + dir
			}
			byDir[dir] = p
			pkgs = append(pkgs, p)
		}
		file := &File{Rel: rel, Test: strings.HasSuffix(rel, "_test.go"), pkg: p,
			wire: heads[i].wire, visit: heads[i].visit}
		name := f.Name.Name
		file.External = file.Test && strings.HasSuffix(name, "_test")
		if !file.External && p.Name == "" {
			p.Name = name
		}
		if f.Doc != nil {
			file.Doc = f.Doc.Text()
		}
		for _, c := range f.Comments {
			if c.Pos() > f.Package {
				break
			}
			for _, line := range c.List {
				if !strings.HasPrefix(line.Text, directivePrefix) {
					continue
				}
				layer := strings.TrimPrefix(line.Text, directivePrefix)
				if strings.HasPrefix(layer, " ") {
					layer = layer[1:]
				} else {
					layer = "" // //persona:layercore is no directive of any layer
				}
				if !file.External {
					p.declared = append(p.declared, directive{layer, t.fset.Position(line.Pos()), c == f.Doc})
				}
			}
		}
		file.Imports = fileImports(t.fset, f)
		p.Files = append(p.Files, file)
	}
	for _, p := range pkgs {
		for _, d := range p.declared {
			if d.placed && knownLayer(d.layer) {
				p.Layer = d.layer
				break
			}
		}
	}
	t.dirs = byDir
	for dir, files := range t.generated {
		p := byDir[dir]
		if p == nil {
			// A package whose files are all generated: a stand-in that holds them, which no rule runs over.
			p = &Pkg{Rel: dir, Path: t.module, tree: t}
			if dir != "" {
				p.Path = t.module + "/" + dir
			}
		}
		for _, f := range files {
			f.pkg = p
		}
	}
	return pkgs, nil
}

// parse reads f in full, once.
func (f *File) parse() error { return parseAll([]*File{f}) }

// parseAll reads files in full, each once, several at a time.
func parseAll(files []*File) error {
	var fresh []*File
	for _, f := range files {
		if f.ast == nil {
			fresh = append(fresh, f)
		}
	}
	asts, errs := make([]*ast.File, len(fresh)), make([]error, len(fresh))
	atOnce(len(fresh), func(i int) {
		t := fresh[i].pkg.tree
		var src []byte
		if src, errs[i] = t.read(fresh[i].Rel); errs[i] == nil {
			asts[i], errs[i] = parser.ParseFile(t.fset, fresh[i].Rel, src, parser.ParseComments|parser.SkipObjectResolution)
		}
	})
	for i, f := range fresh {
		if errs[i] != nil {
			return errs[i]
		}
		f.parsed(asts[i])
	}
	return nil
}

// atOnce calls do for 0 to n-1, eight at a time at most, and returns when all are done. do only writes what is its own.
func atOnce(n int, do func(i int)) {
	const workers = 8
	next, done := make(chan int), make(chan struct{})
	for range min(n, workers) {
		go func() {
			for i := range next {
				do(i)
			}
			done <- struct{}{}
		}()
	}
	for i := range n {
		next <- i
	}
	close(next)
	for range min(n, workers) {
		<-done
	}
}

// parsed keeps a, f in full.
func (f *File) parsed(a *ast.File) {
	t := f.pkg.tree
	f.ast = a
	if len(f.Imports) == 0 && len(a.Imports) > 0 {
		f.Imports = fileImports(t.fset, a)
	}
	t.parsed++
}

func fileImports(fset *token.FileSet, f *ast.File) []Import {
	if len(f.Imports) == 0 {
		return nil
	}
	out := make([]Import, 0, len(f.Imports))
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, "\"`")
		name := ""
		if imp.Name != nil {
			name = imp.Name.Name
		}
		out = append(out, Import{path, name, fset.Position(imp.Pos())})
	}
	return out
}

// Full parses every file of p in full and indexes its declarations.
func (p *Pkg) Full() error {
	if err := parseAll(p.Files); err != nil {
		return err
	}
	p.decls = index(p)
	return nil
}

// pos is where n is, as a position under the tree's root.
func (f *File) pos(n ast.Node) token.Position { return f.pkg.tree.fset.Position(n.Pos()) }

// importName is the name f refers to an import by: its name as written, else the last element of its path (the
// package name for every package of the tree and the standard library; a versioned path's element before /vN).
func importName(imp Import) string {
	if imp.Name != "" {
		return imp.Name
	}
	parts := strings.Split(imp.Path, "/")
	last := parts[len(parts)-1]
	if len(parts) > 1 && len(last) > 1 && last[0] == 'v' && allDigits(last[1:]) {
		last = parts[len(parts)-2]
	}
	return strings.ReplaceAll(last, "-", "")
}

func allDigits(s string) bool {
	_, ok := atoi(s)
	return ok
}
