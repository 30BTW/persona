package memorydream

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memorycontrols/provenance"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestPreferenceRunStopsWhenAutoMemoryTurnsOff(t *testing.T) {
	t.Setenv("PERSONA_MEMORYLAB", "")
	for _, tc := range []struct {
		name        string
		duringModel bool
		wantReads   int
	}{
		{"while fetching the transcript", false, 0},
		{"while generating", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var h *backgroundDreamHost
			var models atomic.Int32
			disable := func() {
				hello := h.Hello(ctx)
				hello.Assistant.AutoMemoryOff = true
				h.SetHello(hello)
			}
			h = newBackgroundDreamHost(t, true, func() {
				models.Add(1)
				if tc.duringModel {
					disable()
				}
			})
			var reads, applies int
			h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
				if method == assistantwire.DeviceSessionItems {
					if !tc.duringModel {
						disable()
					}
					return Page{Items: []proto.Item{preferenceOwnerMessage(1, "user-1", "I prefer short replies.")}}, nil
				}
				switch params.(map[string]any)["op"] {
				case "dream-read":
					reads++
					return Snapshot{Transactional: true, Revision: "initial"}, nil
				case "dream-apply":
					applies++
					return WriteResult{State: Applied}, nil
				default:
					return nil, fmt.Errorf("unexpected device call %s (%v)", method, params)
				}
			})
			New(h).memoryDream(ctx)
			if reads != tc.wantReads || int(models.Load()) != tc.wantReads || applies != 0 {
				t.Errorf("preference reads/models/applies = %d/%d/%d, want %d/%d/0", reads, models.Load(), applies, tc.wantReads, tc.wantReads)
			}
			var progress Progress
			if _, err := h.Store().Setting(ctx, ProgressKey, &progress); err != nil || progress.Seq != 0 {
				t.Fatalf("interrupted pass checkpoint = %+v, err=%v", progress, err)
			}
		})
	}
}

func TestPreferenceRecoveryWithAutoMemoryOff(t *testing.T) {
	for _, tc := range []struct {
		name, scope, session string
		published            bool
	}{
		{"unsent main intent", progressScopeMain, "main", false},
		{"unsent leader intent", progressScopeLeader, "leader", false},
		{"partially published intent and undo", progressScopeMain, "main", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			base := platformtest.NewBase(t)
			prov := newDreamProvStore()
			store := &memPlatformProvStore{Store: base.MemStore(), pStore: prov}
			binding := NewBinding("server", "main", true, func(context.Context) string { return "server" })
			h := fakeHost{FakeBase: base, store: store, idle: true, binding: binding}
			journal := At(store)
			now := time.Now().UTC()
			run, err := journal.Begin(ctx, assistantwire.MemoryDreamKindPreferences, now, "aaaaaaaaaaaaaaaa")
			if err != nil {
				t.Fatal(err)
			}
			change := Change{
				Before: "Previous preference.", After: "New preference.", Cwd: "/home/example", Revision: "before",
				BeforeRaw: dreamNoteHeader + "Previous preference.\n", AfterRaw: dreamNoteHeader + "New preference.\n",
				Progress: &Progress{Scope: tc.scope, Session: tc.session, Machine: "server", Seq: 1},
			}
			if err := New(h).prepareMemoryDreamChange(ctx, run, change); err != nil {
				t.Fatal(err)
			}

			// The manager restarts on the same store after the setting is read as off.
			hello := base.Hello(ctx)
			hello.Assistant.AutoMemoryOff = true
			base.SetHello(hello)
			var ops []string
			base.HandleCalls(func(_ context.Context, machine, method string, params any) (any, error) {
				args := params.(map[string]any)
				op, _ := args["op"].(string)
				if machine != "server" || method != assistantwire.DeviceAssistantMemory || args["operation_id"] != run.ID {
					t.Fatalf("unexpected recovery call %s %s %v", machine, method, args)
				}
				ops = append(ops, op)
				switch op {
				case "dream-apply":
					if args["resume_only"] != true {
						t.Fatal("recovery tried to start a preference write with auto memory off")
					}
					if tc.published {
						return WriteResult{State: Applied}, nil
					}
					return WriteResult{State: Missing}, nil
				case "dream-undo":
					return WriteResult{State: Undone}, nil
				default:
					return nil, fmt.Errorf("unexpected recovery operation %s", op)
				}
			})
			c := New(h)
			c.RecoverDreamRunsNow(ctx)
			if active, err := journal.Active(ctx); active != nil || err != nil {
				t.Fatalf("recovered active=%+v, err=%v", active, err)
			}
			status, err := journal.Status(ctx, true, "", now)
			if err != nil || len(status.History) != 1 || status.History[0].ID != run.ID {
				t.Fatalf("recovery history = %+v, err=%v", status.History, err)
			}
			entry := status.History[0]
			versions, err := prov.ListArtifactProvenanceHistory(ctx, dreamArtifactID("server", change.Cwd), 10)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.published {
				if entry.State != dreamFailed || entry.Reason != dreamInterrupted || len(versions) != 0 || !slices.Equal(ops, []string{"dream-apply"}) {
					t.Fatalf("unsent intent history=%+v versions=%d ops=%v", entry, len(versions), ops)
				}
				return
			}
			if entry.State != dreamChanged || len(versions) != 1 || versions[0].ContentText != change.AfterRaw {
				t.Fatalf("published receipt history=%+v versions=%+v", entry, versions)
			}
			if _, err := journal.RequestUndo(ctx, string(run.ID), time.Now()); err != nil {
				t.Fatal(err)
			}
			c.RecoverDreamRunsNow(ctx)
			status, err = journal.Status(ctx, true, "", time.Now())
			if err != nil || len(status.History) != 1 || status.History[0].Change == nil ||
				status.History[0].Change.Undo != assistantwire.MemoryDreamUndoUndone || !slices.Equal(ops, []string{"dream-apply", "dream-undo"}) {
				t.Fatalf("undo history=%+v, calls=%v, err=%v", status.History, ops, err)
			}
		})
	}
}

type idempotentDreamTarget struct {
	mu        sync.Mutex
	receipts  map[string]string
	liveRaw   string
	operation string
	calls     int
}

func (t *idempotentDreamTarget) seed(operation, body, raw string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.receipts = map[string]string{operation: body}
	t.operation = operation
	t.liveRaw = raw
}

func (t *idempotentDreamTarget) handle(_ context.Context, _, _ string, params any) (any, error) {
	op, ok := params.(map[string]any)
	if !ok || op["op"] != "dream-apply" {
		return nil, fmt.Errorf("unexpected memory operation: %#v", params)
	}
	id := fmt.Sprint(op["operation_id"])
	body, _ := op["content"].(string)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.calls++
	prior, ok := t.receipts[id]
	if !ok {
		return WriteResult{State: Missing}, nil
	}
	if prior != body {
		return WriteResult{State: Conflict}, nil
	}
	// A settled node receipt makes retrying the same operation idempotent; the manager must not send a new ID or
	// run the model again when only the provenance append failed.
	return WriteResult{State: Applied}, nil
}

func (t *idempotentDreamTarget) snapshot() (raw, operation string, calls int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.liveRaw, t.operation, t.calls
}

func TestDreamProvenanceAppendFailureLeavesRecoverableActiveRun(t *testing.T) {
	for _, committed := range []bool{false, true} {
		name := "append rejected before commit"
		if committed {
			name = "append committed but response lost"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			t.Setenv(provenance.EnvGuardMode, "observe")
			ledgerErr := errors.New("provenance ledger unavailable")
			prov := newDreamProvStore()
			base := platformtest.NewBase(t)
			store := &memPlatformProvStore{Store: base.MemStore(), pStore: prov}

			beforeRaw := dreamNoteHeader + "existing owner rule\n"
			generated := "updated dream rule"
			afterRaw := renderDreamNoteContent(&beforeRaw, generated)
			scope := dreamArtifactScope("server", "/home/me")
			artifactID := dreamArtifactID("server", "/home/me")
			ownerReq := provenance.NewWriteRequest(
				assistantwire.ArtifactKindMemoryFile, scope, "dreaming.md",
				assistantwire.ProvenanceSourceOwnerManual, beforeRaw,
			).WithAuthor("owner").WithMachine(wireids.MachineID("server"))
			if _, err := provenance.RecordVersion(ctx, prov, ownerReq); err != nil {
				t.Fatal(err)
			}
			if err := store.PutSetting(ctx, ProgressKey, Progress{
				Machine: "server", Session: "main", History: "h-recovery",
				CheckedAt: time.Now().UTC().Add(-25 * time.Hour),
			}); err != nil {
				t.Fatal(err)
			}

			page := Page{History: "h-recovery"}
			page.Items = append(page.Items, preferenceOwnerMessage(1, "m-recovery", "Prefer concise answers."))
			initial := &dreamProvHost{
				page: page, noteRaw: &beforeRaw, body: "existing owner rule",
				generated: generated, nonce: "aaaaaaaaaaaaaaaa",
			}
			prov.appendErr = ledgerErr
			prov.appendErrAfterCommit = committed
			prov.appendCalls = 0 // count only the dream's automated versions
			PreferencesOn(store, initial).Run(ctx, "server", "main", "/home/me", "default")

			active, err := At(store).Active(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if active == nil || active.Change == nil || len(initial.applied) != 1 || initial.generations != 1 {
				t.Fatalf("after file apply + provenance failure: active=%+v applied=%d generations=%d",
					active, len(initial.applied), initial.generations)
			}
			if active.Change.AfterRaw != afterRaw {
				t.Fatalf("journal raw after = %q, want %q", active.Change.AfterRaw, afterRaw)
			}
			if !strings.Contains(strings.Join(initial.logs, "\n"), string(active.ID)) ||
				!strings.Contains(strings.Join(initial.logs, "\n"), "record provenance") {
				t.Fatalf("initial failure is not diagnosable for run %s: %v", active.ID, initial.logs)
			}

			target := &idempotentDreamTarget{}
			target.seed(string(active.ID), active.Change.After, afterRaw)
			base.HandleCalls(target.handle)

			// A fresh Component on the same journal and node receipt is the restart/recovery boundary.
			fh := &fakeHost{
				FakeBase: base,
				store:    store,
				idle:     true,
				binding: NewBinding("server", "main", true, func(context.Context) string {
					return "server"
				}).WithManagerID("manager"),
			}
			comp := New(fh)
			if !committed {
				comp.RecoverDreamRunsNow(ctx)
				stillActive, activeErr := At(store).Active(ctx)
				if activeErr != nil || stillActive == nil || stillActive.ID != active.ID {
					t.Fatalf("failed recovery finished or replaced the run: active=%+v err=%v", stillActive, activeErr)
				}
				logs := strings.Join(base.Logs(), "\n")
				if !strings.Contains(logs, string(active.ID)) || !strings.Contains(logs, "provenance ledger unavailable") {
					t.Fatalf("recovery error lacks run and cause: %s", logs)
				}
				prov.mu.Lock()
				prov.appendErr = nil
				prov.mu.Unlock()
			}

			// If the committed version is already present, the same-lineage/digest lookup settles the ambiguous
			// append without another write. Otherwise the retry appends the one missing version.
			comp.RecoverDreamRunsNow(ctx)
			finished, err := At(store).Active(ctx)
			if err != nil || finished != nil {
				t.Fatalf("successful recovery left active=%+v err=%v", finished, err)
			}
			status, err := At(store).Status(ctx, true, "", time.Now())
			if err != nil || len(status.History) != 1 || status.History[0].ID != active.ID ||
				status.History[0].State != assistantwire.MemoryDreamStateChanged {
				t.Fatalf("recovery history = %+v, err=%v", status.History, err)
			}

			versions, err := prov.ListArtifactProvenanceHistory(ctx, artifactID, 10)
			if err != nil || len(versions) != 2 {
				t.Fatalf("provenance versions = %d, %v; want the owner baseline and one automated version", len(versions), err)
			}
			latest, err := prov.LatestArtifactProvenanceVersion(ctx, artifactID)
			if err != nil || latest.Version != 2 || latest.LineageID != assistantwire.ProvenanceLineageID(active.ID) ||
				latest.ContentText != afterRaw || latest.PrevDigest != versions[1].ContentDigest {
				t.Fatalf("recovered latest = %+v, err=%v; baseline=%+v", latest, err, versions[1])
			}
			prov.mu.Lock()
			artifactCount, appendCalls := len(prov.versions), prov.appendCalls
			prov.mu.Unlock()
			if artifactCount != 1 {
				t.Fatalf("recovery created %d artifact chains, want 1", artifactCount)
			}
			wantAppends := 3 // initial attempt, one failed recovery, successful retry
			if committed {
				wantAppends = 1 // the response was lost after the sole commit; dedup handles the retry
			}
			if appendCalls != wantAppends {
				t.Fatalf("append calls = %d, want %d", appendCalls, wantAppends)
			}
			live, operation, calls := target.snapshot()
			if live != afterRaw || operation != string(active.ID) || calls == 0 {
				t.Fatalf("target live=%q operation=%q recovery calls=%d", live, operation, calls)
			}
			if initial.generations != 1 {
				t.Fatalf("recovery ran the model %d times in total, want 1", initial.generations)
			}
		})
	}
}
