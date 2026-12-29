package traex

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

const testOwnerPane = "w1:p2"

func testTitleOrDoneStatus(_ context.Context, p host.Agent) string {
	if TitleWorking(p.RawTitle) {
		return proto.StatusWorking
	}
	return proto.StatusDone
}

// snapshotFixture builds the read-once evidence and the late-step readers the
// pure recognition needs. Tests stay in package traex and only replace setup;
// the assertions below are unchanged from the port-based version.
type snapshotFixture struct {
	home      string
	threads   map[string]Thread
	ownerDeps OwnerDeps
	paneOf    func(pid int) string
	parent    func(pid int) (int, error)
	argv      func(pid int) ([]string, error)
	paneProcs func(context.Context, string) ([]int, error)
	rollout   func(home, id string) string
	meta      func(home, path string) Meta
	isManaged func(name string) bool
}

// evidence is what the node collects before recognition: the writers and the pane each names.
func (f snapshotFixture) evidence() (OwnerSet, map[int]string) {
	owners := ReadOwners(f.ownerDeps, f.threads)
	paneByPID := map[int]string{}
	for pid := range owners.Direct {
		paneByPID[pid] = f.paneOf(pid)
	}
	for pid := range owners.Shared {
		paneByPID[pid] = f.paneOf(pid)
	}
	return owners, paneByPID
}

func (f snapshotFixture) run(ctx context.Context, panes, agents []host.Agent) []host.Agent {
	parent := f.parent
	if parent == nil {
		parent = func(int) (int, error) { return 1, nil }
	}
	rollout := f.rollout
	if rollout == nil {
		rollout = func(string, string) string { return "" }
	}
	meta := f.meta
	if meta == nil {
		meta = func(string, string) Meta { return Meta{} }
	}
	cwdOf := func(home, id string) string {
		return meta(home, rollout(home, id)).Cwd
	}
	owners, paneByPID := f.evidence()
	return SnapshotAgents(ctx, f.home, f.threads, owners, paneByPID, panes, agents,
		parent, f.argv, f.paneProcs, f.isManaged, testIsShell, cwdOf, testTitleOrDoneStatus)
}

// An Orca terminal can use an unrelated workspace as a container, then cd into
// the requested directory. The conversation directory is not that container.
func TestTraexConversationDirectoryDiffersFromTerminalContainer(t *testing.T) {
	const pane = testOwnerPane
	const cwd = "/work/isolated-probe"
	const pid = 6001
	home := t.TempDir()
	writeOwnerFile(t, home, testThreadMain, pid, "TRAE CLI", time.Now())

	rollout := func(_, id string) string {
		if id == testThreadMain {
			return "/rollout/" + id
		}
		return ""
	}
	metaOf := func(_, p string) Meta {
		if p == "/rollout/"+testThreadMain {
			return Meta{Root: testThreadMain, Cwd: cwd, Sub: false}
		}
		return Meta{}
	}
	f := snapshotFixture{
		home:    home,
		threads: nil,
		ownerDeps: OwnerDeps{
			Home:        home,
			Alive:       func(p int) bool { return p == pid },
			ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
			RolloutPath: rollout,
			MetaOf:      metaOf,
		},
		paneOf: func(p int) string {
			if p == pid {
				return pane
			}
			return ""
		},
		rollout: rollout,
		meta:    metaOf,
	}
	panes := []host.Agent{{PaneID: pane, Cwd: "/work/unrelated-project", WorkspaceID: "container", RawTitle: "⠸ running"}}
	agents := f.run(context.Background(), panes, nil)
	if len(agents) != 1 || agents[0].SessionID() != testThreadMain {
		t.Fatalf("conversation identity = %+v", agents)
	}
	if got := agents[0].Cwd; got != cwd {
		t.Fatalf("conversation directory = %q, want %q (terminal container is %q)", got, cwd, panes[0].Cwd)
	}
	if agents[0].WorkspaceID != "container" {
		t.Fatalf("the real terminal container was lost: %+v", agents[0])
	}
}

func TestTraexPaginatedConversationDirectoryDiffersFromContainer(t *testing.T) {
	const pid = 6002
	home := t.TempDir()
	writeOwnerFile(t, home, testThreadMain, pid, "TRAE CLI", time.Now())
	threads := map[string]Thread{
		testThreadMain:     {ID: testThreadMain, Source: "cli", Cwd: "/work/app"},
		testThreadGuardian: {ID: testThreadGuardian, Source: `{"subagent":{"other":"guardian"}}`, Cwd: "/work/app"},
	}
	f := snapshotFixture{
		home:    home,
		threads: threads,
		ownerDeps: OwnerDeps{
			Home:        home,
			Alive:       func(p int) bool { return p == pid },
			ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
			RolloutPath: func(string, string) string { return "" },
			MetaOf:      func(string, string) Meta { return Meta{} },
			Paginated:   true,
		},
		paneOf: func(p int) string {
			if p == pid {
				return testOwnerPane
			}
			return ""
		},
	}
	panes := []host.Agent{{PaneID: testOwnerPane, Cwd: "/work/unrelated-project", WorkspaceID: "container", RawTitle: "⠸ running"}}
	got := f.run(context.Background(), panes, nil)
	if len(got) != 1 || got[0].Cwd != "/work/app" || got[0].WorkspaceID != "container" {
		t.Fatalf("paginated conversation directory or terminal placement is wrong: %+v", got)
	}
}

func newNestedOwnerFixture(t *testing.T) (string, int, int, snapshotFixture) {
	t.Helper()
	const ancestorPID = 7001
	const nestedPID = 7002
	home := t.TempDir()
	now := time.Now()
	writeOwnerFile(t, home, testThreadMain, ancestorPID, "TRAE CLI", now.Add(-time.Minute))
	writeOwnerFile(t, home, testThreadNew, nestedPID, "TRAE CLI", now)
	threads := map[string]Thread{
		testThreadMain:     {ID: testThreadMain, Source: "cli", Cwd: "/work/app"},
		testThreadNew:      {ID: testThreadNew, Source: "cli", Cwd: "/work/app"},
		testThreadGuardian: {ID: testThreadGuardian, Source: `{"subagent":{"other":"guardian"}}`, Cwd: "/work/app"},
	}
	f := snapshotFixture{
		home:    home,
		threads: threads,
		ownerDeps: OwnerDeps{
			Home:        home,
			Alive:       func(p int) bool { return p == ancestorPID || p == nestedPID },
			ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
			RolloutPath: func(string, string) string { return "" },
			MetaOf:      func(string, string) Meta { return Meta{} },
			Paginated:   true,
		},
		paneOf: func(p int) string {
			if p == ancestorPID || p == nestedPID {
				return testOwnerPane
			}
			return ""
		},
		parent: func(p int) (int, error) {
			switch p {
			case nestedPID:
				return ancestorPID, nil
			case ancestorPID:
				return 1, nil
			default:
				return 0, os.ErrNotExist
			}
		},
	}
	return home, ancestorPID, nestedPID, f
}

func TestTraexPaneOwnersKeepConfirmedHostSession(t *testing.T) {
	_, _, _, f := newNestedOwnerFixture(t)
	panes := []host.Agent{{PaneID: testOwnerPane, RawTitle: "⠸ running"}}
	for range 64 {
		agents := []host.Agent{{Agent: agent, PaneID: testOwnerPane,
			AgentSession: &host.AgentSession{Kind: "id", Value: testThreadMain}}}
		if added := f.run(context.Background(), panes, agents); len(added) != 0 {
			t.Fatalf("the same pane was added again: %+v", added)
		}
		if got := agents[0]; got.SessionID() != testThreadMain || got.AgentStatus != proto.StatusWorking {
			t.Fatalf("a nested writer replaced the terminal's confirmed session: %+v", got)
		}
	}
}

func TestTraexPaneOwnersChooseAncestorOncePerPane(t *testing.T) {
	for _, tc := range []struct {
		name     string
		reported bool
		id       string
	}{
		{name: "undetected terminal"},
		{name: "sessionless host", reported: true},
		{name: "stale host", reported: true, id: testThreadOld},
		{name: "nested host claim", reported: true, id: testThreadNew},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, f := newNestedOwnerFixture(t)
			panes := []host.Agent{{PaneID: testOwnerPane, RawTitle: "⠸ running"}}
			for range 32 {
				var agents []host.Agent
				if tc.reported {
					agents = []host.Agent{{Agent: agent, PaneID: testOwnerPane,
						AgentSession: &host.AgentSession{Kind: "id", Value: tc.id}}}
				}
				added := f.run(context.Background(), panes, agents)
				all := append(agents, added...)
				if len(all) != 1 || all[0].SessionID() != testThreadMain || all[0].AgentStatus != proto.StatusWorking {
					t.Fatalf("expected only the ancestor's terminal conversation, got %+v", all)
				}
			}
		})
	}
}

func TestTraexPaneOwnersKeepOlderMainWriterForSameProcess(t *testing.T) {
	home, ancestorPID, _, f := newNestedOwnerFixture(t)
	now := time.Now()
	writeOwnerFile(t, home, testThreadNew, ancestorPID, "TRAE CLI", now)
	old := now.Add(-time.Hour)
	p := filepath.Join(home, "thread-writer-locks", testThreadMain+".owner.json")
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	agents := []host.Agent{{Agent: agent, PaneID: testOwnerPane,
		AgentSession: &host.AgentSession{Kind: "id", Value: testThreadMain}}}
	added := f.run(context.Background(), []host.Agent{{PaneID: testOwnerPane, RawTitle: "⠸ running"}}, agents)
	if len(added) != 0 || agents[0].SessionID() != testThreadMain {
		t.Fatalf("the newer main thread displaced a still-owned host session: %+v, %+v", agents, added)
	}
}

func TestTraexPaneOwnersDoNotPromotePaginatedGuardian(t *testing.T) {
	const pid = 7101
	home := t.TempDir()
	writeOwnerFile(t, home, testThreadGuardian, pid, "TRAE CLI", time.Now())
	threads := map[string]Thread{
		testThreadMain:     {ID: testThreadMain, Source: "cli", Cwd: "/work/app"},
		testThreadGuardian: {ID: testThreadGuardian, Source: `{"subagent":{"other":"guardian"}}`, Cwd: "/work/app"},
	}
	ownerDeps := OwnerDeps{
		Home:        home,
		Alive:       func(p int) bool { return p == pid },
		ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
		RolloutPath: func(string, string) string { return "" },
		MetaOf:      func(string, string) Meta { return Meta{} },
		Paginated:   true,
	}
	if got := ReadOwners(ownerDeps, threads).Direct; len(got) != 0 {
		t.Fatalf("a guardian without rollout ancestry became a main owner: %v", got)
	}
	f := snapshotFixture{
		home:      home,
		threads:   threads,
		ownerDeps: ownerDeps,
		paneOf: func(p int) string {
			if p == pid {
				return testOwnerPane
			}
			return ""
		},
	}
	for _, reported := range []bool{false, true} {
		var agents []host.Agent
		if reported {
			agents = []host.Agent{{Agent: agent, PaneID: testOwnerPane,
				AgentSession: &host.AgentSession{Kind: "id", Value: testThreadGuardian}}}
		}
		added := f.run(context.Background(), []host.Agent{{PaneID: testOwnerPane}}, agents)
		if len(added) != 0 || reported && agents[0].SessionID() != "" {
			t.Fatalf("a known guardian surfaced as a root conversation: %+v, %+v", agents, added)
		}
	}
}

func TestTraexPaginatedGuardianRolloutIdentifiesPane(t *testing.T) {
	const pid = 7102
	home := t.TempDir()
	writeOwnerFile(t, home, testThreadGuardian, pid, "TRAE CLI", time.Now())
	threads := map[string]Thread{
		testThreadMain:     {ID: testThreadMain, Source: "cli", Cwd: "/work/app"},
		testThreadGuardian: {ID: testThreadGuardian, Source: `{"subagent":{"other":"guardian"}}`, Cwd: "/work/app"},
	}
	rolloutPath := func(_, id string) string {
		if id == testThreadGuardian {
			return "/rollout/" + testThreadGuardian
		}
		return ""
	}
	metaOf := func(_, p string) Meta {
		if p == "/rollout/"+testThreadGuardian {
			return Meta{Root: testThreadMain, Sub: true}
		}
		return Meta{}
	}
	f := snapshotFixture{
		home:    home,
		threads: threads,
		ownerDeps: OwnerDeps{
			Home:        home,
			Alive:       func(p int) bool { return p == pid },
			ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
			RolloutPath: rolloutPath,
			MetaOf:      metaOf,
			Paginated:   true,
		},
		paneOf: func(p int) string {
			if p == pid {
				return testOwnerPane
			}
			return ""
		},
		rollout: rolloutPath,
		meta:    metaOf,
	}
	got := f.run(context.Background(), []host.Agent{{PaneID: testOwnerPane}}, nil)
	if len(got) != 1 || got[0].SessionID() != testThreadMain {
		t.Fatalf("pane with only the guardian's lock: %+v, want its parent", got)
	}
}

func TestSnapshotAgentsSharedWriterIsolationAndForegroundResolution(t *testing.T) {
	const (
		daemonPID = 8001
		fgPID1    = 8101
		fgPID2    = 8102
	)
	home := t.TempDir()
	now := time.Now()
	// Generic daemon (not named app-server) owns both testThreadMain and testThreadNew while inheriting w1:p1.
	// Pane w1:p2 explicitly claims testThreadNew via foreground resume, proving the writer is shared across panes,
	// so w1:p1 (running a bare shell / fresh client without a bound conversation) must NEVER inherit testThreadMain.
	writeOwnerFile(t, home, testThreadMain, daemonPID, "TRAE CLI", now.Add(-time.Minute))
	writeOwnerFile(t, home, testThreadNew, daemonPID, "TRAE CLI", now)
	threads := map[string]Thread{
		testThreadMain:     {ID: testThreadMain, Source: "cli", Cwd: "/work/a"},
		testThreadNew:      {ID: testThreadNew, Source: "cli", Cwd: "/work/b"},
		testThreadGuardian: {ID: testThreadGuardian, Source: `{"subagent":{"other":"guardian"}}`, Cwd: "/work/a"},
	}
	procArgv := func(pid int) ([]string, error) {
		switch pid {
		case daemonPID:
			return []string{"traex-daemon"}, nil
		case fgPID1:
			return []string{"traecli"}, nil
		case fgPID2:
			return []string{"traecli", "resume", testThreadNew}, nil
		default:
			return nil, os.ErrNotExist
		}
	}
	f := snapshotFixture{
		home:    home,
		threads: threads,
		ownerDeps: OwnerDeps{
			Home:        home,
			Alive:       func(p int) bool { return p == daemonPID },
			ProcessArgv: procArgv,
			RolloutPath: func(string, string) string { return "" },
			MetaOf:      func(string, string) Meta { return Meta{} },
			Paginated:   true,
		},
		paneOf: func(p int) string {
			if p == daemonPID {
				return "w1:p1"
			}
			return ""
		},
		argv: procArgv,
		paneProcs: func(_ context.Context, pane string) ([]int, error) {
			if pane == "w1:p1" {
				return []int{fgPID1}, nil
			}
			if pane == "w1:p2" {
				return []int{fgPID2}, nil
			}
			return nil, nil
		},
	}
	panes := []host.Agent{
		{PaneID: "w1:p1", Cwd: "/work/container"},
		{PaneID: "w1:p2", Cwd: "/work/container"},
		{PaneID: "w1:p3", Cwd: "/work/container", ForegroundArgv: []string{"traecli", "resume", testThreadGuardian}},
	}
	added := f.run(context.Background(), panes, nil)
	if len(added) != 1 {
		t.Fatalf("expected only pane w1:p2 (w1:p1 must not inherit cross-pane daemon thread, w1:p3 guardian must be ignored), got %+v", added)
	}
	if added[0].PaneID != "w1:p2" || added[0].SessionID() != testThreadNew || added[0].Cwd != "/work/b" {
		t.Fatalf("resolved pane mismatch: %+v", added[0])
	}
}
