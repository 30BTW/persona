package archguard

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const (
	syntaxTestBase  = repoModules + "internal/archguardcache/syntaxbase"
	syntaxTestLeaf  = repoModules + "internal/archguardcache/syntaxleaf"
	syntaxTestOther = repoModules + "internal/archguardcache/syntaxother"
	visitorTestCore = repoModules + "internal/archguardcache/visitorcore"
	visitorTestApp  = repoModules + "internal/archguardcache/visitorapp"
)

func syntaxTestPackage(t *testing.T, importPath, name, source string, imports ...string) listedPkg {
	t.Helper()
	dir := t.TempDir()
	file := name + ".go"
	if err := os.WriteFile(filepath.Join(dir, file), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	return listedPkg{
		ImportPath: importPath,
		Dir:        dir,
		GoFiles:    []string{file},
		Imports:    imports,
	}
}

func syntaxTestListed(t *testing.T) map[string]listedPkg {
	t.Helper()
	base := syntaxTestPackage(t, syntaxTestBase, "base", `package syntaxbase

func Value() int { return 1 }
`)
	leaf := syntaxTestPackage(t, syntaxTestLeaf, "leaf", `package syntaxleaf

import "`+syntaxTestBase+`"

func Value() int { return syntaxbase.Value() }
`, syntaxTestBase)
	other := syntaxTestPackage(t, syntaxTestOther, "other", `package syntaxother

func Value() int { return 2 }
`)
	return map[string]listedPkg{
		syntaxTestBase:  base,
		syntaxTestLeaf:  leaf,
		syntaxTestOther: other,
	}
}

func assertSyntaxAvailable(t *testing.T, imp sourceImporter, path string) {
	t.Helper()
	p := imp.pkgs[path]
	if p == nil {
		t.Fatalf("package %s was not loaded", path)
	}
	if p.info == nil {
		t.Fatalf("package %s was loaded without syntax", path)
	}
	if len(p.files) != 1 {
		t.Fatalf("package %s has %d syntax files, want 1", path, len(p.files))
	}
}

func assertSyntaxMissing(t *testing.T, imp sourceImporter, path string) {
	t.Helper()
	p := imp.pkgs[path]
	if p == nil {
		t.Fatalf("package %s was not loaded", path)
	}
	if p.info != nil || p.files != nil {
		t.Fatalf("package %s kept syntax when none was requested", path)
	}
}

func TestSourceTypesLoadUpgradesRequestedSyntax(t *testing.T) {
	for _, tc := range []struct {
		name   string
		judged map[string]bool
	}{
		{name: "all packages", judged: nil},
		{
			name: "named packages",
			judged: map[string]bool{
				syntaxTestBase:  true,
				syntaxTestLeaf:  true,
				syntaxTestOther: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed := syntaxTestListed(t)
			var l sourceLoader

			if _, err := l.load(listed, map[string]bool{}); err != nil {
				t.Fatal(err)
			}
			imp, err := l.load(listed, tc.judged)
			if err != nil {
				t.Fatal(err)
			}
			assertSyntaxAvailable(t, imp, syntaxTestBase)
			assertSyntaxAvailable(t, imp, syntaxTestLeaf)
			assertSyntaxAvailable(t, imp, syntaxTestOther)
			if _, err := imp.Import(syntaxTestLeaf); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSourceTypesLoadStoresSyntaxOnlyForRequested(t *testing.T) {
	listed := syntaxTestListed(t)
	var l sourceLoader
	if _, err := l.load(listed, map[string]bool{}); err != nil {
		t.Fatal(err)
	}

	imp, err := l.load(listed, map[string]bool{syntaxTestLeaf: true})
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxAvailable(t, imp, syntaxTestLeaf)
	assertSyntaxMissing(t, imp, syntaxTestBase)
	assertSyntaxMissing(t, imp, syntaxTestOther)
	if p := l.syntaxPkgs[syntaxTestBase]; p != nil {
		t.Fatal("transitive dependency kept a syntax entry")
	}
	if p := l.pkgs[syntaxTestBase]; p == nil || p.info != nil || p.files != nil {
		t.Fatal("type-only dependency retained syntax")
	}

	imp, err = l.load(listed, map[string]bool{syntaxTestBase: true})
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxAvailable(t, imp, syntaxTestBase)
	assertSyntaxMissing(t, imp, syntaxTestOther)

	imp, err = l.load(listed, map[string]bool{
		syntaxTestBase: true,
		syntaxTestLeaf: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxAvailable(t, imp, syntaxTestBase)
	assertSyntaxAvailable(t, imp, syntaxTestLeaf)
	assertSyntaxMissing(t, imp, syntaxTestOther)
	if _, err := imp.Import(syntaxTestLeaf); err != nil {
		t.Fatal(err)
	}
}

func TestSourceTypesLoadKeepsGenerationsSeparate(t *testing.T) {
	listed := syntaxTestListed(t)
	var l sourceLoader
	if _, err := l.load(listed, map[string]bool{}); err != nil {
		t.Fatal(err)
	}
	syntaxImp, err := l.load(listed, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxAvailable(t, syntaxImp, syntaxTestBase)
	assertSyntaxAvailable(t, syntaxImp, syntaxTestLeaf)
	assertSyntaxAvailable(t, syntaxImp, syntaxTestOther)

	baseImp, err := l.load(listed, map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxMissing(t, baseImp, syntaxTestBase)
	assertSyntaxMissing(t, baseImp, syntaxTestLeaf)
	assertSyntaxMissing(t, baseImp, syntaxTestOther)
	if baseImp.pkgs[syntaxTestLeaf] != l.pkgs[syntaxTestLeaf] {
		t.Fatal("type-only importer did not use the stable type-only entry")
	}

	syntaxImp, err = l.load(listed, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxAvailable(t, syntaxImp, syntaxTestBase)
	assertSyntaxAvailable(t, syntaxImp, syntaxTestLeaf)
	assertSyntaxAvailable(t, syntaxImp, syntaxTestOther)
}

func visitorTestFixture(t *testing.T, suffix string) (map[string]listedPkg, []typedUnit, string) {
	t.Helper()
	corePath := visitorTestCore + "/" + suffix
	appPath := visitorTestApp + "/" + suffix
	core := syntaxTestPackage(t, corePath, "core", `package visitorcore

type Event struct{ ID int }

type Visitor interface {
	Visit(Event)
}
`)
	app := syntaxTestPackage(t, appPath, "app", `package visitorapp

import "`+corePath+`"

type Visitor struct{}

func (Visitor) Visit(event visitorcore.Event) {}
`, corePath)
	listed := map[string]listedPkg{corePath: core, appPath: app}
	units := []typedUnit{
		{path: corePath, layer: "core", files: []string{filepath.Join(core.Dir, core.GoFiles[0])}},
		{path: appPath, layer: "application", files: []string{filepath.Join(app.Dir, app.GoFiles[0])}},
	}
	return listed, units, app.GoFiles[0]
}

func TestTypedCheckDetectsVisitorInAnotherPackage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		preload bool
	}{
		{name: "fresh syntax load"},
		{name: "after type-only load", preload: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listed, units, appFile := visitorTestFixture(t, strings.ReplaceAll(tc.name, " ", "-"))
			if tc.preload {
				if _, err := sourceTypes.load(listed, map[string]bool{}); err != nil {
					t.Fatal(err)
				}
			}
			findings, checked, err := typedCheck(
				units,
				map[string]bool{units[0].path: true},
				map[string]string{units[0].path: "core", units[1].path: "application"},
				nil,
				listed,
			)
			if err != nil {
				t.Fatal(err)
			}
			if checked != len(units) {
				t.Fatalf("checked %d packages, want %d", checked, len(units))
			}
			for _, finding := range findings {
				if finding.rule == "typed-visitor-impl" && filepath.Base(finding.pos.Filename) == appFile {
					return
				}
			}
			var messages []string
			for _, finding := range findings {
				messages = append(messages, finding.rule+": "+finding.msg)
			}
			t.Fatalf("visitor implementation was not reported: %v", messages)
		})
	}
}

func TestSourceTypesLoadConcurrentSyntaxRequests(t *testing.T) {
	listed := syntaxTestListed(t)
	var l sourceLoader
	if _, err := l.load(listed, map[string]bool{}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			judged := map[string]bool{}
			if i%2 == 0 {
				judged = nil
			}
			imp, err := l.load(listed, judged)
			if err != nil {
				t.Errorf("load %d: %v", i, err)
				return
			}
			if judged == nil {
				assertSyntaxAvailable(t, imp, syntaxTestBase)
				assertSyntaxAvailable(t, imp, syntaxTestLeaf)
				assertSyntaxAvailable(t, imp, syntaxTestOther)
			}
		}(i)
	}
	wg.Wait()

	imp, err := l.load(listed, nil)
	if err != nil {
		t.Fatal(err)
	}
	assertSyntaxAvailable(t, imp, syntaxTestBase)
	assertSyntaxAvailable(t, imp, syntaxTestLeaf)
	assertSyntaxAvailable(t, imp, syntaxTestOther)
}
