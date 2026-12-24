package taskapp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestStoppedForReview(t *testing.T) {
	history := proto.Session{Status: proto.StatusOffline, SourceKind: "codex_history"}
	archived := proto.Session{Status: proto.StatusOffline, Archived: true}
	for _, tc := range []struct {
		name string
		row  proto.Session
		want bool
	}{
		{"history", history, true},
		{"archived", archived, true},
		{"read-only terminal exit", proto.Session{Status: proto.StatusOffline, Capabilities: &proto.SessionCapabilities{Read: true, StopCause: proto.StopExit}}, true},
		{"network loss", proto.Session{Status: proto.StatusOffline}, false},
		{"unknown runtime", proto.Session{Status: proto.StatusUnknown, Archived: true}, false},
		{"interactive idle", proto.Session{Status: proto.StatusIdle, Archived: true}, false},
		{"working", proto.Session{Status: proto.StatusWorking, Archived: true}, false},
		{"conflicting state", proto.Session{Status: proto.StatusOffline, Archived: true, State: proto.StateWorking}, false},
		{"identity conflict", proto.Session{Status: proto.StatusOffline, Archived: true, SourceKind: "identity_conflict"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := stoppedForReview(tc.row); got != tc.want {
				t.Fatalf("stopped = %v, want %v", got, tc.want)
			}
		})
	}
	for name, change := range map[string]func(*proto.Session){
		"send":             func(c *proto.Session) { c.Capabilities.Send = true },
		"restart":          func(c *proto.Session) { c.Capabilities.StopCause = proto.StopRestart },
		"takeover running": func(c *proto.Session) { c.Capabilities.Takeover = &proto.CodexTakeover{Running: true} },
		"pane":             func(c *proto.Session) { c.PaneID = "pane" },
		"queued":           func(c *proto.Session) { c.QueuedRelayed = 1 },
		"pending input":    func(c *proto.Session) { c.Undelivered = &[]proto.UndeliveredMessage{{State: proto.UndeliveredWaiting}} },
		"starting":         func(c *proto.Session) { c.Starting = true },
		"question":         func(c *proto.Session) { c.PendingInteractions = 1 },
		"retry":            func(c *proto.Session) { c.TurnErrorResumes = true },
		"background":       func(c *proto.Session) { c.BackgroundWorking = true },
		"compacting":       func(c *proto.Session) { c.Compaction = &proto.Compaction{State: proto.CompactionRunning} },
	} {
		t.Run(name, func(t *testing.T) {
			c := history
			c.Archived = true
			c.Capabilities = &proto.SessionCapabilities{Read: true}
			change(&c)
			if stoppedForReview(c) {
				t.Fatal("archive hid pending or recoverable work")
			}
		})
	}
}

func TestReviewStopsRequiresEveryLinkAndCurrentConnection(t *testing.T) {
	a := proto.Session{SessionID: "old", Status: proto.StatusOffline, SourceKind: "codex_history"}
	b := proto.Session{SessionID: "peer", Status: proto.StatusOffline, Archived: true}
	rows := []proto.Session{a, b}
	var live proto.Session
	fresh, complete, queued, epoch := true, true, 0, uint64(1)
	check := func() func() bool {
		return ReviewStops(t.Context(), 2, func(i int) (string, string) { return "box", []string{"old", "peer"}[i] },
			func(context.Context, string) ([]proto.Session, map[string]bool, bool, error) {
				return rows, nil, complete, nil
			},
			func(string, string) (proto.Session, bool, error) { return live, live.SessionID != "", nil },
			func(string) bool { return fresh }, func(string) (uint64, time.Time) { return epoch, time.Time{} },
			func(string) int { return queued }, func(proto.Session) bool { return false })
	}
	proof := check()
	if proof == nil || !proof() {
		t.Fatal("two stopped workers must permit review")
	}
	live = proto.Session{SessionID: "peer", Status: proto.StatusWorking}
	if proof() {
		t.Fatal("missed a start before the turn callback")
	}
	live = proto.Session{}
	queued = 1
	if proof() {
		t.Fatal("ignored a new relay")
	}
	queued = 0
	epoch++
	if proof() {
		t.Fatal("reused proof after reconnect")
	}
	fresh = false
	if check() != nil {
		t.Fatal("stale machine")
	}
	fresh, complete = true, false
	if check() != nil {
		t.Fatal("partial list")
	}
	complete = true
	rows = rows[:1]
	if check() != nil {
		t.Fatal("missing peer")
	}
	for _, status := range []string{proto.StatusWorking, proto.StatusIdle, proto.StatusDone} {
		peer := proto.Session{SessionID: "peer", Title: "Live worker", Status: status}
		rows = []proto.Session{a, peer}
		if check() != nil {
			t.Fatalf("accepted %s peer", status)
		}
		err := ResumedReviewError("task", rows, rows, nil, 2, func(i int) (string, string, string, bool) {
			return "box", rows[i].SessionID, "", false
		}, func(c proto.Session) (bool, bool, bool) { return c.Status != proto.StatusWorking, false, false })
		if !strings.Contains(err.Error(), "Live worker") {
			t.Fatalf("missing %s peer in %v", status, err)
		}
	}
	alias := proto.Session{SessionID: "live", Status: proto.StatusWorking}
	alias.SetAliases([]string{"old"})
	rows = []proto.Session{a, b, alias}
	if check() != nil {
		t.Fatal("history masked a working alias")
	}
	if ReviewStops(t.Context(), 0, nil, nil, nil, nil, nil, nil, nil) != nil {
		t.Fatal("ReviewStops(count=0) must remain nil")
	}
}

func TestReviewNoActiveAgents(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	proof := ReviewNoActiveAgents(ctx, 1, 0, false, false, false, false)
	if proof == nil || !proof() {
		t.Fatal("released agent task with no in-flight work must permit explicit review")
	}
	for _, tc := range []struct {
		name             string
		total, active    int
		starting         bool
		settling         bool
		unconfirmedStart bool
		interrupted      bool
	}{
		{"never linked", 0, 0, false, false, false, false},
		{"active link remains", 2, 1, false, false, false, false},
		{"start in flight", 1, 0, true, false, false, false},
		{"settling in flight", 1, 0, false, true, false, false},
		{"unconfirmed start", 1, 0, false, false, true, false},
		{"interrupted round", 1, 0, false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if ReviewNoActiveAgents(ctx, tc.total, tc.active, tc.starting, tc.settling, tc.unconfirmedStart, tc.interrupted) != nil {
				t.Fatalf("%s must refuse review bypass", tc.name)
			}
		})
	}
	cancel()
	if proof() {
		t.Fatal("cancelled context must invalidate proof")
	}
	if ReviewNoActiveAgents(ctx, 1, 0, false, false, false, false) != nil {
		t.Fatal("cancelled context must refuse before proof creation")
	}
}

func TestReviewResumedNoNewWork(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 11, 30, 0, 0, time.UTC)
	resumed := t0.Add(13 * time.Minute)
	row := proto.Session{
		MachineID: "box", SessionID: "canonical-1", Title: "Worker",
		Status: proto.StatusDone, State: proto.StateUnread,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		UpdatedAt:    t0, Rev: 20,
	}
	row.SetAliases([]string{"pane-1"})
	rows := []proto.Session{row}
	live := row
	fresh, complete, queued, epoch := true, true, 0, uint64(1)
	noNew := true
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	mk := func(taskBlocked, roundRefuses bool, linkedAt time.Time) func() bool {
		return ReviewResumedNoNewWork(ctx, 1, resumed, taskBlocked, func() bool { return roundRefuses },
			func(int) (string, string, time.Time) { return "box", "pane-1", linkedAt },
			func(context.Context, string) ([]proto.Session, map[string]bool, bool, error) {
				return rows, nil, complete, nil
			},
			func(string, string) (proto.Session, bool, error) { return live, live.SessionID != "", nil },
			func(string) bool { return fresh },
			func(string) (uint64, time.Time) { return epoch, time.Time{} },
			func(string) int { return queued },
			func(proto.Session) bool { return false },
			func(proto.Session) bool { return false },
			func([]proto.Session, proto.Session) bool { return true },
			func(proto.Session) bool { return noNew },
		)
	}

	proof := mk(false, false, t0)
	if proof == nil || !proof() {
		t.Fatal("stopped aliased session with no new work must permit review")
	}
	// Write-boundary recheck invalidates on row rev change, working status, queued message, reconnect, or cancel.
	live.Rev = 21
	if proof() {
		t.Fatal("advanced rev must invalidate proof at write boundary")
	}
	live = row
	live.Status = proto.StatusWorking
	if proof() {
		t.Fatal("working row must invalidate proof at write boundary")
	}
	live = row
	queued = 1
	if proof() {
		t.Fatal("queued input must invalidate proof at write boundary")
	}
	queued = 0
	epoch++
	if proof() {
		t.Fatal("reconnect must invalidate proof at write boundary")
	}

	// Task-level guards, roundRefuses, or post-resumed link must refuse.
	if mk(true, false, t0) != nil || mk(false, true, t0) != nil || mk(false, false, resumed.Add(time.Second)) != nil {
		t.Fatal("task-level guard must refuse no-new-work review bypass")
	}

	// Missing session, stale machine, incomplete list, working alias, or noNewWork=false must refuse.
	fresh = false
	if mk(false, false, t0) != nil {
		t.Fatal("stale machine must refuse")
	}
	fresh, complete = true, false
	if mk(false, false, t0) != nil {
		t.Fatal("incomplete inventory must refuse")
	}
	complete, noNew = true, false
	if mk(false, false, t0) != nil {
		t.Fatal("noNewWork=false must refuse")
	}
	noNew = true
	workingAlias := proto.Session{MachineID: "box", SessionID: "other", Status: proto.StatusWorking}
	workingAlias.SetAliases([]string{"pane-1"})
	rows = []proto.Session{row, workingAlias}
	if mk(false, false, t0) != nil {
		t.Fatal("working alias must refuse")
	}
	rows = nil
	if mk(false, false, t0) != nil {
		t.Fatal("missing session must refuse")
	}
	rows = []proto.Session{row}
	cancel()
	if mk(false, false, t0) != nil {
		t.Fatal("cancelled context must refuse")
	}
}
