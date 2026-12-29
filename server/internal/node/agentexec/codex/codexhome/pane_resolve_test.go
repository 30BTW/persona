package codexhome_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

// Two panes show the same title, which names an indexed thread one of them already runs. The other pane may not stay
// on its stale reported thread: ResolvePane must return an empty match when byTitle reports the title is already claimed.
func TestResolvePaneTitleAlreadyClaimedDoesNotKeepStaleThread(t *testing.T) {
	const (
		home     = "/home/example/.codex"
		reported = "0a000000-0000-4000-8000-000000000051"
		claimed  = "0a000000-0000-4000-8000-000000000052"
		cwd      = "/work/repo"
	)
	resumedPane := host.Agent{
		Agent: "codex", PaneID: "w4:p2", TabID: "w4:t2", Cwd: cwd, ForegroundCwd: cwd,
		Title: "Already open | repo", AgentStatus: proto.StatusIdle,
		AgentSession: &host.AgentSession{Kind: "id", Value: reported},
	}
	taken := map[string]host.Agent{
		claimed: {Agent: "codex", PaneID: "w4:p1", Cwd: cwd, Title: "Already open | repo"},
	}

	ev := codexhome.NewPaneEvidence(home, map[string]string{}, map[string][]string{}, nil,
		codexhome.NewOwnerThread(home, reported, "/rollout/"+reported+".jsonl"), codexhome.OwnerThread{}, codexhome.OwnerThread{})
	rolloutPath := func(string, string) string { return "" }
	forkParent := func(string, string) (string, bool) { return "", false }
	openRollouts := func([]int) (map[int][]string, bool) { return nil, false }
	titleThread := func(string, host.Agent) string { return "" }
	byTitle := func(_ string, _ host.Agent, _ string, gotTaken map[string]host.Agent) (string, bool) {
		if _, ok := gotTaken[claimed]; ok {
			return "", true
		}
		return claimed, false
	}
	threadTitle := func(string, string) string { return "" }
	threadFormerlyNamed := func(string, string, func(string) bool) bool { return false }

	q := codexhome.NewPaneQuery(home, reported, "", resumedPane.Title, "", false, true, false)
	if match := codexhome.ResolvePane(q, resumedPane, taken, ev,
		rolloutPath, forkParent, openRollouts, titleThread, byTitle, threadTitle, threadFormerlyNamed); match.ID() != "" {
		t.Fatalf("pane whose title names another pane's thread stayed on %q, want empty match", match.ID())
	}
	// When no other pane has claimed the titled thread, ResolvePane switches to it.
	if match := codexhome.ResolvePane(q, resumedPane, map[string]host.Agent{}, ev,
		rolloutPath, forkParent, openRollouts, titleThread, byTitle, threadTitle, threadFormerlyNamed); match.ID() != claimed {
		t.Fatalf("unclaimed titled thread resolved to %q, want %q", match.ID(), claimed)
	}
}

// A thread whose rollout is not written yet is still registered with its home, for a listed pane and a waiting start:
// without that, its messages would go to the default home.
func TestResolvePaneRegistersAThreadBeforeItsRollout(t *testing.T) {
	const home, legacy, id = "/second/.codex", "/home/.codex", "fa000000-0000-4000-8000-000000000002"
	resolve := func(id string, waiting bool) codexhome.PaneMatch {
		ev := codexhome.NewPaneEvidence(legacy, nil, nil, nil,
			codexhome.NewOwnerThread(home, id, ""), codexhome.OwnerThread{}, codexhome.OwnerThread{})
		return codexhome.ResolvePane(codexhome.NewPaneQuery(home, id, "", "", "", waiting, true, false),
			host.Agent{Agent: "codex", PaneID: "w1:p1"}, nil, ev,
			func(string, string) string { return "" },
			func(string, string) (string, bool) { return "", false },
			func([]int) (map[int][]string, bool) { return nil, false },
			func(string, host.Agent) string { return "" },
			func(string, host.Agent, string, map[string]host.Agent) (string, bool) { return "", false },
			func(string, string) string { return "" },
			func(string, string, func(string) bool) bool { return false })
	}
	for _, waiting := range []bool{false, true} {
		m := resolve(id, waiting)
		gotHome, thread, path, ok := m.Registration()
		if !ok || gotHome != home || thread != id || path != "" {
			t.Errorf("waiting=%v: registration = %q %q %q %v", waiting, gotHome, thread, path, ok)
		}
		if want := codexhome.SourceID(home, id, legacy); m.ID()+m.Named() != want || (m.Named() != "") != waiting {
			t.Errorf("waiting=%v: id=%q named=%q, want %q", waiting, m.ID(), m.Named(), want)
		}
		public := resolve(m.ID()+m.Named(), waiting) // a kept row reports the public id
		if _, _, _, ok := public.Registration(); ok || public.ID()+public.Named() != m.ID()+m.Named() {
			t.Errorf("waiting=%v: a public id resolved to %+v", waiting, public)
		}
	}
}
