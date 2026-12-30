package panes

import (
	"crypto/sha256"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// quietFingerprint stands in for screen.ProgressFingerprint, which strips
// spinner counters so both elapsed-time frames are the same quiet progress.
var (
	quietFingerprint  = sha256.Sum256([]byte("Thinking…"))
	outputFingerprint = sha256.Sum256([]byte("substantive output"))
)

func foregroundTestSession(at time.Time) proto.Session {
	return proto.Session{SessionID: "s1", PaneID: "w1:p1", Agent: "claude",
		Status: proto.StatusWorking, UpdatedAt: at, Rev: 100}
}

func sampleForeground(t *testing.T, w *ForegroundStallWatch, rows []proto.Session, at time.Time, fingerprint [sha256.Size]byte) {
	t.Helper()
	probe := w.Observe(rows, at, nil)
	if probe == nil {
		t.Fatal("eligible pane did not get a sample")
	}
	w.Finish(probe, at, true, fingerprint)
}

func TestForegroundStallNeedsContinuousQuiet(t *testing.T) {
	now := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	rows := []proto.Session{foregroundTestSession(now.Add(-time.Hour))}
	var w ForegroundStallWatch
	if p := w.Observe(rows, now, nil); p != nil || rows[0].ForegroundStalledSince != 0 {
		t.Fatal("old transcript alone cannot establish a stall or trigger an immediate read")
	}
	first := now.Add(foregroundStallEvery)
	for i := 0; i <= int(foregroundStallAfter/foregroundStallEvery); i++ {
		at := first.Add(time.Duration(i) * foregroundStallEvery)
		sampleForeground(t, &w, rows, at, quietFingerprint)
		if p := w.Observe(rows, at.Add(time.Second), nil); p != nil {
			t.Fatal("pane was read again inside the throttle interval")
		}
		var want proto.UnixTime32
		if at.Sub(first) >= foregroundStallAfter {
			want = proto.UnixTime32Of(first)
		}
		if got := rows[0].ForegroundStalledSince; got != want {
			t.Fatalf("since at %v = %v, want %v", at, got, want)
		}
	}
	at := first.Add(foregroundStallAfter + foregroundStallEvery)
	sampleForeground(t, &w, rows, at, outputFingerprint)
	w.Observe(rows, at.Add(time.Second), nil)
	if rows[0].ForegroundStalledSince != 0 {
		t.Fatal("substantive pane output must clear the alert")
	}
}

func TestForegroundStallClearsOnLostEvidence(t *testing.T) {
	start := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(*proto.Session)
		child  bool
		prompt bool
	}{
		{name: "transcript timestamp", change: func(s *proto.Session) { s.UpdatedAt = s.UpdatedAt.Add(time.Second) }},
		{name: "activity even before updated_at", change: func(s *proto.Session) {
			at := s.UpdatedAt.Add(-time.Second)
			s.ActivityAt = &at
		}},
		{name: "transcript revision", change: func(s *proto.Session) { s.Rev++ }},
		{name: "turn ended", change: func(s *proto.Session) { s.Status = proto.StatusDone }},
		{name: "background working", change: func(s *proto.Session) { s.BackgroundWorking = true }},
		{name: "pending card", change: func(s *proto.Session) { s.PendingInteractions = 1 }},
		{name: "live prompt bookkeeping", prompt: true},
		{name: "subagent", change: func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} }},
		{name: "separately listed child", child: true},
		{name: "workflow", change: func(s *proto.Session) { s.Workflows = []proto.Workflow{{Status: proto.WorkflowRunning}} }},
		{name: "shell", change: func(s *proto.Session) { s.Background = []proto.BackgroundTask{{Kind: proto.BackgroundTaskKindShell}} }},
		{name: "pane changed", change: func(s *proto.Session) { s.PaneID = "w1:p2" }},
		{name: "pane removed", change: func(s *proto.Session) { s.PaneID = "" }},
		{name: "missing transcript", change: func(s *proto.Session) { s.UpdatedAt, s.Rev = time.Time{}, 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := ForegroundStallWatch{after: foregroundStallEvery}
			rows := []proto.Session{foregroundTestSession(start.Add(-time.Minute))}
			w.Observe(rows, start, nil)
			sampleForeground(t, &w, rows, start.Add(foregroundStallEvery), quietFingerprint)
			sampleForeground(t, &w, rows, start.Add(2*foregroundStallEvery), quietFingerprint)
			w.Observe(rows, start.Add(2*foregroundStallEvery+time.Second), nil)
			if rows[0].ForegroundStalledSince == 0 {
				t.Fatal("test setup did not reach a stall")
			}
			if tc.change != nil {
				tc.change(&rows[0])
			}
			if tc.child {
				rows = append(rows, proto.Session{SessionID: "child", ParentSessionID: "s1", Status: proto.StatusWorking})
			}
			w.Observe(rows, start.Add(3*foregroundStallEvery), func(*proto.Session) bool { return tc.prompt })
			if rows[0].ForegroundStalledSince != 0 {
				t.Fatal("alert survived loss of evidence or progress")
			}
		})
	}
}

func TestForegroundStallRejectsStaleReadsAndObservationGaps(t *testing.T) {
	start := time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)
	rows := []proto.Session{foregroundTestSession(start)}
	w := ForegroundStallWatch{after: foregroundStallEvery}
	w.Observe(rows, start, nil)
	at := start.Add(foregroundStallEvery)
	old := w.Observe(rows, at, nil)
	if old == nil {
		t.Fatal("first probe missing")
	}
	rows[0].Rev++
	w.Observe(rows, at.Add(time.Second), nil)
	w.Finish(old, at.Add(2*time.Second), true, quietFingerprint)
	at = at.Add(2 * foregroundStallEvery)
	sampleForeground(t, &w, rows, at, quietFingerprint)
	w.Observe(rows, at.Add(time.Second), nil)
	if rows[0].ForegroundStalledSince != 0 {
		t.Fatal("a capture from before transcript progress was reused")
	}
	at = at.Add(foregroundStallEvery)
	sampleForeground(t, &w, rows, at, quietFingerprint)
	w.Observe(rows, at.Add(time.Second), nil)
	if rows[0].ForegroundStalledSince == 0 {
		t.Fatal("expected a stall from current observations")
	}
	w.Observe(rows, at.Add(foregroundStallAfter), nil)
	if rows[0].ForegroundStalledSince != 0 {
		t.Fatal("alert survived a gap in pane observations")
	}
}

// An unusable read clears the quiet evidence rather than extending it.
func TestForegroundStallUnusableReadClears(t *testing.T) {
	start := time.Date(2026, 12, 5, 1, 2, 3, 0, time.UTC)
	rows := []proto.Session{foregroundTestSession(start.Add(-time.Minute))}
	w := ForegroundStallWatch{after: foregroundStallEvery}
	w.Observe(rows, start, nil)
	sampleForeground(t, &w, rows, start.Add(foregroundStallEvery), quietFingerprint)
	probe := w.Observe(rows, start.Add(2*foregroundStallEvery), nil)
	if probe == nil {
		t.Fatal("probe missing")
	}
	w.Finish(probe, start.Add(2*foregroundStallEvery+time.Second), false, [sha256.Size]byte{})
	w.Observe(rows, start.Add(2*foregroundStallEvery+2*time.Second), nil)
	if rows[0].ForegroundStalledSince != 0 {
		t.Fatal("unusable read kept the stall")
	}
}
