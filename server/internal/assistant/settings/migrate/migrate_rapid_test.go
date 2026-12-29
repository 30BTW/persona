package migrate

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

type migrationOracle struct {
	defaultTarget bool
	convBlocked   bool
	undo          bool
}

func TestMigrationRapidSeedModel(t *testing.T) {
	hits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		svc, _, ports := newTestService()
		ports.convCount = 2
		fault := rapid.IntRange(0, 5).Draw(rt, "fault")
		switch fault {
		case 1:
			ports.convFault = fakeFault{err: Temporary(errors.New("busy"))}
		case 2:
			ports.taskFault = fakeFault{err: ErrConflict}
		case 3:
			ports.defaultFault = fakeFault{err: ErrConflict}
		case 4:
			ports.convFault = fakeFault{err: Uncertain(errors.New("timeout")), commit: true}
		case 5:
			ports.targetFiles["notes.md"] = true
			hits["skipped_exists"]++
		}
		req := migrationRequest()
		req.IncludeFiles = true
		req.IncludeOtherConversations = true
		ids := []assistantwire.AssistantMigrationItemID{"conv-0", "conv-1"}
		req.ConversationIDs = &ids
		req.Preview = true
		plan, err := svc.Create(context.Background(), req)
		if err != nil || plan.Plan == nil {
			rt.Fatalf("preview: %v", err)
		}
		req.Preview = false
		req.RequestID = "rapid-request"
		req.PlanDigest = plan.Plan.PlanDigest
		created, err := svc.Create(context.Background(), req)
		if err != nil || created.Batch == nil {
			rt.Fatalf("create: %v", err)
		}
		id := string(created.Batch.ID)
		oracle := migrationOracle{convBlocked: fault == 1 || fault == 4}
		actions := rapid.IntRange(4, 10).Draw(rt, "actions")
		for i := 0; i < actions; i++ {
			action := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("action-%d", i))
			switch action {
			case 0:
				hits["run"]++
				if err := svc.Run(context.Background(), id); err != nil {
					rt.Fatalf("run: %v", err)
				}
				if fault != 3 && !oracle.convBlocked && !oracle.undo {
					oracle.defaultTarget = true
				}
			case 1:
				hits["retry"]++
				if fault == 1 {
					ports.convFault = fakeFault{}
					oracle.convBlocked = false
				}
				_, _ = svc.Retry(context.Background(), id)
				if err := svc.Run(context.Background(), id); err != nil {
					rt.Fatalf("retry run: %v", err)
				}
				if fault != 3 && !oracle.convBlocked && !oracle.undo {
					oracle.defaultTarget = true
				}
			case 2:
				hits["duplicate"]++
				before := ports.calls["task"] + ports.calls["twin"] + ports.calls["conversation-start"]
				dup, err := svc.Create(context.Background(), req)
				if err != nil || !dup.Duplicate || dup.Batch == nil || string(dup.Batch.ID) != id {
					rt.Fatalf("duplicate = %+v, %v", dup, err)
				}
				after := ports.calls["task"] + ports.calls["twin"] + ports.calls["conversation-start"]
				if before != after {
					rt.Fatalf("duplicate replayed ports: %d -> %d", before, after)
				}
			case 3:
				hits["restart"]++
				restarted := New(svc.store, ports)
				restarted.async = false
				restarted.now = svc.now
				svc = restarted
				if err := svc.Run(context.Background(), id); err != nil {
					rt.Fatalf("restart run: %v", err)
				}
				if fault != 3 && !oracle.convBlocked && !oracle.undo {
					oracle.defaultTarget = true
				}
			case 4:
				hits["undo"]++
				_, err := svc.Undo(context.Background(), id, "rapid-undo")
				if err == nil {
					oracle.undo = true
				} else if !errors.Is(err, ErrUndoUnavailable) && !errors.Is(err, ErrRequestConflict) {
					rt.Fatalf("undo: %v", err)
				}
				if err := svc.Run(context.Background(), id); err != nil {
					rt.Fatalf("undo run: %v", err)
				}
				if oracle.undo && fault != 3 {
					oracle.defaultTarget = false
				} else if fault != 3 && !oracle.convBlocked {
					// An undo attempted before anything was applied is rejected, and Run then performs the forward pass.
					oracle.defaultTarget = true
				}
			case 5:
				hits["poll"]++
				if _, err := svc.Get(context.Background(), id); err != nil {
					rt.Fatalf("get: %v", err)
				}
			}
			if fault != 4 && oracle.defaultTarget && ports.defaultMachine != "target" {
				rt.Fatalf("oracle expected target default, got %s (fault %d)", ports.defaultMachine, fault)
			}
			if fault != 4 && !oracle.defaultTarget && ports.defaultMachine != "source" {
				rt.Fatalf("oracle expected source default, got %s (fault %d)", ports.defaultMachine, fault)
			}
			if len(ports.copied) > 0 && !ports.targetFiles["notes.md"] && !ports.targetFiles[".claude/settings.json"] {
				rt.Fatal("a copied file disappeared during rollback")
			}
		}
		view, err := svc.Get(context.Background(), id)
		if err != nil || view.Batch == nil {
			rt.Fatalf("final get: %v", err)
		}
		seenSteps := map[string]bool{}
		for _, step := range view.Batch.Steps {
			if seenSteps[string(step.ID)] {
				rt.Fatalf("duplicate step %s", step.ID)
			}
			seenSteps[string(step.ID)] = true
			if step.Status == assistantwire.AssistantMigrationRunning {
				rt.Fatalf("step remained running after Run: %+v", step)
			}
		}
		if fault == 4 && ports.calls["conversation-start"] > 1 {
			rt.Fatal("uncertain conversation start was replayed")
		}
	})
	for _, branch := range []string{"run", "retry", "duplicate", "restart", "undo", "poll", "skipped_exists"} {
		if hits[branch] == 0 {
			t.Errorf("rapid branch %q was never hit", branch)
		}
	}
}

func TestPreflightFailsClosedForOfflineTargetAndTruncatedInventory(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*fakePorts)
		blocker string
	}{
		{name: "offline", mutate: func(f *fakePorts) { f.targetOnline = false }, blocker: "target_offline"},
		{name: "unknown launcher", mutate: func(f *fakePorts) { f.launcher = "mystery" }, blocker: "target_launcher_unknown"},
		{name: "truncated files", mutate: func(f *fakePorts) {
			f.seedDefaultFiles()
			f.truncatedDirs = map[string]bool{"": true}
		}, blocker: "files_directory_truncated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, store, ports := newTestService()
			tc.mutate(ports)
			req := migrationRequest()
			if tc.name == "truncated files" {
				req.IncludeFiles = true
			}
			req.Preview = true
			reply, err := svc.Create(t.Context(), req)
			if err != nil || reply.Plan == nil {
				t.Fatalf("preview: %v", err)
			}
			if reply.Plan.CanExecute || !containsString(reply.Plan.Blockers, tc.blocker) {
				t.Fatalf("blockers = %v, can_execute = %v; want %s", reply.Plan.Blockers, reply.Plan.CanExecute, tc.blocker)
			}
			if store.updates != 0 {
				t.Fatalf("blocked preview wrote %d updates", store.updates)
			}
		})
	}
}

func TestMigrationPathFailClosedCases(t *testing.T) {
	cases := []struct {
		path      string
		directory bool
		wantErr   bool
	}{
		{path: "notes.md"},
		{path: ".claude/rules/personal.md"},
		{path: "../escape.md", wantErr: true},
		{path: "a/../../escape.md", wantErr: true},
		{path: "/absolute.md", wantErr: true},
		{path: `..\escape.md`, wantErr: true},
		{path: "a/./b.md", wantErr: true},
		{path: ".", directory: true, wantErr: true},
	}
	for _, tc := range cases {
		got, err := cleanMigrationPath(tc.path, tc.directory)
		if tc.wantErr && err == nil {
			t.Errorf("cleanMigrationPath(%q) = %q, want rejection", tc.path, got)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("cleanMigrationPath(%q): %v", tc.path, err)
		}
	}
	generated := []string{
		"CLAUDE.md", "AGENTS.md", ".persona-assistant-prepared-claude.md",
		".claude/rules/persona-assistant-generated.md", ".agents/rules/persona-assistant-generated.md",
		".claude/skills/persona-ext-guides/SKILL.md", ".agents/skills/persona-ext-guides/SKILL.md",
	}
	for _, path := range generated {
		if !excludedGeneratedPath(path, false) {
			t.Errorf("generated path not excluded: %s", path)
		}
	}
	kept := []string{".claude/settings.json", ".agents/rules/personal.md", ".claude/skills/custom/SKILL.md"}
	for _, path := range kept {
		if excludedGeneratedPath(path, false) {
			t.Errorf("personal path was broadly excluded: %s", path)
		}
	}
}

func fixedMigrationTime(i int) time.Time {
	return time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Minute)
}

func TestLedgerRetentionIsBounded(t *testing.T) {
	l := emptyLedger()
	for i := 0; i < 40; i++ {
		l.Batches = append(l.Batches, &batch{
			ID: fmt.Sprintf("batch-%02d", i), State: assistantwire.AssistantMigrationBatchCompleted,
			UpdatedAt: fixedMigrationTime(i),
		})
	}
	l.prune()
	if len(l.Batches) != maxRetainedTerminal {
		t.Fatalf("retained %d terminal batches, want %d", len(l.Batches), maxRetainedTerminal)
	}
}
