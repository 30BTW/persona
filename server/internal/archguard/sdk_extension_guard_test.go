package archguard

import (
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	sdkGuardRepo       = "github.com/nwverse/persona"
	sdkGuardModule     = sdkGuardRepo + "/server"
	sdkGuardSDK        = sdkGuardRepo + "/sdk/go"
	sdkGuardPlugins    = sdkGuardModule + "/plugins"    // retired legacy plugin directory; must not return
	sdkGuardExtensions = sdkGuardModule + "/extensions" // holds in-repo standalone standard extension modules
)

// sdkWithin says the import path p is path or a package under it.
func sdkWithin(p, path string) bool { return p == path || strings.HasPrefix(p, path+"/") }

// sdkOwn says the SDK or an extension module may use the package p: the standard library, a third-party module, the SDK,
// or a package of its own (one of mine). Nothing else of this repository.
func sdkOwn(p string, mine ...string) bool {
	if !sdkWithin(p, sdkGuardRepo) || sdkWithin(p, sdkGuardSDK) {
		return true
	}
	return slices.ContainsFunc(mine, func(m string) bool { return sdkWithin(p, m) })
}

// sdkParseImports reads a .go file's imports, whatever its build constraints.
func sdkParseImports(fset *token.FileSet, path string) ([]string, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		return nil, err
	}
	var imps []string
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		imps = append(imps, p)
	}
	return imps, nil
}

// sdkResolved is path's real absolute location, links followed.
func sdkResolved(t *testing.T, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	loc, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// sdkInside says the location path is dir or under it, ignoring case where the file system does by default (macOS,
// Windows).
func sdkInside(path, dir string) bool {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		path, dir = strings.ToLower(path), strings.ToLower(dir)
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// sdkSamePlace says the locations a and b are the same, as sdkInside judges.
func sdkSamePlace(a, b string) bool { return sdkInside(a, b) && sdkInside(b, a) }

// sdkUnbuilt says the go tool never builds the file at path: its name starts with . or _ (an editor's lock or backup). A
// directory so named is read all the same: a package in it can still be imported by its path.
func sdkUnbuilt(path string, d fs.DirEntry) bool {
	if name := d.Name(); d.IsDir() || !strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "_") {
		return false
	}
	info, err := os.Stat(path) // a link: what it leads to
	return d.Type()&fs.ModeSymlink == 0 || err != nil || !info.IsDir()
}

// sdkImports reads what every .go file under dir (the SDK) imports, by file: tests, testdata and every build constraint
// included (a _darwin.go or a `//go:build public` file counts as much as any). WalkDir does not follow links, so a link
// could hide a package; allow only the SDK's local guide link. A file whose imports cannot be read (a template, a broken
// fixture) cannot be built, so it imports nothing.
func sdkImports(t *testing.T, dir string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if sdkUnbuilt(path, d) {
			return nil
		}
		name, _ := filepath.Rel(serverDir, path) // relative to server/
		if d.Type()&fs.ModeSymlink != 0 {
			if filepath.ToSlash(name) == "../sdk/go/AGENTS.md" {
				target, linkErr := os.Readlink(path)
				guide, statErr := os.Lstat(filepath.Join(dir, "CLAUDE.md"))
				if linkErr == nil && target == "CLAUDE.md" && statErr == nil && guide.Mode().IsRegular() {
					return nil
				}
			}
			t.Errorf("%s is a symbolic link: the files of the SDK are its own", name)
			return nil
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		imps, err := sdkParseImports(fset, path)
		if err != nil {
			t.Logf("%s: %v (cannot be built, so it imports nothing)", name, err)
			return nil
		}
		out[name] = imps
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// The SDK is what extensions may use of this repository, let through by its path: every file is read whatever its build
// constraints, and it imports nothing of this repository but itself (no server package). The SDK is the only code of
// this repository a build takes from outside server/: the server's go.mod puts no other local directory outside server/,
// nor a version of this repository's code, in place of a module, and a workspace in the repository (an editor's, say)
// uses only the server and the SDK. An in-repo standard extension module directly under server/extensions/<id> may be
// replaced 1:1 by ./extensions/<id> in server/go.mod so same-source modules build offline, provided its own go.mod and
// every .go file in it satisfy strict isolation (no symlinks, no server/internal or sibling-extension imports, no nested
// sub-modules). So all code in a build of the server is the server's (held by these guards), an audited in-repo
// extension module's, the SDK's or a published module's.
func TestTheSDKStandsAlone(t *testing.T) {
	sdkDir := filepath.Join(serverDir, "..", "sdk", "go")
	repoRootDir := filepath.Join(serverDir, "..")
	for file, imps := range sdkImports(t, sdkDir) {
		for _, p := range imps {
			if !sdkOwn(p) {
				t.Errorf("%s imports %s: the SDK imports nothing of this repository but itself", file, p)
			}
		}
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool:", err)
	}
	if out, err := exec.Command(goBin, "env", "GOWORK").Output(); err != nil {
		t.Fatalf("go env GOWORK: %v", err)
	} else if w := strings.TrimSpace(string(out)); w != "" && w != "off" {
		if sdkInside(sdkResolved(t, w), sdkResolved(t, repoRootDir)) {
			for _, problem := range serverWorkspaceProblems(t, goBin, w, false, sdkResolved(t, serverDir)) {
				t.Error(problem)
			}
		} else { // a developer's own: what is checked in builds without it
			t.Logf("the server builds in the workspace %s, outside the repository: not judged", w)
		}
	}
	out, err := exec.Command(goBin, "mod", "edit", "-json", filepath.Join(serverDir, "go.mod")).Output()
	if err != nil {
		t.Fatalf("go mod edit -json: %v", err)
	}
	var mod struct {
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatal(err)
	}
	serverRoot := sdkResolved(t, serverDir)
	for _, r := range mod.Replace {
		if r.Old.Path == sdkGuardSDK && r.New.Path == "../sdk/go" && r.New.Version == "" {
			continue // the SDK, read by this test
		}
		if matched, problems := validateServerExtensionReplace(goBin, serverRoot, r.Old.Path, r.New.Path, r.New.Version); matched {
			for _, problem := range problems {
				t.Errorf("go.mod replaces %s with %s: %s", r.Old.Path, r.New.Path, problem)
			}
			continue
		}
		if why := sdkBadReplace(r.Old.Path, r.New.Path, r.New.Version); why != "" {
			t.Errorf("go.mod replaces %s with %s: %s", r.Old.Path, strings.TrimSpace(r.New.Path+" "+r.New.Version), why)
		}
	}
}

// validateServerExtensionReplace reports whether a replace entry in server/go.mod matches an exact 1:1 in-repo
// standard extension module (github.com/nwverse/persona/server/extensions/<id> => ./extensions/<id>) and audits that
// extension module's go.mod and Go sources. Entries that do not match the exact 1:1 pattern return matched=false so
// the caller falls through to sdkBadReplace.
func validateServerExtensionReplace(goBin, serverRoot, oldPath, newPath, newVersion string) (matched bool, problems []string) {
	if newVersion != "" {
		return false, nil
	}
	id, ok := strings.CutPrefix(oldPath, sdkGuardExtensions+"/")
	if !ok || id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) {
		return false, nil
	}
	if newPath != "./extensions/"+id {
		return false, nil
	}
	extParent := filepath.Join(serverRoot, "extensions")
	if info, err := os.Lstat(extParent); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return true, []string{"server/extensions is not a real directory"}
	}
	dir := filepath.Join(extParent, id)
	if info, err := os.Lstat(dir); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return true, []string{fmt.Sprintf("extensions/%s is not a real directory", id)}
	}
	realExtParent, err := filepath.EvalSymlinks(extParent)
	if err != nil {
		return true, []string{fmt.Sprintf("resolve server/extensions: %v", err)}
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil || !sdkInside(realDir, realExtParent) {
		return true, []string{fmt.Sprintf("extensions/%s escapes server/extensions", id)}
	}
	gomod := filepath.Join(dir, "go.mod")
	if info, err := os.Lstat(gomod); err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return true, []string{fmt.Sprintf("extensions/%s has no regular go.mod file", id)}
	}
	out, err := exec.Command(goBin, "mod", "edit", "-json", gomod).Output()
	if err != nil {
		return true, []string{fmt.Sprintf("extensions/%s go mod edit -json: %v", id, err)}
	}
	var mod struct {
		Module  struct{ Path string }
		Require []struct{ Path string }
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		return true, []string{fmt.Sprintf("extensions/%s parse go.mod: %v", id, err)}
	}
	if mod.Module.Path != oldPath {
		problems = append(problems, fmt.Sprintf("extensions/%s/go.mod declares module %q, want %q", id, mod.Module.Path, oldPath))
	}
	for _, r := range mod.Require {
		if sdkWithin(r.Path, sdkGuardRepo) && !sdkWithin(r.Path, sdkGuardSDK) {
			problems = append(problems, fmt.Sprintf("extensions/%s requires %s: an extension module may use only the SDK from this repository", id, r.Path))
		}
	}
	for _, r := range mod.Replace {
		if r.Old.Path == sdkGuardSDK && r.New.Path == "../../../sdk/go" && r.New.Version == "" {
			continue // the SDK, from its directory in this repository
		}
		if why := sdkBadReplace(r.Old.Path, r.New.Path, r.New.Version); why != "" {
			problems = append(problems, fmt.Sprintf("extensions/%s replaces %s with %s: %s", id, r.Old.Path,
				strings.TrimSpace(r.New.Path+" "+r.New.Version), why))
		}
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if sdkUnbuilt(path, d) {
			return nil
		}
		rel, _ := filepath.Rel(serverRoot, path)
		rel = filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			problems = append(problems, fmt.Sprintf("%s is a symbolic link: an extension module's files are its own", rel))
			return nil
		}
		if d.IsDir() {
			if path != dir && sdkModuleFile(filepath.Join(path, "go.mod")) {
				problems = append(problems, fmt.Sprintf("%s holds a nested go.mod inside extensions/%s", rel, id))
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		imps, parseErr := sdkParseImports(fset, path)
		if parseErr != nil {
			return nil // cannot be built, so it imports nothing
		}
		for _, imp := range imps {
			if !sdkOwn(imp, oldPath) {
				problems = append(problems, fmt.Sprintf("%s imports %s: an extension module may import only stdlib, third-party modules, the SDK, or itself", rel, imp))
			}
		}
		return nil
	})
	if err != nil {
		problems = append(problems, fmt.Sprintf("walk extensions/%s: %v", id, err))
	}
	return true, problems
}

// sdkBadReplace says why a replace (other than the SDK's own) would bring code past these guards, "" if it does not: a
// directory is code from elsewhere under a module's path; a version of this repository's own modules, or one for the
// SDK, is this repository's code under another path, or an SDK this test has not read.
func sdkBadReplace(old, newPath, newVersion string) string {
	switch {
	case newVersion == "":
		return "only the SDK comes from a directory"
	case sdkWithin(newPath, sdkGuardRepo):
		return "a version of this repository's own code would come in under another path"
	case sdkWithin(old, sdkGuardSDK):
		return "the SDK is the one in sdk/go"
	}
	return ""
}

// serverWorkspaceProblems holds the workspace the server builds in to the server and the SDK, replacing modules only as
// go.mod may: a workspace builds code from elsewhere as a module's. A nested module's own workspace (nested) may use
// anything but the server.
func serverWorkspaceProblems(t *testing.T, goBin, file string, nested bool, serverRoot string) []string {
	t.Helper()
	out, err := exec.Command(goBin, "work", "edit", "-json", file).Output()
	if err != nil {
		t.Fatalf("go work edit -json %s: %v", file, err)
	}
	var w struct {
		Use     []struct{ DiskPath string }
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out, &w); err != nil {
		t.Fatal(err)
	}
	var problems []string
	allowed := []string{serverRoot, sdkResolved(t, filepath.Join(serverDir, "..", "sdk", "go"))}
	for _, u := range w.Use {
		p := u.DiskPath
		if !filepath.IsAbs(p) {
			p = filepath.Join(filepath.Dir(file), p)
		}
		loc, err := filepath.EvalSymlinks(p)
		switch {
		case nested && (err != nil || sdkSamePlace(loc, serverRoot)):
			problems = append(problems, fmt.Sprintf("the workspace %s uses %s: a module of its own would use the server's code past these guards",
				file, u.DiskPath))
		case !nested && (err != nil || !slices.Contains(allowed, loc)):
			problems = append(problems, fmt.Sprintf("the workspace %s uses %s: the server builds in a workspace of the server and the SDK only",
				file, u.DiskPath))
		}
	}
	for _, r := range w.Replace {
		if why := sdkBadReplace(r.Old.Path, r.New.Path, r.New.Version); why != "" {
			problems = append(problems, fmt.Sprintf("the workspace %s replaces %s with %s: %s", file, r.Old.Path,
				strings.TrimSpace(r.New.Path+" "+r.New.Version), why))
		}
	}
	return problems
}

// TestServerTreeIsolationAndNoLegacyPlugins guards the server tree boundaries formerly kept in server/plugins/guard_test.go:
//   - the retired server/plugins/ directory must not return, and no package may import github.com/nwverse/persona/server/plugins;
//   - no package outside a program's tree (cmd/<program>/…) imports one of that program's packages (cmd/internal is shared
//     by cmd/ programs and is no single program's tree);
//   - no symbolic link brings a program's files or unread code (outside server/ or inside a nested module) into another
//     part of the server, and a compatibility alias directly in cmd/ only links to a program directly in cmd/;
//   - a nested module under server/ (which the walk skips) does not require the server's code or replace modules with
//     arbitrary local directories, nor does a go.work workspace of its own.
func TestServerTreeIsolationAndNoLegacyPlugins(t *testing.T) {
	root := sdkResolved(t, serverDir)
	for _, problem := range serverTreeIsolationProblems(t, root) {
		t.Error(problem)
	}
}

func serverTreeIsolationProblems(t *testing.T, root string) []string {
	t.Helper()
	var problems []string
	cmdDir := filepath.Join(root, "cmd")
	if resolvedCmd, err := filepath.EvalSymlinks(cmdDir); err == nil {
		cmdDir = resolvedCmd
	}
	if _, err := os.Lstat(filepath.Join(root, "plugins")); err == nil {
		problems = append(problems, "server/plugins exists: the legacy server/plugins layout is retired; place new extensions under extensions/<id>/ (or audited server/extensions/<id>/)")
	} else if !os.IsNotExist(err) {
		t.Fatal(err)
	}
	toolDirs := sdkGoToolDirs(t)
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() && slices.ContainsFunc(toolDirs, func(dir string) bool { return sdkSamePlace(path, dir) }) {
			return filepath.SkipDir // a module cache or Go's own tree inside the checkout: published code, not the server's
		}
		if d.IsDir() && path != root {
			if gomod := filepath.Join(path, "go.mod"); sdkModuleFile(gomod) {
				problems = append(problems, nestedServerModuleProblems(t, rel, gomod)...)
				if gowork := filepath.Join(path, "go.work"); sdkModuleFile(gowork) { // a module may be built in its own
					problems = append(problems, serverWorkspaceProblems(t, sdkGoBinOrSkip(t), gowork, true, root)...)
				}
				return filepath.SkipDir // a module of its own (extensions/<id>, say): serverLinkProblems holds links into it
			}
		}
		if sdkUnbuilt(path, d) {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			problems = append(problems, serverLinkProblems(t, rel, path, root, cmdDir)...)
			if !strings.HasSuffix(path, ".go") { // a linked .go file is read like any: the go tool reads through it
				return nil
			}
		} else if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		imps, err := sdkParseImports(fset, path)
		if err != nil { // a template or a broken fixture: it cannot be built, so it imports nothing
			t.Logf("%s: %v (cannot be built, so it imports nothing)", rel, err)
			return nil
		}
		program := "" // the program whose tree the file is in; cmd/internal is shared by the programs, so it is none
		if len(parts) >= 3 && parts[0] == "cmd" && parts[1] != "internal" {
			program = sdkGuardModule + "/cmd/" + parts[1]
		}
		for _, p := range imps {
			switch {
			case sdkWithin(p, sdkGuardPlugins):
				problems = append(problems, fmt.Sprintf("%s imports %s: server/plugins is retired; use extensions/<id>/ or server/extensions/<id>/", rel, p))
			case sdkWithin(p, sdkGuardModule+"/cmd") && !sdkWithin(p, program) && !sdkWithin(p, sdkGuardModule+"/cmd/internal"):
				problems = append(problems, fmt.Sprintf("%s imports %s: a program's packages are its own (only its tree in cmd/ imports them)", rel, p))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

func TestServerTreeIsolationRules(t *testing.T) {
	writeFile := func(t *testing.T, root, rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("rejects reintroduced server/plugins dir and imports", func(t *testing.T) {
		root := sdkResolved(t, t.TempDir())
		writeFile(t, root, "plugins/foo/foo.go", "package foo\n")
		writeFile(t, root, "internal/hub/bad.go", "package hub\n\nimport _ "+strconv.Quote(sdkGuardPlugins+"/foo")+"\n")
		got := strings.Join(serverTreeIsolationProblems(t, root), "\n")
		for _, want := range []string{"server/plugins exists", "imports " + sdkGuardPlugins + "/foo"} {
			if !strings.Contains(got, want) {
				t.Errorf("expected violation containing %q, got:\n%s", want, got)
			}
		}
	})

	t.Run("rejects cross-program cmd imports and allows cmd/internal", func(t *testing.T) {
		root := sdkResolved(t, t.TempDir())
		writeFile(t, root, "cmd/internal/shared/shared.go", "package shared\n")
		writeFile(t, root, "cmd/progA/sub/sub.go", "package sub\n")
		writeFile(t, root, "cmd/progB/main.go",
			"package main\n\nimport (\n\t_ "+strconv.Quote(sdkGuardModule+"/cmd/internal/shared")+"\n\t_ "+strconv.Quote(sdkGuardModule+"/cmd/progA/sub")+"\n)\n")
		got := serverTreeIsolationProblems(t, root)
		if len(got) != 1 || !strings.Contains(got[0], "cmd/progA/sub") {
			t.Fatalf("expected only cmd/progA/sub violation, got: %q", got)
		}
	})
}

// serverLinkProblems holds a symbolic link in the server: it may not lead into a program's tree in cmd/ from outside it
// (a compatibility alias directly in cmd/ to a program directly in cmd/ aside), nor to code these guards do not read
// (outside the server, or in a module of its own under it, which the go tool builds as the server's through the link
// all the same). Code is a .go file, by the link's name or the target's, or a directory with a .go file or a link in
// it. Links to data, and links that lead nowhere, carry no code.
func serverLinkProblems(t *testing.T, rel, path, root, cmdDir string) []string {
	t.Helper()
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil
	}
	info, err := os.Stat(target)
	if err != nil {
		return nil
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) == 2 && parts[0] == "cmd" && info.IsDir() && !sdkSamePlace(filepath.Dir(sdkResolved(t, target)), cmdDir) {
		to, _ := filepath.Rel(root, sdkResolved(t, target))
		return []string{fmt.Sprintf("cmd/%s links to %s: a compatibility alias leads to a program directly in cmd/", parts[1], to)}
	}
	codeFile := !info.IsDir() && (strings.HasSuffix(path, ".go") || strings.HasSuffix(target, ".go"))
	switch {
	case sdkInside(target, cmdDir) && (info.IsDir() || codeFile) && !sdkSameProgram(rel, target, root):
		return []string{fmt.Sprintf("%s links into cmd/: a program's files are its own", rel)}
	case sdkUnread(target, root) && (codeFile || info.IsDir() && sdkHoldsCode(target)):
		return []string{fmt.Sprintf("%s links to code these guards do not read (outside server/, or in a module of its own)", rel)}
	}
	return nil
}

// sdkGoToolDirs are the go tool's own directories (the module cache and GOROOT), wherever they are.
func sdkGoToolDirs(t *testing.T) []string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		return nil
	}
	out, err := exec.Command(goBin, "env", "GOMODCACHE", "GOROOT").Output()
	if err != nil {
		t.Fatalf("go env: %v", err)
	}
	var dirs []string
	for _, d := range strings.Split(strings.TrimSpace(string(out)), "\n") { // one per line: a path may hold spaces
		if loc, err := filepath.EvalSymlinks(d); err == nil {
			dirs = append(dirs, loc)
		}
	}
	return dirs
}

// sdkGoBinOrSkip is the go tool; without one the test is skipped.
func sdkGoBinOrSkip(t *testing.T) string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool:", err)
	}
	return goBin
}

// nestedServerModuleProblems holds a module of its own under the server (rel is its directory): it may not use the
// server's code, which it would build past these guards (Go's internal rule judges by import path, so it could reach
// server/internal too), nor code from a directory in place of a module.
func nestedServerModuleProblems(t *testing.T, rel, gomod string) []string {
	t.Helper()
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go tool:", err)
	}
	out, err := exec.Command(goBin, "mod", "edit", "-json", gomod).Output()
	if err != nil {
		return []string{fmt.Sprintf("%s: go mod edit -json: %v", rel, err)}
	}
	var mod struct {
		Require []struct{ Path string }
		Replace []struct {
			Old, New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal(out, &mod); err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, r := range mod.Require {
		if sdkWithin(r.Path, sdkGuardRepo) && !sdkWithin(r.Path, sdkGuardSDK) {
			problems = append(problems, fmt.Sprintf("%s is a module of its own that requires %s: it would use this repository's code past these guards",
				rel, r.Path))
		}
	}
	for _, r := range mod.Replace {
		if r.Old.Path == sdkGuardSDK && r.New.Version == "" {
			continue // the SDK, from its directory
		}
		if why := sdkBadReplace(r.Old.Path, r.New.Path, r.New.Version); why != "" {
			problems = append(problems, fmt.Sprintf("%s is a module of its own that replaces %s with %s: %s", rel, r.Old.Path,
				strings.TrimSpace(r.New.Path+" "+r.New.Version), why))
		}
	}
	return problems
}

// sdkModuleFile says path is a go.mod as the go tool counts one: a file (a directory so named is not).
func sdkModuleFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// sdkUnread says the guards do not read the location path: it is outside root (the server), or in a module of its own
// under it, which TestServerTreeIsolationAndNoLegacyPlugins skips.
func sdkUnread(path, root string) bool {
	if !sdkInside(path, root) {
		return true
	}
	for dir := path; !sdkSamePlace(dir, root); dir = filepath.Dir(dir) {
		if sdkModuleFile(filepath.Join(dir, "go.mod")) {
			return true
		}
	}
	return false
}

// sdkSameProgram says the link at rel (relative to the server) may lead to target in cmd/: it is in the same program's
// tree, or it is a compatibility alias directly in cmd/ for a program directly in cmd/.
func sdkSameProgram(rel, target, root string) bool {
	to, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	from, dest := strings.Split(filepath.ToSlash(rel), "/"), strings.Split(filepath.ToSlash(to), "/")
	if from[0] != "cmd" {
		return false
	}
	if len(from) == 2 && len(dest) == 2 { // cmd/personad → cmd/personad
		return true
	}
	return len(from) >= 3 && len(dest) >= 2 && from[1] == dest[1]
}

// sdkHoldsCode says the directory dir has a .go file or a link (which could lead to one) anywhere in it.
func sdkHoldsCode(dir string) bool {
	found := false
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.Type()&fs.ModeSymlink != 0 || !d.IsDir() && strings.HasSuffix(path, ".go") {
			found = true // what cannot be read could hold code too
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// TestServerExtensionReplaceGuard verifies that server/go.mod directory replacements are accepted only for verified
// 1:1 in-repo standard extension modules and that aliases, traversals, symlinks, nested sub-modules and forbidden
// imports are all rejected.
func TestServerExtensionReplaceGuard(t *testing.T) {
	goBin := sdkGoBinOrSkip(t)
	writeFile := func(t *testing.T, root, rel, body string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	newValidRoot := func(t *testing.T, id string) string {
		t.Helper()
		root := t.TempDir()
		writeFile(t, root, "extensions/"+id+"/go.mod",
			"module "+sdkGuardExtensions+"/"+id+"\n\ngo 1.25.0\n\nrequire "+sdkGuardSDK+" v0.0.0\n\nreplace "+sdkGuardSDK+" => ../../../sdk/go\n")
		writeFile(t, root, "extensions/"+id+"/pkg.go",
			"package "+id+"\n\nimport (\n\t_ \"fmt\"\n\t_ \""+sdkGuardSDK+"/wire\"\n\t_ \""+sdkGuardExtensions+"/"+id+"/sub\"\n)\n")
		writeFile(t, root, "extensions/"+id+"/sub/sub.go", "package sub\n")
		return root
	}

	t.Run("valid 1:1 in-repo extension module passes", func(t *testing.T) {
		root := newValidRoot(t, "sample")
		matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
		if !matched || len(problems) != 0 {
			t.Fatalf("matched=%v problems=%q, want matched=true and no problems", matched, problems)
		}
	})

	t.Run("non-matching replacements fall through to sdkBadReplace", func(t *testing.T) {
		root := newValidRoot(t, "sample")
		for _, tc := range []struct {
			name, oldPath, newPath, newVersion string
		}{
			{"foreign alias to extension dir", "example.com/foo", "./extensions/sample", ""},
			{"mismatched extension alias", sdkGuardExtensions + "/other", "./extensions/sample", ""},
			{"subpath inside extensions", sdkGuardExtensions + "/sample/sub", "./extensions/sample/sub", ""},
			{"parent traversal", sdkGuardExtensions + "/..", "./extensions/..", ""},
			{"non-extension local dir", sdkGuardModule + "/internal/hub", "./internal/hub", ""},
			{"plugins local dir", sdkGuardPlugins + "/sample", "./plugins/sample", ""},
			{"versioned repo replace", "example.com/foo", sdkGuardExtensions + "/sample", "v0.1.0"},
		} {
			matched, problems := validateServerExtensionReplace(goBin, root, tc.oldPath, tc.newPath, tc.newVersion)
			if matched || len(problems) != 0 {
				t.Errorf("%s: matched=%v problems=%q, want matched=false", tc.name, matched, problems)
			}
			if why := sdkBadReplace(tc.oldPath, tc.newPath, tc.newVersion); why == "" {
				t.Errorf("%s: sdkBadReplace unexpectedly allowed it", tc.name)
			}
		}
	})

	t.Run("rejects missing go.mod", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "extensions/sample/pkg.go", "package sample\n")
		matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
		if !matched || len(problems) == 0 {
			t.Fatalf("expected missing go.mod failure, got matched=%v problems=%q", matched, problems)
		}
	})

	t.Run("rejects mismatched module path in go.mod", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "extensions/sample/go.mod", "module example.com/wrong\n\ngo 1.25.0\n")
		matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
		if !matched || len(problems) == 0 {
			t.Fatalf("expected module path mismatch failure, got matched=%v problems=%q", matched, problems)
		}
	})

	t.Run("rejects forbidden repo require in extension go.mod", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "extensions/sample/go.mod",
			"module "+sdkGuardExtensions+"/sample\n\ngo 1.25.0\n\nrequire "+sdkGuardModule+" v0.0.0\n")
		matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
		if !matched || len(problems) == 0 {
			t.Fatalf("expected forbidden require failure, got matched=%v problems=%q", matched, problems)
		}
	})

	t.Run("rejects arbitrary sdk directory replace in extension go.mod", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, root, "extensions/sample/go.mod",
			"module "+sdkGuardExtensions+"/sample\n\ngo 1.25.0\n\nreplace "+sdkGuardSDK+" => ../evil\n")
		matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
		if !matched || len(problems) == 0 {
			t.Fatalf("expected evil sdk replace failure, got matched=%v problems=%q", matched, problems)
		}
	})

	t.Run("rejects forbidden imports in extension sources and tests", func(t *testing.T) {
		for _, tc := range []struct {
			name, file, imp string
		}{
			{"internal import under windows tag", "extensions/sample/win_windows.go", sdkGuardModule + "/internal/hub"},
			{"plugins import in test file", "extensions/sample/sample_test.go", sdkGuardPlugins + "/other"},
			{"sibling extension import", "extensions/sample/sib.go", sdkGuardExtensions + "/other"},
		} {
			root := newValidRoot(t, "sample")
			writeFile(t, root, tc.file, "package sample\n\nimport _ "+strconv.Quote(tc.imp)+"\n")
			matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
			if !matched || len(problems) == 0 {
				t.Errorf("%s: expected forbidden import failure, got matched=%v problems=%q", tc.name, matched, problems)
			}
		}
	})

	t.Run("rejects nested go.mod inside extension", func(t *testing.T) {
		root := newValidRoot(t, "sample")
		writeFile(t, root, "extensions/sample/sub/go.mod", "module example.com/hidden\n\ngo 1.25.0\n")
		matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
		if !matched || len(problems) == 0 {
			t.Fatalf("expected nested go.mod failure, got matched=%v problems=%q", matched, problems)
		}
	})

	if runtime.GOOS != "windows" {
		t.Run("rejects symlink inside extension or symlinked extension dir", func(t *testing.T) {
			root := newValidRoot(t, "sample")
			outside := t.TempDir()
			writeFile(t, outside, "evil.go", "package sample\n")
			if err := os.Symlink(filepath.Join(outside, "evil.go"), filepath.Join(root, "extensions", "sample", "link.go")); err != nil {
				t.Fatal(err)
			}
			matched, problems := validateServerExtensionReplace(goBin, root, sdkGuardExtensions+"/sample", "./extensions/sample", "")
			if !matched || len(problems) == 0 {
				t.Fatalf("expected file symlink failure, got matched=%v problems=%q", matched, problems)
			}

			root2 := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root2, "extensions"), 0o755); err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(t.TempDir(), "real")
			writeFile(t, target, "go.mod", "module "+sdkGuardExtensions+"/sample\n\ngo 1.25.0\n")
			if err := os.Symlink(target, filepath.Join(root2, "extensions", "sample")); err != nil {
				t.Fatal(err)
			}
			matched, problems = validateServerExtensionReplace(goBin, root2, sdkGuardExtensions+"/sample", "./extensions/sample", "")
			if !matched || len(problems) == 0 {
				t.Fatalf("expected dir symlink failure, got matched=%v problems=%q", matched, problems)
			}
		})
	}
}
