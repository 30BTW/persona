package orcahost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestOrcaFallbackToAvailableWorktree(t *testing.T) {
	o, home := orcarttest.New(t), t.TempDir()
	otherDir := filepath.Join(home, "unregistered")
	mkdir(t, otherDir)

	wtDir := filepath.Join(home, "open-project")
	mkdir(t, wtDir)
	o.SetWorktrees(orcarttest.Worktree("wt-open", wtDir, "refs/heads/main"))

	var launch host.Launcher = testHost(o)

	created, err := launch.CreateSpace(context.Background(), otherDir, "test")
	if err != nil {
		t.Fatalf("expected fallback to wt-open, got err: %v", err)
	}
	if created.SpaceID != "wt-open" {
		t.Errorf("expected container SpaceID wt-open, got %s", created.SpaceID)
	}
}

func TestOrcaRefusesWhenNoWorktrees(t *testing.T) {
	o, home := orcarttest.New(t), t.TempDir()
	unregDir := filepath.Join(home, "unregistered")
	mkdir(t, unregDir)

	o.SetWorktrees()

	var launch host.Launcher = testHost(o)

	_, err := launch.CreateSpace(context.Background(), unregDir, "test")
	if err == nil {
		t.Fatalf("expected refusal when no worktrees in Orca, got nil")
	}
	if !strings.Contains(err.Error(), "orca_not_registered") && !strings.Contains(err.Error(), "没有任何打开的项目") {
		t.Errorf("expected orca_not_registered refusal, got %v", err)
	}
}

func TestOrcaRefusesADirectoryItCannotType(t *testing.T) {
	fake := orcarttest.New(t)
	root := t.TempDir()
	fake.SetWorktrees(orcarttest.Worktree("wt-1", root, "refs/heads/main"))
	h := testHost(fake)
	for _, name := range []string{"a\tb", "a\nb", "a\x1bb", "a\x7fb"} {
		dir := mkdir(t, filepath.Join(root, name))
		if created, err := h.CreateSpace(context.Background(), dir, "tab1"); created != nil || !errors.Is(err, host.ErrNotDelivered) || refusalCode(err) != proto.CodeDirectoryUntypable {
			t.Errorf("CreateSpace(%q) = %v, %v", name, created, err)
		}
		if created, err := h.CreateSlot(context.Background(), "wt-1", dir, "tab1"); created != nil || !errors.Is(err, host.ErrNotDelivered) || refusalCode(err) != proto.CodeDirectoryUntypable {
			t.Errorf("CreateSlot(%q) = %v, %v", name, created, err)
		}
	}
	if c := fake.Trace("terminal.create", "terminal.send"); len(c) != 0 {
		t.Errorf("Orca was asked %v", c)
	}

	dir := mkdir(t, filepath.Join(root, `it's a \dir`))
	created, err := h.CreateSpace(context.Background(), dir, "tab1")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	if err := h.Run(context.Background(), created.Pane, "echo hello"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if w := fake.Writes(); len(w) != 1 || !strings.HasPrefix(w[0].Text, "cd -- "+shellQuote(dir)+" && echo hello") {
		t.Errorf("typed %v", w)
	}
}

func TestOrcaRunSingleUseGrant(t *testing.T) {
	fake := orcarttest.New(t)
	fake.SetWorktrees(orcarttest.Worktree("wt-1", "/tmp/repo", "refs/heads/main"))
	c := &orcart.Client{MetaPath: fake.MetaPath}
	h := New(c, &testLocal{})

	created, err := h.CreateSpace(context.Background(), "/tmp/repo", "tab1")
	if err != nil {
		t.Fatalf("CreateSpace failed: %v", err)
	}

	if err := h.Run(context.Background(), created.Pane, "echo hello"); err != nil {
		t.Fatalf("first Run failed: %v", err)
	}

	if err := h.Run(context.Background(), created.Pane, "echo twice"); err == nil {
		t.Fatalf("second Run expected error, got nil")
	}
}

func TestOrcaFallbackPrefersTheActiveWorktree(t *testing.T) {
	fake := orcarttest.New(t)
	root := t.TempDir()
	first, active := mkdir(t, filepath.Join(root, "first")), mkdir(t, filepath.Join(root, "active"))
	outside := mkdir(t, filepath.Join(root, "outside"))
	wtActive := orcarttest.Worktree("wt-active", active, "refs/heads/main")
	wtActive["isActive"] = true
	fake.SetWorktrees(orcarttest.Worktree("wt-first", first, "refs/heads/main"), wtActive)
	h := testHost(fake)
	created, err := h.CreateSpace(context.Background(), outside, "tab1")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	if created.SpaceID != "wt-active" {
		t.Errorf("terminal opened in %s, want the active worktree", created.SpaceID)
	}

	fake.SetWorktrees(orcarttest.Worktree("wt-first", first, "refs/heads/main"), orcarttest.Worktree("wt-2", active, "refs/heads/main"))
	if created, err = h.CreateSpace(context.Background(), outside, "tab2"); err != nil || created.SpaceID != "wt-first" {
		t.Errorf("CreateSpace = %+v, %v; want wt-first", created, err)
	}
}

func TestOrcaListsAMovedTerminalWhereItIs(t *testing.T) {
	fake := orcarttest.New(t)
	root := t.TempDir()
	fake.SetWorktrees(orcarttest.Worktree("wt-1", root, "refs/heads/main"))
	h := testHost(fake)

	created, err := h.CreateSpace(context.Background(), root, "tab1")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	fake.Move("term_fake_1", "tab_moved", "leaf_moved")
	l, err := h.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Panes) != 1 || l.Panes[0].PaneID != (host.PaneRef{Kind: host.Orca, ID: "tab_moved:leaf_moved"}).String() || l.Panes[0].TabID != "tab_moved" {
		t.Errorf("panes %+v, want the moved one under tab_moved:leaf_moved (made as %s)", l.Panes, created.Pane.ID)
	}
	if err := h.RenameSlot(context.Background(), "tab_moved", "renamed"); err != nil {
		t.Errorf("RenameSlot(tab_moved): %v", err)
	}
	if tr := fake.Trace("terminal.rename"); len(tr) != 1 || !strings.Contains(tr[0], `"terminal":"term_fake_1"`) {
		t.Errorf("renames %v", tr)
	}
}

func TestOrcaRunRefusesAnotherTerminalUnderItsKey(t *testing.T) {
	fake := orcarttest.New(t)
	root := t.TempDir()
	fake.SetWorktrees(orcarttest.Worktree("wt-1", root, "refs/heads/main"))
	h := testHost(fake)
	created, err := h.CreateSpace(context.Background(), root, "tab1")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	fake.Update("term_fake_1", map[string]any{"orphaned": true})
	if err := h.Run(context.Background(), created.Pane, "echo hi"); err == nil || !errors.Is(err, host.ErrNotDelivered) {
		t.Errorf("Run in an orphaned terminal Orca did not re-key: %v", err)
	}

	created, err = h.CreateSpace(context.Background(), root, "tab2")
	if err != nil {
		t.Fatalf("CreateSpace: %v", err)
	}
	tab, leaf, _ := strings.Cut(created.Pane.ID, ":")
	fake.SetTerminals(orcarttest.Terminal("term_other", tab, leaf, "wt-1", root, "refs/heads/main", "tab2", ""))
	if err := h.Run(context.Background(), created.Pane, "echo hi"); err == nil || !errors.Is(err, host.ErrNotDelivered) {
		t.Errorf("Run under the same pane key with another handle: %v", err)
	}
	if w := fake.Writes(); len(w) != 0 {
		t.Errorf("typed %+v", w)
	}
}

func TestOrcaRegisterableSeesThroughLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix folders and links")
	}
	base := t.TempDir()
	tempReal := mkdir(t, filepath.Join(base, "temp"))
	homeReal := mkdir(t, filepath.Join(base, "home"))
	tempLink, homeLink := filepath.Join(base, "temp-link"), filepath.Join(base, "home-link")
	for target, link := range map[string]string{tempReal: tempLink, homeReal: homeLink} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{
		filepath.Join(realPath(tempReal), "repo"),
		filepath.Join(tempLink, "repo"),
		mkdir(t, filepath.Join(tempReal, "..cache", "repo")),
		realPath(homeReal),
		homeLink,
		"/",
	} {
		if orcaRegisterable(realPath, p, homeLink, tempLink) {
			t.Errorf("%s may be added to Orca", p)
		}
	}
	for _, p := range []string{
		mkdir(t, filepath.Join(base, "temp-project")),
		mkdir(t, filepath.Join(homeReal, "proj")),
	} {
		if !orcaRegisterable(realPath, realPath(p), homeLink, tempLink) {
			t.Errorf("%s may not be added to Orca", p)
		}
	}
}

func TestOrcaExplicitWorkspaceDoesNotFallBackToAnotherWorkspace(t *testing.T) {
	h := New(nil, &testLocal{})
	trees := []orcart.Worktree{{WorktreeID: "first", Path: "/work/shared"}, {WorktreeID: "chosen", Path: "/work/shared"}}
	got, err := h.resolveWorktree(t.Context(), trees, "chosen", "/work/shared/sub")
	if err != nil || got.WorktreeID != "chosen" {
		t.Fatalf("explicit workspace was not honored: %v, %v", got, err)
	}
	for _, target := range []struct{ id, cwd string }{{"gone", "/work/shared"}, {"chosen", "/elsewhere"}} {
		if got, err := h.resolveWorktree(t.Context(), trees, target.id, target.cwd); err == nil || got != nil {
			t.Fatalf("stale or incompatible selection silently moved to another workspace: %v, %v", got, err)
		}
	}
}

func TestOrcaCdLine(t *testing.T) {
	h := New(nil, &testLocal{})
	root := t.TempDir()
	for _, tc := range []struct{ cwd, want string }{
		{root, ""},
		{root + "/", ""},
		{filepath.Join(root, "a b"), "cd '" + filepath.Join(root, "a b") + "'"},
		{"relative/dir", ""},
		{filepath.Join(root, "it's"), "cd '" + filepath.Join(root, `it'\''s`) + "'"},
	} {
		if got := h.cdLine(tc.cwd, root); got != tc.want {
			t.Errorf("orcaCdLine(%q) = %q, want %q", tc.cwd, got, tc.want)
		}
	}
}
