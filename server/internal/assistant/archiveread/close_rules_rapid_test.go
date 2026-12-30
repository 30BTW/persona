package archiveread

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCodexQuestionArchiveSafeBoundaries(t *testing.T) {
	base := proto.Session{
		Agent:               "codex",
		Status:              proto.StatusIdle,
		State:               proto.StateNeedsYou,
		PendingInteractions: 1,
	}
	for _, status := range []string{proto.StatusBlocked, proto.StatusIdle, proto.StatusDone} {
		row := base
		row.Status = status
		if !CodexQuestionArchiveSafe(row) {
			t.Fatalf("CodexQuestionArchiveSafe(%s) = false, want true", status)
		}
		// Must never mutate the caller's copy.
		if row.Status != status || row.State != proto.StateNeedsYou || row.PendingInteractions != 1 {
			t.Fatalf("CodexQuestionArchiveSafe mutated input: %+v", row)
		}
	}
	for name, mut := range map[string]func(*proto.Session){
		"assistant":          func(s *proto.Session) { s.Assistant = true },
		"non-codex claude":   func(s *proto.Session) { s.Agent = "claude" },
		"empty agent":        func(s *proto.Session) { s.Agent = "" },
		"working status":     func(s *proto.Session) { s.Status = proto.StatusWorking },
		"offline status":     func(s *proto.Session) { s.Status = proto.StatusOffline },
		"unknown status":     func(s *proto.Session) { s.Status = proto.StatusUnknown },
		"interrupted status": func(s *proto.Session) { s.Status = proto.StatusInterrupted },
		"working state":      func(s *proto.Session) { s.State = proto.StateWorking },
		"starting":           func(s *proto.Session) { s.Starting = true },
		"background working": func(s *proto.Session) { s.BackgroundWorking = true },
		"background waiting": func(s *proto.Session) { s.BackgroundWaiting = true },
		"background task":    func(s *proto.Session) { s.Background = []proto.BackgroundTask{{ID: "b1"}} },
		"running subagent":   func(s *proto.Session) { s.Subagents = []proto.Subagent{{Running: true}} },
		"running workflow":   func(s *proto.Session) { s.Workflows = []proto.Workflow{{Running: true}} },
		"loop":               func(s *proto.Session) { s.Loop = &proto.LoopInfo{} },
		"queued":             func(s *proto.Session) { s.Queued = []string{"next"} },
		"serving port":       func(s *proto.Session) { s.Ports = []proto.Port{{Port: 3000}} },
	} {
		t.Run(name, func(t *testing.T) {
			row := base
			mut(&row)
			if CodexQuestionArchiveSafe(row) {
				t.Fatalf("CodexQuestionArchiveSafe(%s) = true, want false", name)
			}
		})
	}
}

func TestRecordActiveForceArchiveCodexCloseWindow(t *testing.T) {
	baseAt := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	fenceRec := Record{
		Session:   storedSession{Agent: "codex", UpdatedAt: baseAt.Add(-time.Hour)},
		Archived:  true,
		ChangedAt: baseAt,
		ClosedAt:  baseAt.Add(23 * time.Second),
		Source:    &proto.ArchiveSource{Kind: proto.ArchiveSourceAssistant, Action: proto.ArchiveActionForceArchive},
	}

	// Stale idle/done Codex snapshot carrying its pre-close pending cxq_ card must not undo the force-archive fence.
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusBlocked} {
		stale := proto.Session{
			Agent: "codex", Status: status, State: proto.StateNeedsYou, PendingInteractions: 1,
			UpdatedAt: baseAt.Add(-time.Hour),
		}
		if fenceRec.Active(stale, 0) {
			t.Fatalf("stale force-archived codex snapshot (%s) restored the archive", status)
		}
	}

	// New work or newer transcript activity MUST restore the archived session immediately.
	for name, row := range map[string]proto.Session{
		"working status": {Agent: "codex", Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: baseAt.Add(-time.Hour)},
		"working state":  {Agent: "codex", Status: proto.StatusIdle, State: proto.StateWorking, UpdatedAt: baseAt.Add(-time.Hour)},
		"starting":       {Agent: "codex", Status: proto.StatusIdle, Starting: true, UpdatedAt: baseAt.Add(-time.Hour)},
		"background":     {Agent: "codex", Status: proto.StatusIdle, BackgroundWorking: true, UpdatedAt: baseAt.Add(-time.Hour)},
		"newer update":   {Agent: "codex", Status: proto.StatusIdle, UpdatedAt: baseAt.Add(time.Minute)},
	} {
		if !fenceRec.Active(row, 0) {
			t.Fatalf("%s did not restore the force-archived codex session", name)
		}
	}

	// Ordinary (non-force) archive close or plain archive without ClosedAt still restores on pending card on idle Codex.
	plainClosed := fenceRec
	plainClosed.Source = &proto.ArchiveSource{Kind: proto.ArchiveSourceUser, Action: proto.ArchiveActionArchiveClose}
	idlePending := proto.Session{Agent: "codex", Status: proto.StatusIdle, State: proto.StateNeedsYou, PendingInteractions: 1, UpdatedAt: baseAt.Add(-time.Hour)}
	if !plainClosed.Active(idlePending, 0) {
		t.Fatal("non-force archive close should still restore on pending card")
	}
	noClose := fenceRec
	noClose.ClosedAt = time.Time{}
	if !noClose.Active(idlePending, 0) {
		t.Fatal("archive without ClosedAt should still restore on pending card")
	}
	// Non-codex idle session with pending card still restores even on force-archive record.
	nonCodex := idlePending
	nonCodex.Agent = "claude"
	if !fenceRec.Active(nonCodex, 0) {
		t.Fatal("non-codex idle pending snapshot should not use codex force-archive exemption")
	}
}

func TestCodexQuestionArchiveSafeRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom([]string{"codex", "claude", "agy", ""}).Draw(rt, "agent")
		status := rapid.SampledFrom([]string{
			proto.StatusIdle, proto.StatusDone, proto.StatusBlocked,
			proto.StatusWorking, proto.StatusOffline, proto.StatusUnknown, proto.StatusInterrupted, "",
		}).Draw(rt, "status")
		state := rapid.SampledFrom([]string{
			"", proto.StateIdle, proto.StateUnread, proto.StateNeedsYou,
			proto.StateWorking, proto.StateOffline, proto.StateUnknown,
		}).Draw(rt, "state")
		assistant := rapid.Bool().Draw(rt, "assistant")
		starting := rapid.Bool().Draw(rt, "starting")
		bgWorking := rapid.Bool().Draw(rt, "bgWorking")
		bgWaiting := rapid.Bool().Draw(rt, "bgWaiting")
		hasBgTask := rapid.Bool().Draw(rt, "hasBgTask")
		hasSubagent := rapid.Bool().Draw(rt, "hasSubagent")
		hasWorkflow := rapid.Bool().Draw(rt, "hasWorkflow")
		hasLoop := rapid.Bool().Draw(rt, "hasLoop")
		hasQueued := rapid.Bool().Draw(rt, "hasQueued")
		hasPorts := rapid.Bool().Draw(rt, "hasPorts")
		pending := rapid.IntRange(0, 3).Draw(rt, "pending")

		row := proto.Session{
			Agent:               agent,
			Assistant:           assistant,
			Status:              status,
			State:               state,
			Starting:            starting,
			BackgroundWorking:   bgWorking,
			BackgroundWaiting:   bgWaiting,
			PendingInteractions: pending,
		}
		if hasBgTask {
			row.Background = []proto.BackgroundTask{{ID: "bg1"}}
		}
		if hasSubagent {
			row.Subagents = []proto.Subagent{{Running: true}}
		}
		if hasWorkflow {
			row.Workflows = []proto.Workflow{{Running: true}}
		}
		if hasLoop {
			row.Loop = &proto.LoopInfo{}
		}
		if hasQueued {
			row.Queued = []string{"queued"}
		}
		if hasPorts {
			row.Ports = []proto.Port{{Port: 8080}}
		}

		got := CodexQuestionArchiveSafe(row)
		validStatus := status == proto.StatusBlocked || status == proto.StatusIdle || status == proto.StatusDone
		anyWork := assistant || starting || state == proto.StateWorking || bgWorking || bgWaiting ||
			hasBgTask || hasSubagent || hasWorkflow || hasLoop || hasQueued || hasPorts
		want := agent == "codex" && validStatus && !anyWork
		if got != want {
			rt.Fatalf("CodexQuestionArchiveSafe(%+v) = %v, want %v", row, got, want)
		}

		// ConfirmationArchiveSafe must imply CodexQuestionArchiveSafe whenever agent == "codex".
		if agent == "codex" && ConfirmationArchiveSafe(row) && !got {
			rt.Fatalf("ConfirmationArchiveSafe was true while CodexQuestionArchiveSafe was false for %+v", row)
		}
	})
}

func TestRecordActiveForceArchiveRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		baseAt := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
		hasClosedAt := rapid.Bool().Draw(rt, "hasClosedAt")
		action := rapid.SampledFrom([]proto.ArchiveSourceAction{
			proto.ArchiveActionForceArchive,
			proto.ArchiveActionArchiveClose,
			proto.ArchiveActionArchive,
			"",
		}).Draw(rt, "action")
		agent := rapid.SampledFrom([]string{"codex", "claude"}).Draw(rt, "agent")
		status := rapid.SampledFrom([]string{
			proto.StatusIdle, proto.StatusDone, proto.StatusBlocked,
			proto.StatusWorking, proto.StatusOffline,
		}).Draw(rt, "status")
		state := rapid.SampledFrom([]string{
			proto.StateIdle, proto.StateNeedsYou, proto.StateWorking,
		}).Draw(rt, "state")
		starting := rapid.Bool().Draw(rt, "starting")
		bgWorking := rapid.Bool().Draw(rt, "bgWorking")
		bgWaiting := rapid.Bool().Draw(rt, "bgWaiting")
		newerUpdate := rapid.Bool().Draw(rt, "newerUpdate")
		pending := rapid.IntRange(0, 2).Draw(rt, "pending")

		rec := Record{
			Session:   storedSession{Agent: agent, UpdatedAt: baseAt.Add(-time.Hour)},
			Archived:  true,
			ChangedAt: baseAt,
			Source:    &proto.ArchiveSource{Kind: proto.ArchiveSourceAssistant, Action: action},
		}
		if hasClosedAt {
			rec.ClosedAt = baseAt.Add(20 * time.Second)
		}
		updated := baseAt.Add(-time.Minute)
		if newerUpdate {
			updated = baseAt.Add(time.Minute)
		}
		s := proto.Session{
			Agent:               agent,
			Status:              status,
			State:               state,
			Starting:            starting,
			BackgroundWorking:   bgWorking,
			BackgroundWaiting:   bgWaiting,
			PendingInteractions: pending,
			UpdatedAt:           updated,
		}

		active := rec.Active(s, 0)
		realWork := starting || status == proto.StatusWorking || state == proto.StateWorking || bgWorking || bgWaiting
		if newerUpdate && !active {
			rt.Fatalf("newer update did not restore record: rec=%+v s=%+v", rec, s)
		}
		if realWork && !active {
			rt.Fatalf("real work did not restore record: rec=%+v s=%+v", rec, s)
		}
		if hasClosedAt && !newerUpdate && !realWork && action == proto.ArchiveActionForceArchive &&
			agent == "codex" && (status == proto.StatusIdle || status == proto.StatusDone || status == proto.StatusBlocked) && active {
			rt.Fatalf("stale pre-close force-archived codex snapshot restored archive: rec=%+v s=%+v", rec, s)
		}
	})
}
