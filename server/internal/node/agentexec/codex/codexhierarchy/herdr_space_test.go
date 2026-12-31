package codexhierarchy_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssociateHerdrSpacesUniqueMatchAndSubdirectories(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	nonGitRoot := filepath.Join(realBase, "plain-docs")
	nonGitSub := filepath.Join(nonGitRoot, "notes", "2026")
	gitRoot := filepath.Join(realBase, "alpha-repo")
	gitSub := filepath.Join(gitRoot, "pkg", "api")
	for _, dir := range []string{nonGitSub, gitSub, filepath.Join(gitRoot, ".git")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkedRoot := filepath.Join(realBase, "plain-link")
	if err := os.Symlink(nonGitRoot, linkedRoot); err != nil {
		t.Fatal(err)
	}

	spaces := []codexhierarchy.HerdrSpace{
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-plain", "Plain", nonGitRoot, "w-parent", 3),
		codexhierarchy.NewHerdrSpace(host.HerdrCore, "hc-alpha", "Alpha", gitRoot, "", 2),
		// Non-Herdr host spaces and dir: groups must be ignored.
		codexhierarchy.NewHerdrSpace(host.Orca, "orca-plain", "OrcaPlain", nonGitRoot, "", 9),
		codexhierarchy.NewHerdrSpace(host.HerdrCore, "dir:"+nonGitRoot, "dir-group", nonGitRoot, "", 8),
	}

	list := []proto.Session{
		{
			SessionID:    "root-plain",
			Agent:        "codex",
			SourceKind:   "codex_app_server",
			Status:       proto.StatusWorking,
			Cwd:          filepath.Join(linkedRoot, "notes", "2026"),
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		},
		{
			SessionID:       "child-plain",
			Agent:           "codex",
			SourceKind:      "codex_app_server",
			Status:          proto.StatusDone,
			IsSubagent:      true,
			ParentSessionID: "root-plain",
			Cwd:             nonGitSub,
			Capabilities:    &proto.SessionCapabilities{Read: true},
		},
		{
			SessionID:       "grandchild-plain",
			Agent:           "codex",
			SourceKind:      "codex_app_server",
			Status:          proto.StatusOffline,
			IsSubagent:      true,
			ParentSessionID: "child-plain",
			Cwd:             nonGitSub,
			Capabilities:    &proto.SessionCapabilities{Read: true},
		},
		{
			SessionID:    "root-git",
			Agent:        "codex",
			SourceKind:   "codex_app_server",
			Status:       proto.StatusDone,
			Cwd:          gitSub,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		},
	}

	codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, nil, nil)

	rootPlain := list[0]
	if rootPlain.SpaceKind != host.Herdr || rootPlain.SpaceID != "w-plain" || rootPlain.SpaceName != "Plain" ||
		rootPlain.SpaceIndex != 3 || rootPlain.ParentSpaceID != "w-parent" || rootPlain.SpaceRole != proto.SessionSpaceOrdinary {
		t.Fatalf("plain root placement = %+v", rootPlain)
	}
	if rootPlain.PaneID != "" || rootPlain.WorkspaceID != "" || rootPlain.Capabilities.Terminal {
		t.Fatalf("plain root gained terminal placement or capability: pane=%q ws=%q caps=%+v",
			rootPlain.PaneID, rootPlain.WorkspaceID, rootPlain.Capabilities)
	}
	for _, child := range []proto.Session{list[1], list[2]} {
		if child.SpaceKind != host.Herdr || child.SpaceID != "w-plain" || child.SpaceName != "Plain" ||
			child.SpaceIndex != 3 || child.ParentSpaceID != "w-parent" || child.RootSessionID != "root-plain" {
			t.Fatalf("delegated child did not inherit root placement: %+v", child)
		}
	}
	rootGit := list[3]
	if rootGit.SpaceKind != host.HerdrCore || rootGit.SpaceID != "hc-alpha" || rootGit.SpaceName != "Alpha" || rootGit.SpaceIndex != 2 {
		t.Fatalf("git root placement = %+v", rootGit)
	}
}

func TestAssociateHerdrSpacesAmbiguousExplicitOfflineExitedAndHomeGuard(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	ambigDir := filepath.Join(realBase, "shared")
	uniqueDir := filepath.Join(realBase, "unique")
	homeSub := filepath.Join(realBase, "other-project")
	for _, dir := range []string{ambigDir, uniqueDir, homeSub} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	spaces := []codexhierarchy.HerdrSpace{
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-root", "/", "/", "", 0),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-home", "~", realBase, "", 1),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-a", "Task A", ambigDir, "", 2),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-b", "Task B", ambigDir, "", 3),
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-u", "Unique", uniqueDir, "", 4),
	}

	exited := map[string]bool{"exited-working": true}
	list := []proto.Session{
		// Ambiguous: two Herdr spaces share ambigDir.
		{SessionID: "ambig", Agent: "codex", Status: proto.StatusWorking, Cwd: ambigDir},
		// Explicit terminal/workspace placement must be preserved.
		{SessionID: "explicit-space", Agent: "codex", Status: proto.StatusWorking, Cwd: uniqueDir, SpaceKind: "codex_app", SpaceID: "codex-project:/other", SpaceName: "Other"},
		{SessionID: "explicit-pane", Agent: "codex", Status: proto.StatusWorking, Cwd: uniqueDir, PaneID: "w9:p1", WorkspaceID: "w9"},
		// Offline/interrupted must never be associated.
		{SessionID: "offline", Agent: "codex", Status: proto.StatusOffline, Cwd: uniqueDir},
		{SessionID: "interrupted", Agent: "codex", Status: proto.StatusInterrupted, Cwd: uniqueDir},
		// Exited thread (even transiently working from phone message) must NEVER be associated.
		{SessionID: "exited-working", Agent: "codex", Status: proto.StatusWorking, Cwd: uniqueDir},
		{SessionID: "exited-child", Agent: "codex", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: "exited-working", Cwd: uniqueDir},
		// Root "/" and "$HOME" workspaces must be rejected completely (both exact and prefix match).
		{SessionID: "under-home", Agent: "codex", Status: proto.StatusWorking, Cwd: homeSub},
		{SessionID: "at-home", Agent: "codex", Status: proto.StatusWorking, Cwd: realBase},
		{SessionID: "at-root", Agent: "codex", Status: proto.StatusWorking, Cwd: "/"},
	}

	codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, nil, func(id string) bool { return exited[id] })

	for _, idx := range []int{0, 3, 4, 5, 6, 7, 8, 9} {
		if list[idx].SpaceID != "" {
			t.Errorf("%s unexpectedly placed into %q", list[idx].SessionID, list[idx].SpaceID)
		}
	}
	if list[1].SpaceID != "codex-project:/other" || list[1].SpaceKind != "codex_app" {
		t.Errorf("explicit space overwritten: %+v", list[1])
	}
	if list[2].SpaceID != "" || list[2].PaneID != "w9:p1" || list[2].WorkspaceID != "w9" {
		t.Errorf("explicit pane modified: %+v", list[2])
	}
}

func TestAssociateHerdrSpacesDoesNotRewriteNonCodexOrUnrelatedSubsessions(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	projDir := filepath.Join(realBase, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	spaces := []codexhierarchy.HerdrSpace{
		codexhierarchy.NewHerdrSpace(host.Herdr, "w-proj", "Proj", projDir, "", 1),
	}
	list := []proto.Session{
		// Matching Codex root + its unplaced Codex child (should inherit Herdr space without touching RepoRoot).
		{SessionID: "codex-root", Agent: "codex", Status: proto.StatusWorking, Cwd: projDir, RepoRoot: "/repo/root"},
		{SessionID: "codex-child", Agent: "codex", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: "codex-root", Cwd: projDir, RepoRoot: "/child/repo"},
		// Codex sub-session with an explicit Orca placement under the associated root MUST NOT be overwritten.
		{SessionID: "codex-orca-child", Agent: "codex", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: "codex-root", Cwd: projDir, RepoRoot: "/orca/codex", SpaceKind: host.Orca, SpaceID: "orca-w9", SpaceName: "OrcaChild", SpaceIndex: 9},
		// Non-Codex (Claude / Orca) root + sub-session MUST NOT have RepoRoot or Space* rewritten.
		{SessionID: "orca-root", Agent: "claude", Status: proto.StatusWorking, Cwd: projDir, RepoRoot: "/orca/root", SpaceKind: host.Orca, SpaceID: "orca-w1", SpaceName: "OrcaRoot"},
		{SessionID: "orca-sub", Agent: "claude", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: "orca-root", Cwd: projDir, RepoRoot: "/orca/worker", SpaceKind: host.Orca, SpaceID: "orca-w2", SpaceName: "OrcaWorker", SpaceIndex: 7},
		// Unrelated Codex root already placed elsewhere + its child MUST NOT be rewritten.
		{SessionID: "other-codex-root", Agent: "codex", Status: proto.StatusWorking, Cwd: projDir, SpaceKind: "codex_app", SpaceID: "codex-project:/other", SpaceName: "Other"},
		{SessionID: "other-codex-child", Agent: "codex", Status: proto.StatusWorking, IsSubagent: true, ParentSessionID: "other-codex-root", Cwd: projDir, RepoRoot: "/keep/me", SpaceKind: "codex_app", SpaceID: "codex-project:/child", SpaceName: "ChildKeep"},
	}

	codexhierarchy.AssociateHerdrSpaces(list, spaces, realBase, nil, nil)

	if list[0].SpaceID != "w-proj" || list[1].SpaceID != "w-proj" || list[1].RootSessionID != "codex-root" {
		t.Fatalf("associated Codex root/child placement wrong: root=%+v child=%+v", list[0], list[1])
	}
	if list[1].RepoRoot != "/child/repo" {
		t.Fatalf("associated Codex child RepoRoot overwritten: %q", list[1].RepoRoot)
	}
	if list[2].SpaceID != "orca-w9" || list[2].SpaceKind != host.Orca || list[2].SpaceIndex != 9 || list[2].RepoRoot != "/orca/codex" {
		t.Fatalf("explicitly placed Orca Codex sub-session overwritten: %+v", list[2])
	}
	if list[4].SpaceID != "orca-w2" || list[4].SpaceKind != host.Orca || list[4].SpaceIndex != 7 || list[4].RepoRoot != "/orca/worker" {
		t.Fatalf("non-Codex/Orca sub-session rewritten: %+v", list[4])
	}
	if list[6].SpaceID != "codex-project:/child" || list[6].RepoRoot != "/keep/me" {
		t.Fatalf("unrelated Codex sub-session rewritten: %+v", list[6])
	}
}
