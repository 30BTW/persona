package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func put(t *testing.T, file, text string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(file), 0700))
	check(t, os.WriteFile(file, []byte(text), 0600))
}

func TestReadOnlyPilot(t *testing.T) {
	root := t.TempDir()
	s := store(t.TempDir())
	files := map[string]string{
		"workspaces/projects.json":    `{"directions":{"north":{"project_id":"park","project_name":"City park","binding_revision":4}}}`,
		"workspaces/a/direction.json": `{"stable_workspace_id":"trail","direction_id":"north","title":"North trail"}`,
		"workspaces/a/CURRENT.md":     "Meet at the gate.\n",
		"workspaces/a/DECISIONS.md": `# Decisions
| ID | Status | Decision | Reason | supersedes_id |
| --- | --- | --- | --- | --- |
| first | confirmed | Walk | Quiet | |
| second | confirmed | Cycle | Faster | first |
| third | withdrawn | Run | Too hot | |

- Bring water`,
		"workspaces/a/INDEX.md": `| id | summary | source | status | date |
|---|---|---|---|---|
| map | Trail map | brochure | ready | 2026-02-01 |`,
		"workspaces/a/FILES.md":       "- [Guide](guide.md) 2026-02-02",
		"workspaces/b/direction.json": `{"workspace_id":"lake","title":"Lake walk"}`,
		"workspaces/b/CURRENT.md":     "Private lake route",
	}
	before := map[string]os.FileInfo{}
	for name, data := range files {
		f := filepath.Join(root, name)
		put(t, f, data)
		info, err := os.Stat(f)
		check(t, err)
		before[name] = info
	}
	if _, err := store(filepath.Join(root, "bad")).importPilot(root); err == nil {
		t.Fatal("allowed writes inside source")
	}
	ids, err := s.importPilot(root)
	check(t, err)
	if strings.Join(ids, ",") != "trail,lake" {
		t.Fatal(ids)
	}
	w := load(t, s, "trail")
	if w.Project != "park" || w.Name != "City park" || w.Revision != 4 || w.Current != "Meet at the gate.\n" || w.Projection != nil {
		t.Fatal(w)
	}
	if len(w.Decisions) != 4 || w.find("first").Status != "superseded" || w.find("second").Reason != "Faster" || w.find("third").Status != "withdrawn" || w.Decisions[3].Status != "proposed" {
		t.Fatal(w.Decisions)
	}
	if len(w.Index) != 2 || w.Index[0].Source != "brochure" || w.Index[0].Status != "ready" || w.Index[1].Source != "guide.md" || w.Index[1].Date != "2026-02-02" || w.Index[1].Public {
		t.Fatal(w.Index)
	}
	if other := load(t, s, "lake"); other.Project != "" || len(other.Decisions) != 0 || other.Current != "Private lake route" {
		t.Fatal(other)
	}
	command(t, s, "current", "trail", `{"text":"Later edit"}`)
	dir, err := s.dir("trail")
	check(t, err)
	file := filepath.Join(dir, "workspace.json")
	old, err := os.Stat(file)
	check(t, err)
	_, err = s.importPilot(filepath.Join(root, "workspaces"))
	check(t, err)
	now, err := os.Stat(file)
	check(t, err)
	if !os.SameFile(old, now) || load(t, s, "trail").Current != "Later edit" {
		t.Fatal("reimport rewrote workspace")
	}
	for name, data := range files {
		f := filepath.Join(root, name)
		got, err := os.ReadFile(f)
		check(t, err)
		info, err := os.Stat(f)
		check(t, err)
		if !bytes.Equal(got, []byte(data)) || !info.ModTime().Equal(before[name].ModTime()) || !os.SameFile(info, before[name]) {
			t.Fatal("source changed", name)
		}
	}
	put(t, filepath.Join(root, "workspaces/a/CURRENT.md"), "Conflicting edit")
	if _, err = s.importPilot(root); err == nil || load(t, s, "trail").Current != "Later edit" {
		t.Fatal("silently merged changes")
	}
}

func TestRejectInvalidPilot(t *testing.T) {
	for _, input := range []string{`{"workspace_id":"../outside"}`, `{"workspace_id":"same"}`, `{`} {
		root := t.TempDir()
		s := store(t.TempDir())
		put(t, filepath.Join(root, "a/direction.json"), `{"workspace_id":"same"}`)
		put(t, filepath.Join(root, "b/direction.json"), input)
		if _, err := s.importPilot(root); err == nil {
			t.Fatal(input)
		}
		if _, err := s.load("same"); !os.IsNotExist(err) {
			t.Fatal("invalid import wrote partial state")
		}
	}
}

func TestProjectMapping(t *testing.T) {
	for _, raw := range []string{
		`{"walk":"park"}`,
		`{"projects":[{"workspace_id":"walk","project_id":"park"}]}`,
		`{"workspaces":{"walk":{"project_id":"park"}}}`,
	} {
		b, err := mapping([]byte(raw), "walk")
		check(t, err)
		if b.Project != "park" {
			t.Fatal(b)
		}
	}
	if _, err := mapping([]byte(`[{"direction_id":"walk","project_id":"a"},{"direction_id":"walk","project_id":"b"}]`), "walk"); err == nil {
		t.Fatal("accepted conflicting projects")
	}
}
