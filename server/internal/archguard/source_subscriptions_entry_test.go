package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The extension manager reaches the source subscriptions through extmgr/sourcesubs (#44694), so they can move out of
// the server without the manager changing at every place that uses them.
const (
	sourceSubsRoot = "internal/extmgr"
	sourceSubsHome = "sourcesubs/"
)

// sourceSubsImporters are the packages behind that entry, each with the one production file of the manager that still
// imports it. The list only gets shorter.
var sourceSubsImporters = map[string]string{
	"internal/subscriptions":   "subscriptions.go", // makes the service and wires it to the manager
	"internal/subscriptionsui": "inbox_sources.go", // fills in the built-in sources' rows
}

// sourceSubsFindings lists the packages behind the entry that f, a production file named name under the manager's root,
// imports past it, and those it may import.
func sourceSubsFindings(name string, f *ast.File) (past, allowed []string) {
	if strings.HasPrefix(name, sourceSubsHome) {
		return nil, nil
	}
	for _, spec := range f.Imports {
		at, _ := strconv.Unquote(spec.Path.Value)
		pkg := strings.TrimPrefix(at, "github.com/nwverse/persona/server/")
		switch file, behind := sourceSubsImporters[pkg]; {
		case behind && file == name:
			allowed = append(allowed, pkg)
		case behind:
			past = append(past, pkg)
		}
	}
	return past, allowed
}

func TestManagerReachesSubscriptionsThroughOneEntry(t *testing.T) {
	t.Parallel()
	root := filepath.Join(serverDir, filepath.FromSlash(sourceSubsRoot))
	used := map[string]bool{}
	err := sourceScan{root: root, mode: parser.ImportsOnly}.each(func(f scannedFile) error {
		if f.err != nil {
			return f.err
		}
		rel, err := filepath.Rel(root, f.path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(rel)
		past, allowed := sourceSubsFindings(name, f.ast)
		for _, pkg := range past {
			t.Errorf("%s/%s imports %s: ask extmgr/sourcesubs (the manager's subs and sources()) instead", sourceSubsRoot, name, pkg)
		}
		for _, pkg := range allowed {
			used[pkg] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for pkg, file := range sourceSubsImporters {
		if !used[pkg] {
			t.Errorf("%s/%s does not import %s any more: take it off sourceSubsImporters", sourceSubsRoot, file, pkg)
		}
	}
}

func TestManagerImportsPastTheSubscriptionsEntryAreFound(t *testing.T) {
	const internal = `"github.com/nwverse/persona/server/internal/`
	for _, tc := range []struct {
		name, imp     string
		past, allowed int
	}{
		{"manager.go", internal + `subscriptions"`, 1, 0},
		{"manager.go", `subs ` + internal + `subscriptions"`, 1, 0},
		{"subscriptions.go", internal + `subscriptions"`, 0, 1},
		{"subscriptions.go", internal + `subscriptionsui"`, 1, 0},
		{"inbox_sources.go", internal + `subscriptions"`, 1, 0},
		{"mailhost/subscriptions.go", internal + `subscriptions"`, 1, 0},
		{"sourcesubs/tools.go", internal + `subscriptions"`, 0, 0},
		{"manager.go", internal + `extmgr/sourcesubs"`, 0, 0},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), tc.name, "package extmgr\nimport "+tc.imp, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		if past, allowed := sourceSubsFindings(tc.name, f); len(past) != tc.past || len(allowed) != tc.allowed {
			t.Errorf("%s with %s: past %q, allowed %q", tc.name, tc.imp, past, allowed)
		}
	}
}

// sourceSubsShaping turns recipes into arguments and answers into items (#44694). It works on values alone, so it may
// reach nothing that calls a connector or keeps anything: only the libraries here and the contracts.
const sourceSubsShaping = "internal/subscriptions/shaping"

var sourceSubsShapingLibraries = []string{"internal/jsonsubset", "internal/lazyre"}

func TestSubscriptionShapingWorksOnValuesAlone(t *testing.T) {
	t.Parallel()
	contracts := readList(t, "contracts.txt")
	for _, dep := range serverImportGraph(t).nonStandardDeps(t, sourceSubsShaping) {
		rel, inServer := strings.CutPrefix(dep, modulePath)
		switch {
		case dep == importPath(sourceSubsShaping), !inServer && !strings.HasPrefix(dep, repoPath):
		case slices.Contains(contracts, dep), slices.Contains(contracts, rel), slices.Contains(sourceSubsShapingLibraries, rel):
		default:
			t.Errorf("%s depends on %s: it shapes values, so the call, the store and what they need stay in internal/subscriptions", sourceSubsShaping, dep)
		}
	}
}
