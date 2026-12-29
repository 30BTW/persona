package archiveread

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// closedAutoAgent is the closed-session shape the auto-admission table starts from, mirroring the root test kit's
// closedAgent (the pure rule has no Service or store dependency).
func closedAutoAgent(at time.Time) proto.Session {
	return proto.Session{SessionID: "s1", MachineID: "box", Cwd: "/code/app", Agent: "claude", Status: proto.StatusOffline,
		State: proto.StateOffline, StartedByPersona: true, UpdatedAt: at, LastText: "API Error: 400"}
}

func TestAutoArchivable(t *testing.T) {
	now := time.Now()
	idle := 3 * 24 * time.Hour
	old := now.Add(-4 * 24 * time.Hour)
	wake := now.Add(time.Hour)
	type link struct {
		open, filed, onTodo, reviewer bool
		lastDone                      time.Time
	}
	none := link{}
	doneLong := link{onTodo: true, lastDone: old}
	cases := []struct {
		name string
		edit func(*proto.Session)
		link link
		idle time.Duration
		want bool
	}{
		{"closed, idle, on no to-do", func(*proto.Session) {}, none, idle, true},
		{"closed, idle, its to-dos done", func(*proto.Session) {}, doneLong, idle, true},
		{"unread result", func(s *proto.Session) { s.State = proto.StateUnread }, doneLong, idle, true},
		{"asks something, its to-dos done", func(s *proto.Session) { s.AwaitsReply = true }, doneLong, idle, true},
		{"work done", func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkDone} }, none, idle, true},
		// The shapes closed sessions have in a real list: no host and no pane, whatever the status says.
		{"hostless, offline / offline", func(s *proto.Session) { s.Status, s.State = proto.StatusOffline, proto.StateOffline }, doneLong, idle, true},
		{"hostless, interrupted / unknown (cut off by a node restart)", func(s *proto.Session) { s.Status, s.State = proto.StatusInterrupted, proto.StateUnknown }, doneLong, idle, true},
		{"hostless, idle / idle", func(s *proto.Session) { s.Status, s.State = proto.StatusIdle, proto.StateIdle }, doneLong, idle, true},
		{"hostless, unknown / unknown", func(s *proto.Session) { s.Status, s.State = proto.StatusUnknown, proto.StateUnknown }, doneLong, idle, true},
		{"hostless, interrupted, on no to-do", func(s *proto.Session) { s.Status, s.State = proto.StatusInterrupted, proto.StateUnknown }, none, idle, true},

		{"switched off", func(*proto.Session) {}, none, 0, false},
		{"active two days ago", func(s *proto.Session) { s.UpdatedAt = now.Add(-2 * 24 * time.Hour) }, none, idle, false},
		{"its to-do done two days ago", func(*proto.Session) {}, link{onTodo: true, lastDone: now.Add(-2 * 24 * time.Hour)}, idle, false},
		{"restored by the user yesterday", func(s *proto.Session) { s.ArchiveChangedAt = ChangedAt(now.Add(-24 * time.Hour)) }, none, idle, false},
		{"no last step known", func(s *proto.Session) { s.UpdatedAt = time.Time{} }, none, idle, false},
		{"archived already", func(s *proto.Session) { s.Archived = true }, none, idle, false},
		{"linked to an open to-do", func(*proto.Session) {}, link{open: true, onTodo: true}, idle, false},
		{"linked to an open to-do and a done one", func(*proto.Session) {}, link{open: true, onTodo: true, lastDone: old}, idle, false},
		{"filed under a current direction", func(*proto.Session) {}, link{filed: true}, idle, false},
		{"filed under a current direction, its to-dos done", func(*proto.Session) {}, link{filed: true, onTodo: true, lastDone: old}, idle, false},
		{"assistant conversation", func(s *proto.Session) { s.Assistant = true }, none, idle, false},
		{"a review's reviewer", func(*proto.Session) {}, link{reviewer: true, onTodo: true, lastDone: old}, idle, false},
		{"a subagent's row", func(s *proto.Session) { s.IsSubagent = true }, none, idle, false},
		{"another tool's session", func(s *proto.Session) { s.SourceKind = "codex_app_server" }, none, idle, false},
		// Closed non-desktop Codex threads and runtime sessions archive themselves too, in Persona alone (#25036).
		{"a closed Codex CLI thread", func(s *proto.Session) {
			s.Agent, s.SourceKind, s.AgentSurface, s.Status = "codex", "codex_history", transcript.SurfaceCLI, proto.StatusOffline
		}, none, idle, true},
		{"a closed Codex thread with no surface", func(s *proto.Session) {
			s.Agent, s.SourceKind, s.Status = "codex", "codex_history", proto.StatusOffline
		}, none, idle, true},
		{"a closed Codex App thread, quiet in its sidebar (#40213)", func(s *proto.Session) {
			s.Agent, s.SourceKind, s.AgentSurface, s.Status = "codex", "codex_history", transcript.SurfaceDesktop, proto.StatusOffline
		}, none, idle, false},
		{"a closed runtime session", func(s *proto.Session) {
			s.Agent, s.SourceKind, s.Status, s.State = "agy", proto.SourceRuntime, proto.StatusOffline, proto.StateOffline
		}, none, idle, true},
		{"a runtime session its runtime still lists as idle", func(s *proto.Session) {
			s.Agent, s.SourceKind, s.Status, s.State = "agy", proto.SourceRuntime, proto.StatusIdle, proto.StateIdle
		}, none, idle, false},
		{"the Claude desktop app's session, quiet in its sidebar", func(s *proto.Session) {
			s.Agent, s.AgentSurface, s.Status, s.State = "claude", transcript.SurfaceDesktop, proto.StatusOffline, proto.StateOffline
		}, doneLong, idle, false},
		{"a command-line session", func(s *proto.Session) { s.Agent, s.AgentSurface = "claude", transcript.SurfaceCLI }, none, idle, true},
		{"still open in a tab", func(s *proto.Session) { s.Status, s.PaneID = proto.StatusIdle, "w1:p1" }, none, idle, false},
		{"a tab without a status", func(s *proto.Session) { s.PaneID = "w1:p1" }, none, idle, false},
		{"working", func(s *proto.Session) { s.Status, s.State = proto.StatusWorking, proto.StateWorking }, none, idle, false},
		{"working by its state", func(s *proto.Session) { s.State = proto.StateWorking }, none, idle, false},
		{"working in the background", func(s *proto.Session) { s.BackgroundWorking = true }, none, idle, false},
		{"state unknown in a pane", func(s *proto.Session) { s.Status, s.State, s.PaneID = proto.StatusUnknown, proto.StateUnknown, "w1:p1" }, none, idle, false},
		{"state unknown in a host", func(s *proto.Session) { s.Status, s.State, s.Host = proto.StatusUnknown, proto.StateUnknown, "herdr" }, none, idle, false},
		{"idle in a host without a pane", func(s *proto.Session) { s.Status, s.State, s.Host = proto.StatusIdle, proto.StateIdle, "paseo" }, none, idle, false},
		{"hostless, interrupted, a card waits", func(s *proto.Session) {
			s.Status, s.State, s.PendingInteractions = proto.StatusInterrupted, proto.StateNeedsYou, 1
		}, doneLong, idle, false},
		{"hostless, interrupted, linked to an open to-do", func(s *proto.Session) { s.Status, s.State = proto.StatusInterrupted, proto.StateUnknown },
			link{open: true, onTodo: true}, idle, false},
		{"hostless, blocked", func(s *proto.Session) { s.Status = proto.StatusBlocked }, none, idle, false},
		{"another tool's, idle without a pane", func(s *proto.Session) {
			s.SourceKind, s.Status, s.State = "codex_app_server", proto.StatusIdle, proto.StateIdle
		}, none, idle, false},
		{"starting", func(s *proto.Session) { s.Starting = true }, none, idle, false},
		{"a card waits", func(s *proto.Session) { s.PendingInteractions = 1 }, doneLong, idle, false},
		{"needs you", func(s *proto.Session) { s.State = proto.StateNeedsYou }, doneLong, idle, false},
		{"queued input", func(s *proto.Session) { s.Queued = []string{"next"} }, doneLong, idle, false},
		{"background shell", func(s *proto.Session) { s.Background = []proto.BackgroundTask{{}} }, none, idle, false},
		{"subagent running", func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} }, none, idle, false},
		{"workflow running", func(s *proto.Session) { s.Workflows = []proto.Workflow{{TaskID: "w", Running: true}} }, none, idle, false},
		{"loop", func(s *proto.Session) { s.Loop = &proto.LoopInfo{} }, none, idle, false},
		{"serving a port", func(s *proto.Session) { s.Ports = []proto.Port{{}} }, none, idle, false},
		{"a wake is due", func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkDone, WakeAt: wake} }, doneLong, idle, false},
		{"waits on the user's decision", func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser} }, doneLong, idle, false},
		{"waits for CI", func(s *proto.Session) { s.Work = &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal} }, doneLong, idle, false},
		{"asks something, on no to-do", func(s *proto.Session) { s.AwaitsReply = true }, none, idle, false},
	}
	for _, c := range cases {
		s := closedAutoAgent(old)
		s.LastText = "done"
		c.edit(&s)
		if got := AutoArchivable(s, now, c.idle, c.link.open, c.link.filed, c.link.onTodo, c.link.reviewer, c.link.lastDone); got != c.want {
			t.Errorf("%s: autoArchivable = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestAutoArchivableDesktopSurfaceInvariant pins the product norm (#8408, #40213): any desktop app session
// (AgentSurface == SurfaceDesktop) is never auto-archived regardless of Agent, SourceKind, or StartedByPersona,
// while non-desktop closed sessions of AutoArchiveSource kinds remain auto-archivable.
func TestAutoArchivableDesktopSurfaceInvariant(t *testing.T) {
	now := time.Now()
	idle := 3 * 24 * time.Hour
	old := now.Add(-10 * 24 * time.Hour)

	desktopCases := []struct {
		name       string
		agent      string
		sourceKind string
	}{
		{"claude legacy offline desktop", "claude", ""},
		{"claude desktop sourced", "claude", proto.SourceClaudeDesktop},
		{"codex app history", "codex", "codex_history"},
		{"codex app live server", "codex", "codex_app_server"},
		{"runtime on desktop surface", "agy", proto.SourceRuntime},
		{"future desktop app source", "future", "future_desktop_app"},
	}
	for _, tc := range desktopCases {
		for _, startedByPersona := range []bool{false, true} {
			s := closedAutoAgent(old)
			s.Agent = tc.agent
			s.SourceKind = tc.sourceKind
			s.AgentSurface = transcript.SurfaceDesktop
			s.StartedByPersona = startedByPersona
			s.LastText = "done"
			if !DesktopSidebarOwned(s) {
				t.Errorf("%s (startedByPersona=%v): DesktopSidebarOwned = false, want true", tc.name, startedByPersona)
			}
			if AutoArchivable(s, now, idle, false, false, false, false, time.Time{}) {
				t.Errorf("%s (startedByPersona=%v): AutoArchivable = true, want false", tc.name, startedByPersona)
			}
			if AutoArchivable(s, now, idle, false, false, true, false, old) {
				t.Errorf("%s (startedByPersona=%v, done todo): AutoArchivable = true, want false", tc.name, startedByPersona)
			}
		}
	}

	nonDesktopCases := []struct {
		name       string
		agent      string
		sourceKind string
		surface    string
	}{
		{"persona claude no surface", "claude", "", ""},
		{"claude cli", "claude", "", transcript.SurfaceCLI},
		{"codex cli history", "codex", "codex_history", transcript.SurfaceCLI},
		{"codex history no surface", "codex", "codex_history", ""},
		{"t3code orphaned codex rollout", "codex", "codex_history", transcript.SurfaceT3Code},
		{"runtime offline", "agy", proto.SourceRuntime, ""},
	}
	for _, tc := range nonDesktopCases {
		s := closedAutoAgent(old)
		s.Agent = tc.agent
		s.SourceKind = tc.sourceKind
		s.AgentSurface = tc.surface
		s.LastText = "done"
		if DesktopSidebarOwned(s) {
			t.Errorf("%s: DesktopSidebarOwned = true, want false", tc.name)
		}
		if !AutoArchivable(s, now, idle, false, false, false, false, time.Time{}) {
			t.Errorf("%s: AutoArchivable = false, want true", tc.name)
		}
	}
}

func TestAutoArchivableWithPolicyPRAndSnooze(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	policy := AutoArchivePolicy{
		Idle:          3 * 24 * time.Hour,
		KeepOpenPRs:   true,
		MergedPRGrace: 2 * time.Hour,
	}
	old := now.Add(-5 * 24 * time.Hour)
	recent := now.Add(-3 * time.Hour)
	mergedAt := now.Add(-3 * time.Hour)
	justMerged := now.Add(-30 * time.Minute)

	cases := []struct {
		name   string
		edit   func(*proto.Session)
		policy AutoArchivePolicy
		facts  AutoArchiveFacts
		want   bool
	}{
		{
			name:   "open PR protected when keep_open_pr_sessions is enabled",
			edit:   func(*proto.Session) {},
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: old, PR: SessionPRState{HasOpenPR: true, HasUnmergedPR: true}},
			want:   false,
		},
		{
			name:   "open PR archivable when keep_open_pr_sessions is disabled",
			edit:   func(*proto.Session) {},
			policy: AutoArchivePolicy{Idle: 3 * 24 * time.Hour, KeepOpenPRs: false, MergedPRGrace: 2 * time.Hour},
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: old, PR: SessionPRState{HasOpenPR: true, HasUnmergedPR: true}},
			want:   true,
		},
		{
			name:   "merged PR settles after short grace window",
			edit:   func(s *proto.Session) { s.UpdatedAt = recent },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: recent, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   true,
		},
		{
			name:   "merged PR waits during grace window",
			edit:   func(s *proto.Session) { s.UpdatedAt = recent },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: recent, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: justMerged}},
			want:   false,
		},
		{
			name:   "merged PR fast settle disabled when grace is zero",
			edit:   func(s *proto.Session) { s.UpdatedAt = recent },
			policy: AutoArchivePolicy{Idle: 3 * 24 * time.Hour, KeepOpenPRs: true, MergedPRGrace: 0},
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: recent, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "merged PR still respects awaits_reply protection",
			edit:   func(s *proto.Session) { s.UpdatedAt = recent; s.AwaitsReply = true },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: recent, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "pinned session protected even when PR merged",
			edit:   func(s *proto.Session) { s.UpdatedAt = old },
			policy: policy,
			facts:  AutoArchiveFacts{Pinned: true, OnTodo: true, LastDone: old, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "snoozed session protected via facts",
			edit:   func(s *proto.Session) { s.UpdatedAt = old },
			policy: policy,
			facts:  AutoArchiveFacts{Snoozed: true, OnTodo: true, LastDone: old, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "snoozed session protected via row snoozed_until",
			edit:   func(s *proto.Session) { s.UpdatedAt = old; s.SetSnoozedUntil(now.Add(time.Hour)) },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: old, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "expired row snooze does not block auto-archive",
			edit:   func(s *proto.Session) { s.UpdatedAt = recent; s.SetSnoozedUntil(now.Add(-time.Minute)) },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: recent, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   true,
		},
		{
			name:   "desktop app session never auto-archives even when PR merged",
			edit:   func(s *proto.Session) { s.UpdatedAt = old; s.AgentSurface = transcript.SurfaceDesktop },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: old, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "direction-filed session protected even when PR merged",
			edit:   func(s *proto.Session) { s.UpdatedAt = old },
			policy: policy,
			facts:  AutoArchiveFacts{Filed: true, OnTodo: true, LastDone: old, PR: SessionPRState{HasMergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
		{
			name:   "partial merged plus unmerged PR does not fast-settle",
			edit:   func(s *proto.Session) { s.UpdatedAt = recent },
			policy: policy,
			facts:  AutoArchiveFacts{OnTodo: true, LastDone: recent, PR: SessionPRState{HasMergedPR: true, HasUnmergedPR: true, LatestMergedAt: mergedAt}},
			want:   false,
		},
	}
	for _, tc := range cases {
		s := closedAutoAgent(old)
		s.LastText = "done"
		tc.edit(&s)
		if got := AutoArchivableWithPolicy(s, now, tc.policy, tc.facts); got != tc.want {
			t.Errorf("%s: AutoArchivableWithPolicy = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSweepArchiveClosedPRAndSnoozeAndPins(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	old := now.Add(-5 * 24 * time.Hour)
	recent := now.Add(-3 * time.Hour)
	mergedAt := now.Add(-3 * time.Hour)

	row := func(id string, at time.Time) proto.Session {
		return proto.Session{
			MachineID: "mac", SessionID: id, Agent: "claude", Title: id,
			Status: proto.StatusOffline, State: proto.StateOffline,
			StartedByPersona: true, UpdatedAt: at, LastText: "done",
		}
	}
	rows := map[string]proto.Session{
		"open-pr":        row("open-pr", old),
		"merged-pr":      row("merged-pr", recent),
		"pinned-merged":  row("pinned-merged", recent),
		"snoozed-merged": row("snoozed-merged", recent),
	}
	norm := func(u string) string { return u }
	openState := SummarizePRState([]PRFactInput{{URL: "https://example.com/pr/1", State: "open", CheckedAt: now}}, []string{"https://example.com/pr/1"}, norm)
	mergedState := SummarizePRState([]PRFactInput{{URL: "https://example.com/pr/2", State: "merged", MergedAt: &mergedAt, CheckedAt: now}}, []string{"https://example.com/pr/2"}, norm)
	links := SessionLinks{
		Open:      map[[2]string]bool{},
		Done:      map[[2]string]time.Time{{"mac", "open-pr"}: old, {"mac", "merged-pr"}: recent, {"mac", "pinned-merged"}: recent, {"mac", "snoozed-merged"}: recent},
		Reviewers: map[[2]string]bool{},
		PRs: map[[2]string]SessionPRState{
			{"mac", "open-pr"}:        openState,
			{"mac", "merged-pr"}:      mergedState,
			{"mac", "pinned-merged"}:  mergedState,
			{"mac", "snoozed-merged"}: mergedState,
		},
	}

	keepOpen := true
	archived := map[string]bool{}
	published := 0
	host := SweepHost{
		Policy: func(context.Context) AutoArchivePolicy {
			return Settings{stored{KeepOpenPRSessions: &keepOpen}}.Policy()
		},
		TodosReady: func() bool { return true },
		Links:      func() SessionLinks { return links },
		Filed:      func(context.Context) (map[[2]string]bool, error) { return map[[2]string]bool{}, nil },
		Devices:    func(context.Context) []string { return []string{"mac"} },
		Sessions: func(context.Context, string) ([]proto.Session, error) {
			return []proto.Session{rows["open-pr"], rows["merged-pr"], rows["pinned-merged"], rows["snoozed-merged"]}, nil
		},
		Canonical: func(m string) string { return m },
		Pinned:    func(string) func(string) bool { return func(id string) bool { return id == "pinned-merged" } },
		Snoozed:   func(_ string, s proto.Session, _ time.Time) bool { return s.SessionID == "snoozed-merged" },
		Target:    func(_ context.Context, _, sid string) (proto.Session, error) { return rows[sid], nil },
		Archive: func(_ context.Context, s proto.Session) error {
			archived[s.SessionID] = true
			r := rows[s.SessionID]
			r.Archived = true
			rows[s.SessionID] = r
			return nil
		},
		Publish: func(string) { published++ },
		Logf:    func(string, ...any) {},
	}

	if n := ArchiveClosed(context.Background(), now, 20, host); n != 1 || !archived["merged-pr"] || archived["open-pr"] || archived["pinned-merged"] || archived["snoozed-merged"] || published != 1 {
		t.Fatalf("first pass: n=%d archived=%v published=%d", n, archived, published)
	}
	keepOpen = false
	if n := ArchiveClosed(context.Background(), now, 20, host); n != 1 || !archived["open-pr"] {
		t.Fatalf("second pass (keep_open_pr_sessions=false): n=%d archived=%v", n, archived)
	}
}
