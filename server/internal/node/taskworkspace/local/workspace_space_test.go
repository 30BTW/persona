package local

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

func a2WriteTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSpaceWorkspaceSiblingIsolationReuseAndClaudeAccess(t *testing.T) {
	home := workspaceTemp(t)
	state := filepath.Join(home, ".persona")
	space := filepath.Join(state, "tracks", "example-space")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	host := newA2Host(home, state)
	svc := New(&State{}, home, state, nil, false, host)
	req := nodeproto.SpaceWorkspaceRequest{
		TodoID: "todo_space123", Slug: "example-space", SpaceDir: space, TargetSubpath: "trips",
		Categories: []string{"health"}, CategoriesKnown: true,
	}
	created, err := svc.PrepareSpace(context.Background(), host, req)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	want := filepath.Join(state, SpaceWorkDirName, "example-space", "todo_space123")
	if created.Path != want {
		t.Fatalf("path = %q, want %q", created.Path, want)
	}
	if strings.HasPrefix(created.Path, space+string(filepath.Separator)) {
		t.Fatalf("managed cwd %q is a descendant of the Space %q", created.Path, space)
	}
	if st, err := os.Stat(created.Path); err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("managed dir stat=%v err=%v", st, err)
	}
	if st, err := os.Stat(filepath.Join(space, "trips")); err != nil || !st.IsDir() {
		t.Fatalf("target subdirectory was not created: %v", err)
	}
	if err := host.GuardAgentDirectory(context.Background(), created.Path); err != nil {
		t.Fatalf("guard rejected managed space-work dir: %v", err)
	}
	note := filepath.Join(created.Path, "notes.md")
	if err := os.WriteFile(note, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	reused, err := svc.PrepareSpace(context.Background(), host, req)
	if err != nil || !reused.Reused || reused.Created {
		t.Fatalf("reuse=%+v err=%v", reused, err)
	}
	if raw, err := os.ReadFile(note); err != nil || string(raw) != "keep" {
		t.Fatalf("reuse disturbed work: %q %v", raw, err)
	}

	settingsPath, dirs, err := svc.ApplySpaceClaudeLaunch(context.Background(), host, host.spaceSettings(), "claude", created.Path, "", nil)
	if err != nil {
		t.Fatalf("Claude Space settings: %v", err)
	}
	wantSpace := space
	if resolved, err := filepath.EvalSymlinks(space); err == nil {
		wantSpace = resolved
	}
	if len(dirs) != 1 || dirs[0] != wantSpace {
		t.Fatalf("additional dirs = %v, want %q", dirs, wantSpace)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	excludes, _ := settings["claudeMdExcludes"].([]any)
	joined := strings.Builder{}
	for _, item := range excludes {
		joined.WriteString(item.(string))
		joined.WriteByte('\n')
	}
	for _, suffix := range []string{"CLAUDE.md", "AGENTS.md", filepath.Join(".claude", "**")} {
		if !strings.Contains(joined.String(), suffix) {
			t.Errorf("claudeMdExcludes lacks %q: %v", suffix, excludes)
		}
	}
	env, _ := settings["env"].(map[string]any)
	if env[categoriesEnv] != "health" {
		t.Errorf("PERSONA_CATEGORIES = %v, want health", env[categoriesEnv])
	}
	// The fast-mode settings merge (claudeFastModeSettings) belongs to the
	// session-start launcher domain, not this owner; it is covered by
	// TestClaudeFastSpeedIsEffectiveStartOnlySettings in the root node package.
}

func TestSpaceWorkspaceRejectsForeignSpaceAndControlSubpaths(t *testing.T) {
	home := workspaceTemp(t)
	state := filepath.Join(home, ".persona")
	own := filepath.Join(state, "tracks", "example-space")
	other := filepath.Join(state, "tracks", "other-space")
	for _, dir := range []string{own, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	host := newA2Host(home, state)
	svc := New(&State{}, home, state, nil, false, host)
	base := nodeproto.SpaceWorkspaceRequest{TodoID: "todo_space123", Slug: "example-space", SpaceDir: own, DryRun: true}
	for _, sub := range []string{".space/history", ".claude/settings.json", "CLAUDE.md", "AGENTS.md", "../private"} {
		req := base
		req.TargetSubpath = sub
		if _, err := svc.PrepareSpace(context.Background(), host, req); err == nil {
			t.Errorf("accepted forbidden target subpath %q", sub)
		}
	}
	foreign := base
	foreign.SpaceDir = other
	if _, err := svc.PrepareSpace(context.Background(), host, foreign); err == nil {
		t.Fatal("foreign Space directory was accepted")
	}
	for _, invalid := range []string{
		state,
		filepath.Join(state, "tracks"),
		filepath.Join(state, "profiles"),
		filepath.Join(state, "assistant"),
	} {
		if err := os.MkdirAll(invalid, 0o700); err != nil {
			t.Fatal(err)
		}
		foreign.SpaceDir = invalid
		if _, err := svc.PrepareSpace(context.Background(), host, foreign); err == nil {
			t.Fatalf("accepted non-Space data root %q", invalid)
		}
	}
}

func TestSpaceLaunchContextIgnoresForgedReceiptOutsideManagedTree(t *testing.T) {
	home := workspaceTemp(t)
	state := filepath.Join(home, ".persona")
	project := filepath.Join(home, "project")
	if err := os.MkdirAll(filepath.Join(project, ScratchMetaDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	fileID, err := FileID(project)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"todo_id": "project", "slug": "example-space", "path": project,
		"space_dir": filepath.Join(state, "tracks", "example-space"), "file_id": fileID,
	})
	if err := os.WriteFile(filepath.Join(project, ScratchMetaDirName, "project.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	host := newA2Host(home, state)
	svc := New(&State{}, home, state, nil, false, host)
	settings, dirs, err := svc.ApplySpaceClaudeLaunch(context.Background(), host, host.spaceSettings(), "claude", project, "", nil)
	if err != nil || settings != "" || len(dirs) != 0 {
		t.Fatalf("ordinary project accepted a forged Space receipt: settings=%q dirs=%v err=%v", settings, dirs, err)
	}
}

func TestSpaceWorkspaceSymlinkedHomeAndExternalSymlinkRejection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinked home test uses POSIX symlinks")
	}
	base := workspaceTemp(t)
	realHome := filepath.Join(base, "real-home")
	realState := filepath.Join(realHome, ".persona")
	realSpace := filepath.Join(realState, "tracks", "example-space")
	if err := os.MkdirAll(realSpace, 0o700); err != nil {
		t.Fatal(err)
	}
	linkHome := filepath.Join(base, "link-home")
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	linkState := filepath.Join(linkHome, ".persona")
	linkSpace := filepath.Join(linkState, "tracks", "example-space")

	host := newA2Host(linkHome, linkState)
	svc := New(&State{}, linkHome, linkState, nil, false, host)
	req := nodeproto.SpaceWorkspaceRequest{
		TodoID: "todo_symhome1", Slug: "example-space", SpaceDir: linkSpace, TargetSubpath: "notes",
		Categories: []string{"finance"}, CategoriesKnown: true,
	}
	created, err := svc.PrepareSpace(context.Background(), host, req)
	if err != nil {
		t.Fatalf("prepare under symlinked home: %v", err)
	}
	wantVisible := filepath.Join(linkState, SpaceWorkDirName, "example-space", "todo_symhome1")
	if created.Path != wantVisible {
		t.Fatalf("visible path = %q, want %q", created.Path, wantVisible)
	}

	settingsPath, dirs, err := svc.ApplySpaceClaudeLaunch(context.Background(), host, host.spaceSettings(), "claude", created.Path, "", nil)
	if err != nil {
		t.Fatalf("applySpaceClaudeLaunch under symlinked home: %v", err)
	}
	wantSpace := realSpace
	if resolved, err := filepath.EvalSymlinks(realSpace); err == nil {
		wantSpace = resolved
	}
	if len(dirs) != 1 || dirs[0] != wantSpace {
		t.Fatalf("additional dirs = %v, want %q", dirs, wantSpace)
	}
	if settingsPath == "" {
		t.Fatal("expected generated Space settings file")
	}

	// An external symlink pointing into space-work must be rejected.
	externalLink := filepath.Join(linkHome, "outside-link")
	if err := os.Symlink(created.Path, externalLink); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ApplySpaceClaudeLaunch(context.Background(), host, host.spaceSettings(), "claude", externalLink, "", nil); err == nil {
		t.Fatal("external symlink pointing into space-work was accepted")
	}

	// Replacing .persona-managed with a symlink to an external directory must also be rejected.
	metaDir := filepath.Join(realState, SpaceWorkDirName, "example-space", ScratchMetaDirName)
	forgedMeta := filepath.Join(base, "forged-meta")
	if err := os.Rename(metaDir, forgedMeta); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(forgedMeta, metaDir); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.ApplySpaceClaudeLaunch(context.Background(), host, host.spaceSettings(), "claude", created.Path, "", nil); err == nil {
		t.Fatal("symlinked .persona-managed directory was accepted")
	}
}

func TestSpaceClaudeLaunchPreservesExternalAliasLauncherSettings(t *testing.T) {
	home := workspaceTemp(t)
	state := filepath.Join(home, ".persona")
	space := filepath.Join(state, "tracks", "example-space")
	if err := os.MkdirAll(space, 0o700); err != nil {
		t.Fatal(err)
	}
	ownPath := filepath.Join(home, "custom-gateway.json")
	a2WriteTestFile(t, ownPath, `{
		"env": {
			"ANTHROPIC_BASE_URL": "https://gateway.example.test",
			"ANTHROPIC_AUTH_TOKEN": "test-placeholder-token"
		},
		"permissions": {
			"allow": ["Read"],
			"additionalDirectories": ["/tmp/existing-dir"]
		},
		"claudeMdExcludes": ["/tmp/existing/CLAUDE.md"]
	}`)

	host := newA2Host(home, state)
	host.launcherOwn = map[string]string{"gateway-alias": ownPath}
	svc := New(&State{}, home, state, nil, false, host)
	created, err := svc.PrepareSpace(context.Background(), host, nodeproto.SpaceWorkspaceRequest{
		TodoID: "todo_alias1", Slug: "example-space", SpaceDir: space,
		Categories: []string{"health"}, CategoriesKnown: true,
	})
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	settingsPath, dirs, err := svc.ApplySpaceClaudeLaunch(context.Background(), host, host.spaceSettings(), "gateway-alias", created.Path, "", nil)
	if err != nil {
		t.Fatalf("applySpaceClaudeLaunch for external alias launcher: %v", err)
	}
	if !strings.HasSuffix(settingsPath, "gateway-alias-space-todo_alias1-settings.json") {
		t.Fatalf("settingsPath = %q, want gateway-alias-space-todo_alias1-settings.json", settingsPath)
	}
	wantSpace := space
	if resolved, err := filepath.EvalSymlinks(space); err == nil {
		wantSpace = resolved
	}
	if len(dirs) != 1 || dirs[0] != wantSpace {
		t.Fatalf("additional dirs = %v, want %q", dirs, wantSpace)
	}

	got := a2ReadJSONFile(t, settingsPath)
	env, _ := got["env"].(map[string]any)
	if env["ANTHROPIC_BASE_URL"] != "https://gateway.example.test" || env["ANTHROPIC_AUTH_TOKEN"] != "test-placeholder-token" {
		t.Fatalf("external launcher env credentials were dropped: %+v", env)
	}
	if env[categoriesEnv] != "health" {
		t.Fatalf("PERSONA_CATEGORIES = %v, want health", env[categoriesEnv])
	}

	perms, _ := got["permissions"].(map[string]any)
	allow := stringSlice(perms["allow"])
	if !slices.Contains(allow, "Read") {
		t.Fatalf("permissions.allow dropped external launcher entries: %v", allow)
	}
	addDirs := stringSlice(perms["additionalDirectories"])
	if !slices.Contains(addDirs, "/tmp/existing-dir") || !slices.Contains(addDirs, wantSpace) {
		t.Fatalf("permissions.additionalDirectories = %v, want existing dir and Space dir %q", addDirs, wantSpace)
	}
	deny := stringSlice(perms["deny"])
	for _, want := range []string{
		"Edit(" + filepath.Join(wantSpace, "CLAUDE.md") + ")",
		"Write(" + filepath.Join(wantSpace, "SPACE.md") + ")",
		"Edit(" + filepath.Join(wantSpace, ".agents", "**") + ")",
	} {
		if !slices.Contains(deny, want) {
			t.Errorf("permissions.deny lacks %q: %v", want, deny)
		}
	}

	excludes := stringSlice(got["claudeMdExcludes"])
	for _, want := range []string{
		"/tmp/existing/CLAUDE.md",
		filepath.Join(wantSpace, "CLAUDE.md"),
		filepath.Join(wantSpace, "SPACE.md"),
		filepath.Join(wantSpace, ".agents", "**"),
	} {
		if !slices.Contains(excludes, want) {
			t.Errorf("claudeMdExcludes lacks %q: %v", want, excludes)
		}
	}
}
