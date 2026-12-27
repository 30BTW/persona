package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
)

const cursorUserHooks = `{
	"version": 1,
	"hooks": {
		"sessionStart": [
			{"command": "node /opt/herdr-core-hook.mjs"}
		],
		"afterFileEdit": [
			{"command": "./format.sh", "timeout": 3}
		]
	},
	"extra": true
}
`

func readCursorHooks(t *testing.T, path string) (jsonObject, map[string][]json.RawMessage) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top jsonObject
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatalf("hooks file is not JSON: %v\n%s", err, b)
	}
	raw, _ := top.get("hooks")
	var hooks jsonObject
	if err := json.Unmarshal(raw, &hooks); err != nil {
		t.Fatal(err)
	}
	out := map[string][]json.RawMessage{}
	for _, m := range hooks {
		var list []json.RawMessage
		_ = json.Unmarshal(m.Val, &list)
		out[m.Key] = list
	}
	return top, out
}

func TestCursorHooksKeepThePersonsEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	if err := os.WriteFile(path, []byte(cursorUserHooks), 0o644); err != nil {
		t.Fatal(err)
	}
	want := cursorHooksWanted("/opt/persona/personad", dir, dir)
	changed, err := editCursorHooks(path, want)
	if err != nil || !changed {
		t.Fatalf("install: changed %v, %v", changed, err)
	}
	top, hooks := readCursorHooks(t, path)
	if _, ok := top.get("extra"); !ok {
		t.Fatal("the person's other keys went")
	}
	if v, _ := top.get("version"); string(v) != "1" {
		t.Fatalf("version = %s", v)
	}
	start := hooks["sessionStart"]
	if len(start) != 2 || !strings.Contains(string(start[0]), "herdr-core-hook.mjs") || !isCursorPersonaEntry(start[1]) {
		t.Fatalf("sessionStart = %s", start)
	}
	if edit := hooks["afterFileEdit"]; len(edit) != 1 || !strings.Contains(string(edit[0]), "format.sh") {
		t.Fatalf("afterFileEdit = %s", edit)
	}
	for _, ev := range nodeclient.CursorEvents {
		n := 0
		for _, e := range hooks[ev] {
			if isCursorPersonaEntry(e) {
				n++
				var flat bytes.Buffer
				_ = json.Compact(&flat, e)
				if !strings.Contains(flat.String(), nodeclient.CursorFlag+" "+ev) || !strings.Contains(flat.String(), `"timeout":5`) {
					t.Errorf("%s entry = %s", ev, e)
				}
			}
		}
		if n != 1 {
			t.Errorf("%s has %d Persona entries", ev, n)
		}
	}
	if st, err := os.Stat(path); err != nil || osproc.PosixFileMode && st.Mode().Perm() != 0o644 {
		t.Fatalf("mode changed: %v %v", st.Mode(), err)
	}
	if st, _ := cursorHooksState(path, want); st != "installed" {
		t.Fatalf("state = %s", st)
	}

	// Idempotent: a second install changes nothing.
	if changed, err := editCursorHooks(path, want); err != nil || changed {
		t.Fatalf("second install: changed %v, %v", changed, err)
	}

	// A moved binary: stale, and an install replaces the entry where it is.
	moved := cursorHooksWanted("/new/personad", dir, dir)
	if st, _ := cursorHooksState(path, moved); st != "stale" {
		t.Fatalf("state after move = %s", st)
	}
	if _, err := editCursorHooks(path, moved); err != nil {
		t.Fatal(err)
	}
	_, hooks = readCursorHooks(t, path)
	if start := hooks["sessionStart"]; len(start) != 2 || !strings.Contains(string(start[1]), "/new/personad") {
		t.Fatalf("sessionStart after move = %s", start)
	}

	// Uninstall removes Persona's entries only, and the events that had nothing else.
	if changed, err := editCursorHooks(path, nil); err != nil || !changed {
		t.Fatalf("uninstall: changed %v, %v", changed, err)
	}
	top, hooks = readCursorHooks(t, path)
	if _, ok := top.get("extra"); !ok {
		t.Fatal("uninstall removed the person's keys")
	}
	if len(hooks) != 2 || len(hooks["sessionStart"]) != 1 || len(hooks["afterFileEdit"]) != 1 {
		t.Fatalf("after uninstall: %v", hooks)
	}
	if st, _ := cursorHooksState(path, want); st != "missing" {
		t.Fatalf("state after uninstall = %s", st)
	}
}

func TestCursorHooksCreateAndLeaveAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hooks.json")
	if changed, err := editCursorHooks(path, nil); err != nil || changed {
		t.Fatalf("uninstall of nothing: changed %v, %v", changed, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("uninstall created the file")
	}
	if changed, err := editCursorHooks(path, cursorHooksWanted("/opt/personad", dir, dir)); err != nil || !changed {
		t.Fatalf("create: changed %v, %v", changed, err)
	}
	_, hooks := readCursorHooks(t, path)
	if len(hooks) != len(nodeclient.CursorEvents) {
		t.Fatalf("created hooks = %v", hooks)
	}
	broken := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(broken, []byte(`{"hooks": {"stop": "not a list"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := editCursorHooks(broken, cursorHooksWanted("/opt/personad", dir, dir)); err == nil {
		t.Fatal("rewrote a hooks file it cannot read")
	}
	if b, _ := os.ReadFile(broken); string(b) != `{"hooks": {"stop": "not a list"}}` {
		t.Fatalf("changed a file it could not read: %s", b)
	}
}

// The persona-node beside personad runs the hooks only when it is the same build: the one an earlier deploy left on the
// hub's computer does not know --cursor. The node finds that program (StableHookBinIn).
func TestCursorHooksUsePersonaNodeOnlyOfTheSameBuild(t *testing.T) {
	const personad, node = "/opt/persona/personad", "/opt/persona/persona-node"
	find := StableHookBinIn
	t.Cleanup(func() { StableHookBinIn = find })
	StableHookBinIn = func(string, string, string) string { return node }
	builds := map[string]string{personad: "v2", node: "v1"}
	t.Cleanup(SetHookBuildForTest(func(_ context.Context, p string) (string, error) { return builds[p], nil }))

	if got := cursorHookBin(personad, "", ""); got != personad {
		t.Fatalf("another build: hooks run %s", got)
	}
	builds[node] = "v2"
	if got := cursorHookBin(personad, "", ""); got != node {
		t.Fatalf("same build: hooks run %s", got)
	}
	if got := cursorHookBin(node, "", ""); got != node {
		t.Fatalf("persona-node itself: hooks run %s", got)
	}
}
