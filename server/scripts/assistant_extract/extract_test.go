package main

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// toySrc is testdata/toy's absolute path, taken while the test binary's directory is still the package's.
var toySrc = sync.OnceValue(func() string {
	src, err := filepath.Abs("testdata/toy")
	if err != nil {
		panic(err)
	}
	return src
})

// copyToy copies testdata/toy, a small module whose package svc stands for the assistant's root package, into a
// temporary directory and works there.
func copyToy(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("no go command")
	}
	src := toySrc() // absolute, read before any t.Chdir: a test may copy the toy twice
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dst)
	return dst
}

func toyOptions() options {
	return options{dir: "svc", to: "svc/knowledge", set: []string{"kb.go", "kb_"}, trim: "kb", mapFile: "map.txt"}
}

func mustRun(t *testing.T, mode string) string {
	t.Helper()
	var b bytes.Buffer
	if err := run(toyOptions(), mode, &b); err != nil {
		t.Fatalf("%s: %v", mode, err)
	}
	return b.String()
}

func TestReportNamesWhatTheSetNeedsAndGives(t *testing.T) {
	copyToy(t)
	report := mustRun(t, "report")
	for _, want := range []string{
		"set: 4 source files (45 lines), 0 test files (0 lines); rest: 2 files",
		"state (Service fields that become the component's): kb, kbMu",
		"- method language -> Base.Lang func() string: 1 uses in kb.go",
		"- field logf -> Base.Logf func(format string, args ...any): 2 uses in kb.go, kb_feed.go",
		"- method recordingDays -> Host.RecordingDays func(n int) []string: 2 uses in kb.go, kb_feed.go",
		// a host line renames the Host method, an ident line sends a root helper to another package, and an export
		// line names what the rest of the package reads it under (map.txt)
		"- method zoneName -> Host.Zone func() string: 1 uses in kb_zone.go",
		"- func clip (service.go): 1 uses in kb_zone.go; map: textx.Clip",
		"- Service method kbStamp (kb_zone.go) -> s.knowledge.Mark: 1 uses in other.go",
		"- var oneLine (service.go): 1 uses in kb.go; forwarder: textx.OneLine",
		"- Service method kbAdd (kb.go) -> s.knowledge.Add: 2 uses in other.go",
		"- func kbDays (kb_days.go) -> knowledge.Days: 1 uses in other.go",
		"- Service method kbSummary (kb.go) -> s.knowledge.Summary: 1 uses in service.go",
		"left out on this platform (moved, package clause only): kb_other.go",
		"## TODO (0)",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	if again := mustRun(t, "report"); again != report {
		t.Errorf("a second run reported differently:\n%s", again)
	}
}

func TestRewriteMovesTheSetAndTheResultBuilds(t *testing.T) {
	dir := copyToy(t)
	todo := mustRun(t, "rewrite")
	if !strings.Contains(todo, "construct the component in New: s.knowledge = knowledge.New(knowledgeHost{s})") {
		t.Errorf("the TODO list lacks the constructor:\n%s", todo)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, gone := range []string{"svc/kb.go", "svc/kb_days.go", "svc/kb_feed.go", "svc/kb_other.go"} {
		if _, err := os.Stat(filepath.Join(dir, gone)); err == nil {
			t.Errorf("%s is still there", gone)
		}
	}
	for file, wants := range map[string][]string{
		"svc/knowledge/kb.go": {
			"package knowledge",
			"// Add adds a note.\nfunc (c *Component) Add(note string) {",
			"c.kb.notes = append(c.kb.notes, textx.OneLine(note))",
			`c.host.Logf("kb: %d notes", len(c.kb.notes))`,
			"return c.host.Lang() + \": \" + strings.Join(c.kb.notes, \"; \") + \" \" + Days(c.host.RecordingDays(2))",
		},
		"svc/knowledge/kb_days.go": {"func Days(days []string) string", "func (s *Component) kbCount() int {"},
		// A *Service held in a set type: the field is a *Component, and what is reached through it goes through Host.
		"svc/knowledge/kb_feed.go": {"type kbFeed struct{ s *Component }", `f.s.host.Logf("kb: feed of %d", len(f.s.kb.notes))`,
			"return f.s.Summary() + f.s.host.RecordingDays(1)[0]", "func (c *Component) kbFeedNext() string { return kbFeed{s: c}.next() }"},
		// Left out on this platform: moved, with only its package clause rewritten.
		"svc/knowledge/kb_other.go": {"//go:build toyother\n\npackage knowledge\n", "func kbOther() string"},
		"svc/knowledge/host.go":     {"\tplatform.Base\n", "RecordingDays(n int) []string", "kb   kbState", "kbMu sync.Mutex"},
		"svc/knowledge_wire.go":     {"var _ knowledge.Host = knowledgeHost{}", "func (h knowledgeHost) RecordingDays(n int) []string { return h.recordingDays(n) }"},
		"svc/other.go":              {"s.knowledge.Add(note)", `h.knowledge.Add("from the harness")`, "knowledge.Days([]string{oneLine(\"a\\nb\")})"},
		"svc/service.go":            {"knowledge *knowledge.Component // the knowledge component (kb, kbMu)", "s.knowledge.Summary()"},
	} {
		got := read(file)
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %q:\n%s", file, want, got)
			}
		}
	}
	if strings.Contains(read("svc/service.go"), `"sync"`) {
		t.Error("service.go still imports sync, which only the moved fields used")
	}
	// Without -tests the package's test files are left as they were, so only its production code builds.
	mustGo(t, dir, "build", "./...")
}

// With -tests the set's own test files move with it, a file the map's "stay" lines name is left in the package and
// rewritten as a caller, and the whole toy, tests included, builds.
func TestRewriteWithTestsMovesThemAndLeavesTheOnesThatStay(t *testing.T) {
	dir := copyToy(t)
	o := toyOptions()
	o.tests = true
	var b bytes.Buffer
	if err := run(o, "rewrite", &b); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	read := func(name string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if _, err := os.Stat(filepath.Join(dir, "svc/kb_notes_test.go")); err == nil {
		t.Error("svc/kb_notes_test.go is still in the package: a test of the set's own code moves with it")
	}
	moved := read("svc/knowledge/kb_notes_test.go")
	for _, want := range []string{"package knowledge", "Days([]string{\"a\", \"b\"})", "textx.Clip(\"abcdef\", 3)"} {
		if !strings.Contains(moved, want) {
			t.Errorf("the moved test lacks %q:\n%s", want, moved)
		}
	}
	stayed := read("svc/kb_int_test.go")
	for _, want := range []string{"package svc", "s.knowledge.Add(\"note\")", "s.knowledge.Mark()"} {
		if !strings.Contains(stayed, want) {
			t.Errorf("the test that stays lacks %q:\n%s", want, stayed)
		}
	}
	mustGo(t, dir, "vet", "./...")
}

// Two runs of the same rewrite give the same tree, so an open draft can replay a move and get what landed.
func TestRewriteIsDeterministic(t *testing.T) {
	o := toyOptions()
	o.tests = true
	tree := func() map[string]string {
		dir := copyToy(t)
		var b bytes.Buffer
		if err := run(o, "rewrite", &b); err != nil {
			t.Fatalf("rewrite: %v", err)
		}
		out := map[string]string{b.String(): "the TODO list"}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(dir, path)
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(rel)] = string(raw)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first, second := tree(), tree()
	if len(first) != len(second) {
		t.Fatalf("the two runs wrote %d and %d files", len(first), len(second))
	}
	for name, want := range first {
		if got := second[name]; got != want {
			t.Errorf("%s differs between two runs:\n%s\n--- and ---\n%s", name, want, got)
		}
	}
}

// mustGo runs the go command in dir and fails with its output.
func mustGo(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go %s in the rewritten toy: %v\n%s", strings.Join(args, " "), err, out)
	}
}
