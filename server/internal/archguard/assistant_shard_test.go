package archguard

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
)

// The assistant root package's tests carry opt-in shard tags while the package is being split (#22546,
// docs/operations/testing.md "Shard tags for the assistant root package's tests"): a test file of one of these
// clusters starts with `//go:build !assistant_shard || assistant_<cluster>`, so a default build compiles every
// file and `-tags assistant_shard,assistant_<cluster>` compiles the untagged files and that cluster's tests only.
// Helpers that tests outside a cluster also use live in testkit_*_test.go files, which every shard compiles: they
// carry no shard tag and hold no Test, Benchmark, Fuzz or Example function. Drop a cluster here only together with
// its tags.
var assistantShardClusters = []string{"todo", "fleet", "inbox", "task", "supervise", "conversation"}

var (
	shardTagRE      = regexp.MustCompile(`\bassistant_[A-Za-z0-9_]+\b`)
	shardClauseRE   = regexp.MustCompile(`^!assistant_shard \|\| assistant_([a-z]+)$`)
	shardCombinedRE = regexp.MustCompile(`^.+ && \(!assistant_shard \|\| assistant_([a-z]+)\)$`)
	testFuncNameRE  = regexp.MustCompile(`^(Test|Benchmark|Fuzz|Example)([A-Z0-9_]|$)`)
)

func TestAssistantShardTags(t *testing.T) {
	names, err := filepath.Glob(filepath.Join("..", "assistant", "*.go"))
	if err != nil || len(names) == 0 {
		t.Fatalf("no files in internal/assistant: %v", err)
	}
	files := map[string]string{}
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		files[filepath.Base(n)] = string(b)
	}
	for _, p := range assistantShardProblems(files) {
		t.Error(p)
	}
}

// assistantShardProblems checks the root package's files, by base name: shard tags only on test files, only the
// known clusters, only in the `!assistant_shard || assistant_<cluster>` clause (alone or after another
// constraint), and testkit files untagged and free of test functions.
func assistantShardProblems(files map[string]string) []string {
	var out []string
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		src := files[name]
		isTest := strings.HasSuffix(name, "_test.go")
		build := ""
		for _, l := range strings.Split(src, "\n") {
			if strings.HasPrefix(l, "package ") {
				break
			}
			if strings.HasPrefix(l, "//go:build ") {
				build = strings.TrimPrefix(l, "//go:build ")
			}
		}
		if tags := shardTagRE.FindAllString(build, -1); len(tags) > 0 {
			cluster := ""
			if m := shardClauseRE.FindStringSubmatch(build); m != nil {
				cluster = m[1]
			} else if m := shardCombinedRE.FindStringSubmatch(build); m != nil {
				cluster = m[1]
			}
			switch {
			case !isTest:
				out = append(out, "internal/assistant/"+name+": shard tags are for test files only")
			case cluster == "" || len(tags) != 2:
				out = append(out, "internal/assistant/"+name+": the shard constraint must be `!assistant_shard || assistant_<cluster>`, "+
					"alone or as `<constraint> && (!assistant_shard || assistant_<cluster>)`, not "+build)
			case !slices.Contains(assistantShardClusters, cluster):
				out = append(out, "internal/assistant/"+name+": unknown shard cluster "+cluster+" (known: "+
					strings.Join(assistantShardClusters, ", ")+")")
			}
			if strings.HasPrefix(name, "testkit_") {
				out = append(out, "internal/assistant/"+name+": a testkit file carries no shard tag; every shard compiles it")
			}
		}
		if !isTest || !strings.HasPrefix(name, "testkit_") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.SkipObjectResolution)
		if err != nil {
			out = append(out, "internal/assistant/"+name+": "+err.Error())
			continue
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && testFuncNameRE.MatchString(fd.Name.Name) {
				out = append(out, "internal/assistant/"+name+": "+fd.Name.Name+" in a testkit file; testkit files hold helpers only, "+
					"put the test in a test file of its cluster")
			}
		}
	}
	return out
}

func TestAssistantShardTagsPlanted(t *testing.T) {
	const tagged = "//go:build !assistant_shard || assistant_todo\n\npackage assistant\n"
	files := map[string]string{
		"todos_test.go":            tagged + "\nfunc TestTodo(t *testing.T) {}\n",
		"eval_live_test.go":        "//go:build eval && (!assistant_shard || assistant_inbox)\n\npackage assistant\n",
		"untagged_test.go":         "package assistant\n",
		"testkit_ok_test.go":       "package assistant\n\nfunc newThing() {}\n\nfunc (x thing) TestLike() {}\n",
		"service.go":               "//go:build !assistant_shard || assistant_todo\n\npackage assistant\n",
		"weather_test.go":          "//go:build !assistant_shard || assistant_weather\n\npackage assistant\n",
		"backwards_test.go":        "//go:build assistant_todo || !assistant_shard\n\npackage assistant\n",
		"two_test.go":              "//go:build !assistant_shard || assistant_todo || assistant_fleet\n\npackage assistant\n",
		"testkit_tagged_test.go":   tagged,
		"testkit_withtest_test.go": "package assistant\n\nfunc TestHidden(t *testing.T) {}\n\nfunc BenchmarkHidden(b *testing.B) {}\n",
	}
	got := assistantShardProblems(files)
	want := []string{
		"backwards_test.go: the shard constraint must be",
		"service.go: shard tags are for test files only",
		"testkit_tagged_test.go: a testkit file carries no shard tag",
		"testkit_withtest_test.go: TestHidden in a testkit file",
		"testkit_withtest_test.go: BenchmarkHidden in a testkit file",
		"two_test.go: the shard constraint must be",
		"weather_test.go: unknown shard cluster weather",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(got), len(want), strings.Join(got, "\n"))
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.HasPrefix(g, "internal/assistant/"+w) }) {
			t.Errorf("missing problem %q in:\n%s", w, strings.Join(got, "\n"))
		}
	}
}
