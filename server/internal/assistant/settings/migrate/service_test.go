package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func newTestService() (*Service, *memorySettingStore, *fakePorts) {
	store := &memorySettingStore{}
	ports := newFakePorts()
	svc := New(store, ports)
	base := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return base }
	next := 0
	svc.newID = func() string {
		next++
		return "batch-test-" + string(rune('a'+next))
	}
	svc.async = false
	svc.pollInterval = time.Millisecond
	return svc, store, ports
}

func migrationRequest() assistantwire.AssistantMigrationCreateRequest {
	return assistantwire.AssistantMigrationCreateRequest{
		TargetMachineID: "target", IncludeFiles: true,
	}
}

func previewMigration(t *testing.T, svc *Service,
	req assistantwire.AssistantMigrationCreateRequest) assistantwire.AssistantMigrationPlan {
	t.Helper()
	req.Preview = true
	reply, err := svc.Create(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Plan == nil || reply.Plan.PlanDigest == "" || !reply.Plan.CanExecute {
		t.Fatalf("unexpected plan: %+v", reply.Plan)
	}
	return *reply.Plan
}

func confirmMigration(t *testing.T, svc *Service,
	req assistantwire.AssistantMigrationCreateRequest, plan assistantwire.AssistantMigrationPlan) string {
	t.Helper()
	req.Preview = false
	req.RequestID = "request-1"
	req.PlanDigest = plan.PlanDigest
	ids := make([]assistantwire.AssistantMigrationItemID, 0)
	for _, item := range plan.Conversations {
		if item.Selected {
			ids = append(ids, item.ID)
		}
	}
	req.ConversationIDs = &ids
	reply, err := svc.Create(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Batch == nil || reply.Batch.State != assistantwire.AssistantMigrationBatchExecuting {
		t.Fatalf("unexpected confirmed batch: %+v", reply.Batch)
	}
	return string(reply.Batch.ID)
}

func runBatch(t *testing.T, svc *Service, id string) assistantwire.AssistantMigrationBatch {
	t.Helper()
	if err := svc.Run(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	reply, err := svc.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return *reply.Batch
}

func TestPreviewIsReadOnlyAndHappyPathRestoresSnapshots(t *testing.T) {
	svc, store, ports := newTestService()
	ports.seedDefaultFiles()
	ports.targetFiles[".claude/rules/personal.md"] = true
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	if store.updates != 0 {
		t.Fatalf("preview wrote %d setting updates", store.updates)
	}
	if len(plan.Files) != 5 {
		t.Fatalf("files = %d, want five non-generated candidates: %+v", len(plan.Files), plan.Files)
	}
	skipped := 0
	for _, file := range plan.Files {
		switch file.Path {
		case "CLAUDE.md", "AGENTS.md", ".persona-assistant-full.md",
			".claude/rules/persona-assistant-generated.md", ".agents/rules/persona-assistant-generated.md",
			".claude/skills/persona-ext-guides/generated.md":
			t.Fatalf("generated file was not excluded: %s", file.Path)
		}
		if file.Status == assistantwire.AssistantMigrationSkippedExist {
			skipped++
		}
	}
	if skipped != 1 {
		t.Fatalf("existing target conflicts = %d, want one", skipped)
	}
	id := confirmMigration(t, svc, req, plan)
	batch := runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchCompleted || batch.CanRetry || !batch.CanUndo {
		t.Fatalf("unexpected final batch: %+v", batch)
	}
	if ports.defaultMachine != "target" || ports.taskMachine["task-1"] != "target" || ports.twinMachine != "target" {
		t.Fatalf("migration did not rebind all primitives: %+v", ports)
	}
	if len(ports.nativeBatches) != 1 {
		t.Fatalf("native batches = %v", ports.nativeBatches)
	}
	if len(ports.copied) != 4 {
		t.Fatalf("copied = %v, want four missing files", ports.copied)
	}

	// Repeating confirmation after the machine changed must return the original receipt without a fresh plan.
	duplicate, err := svc.Create(t.Context(), func() assistantwire.AssistantMigrationCreateRequest {
		r := req
		r.Preview = false
		r.RequestID = "request-1"
		r.PlanDigest = plan.PlanDigest
		return r
	}())
	if err != nil || !duplicate.Duplicate || duplicate.Batch == nil || string(duplicate.Batch.ID) != id {
		t.Fatalf("duplicate confirmation = %+v, %v", duplicate, err)
	}
	copiedCalls := ports.calls["copy"]
	if _, err := svc.Undo(t.Context(), id, "undo-1"); err != nil {
		t.Fatal(err)
	}
	undone := runBatch(t, svc, id)
	if undone.State != assistantwire.AssistantMigrationBatchUndone || undone.FilesPreserved != true {
		t.Fatalf("unexpected undo state: %+v", undone)
	}
	if ports.defaultMachine != "source" || ports.taskMachine["task-1"] != "source" || ports.twinMachine != "source" {
		t.Fatalf("undo did not restore snapshots: %+v", ports)
	}
	if len(ports.restores) != 1 || len(ports.restores[0]) != 1 || ports.restores[0][0] != ports.nativeBatches[0] {
		t.Fatalf("native restores = %v", ports.restores)
	}
	if len(ports.copied) != 4 || ports.calls["copy"] != copiedCalls {
		t.Fatalf("undo deleted or recopied files: %v calls=%d", ports.copied, ports.calls["copy"])
	}
}

type restoreProgressFailure struct{ *fakePorts }

func (ports restoreProgressFailure) RestoreConversations(ctx context.Context, source string, ids []string) (
	[]string, []assistantwire.AssistantMigrationItem, error) {
	batches, items, err := ports.fakePorts.RestoreConversations(ctx, source, ids)
	if err == nil {
		err = errors.New("reverse progress write failed")
	}
	return batches, items, err
}

func TestCommittedConversationProgressFailureReconcilesWithoutReplay(t *testing.T) {
	svc, store, ports := newTestService()
	ports.queueConversation = true
	ports.convFault = fakeFault{commit: true, err: Temporary(errors.New("progress write failed"))}
	req := migrationRequest()
	id := confirmMigration(t, svc, req, previewMigration(t, svc, req))
	current := storedBatch(t, store, id)
	var conversation *step
	for _, candidate := range current.Steps {
		if candidate.Kind == assistantwire.AssistantMigrationConversation {
			conversation = candidate
			break
		}
	}
	if conversation == nil {
		t.Fatal("missing conversation step")
	}
	if err := svc.runForwardStep(t.Context(), current, conversation); err != nil {
		t.Fatal(err)
	}
	saved := findStep(storedBatch(t, store, id), conversation.ID)
	if saved.Status != assistantwire.AssistantMigrationInDoubt || saved.Retryable ||
		len(saved.NativeBatches) != 1 || saved.NativeBatches[0] != "native-1" || len(saved.Operations) == 0 ||
		saved.Operations[0].NativeBatchID != "native-1" || saved.Operations[0].OperationID == "" {
		t.Fatalf("committed switch was not retained for reconciliation: %+v", saved)
	}
	if _, err := svc.Retry(t.Context(), id); !errors.Is(err, ErrNotRetryable) {
		t.Fatalf("retry of committed switch: %v", err)
	}
	ports.settleOnStatus = true
	restarted := New(store, restoreProgressFailure{ports})
	restarted.async = false
	restarted.pollInterval = time.Millisecond
	if got := runBatch(t, restarted, id); got.State != assistantwire.AssistantMigrationBatchCompleted || ports.calls["conversation-start"] != 1 {
		t.Fatalf("forward recovery: %+v, calls %v", got, ports.calls)
	}
	if _, err := restarted.Undo(t.Context(), id, ""); err != nil {
		t.Fatal(err)
	}
	got := runBatch(t, restarted, id)
	saved = findStep(storedBatch(t, store, id), conversation.ID)
	if got.State != assistantwire.AssistantMigrationBatchUndone || ports.calls["conversation-restore"] != 1 ||
		len(saved.UndoBatches) != 1 || saved.UndoBatches[0] != "reverse-1" || !saved.UndoDone {
		t.Fatalf("reverse recovery: %+v, calls %v", saved, ports.calls)
	}
}

func TestBusyConversationRetryOnlySendsRemainingIDs(t *testing.T) {
	svc, _, ports := newTestService()
	ports.convCount = 3
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	ports.convFault = fakeFault{err: Temporary(errors.New("busy"))}
	batch := runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchPartial || !batch.CanRetry {
		t.Fatalf("busy batch = %+v", batch)
	}
	if ports.defaultMachine != "source" {
		t.Fatal("default changed despite failed required conversation")
	}
	if ports.taskMachine["task-1"] != "target" || ports.twinMachine != "target" {
		t.Fatal("unrelated task/twin work was not isolated")
	}
	ports.convFault = fakeFault{}
	if _, err := svc.Retry(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	batch = runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchCompleted || ports.defaultMachine != "target" {
		t.Fatalf("retry did not finish migration: %+v default=%s", batch, ports.defaultMachine)
	}
	if ports.calls["task"] != 1 || ports.calls["twin"] != 1 {
		t.Fatalf("successful steps replayed: task=%d twin=%d", ports.calls["task"], ports.calls["twin"])
	}
	if ports.calls["conversation-start"] != 2 {
		t.Fatalf("conversation starts = %d, want initial + retry", ports.calls["conversation-start"])
	}
}

func TestCasConflictIsNotRetriedAndConditionalUndoPreservesNewerDefault(t *testing.T) {
	svc, _, ports := newTestService()
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	ports.taskFault = fakeFault{err: ErrConflict}
	batch := runBatch(t, svc, id)
	if batch.CanRetry {
		t.Fatal("CAS conflict was marked retryable")
	}
	if _, err := svc.Retry(t.Context(), id); !errors.Is(err, ErrNotRetryable) {
		t.Fatalf("retry conflict error = %v, want ErrNotRetryable", err)
	}

	ports.taskFault = fakeFault{}
	ports.convFault = fakeFault{}
	// Finish the conversation and default without replaying the conflicted task by clearing and retrying is not
	// allowed for a CAS conflict; create a second clean batch for the conditional-undo half of this test.
	svc2, _, ports2 := newTestService()
	plan2 := previewMigration(t, svc2, req)
	id2 := confirmMigration(t, svc2, req, plan2)
	runBatch(t, svc2, id2)
	ports2.defaultMachine = "later-user-choice"
	if _, err := svc2.Undo(t.Context(), id2, ""); err != nil {
		t.Fatal(err)
	}
	undone := runBatch(t, svc2, id2)
	if undone.State != assistantwire.AssistantMigrationBatchUndoPartial {
		t.Fatalf("undo state = %s, want partial: %+v", undone.State, undone.Steps)
	}
	if ports2.defaultMachine != "later-user-choice" {
		t.Fatalf("undo overwrote a newer default: %s", ports2.defaultMachine)
	}
	if ports2.taskMachine["task-1"] != "source" || ports2.twinMachine != "source" {
		t.Fatal("one failed default undo blocked unrelated rollback")
	}
}

func TestRestartMarksRunningUncertainWithoutBlindConversationReplay(t *testing.T) {
	svc, store, ports := newTestService()
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	if _, err := store.UpdateSetting(context.Background(), SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, _ := l.find(id)
		for _, st := range b.Steps {
			if st.Kind == assistantwire.AssistantMigrationConversation {
				st.Status = assistantwire.AssistantMigrationRunning
			} else if st.Status == assistantwire.AssistantMigrationPending && st.Kind != assistantwire.AssistantMigrationDefaultMachine {
				st.Status = assistantwire.AssistantMigrationSucceeded
			}
		}
		return l.marshal()
	}); err != nil {
		t.Fatal(err)
	}
	restarted := New(store, ports)
	restarted.async = false
	if err := restarted.Run(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	view, err := restarted.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range view.Batch.Steps {
		if step.Kind == assistantwire.AssistantMigrationConversation && step.Status != assistantwire.AssistantMigrationInDoubt {
			t.Fatalf("conversation status = %s, want in_doubt", step.Status)
		}
	}
	if ports.calls["conversation-start"] != 0 {
		t.Fatal("restart replayed an uncertain conversation start")
	}
}
