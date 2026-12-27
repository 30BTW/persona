package memorypurge

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type ledgerStore struct {
	mu  sync.Mutex
	raw json.RawMessage
}

func (s *ledgerStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.raw == nil {
		return false, nil
	}
	return true, json.Unmarshal(s.raw, out)
}

func (s *ledgerStore) UpdateSetting(_ context.Context, _ string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next, err := edit(s.raw)
	if err != nil {
		return nil, err
	}
	if next != nil {
		s.raw = next
	}
	return s.raw, nil
}

type testEngine struct {
	calls, reads            int
	fail, dirty, wrongEpoch bool
}

func (e *testEngine) Purge(_ context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) (assistantwire.PurgeReceipt, error) {
	e.calls++
	if e.fail {
		return assistantwire.PurgeReceipt{}, errors.New("provider disconnected")
	}
	return assistantwire.PurgeReceipt{ID: t.ID, Epoch: t.Epoch, Target: target, Matched: 3, Removed: 2, Recomputed: 1, Operation: "operation"}, nil
}

func (e *testEngine) Readback(_ context.Context, t assistantwire.PurgeTombstone, target assistantwire.PurgeTarget) (assistantwire.PurgeReadback, error) {
	e.reads++
	out := assistantwire.PurgeReadback{ID: t.ID, Epoch: t.Epoch, Target: target, Checkpoint: t.Epoch}
	if e.dirty {
		out.Remaining = 1
	}
	if e.wrongEpoch {
		out.Epoch--
	}
	return out, nil
}

func TestPurgeCoordinatorReceiptsAndRetry(t *testing.T) {
	ctx := t.Context()
	st := &ledgerStore{}
	online := assistantwire.PurgeTarget{Installation: "one", Dataset: "memory"}
	offline := assistantwire.PurgeTarget{Installation: "two", Dataset: "memory"}
	disabled := assistantwire.PurgeTarget{Installation: "three", Dataset: "memory"}
	otherDataset := assistantwire.PurgeTarget{Installation: "one", Dataset: "other"}
	targets := []assistantwire.PurgeTarget{online, offline, disabled, otherDataset}
	if err := Register(ctx, st, targets); err != nil {
		t.Fatal(err)
	}
	selector := assistantwire.PurgeSelector{Source: "connector", IncludeInbox: true}
	i, err := Accept(ctx, st, "purge-1", selector, nil)
	if err != nil || i.Phase != assistantwire.PurgeFenced || len(i.Receipts) != 4 {
		t.Fatalf("accept: %+v %v", i, err)
	}
	tombstone := i.Tombstone
	i, err = ArchiveDone(ctx, st, tombstone, assistantwire.KBForgotten{Chats: 2})
	if err != nil || i.ArchiveDone == false || i.LocalSettled() {
		t.Fatalf("partial local: %+v %v", i, err)
	}
	if err := Failed(ctx, st, tombstone); err != nil {
		t.Fatal(err)
	}
	retry, err := Accept(ctx, st, "purge-1", selector, nil)
	if err != nil || retry.Tombstone.Epoch != tombstone.Epoch || !retry.ArchiveDone || retry.Phase != assistantwire.PurgeFailed {
		t.Fatalf("retry discarded progress: %+v %v", retry, err)
	}
	i, err = InboxDone(ctx, st, tombstone, 2)
	if err != nil || i.Phase != assistantwire.PurgeLocalDone {
		t.Fatalf("inbox: %+v %v", i, err)
	}
	okEngine, failedEngine, dirtyEngine, disabledEngine := &testEngine{}, &testEngine{fail: true}, &testEngine{dirty: true}, &testEngine{}
	engines := map[assistantwire.PurgeTarget]Engine{online: okEngine, offline: failedEngine, otherDataset: dirtyEngine}
	resolve := func(target assistantwire.PurgeTarget) Engine { return engines[target] }
	i, err = ResumeEngines(ctx, st, i, resolve)
	if err != nil || i.Phase != assistantwire.PurgeEnginePending || okEngine.calls != 1 || failedEngine.calls != 1 || dirtyEngine.reads != 1 || !i.Receipts[0].Verified {
		t.Fatalf("partial engines: %+v %v", i, err)
	}
	l, err := Load(ctx, st)
	if err != nil || TargetBlocked(l, online) || !TargetBlocked(l, offline) || !TargetBlocked(l, disabled) || !TargetBlocked(l, otherDataset) {
		t.Fatalf("blocked targets: %+v %v", l, err)
	}
	failedEngine.fail = false
	dirtyEngine.dirty, dirtyEngine.wrongEpoch = false, true
	engines[disabled] = disabledEngine
	i, err = ResumeEngines(ctx, st, i, resolve)
	if err != nil || i.Phase != assistantwire.PurgeEnginePending || okEngine.calls != 1 || disabledEngine.calls != 1 {
		t.Fatalf("wrong epoch or duplicate receipt: %+v %v", i, err)
	}
	dirtyEngine.wrongEpoch = false
	i, err = ResumeEngines(ctx, st, i, resolve)
	if err != nil || i.Phase != assistantwire.PurgeComplete || i.Pending() || failedEngine.calls != 2 || okEngine.calls != 1 {
		t.Fatalf("complete: %+v %v", i, err)
	}
	i, err = Accept(ctx, st, "purge-1", selector, targets)
	if err != nil || i.Phase != assistantwire.PurgeComplete || i.Tombstone.Epoch != tombstone.Epoch || i.Archive.Chats != 2 || i.Inbox != 2 {
		t.Fatalf("terminal retry: %+v %v", i, err)
	}
	if _, err := Accept(ctx, st, "purge-1", assistantwire.PurgeSelector{Source: "other"}, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("reused ID with another selector: %v", err)
	}
}

func TestPurgeEpochRejectsLateRetainAndReflect(t *testing.T) {
	ctx := t.Context()
	st := &ledgerStore{}
	before, err := Load(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	old := WithEpoch(ctx, st, before.Epoch)
	i, err := Accept(ctx, st, "delete", assistantwire.PurgeSelector{Source: "source"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, operation := range []string{"retain", "reflect"} {
		called := false
		err := CommitWork(old, func() error { called = true; return nil })
		if !errors.Is(err, ErrRevoked) || called {
			t.Fatalf("%s escaped fence: %v %v", operation, err, called)
		}
	}
	if err := CheckWork(old); !errors.Is(err, ErrRevoked) {
		t.Fatalf("late recall: %v", err)
	}
	other, err := Accept(ctx, st, "other-delete", assistantwire.PurgeSelector{Source: "other"}, nil)
	if err != nil || other.Tombstone.Epoch <= i.Tombstone.Epoch {
		t.Fatalf("second epoch: %+v %v", other, err)
	}
	if _, err := ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{}); err != nil {
		t.Fatal(err)
	}
	l, err := Load(ctx, st)
	if err != nil || !ArchiveBlocked(l) || SourceBlocked(l, "source", false) || !SourceBlocked(l, "other", false) {
		t.Fatalf("independent obligations: %+v %v", l, err)
	}
	called := false
	if err := Commit(ctx, st, other.Tombstone.Epoch, func() error { called = true; return nil }); err != nil || !called {
		t.Fatalf("current generation: %v %v", err, called)
	}
}

func TestPurgeRestoreMergesNewerTombstones(t *testing.T) {
	ctx := t.Context()
	st := &ledgerStore{}
	target := assistantwire.PurgeTarget{Installation: "old-install", Dataset: "memory"}
	old, err := Accept(ctx, st, "old", assistantwire.PurgeSelector{Source: "old-source"}, []assistantwire.PurgeTarget{target})
	if err != nil {
		t.Fatal(err)
	}
	old, err = ArchiveDone(ctx, st, old.Tombstone, assistantwire.KBForgotten{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ResumeEngines(ctx, st, old, func(assistantwire.PurgeTarget) Engine { return &testEngine{} }); err != nil {
		t.Fatal(err)
	}
	snapshot, err := Load(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	newer, err := Accept(ctx, st, "new", assistantwire.PurgeSelector{Source: "new-source"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	newer, err = ArchiveDone(ctx, st, newer.Tombstone, assistantwire.KBForgotten{Chats: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ResumeEngines(ctx, st, newer, func(assistantwire.PurgeTarget) Engine { return &testEngine{} }); err != nil {
		t.Fatal(err)
	}
	live, err := Load(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	merged, err := assistantwire.MergePurgeRestore(snapshot, live)
	if err != nil || merged.Epoch <= live.Epoch || merged.Intents["old"].Phase != assistantwire.PurgeComplete ||
		merged.Intents["new"].ArchiveDone || !TargetBlocked(merged, target) || !SourceBlocked(merged, "new-source", false) {
		t.Fatalf("merge: %+v %v", merged, err)
	}
}

func TestPurgeArtifactRequiresNoEngineReceipt(t *testing.T) {
	ctx := t.Context()
	note := assistantwire.PurgeSelector{Artifact: &assistantwire.PurgeArtifact{ID: "note", Machine: "example", Scope: "default", Name: "note.md"}}
	first := assistantwire.PurgeTarget{Installation: "one", Dataset: "memory"}
	later := assistantwire.PurgeTarget{Installation: "two", Dataset: "memory"}
	st := &ledgerStore{}
	i, err := Accept(ctx, st, "note", note, []assistantwire.PurgeTarget{first})
	if err != nil {
		t.Fatal(err)
	}
	if i, err = ArtifactDone(ctx, st, i.Tombstone); err != nil || i.Phase != assistantwire.PurgeComplete {
		t.Fatalf("local file purge: %+v %v", i, err)
	}
	if err := Register(ctx, st, []assistantwire.PurgeTarget{later}); err != nil {
		t.Fatal(err)
	}
	l, err := Load(ctx, st)
	if err != nil || SourcePurged(l) || l.Intents["note"].Pending() || len(l.Intents["note"].Receipts) != 0 {
		t.Fatalf("new installation inherited a local file purge: %+v %v", l, err)
	}
	// An earlier build stored receipts for a local file. They no longer block.
	old := l.Intents["note"]
	old.Phase = assistantwire.PurgeEnginePending
	old.Receipts = []assistantwire.PurgeReceipt{{Target: first, ID: "note", Epoch: old.Tombstone.Epoch, Pending: 1}}
	l.Intents["note"] = old
	if old.Pending() || TargetBlocked(l, first) {
		t.Fatalf("an earlier local file purge still blocks: %+v", old)
	}
	merged, err := assistantwire.MergePurgeRestore(assistantwire.PurgeLedger{}, l)
	if err != nil || TargetBlocked(merged, first) || !ArtifactPending(merged, "note") {
		t.Fatalf("restore: %+v %v", merged, err)
	}
	if _, err := Accept(ctx, st, "connector", assistantwire.PurgeSelector{Source: "connector"}, nil); err != nil {
		t.Fatal(err)
	}
	l, err = Load(ctx, st)
	if err != nil || !SourcePurged(l) || !TargetBlocked(l, first) || !TargetBlocked(l, later) {
		t.Fatalf("connector deletion did not fence every dataset: %+v %v", l, err)
	}
}

func TestPurgeExposedWritersAndOwnerRelease(t *testing.T) {
	ctx, st := t.Context(), &ledgerStore{}
	writer := assistantwire.PurgeTarget{Installation: "former-writer", Dataset: "notes"}
	later := assistantwire.PurgeTarget{Installation: "new-installation", Dataset: "notes"}
	i, err := Accept(ctx, st, "delete-one", assistantwire.PurgeSelector{Source: "one"}, []assistantwire.PurgeTarget{writer})
	if err != nil {
		t.Fatal(err)
	}
	if ConfirmClean(ctx, st, i.Tombstone.ID, writer) == nil {
		t.Fatal("released before local cleanup")
	}
	i, err = ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		i, err = ResumeEngines(ctx, st, i, func(assistantwire.PurgeTarget) Engine { return nil })
		if err != nil {
			t.Fatal(err)
		}
	}
	if err = Register(ctx, st, []assistantwire.PurgeTarget{later}); err != nil {
		t.Fatal(err)
	}
	l, err := Load(ctx, st)
	if err != nil || TargetBlocked(l, later) || !TargetBlocked(l, writer) {
		t.Fatalf("unexpected obligations %+v", l)
	}
	if ConfirmClean(ctx, st, i.Tombstone.ID, later) == nil {
		t.Fatal("wrong installation released")
	}
	if err = ConfirmClean(ctx, st, i.Tombstone.ID, writer); err != nil {
		t.Fatal(err)
	}
	l, err = Load(ctx, st)
	if err != nil || TargetBlocked(l, writer) || l.Intents[i.Tombstone.ID].Pending() {
		t.Fatal("manual cleanup did not release writer")
	}
	if _, err = Accept(ctx, st, "delete-two", assistantwire.PurgeSelector{Source: "two"}, nil); err != nil {
		t.Fatal(err)
	}
	l, err = Load(ctx, st)
	if err != nil || !TargetBlocked(l, writer) {
		t.Fatal("manual cleanup bypassed next purge")
	}
}

func TestPurgeWaitsOnlyForAdmittedTarget(t *testing.T) {
	ctx := t.Context()
	st := &ledgerStore{}
	a := assistantwire.PurgeTarget{Installation: "busy", Dataset: "notes"}
	b := assistantwire.PurgeTarget{Installation: "free", Dataset: "notes"}
	first, second := BeginDispatch(a), BeginDispatch(a)
	defer first()
	defer second()
	i, err := Accept(ctx, st, "deleting", assistantwire.PurgeSelector{Source: "connector"}, []assistantwire.PurgeTarget{a, b})
	if err != nil {
		t.Fatal(err)
	}
	i, err = ArchiveDone(ctx, st, i.Tombstone, assistantwire.KBForgotten{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ConfirmClean(ctx, st, i.Tombstone.ID, a); !errors.Is(err, ErrConflict) {
		t.Fatalf("manual release overtook dispatch: %v", err)
	}
	busy, free := &testEngine{}, &testEngine{}
	resolve := func(t assistantwire.PurgeTarget) Engine {
		if t == a {
			return busy
		}
		return free
	}
	for n, finish := range []func(){first, second, func() {}} {
		i, err = ResumeEngines(ctx, st, i, resolve)
		if err != nil || free.calls != 1 || busy.calls != n/2 {
			t.Fatalf("step %d: %v free=%d busy=%d", n, err, free.calls, busy.calls)
		}
		finish()
	}
}
