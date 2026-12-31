package sessionops_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

var settingsFlagRE = regexp.MustCompile(`--settings[ =]([^ ]+)`)

// TestSpaceFastModePreservesIsolationSettings drives a real Space prepare and a
// fast-mode Claude start over RPC, then checks the effective --settings file
// still carries the Space excludes, permissions and categories. It exercises the
// root composition (Space launch mount then fast-mode merge) without exporting
// any test hook.
func TestSpaceFastModePreservesIsolationSettings(t *testing.T) {
	const id = "d6666666-6666-4666-9666-666666666666"
	n := startNode(t, nil)
	n.t.Setenv("SHELL", "/bin/sh")
	n.t.Setenv("PATH", os.Getenv("PATH")+":/usr/bin:/bin")
	h := n.listenTerminal()

	home := os.Getenv("HOME")
	space := filepath.Join(home, ".persona", "tracks", "example-space")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	h.setScreen(claudeScreenFixture(t, "claude-2.1.312-empty-162.txt"),
		claudeScreenFixture(t, "claude-2.1.312-empty-162.ansi"))
	h.setBeforeAnswer(func(method string, _ json.RawMessage) {
		if method == "pane.send_input" {
			h.configureClaude(id, proto.StatusIdle, "")
		}
	})
	n.configure()

	prepared := n.call(nodeproto.MethodWorkspaceSpacePrepare, nodeproto.SpaceWorkspaceRequest{
		TodoID: "todo_spacefast", Slug: "example-space", SpaceDir: space, TargetSubpath: "trips",
		Categories: []string{"health"}, CategoriesKnown: true,
	})
	if prepared.code != "" {
		t.Fatalf("workspace.space.prepare: %+v", prepared)
	}
	var spaceRes nodeproto.SpaceWorkspaceResult
	if err := json.Unmarshal([]byte(prepared.result), &spaceRes); err != nil {
		t.Fatalf("decode space result %q: %v", prepared.result, err)
	}
	if spaceRes.Path == "" {
		t.Fatalf("empty space path: %+v", spaceRes)
	}

	start := n.call("session.start", map[string]any{
		"launcher": "claude", "cwd": spaceRes.Path, "session_id": id, "speed": "fast",
	})
	if start.code != "" {
		t.Fatalf("session.start: %+v", start)
	}

	var settingsPath string
	n.until("the fast-mode --settings flag in pane.send_input", func() bool {
		command := strings.Join(h.got(), "\n") + "\n" + h.startScript()
		match := settingsFlagRE.FindStringSubmatch(command)
		if match == nil {
			return false
		}
		settingsPath = match[1]
		return true
	})

	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("read settings %s: %v", settingsPath, err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatalf("settings json: %v", err)
	}
	if settings["fastMode"] != true {
		t.Fatalf("fastMode = %v, want true", settings["fastMode"])
	}

	wantSpace := space
	if real, err := filepath.EvalSymlinks(space); err == nil {
		wantSpace = real
	}
	excludes, _ := settings["claudeMdExcludes"].([]any)
	var foundExclude bool
	for _, item := range excludes {
		if path, _ := item.(string); path == filepath.Join(wantSpace, "CLAUDE.md") {
			foundExclude = true
		}
	}
	if !foundExclude {
		t.Fatalf("claudeMdExcludes missing %q: %v", filepath.Join(wantSpace, "CLAUDE.md"), excludes)
	}

	permissions, ok := settings["permissions"].(map[string]any)
	if !ok {
		t.Fatalf("permissions missing: %#v", settings["permissions"])
	}
	addDirs, _ := permissions["additionalDirectories"].([]any)
	var foundDir bool
	for _, item := range addDirs {
		if path, _ := item.(string); path == wantSpace {
			foundDir = true
		}
	}
	if !foundDir {
		t.Fatalf("additionalDirectories missing %q: %v", wantSpace, addDirs)
	}
	deny, _ := permissions["deny"].([]any)
	wantDeny := "Edit(" + filepath.Join(wantSpace, "CLAUDE.md") + ")"
	var foundDeny bool
	for _, item := range deny {
		if rule, _ := item.(string); rule == wantDeny {
			foundDeny = true
		}
	}
	if !foundDeny {
		t.Fatalf("deny missing %q: %v", wantDeny, deny)
	}
	env, _ := settings["env"].(map[string]any)
	if env["PERSONA_CATEGORIES"] != "health" {
		t.Fatalf("PERSONA_CATEGORIES = %v, want health; env=%#v", env["PERSONA_CATEGORIES"], env)
	}
}
