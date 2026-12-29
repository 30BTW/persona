package migrate

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func storedBatch(t *testing.T, store *memorySettingStore, id string) *batch {
	t.Helper()
	var raw json.RawMessage
	if _, err := store.Setting(context.Background(), SettingKey, &raw); err != nil {
		t.Fatal(err)
	}
	l, err := decodeLedger(raw)
	if err != nil {
		t.Fatal(err)
	}
	b, ok := l.find(id)
	if !ok {
		t.Fatalf("batch %s not found", id)
	}
	return b
}

func TestConfirmedDigestRejectsTaskEditAndDefaultUsesRawBinding(t *testing.T) {
	t.Run("task edit after preview", func(t *testing.T) {
		svc, _, ports := newTestService()
		req := migrationRequest()
		plan := previewMigration(t, svc, req)
		ports.taskMachine["task-1"] = "third-machine"
		req.Preview = false
		req.RequestID = "request-edit"
		req.PlanDigest = plan.PlanDigest
		_, err := svc.Create(context.Background(), req)
		if !errors.Is(err, ErrPlanDigest) {
			t.Fatalf("Create error = %v, want ErrPlanDigest", err)
		}
	})

	t.Run("raw profile binding", func(t *testing.T) {
		svc, store, ports := newTestService()
		ports.defaultMachine = "effective-source"
		ports.rawDefault = "raw-source"
		ports.taskMachine["task-1"] = "effective-source"
		req := migrationRequest()
		plan := previewMigration(t, svc, req)
		id := confirmMigration(t, svc, req, plan)
		b := storedBatch(t, store, id)
		var previous string
		if err := json.Unmarshal(b.Steps[len(b.Steps)-1].Before, &previous); err != nil {
			t.Fatal(err)
		}
		if previous != "raw-source" {
			t.Fatalf("default before image = %q, want raw-source", previous)
		}
	})
}

func TestZeroSpacesSerializesAsEmptyArray(t *testing.T) {
	svc, _, ports := newTestService()
	ports.noSpaces = true
	plan := previewMigration(t, svc, migrationRequest())
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"spaces":[]`) {
		t.Fatalf("spaces is not an empty array: %s", raw)
	}
}

func TestQueuedConversationIsReconciledBeforeSuccessAndRestoredOnce(t *testing.T) {
	svc, store, ports := newTestService()
	ports.queueConversation = true
	ports.settleOnStatus = true
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	batch := runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchCompleted {
		t.Fatalf("state = %s, want completed", batch.State)
	}
	if ports.calls["conversation-start"] != 1 {
		t.Fatalf("starts = %d, want one", ports.calls["conversation-start"])
	}
	b := storedBatch(t, store, id)
	var conversation *step
	for _, st := range b.Steps {
		if st.Kind == assistantwire.AssistantMigrationConversation {
			conversation = st
		}
	}
	if conversation == nil || len(conversation.Operations) != 1 || conversation.Operations[0].OperationID != "operation-conv-0" {
		t.Fatalf("operations = %+v", conversation)
	}
	if len(conversation.AppliedIDs) != 1 || conversation.AppliedIDs[0] != "conv-0" {
		t.Fatalf("applied ids = %v", conversation.AppliedIDs)
	}
	if _, err := svc.Undo(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	runBatch(t, svc, id)
	if len(ports.restores) != 1 || len(ports.restores[0]) != 1 || ports.restores[0][0] != ports.nativeBatches[0] {
		t.Fatalf("restores = %v, want %s", ports.restores, ports.nativeBatches[0])
	}
}

func TestPartialConversationBatchUndoesOnlyAppliedNativeBatch(t *testing.T) {
	svc, store, ports := newTestService()
	ports.convCount = 2
	ports.partialFailure = true
	req := migrationRequest()
	ids := []assistantwire.AssistantMigrationItemID{"conv-0", "conv-1"}
	req.ConversationIDs = &ids
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	batch := runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchPartial {
		t.Fatalf("state = %s, want partial", batch.State)
	}
	b := storedBatch(t, store, id)
	var conversation *step
	for _, st := range b.Steps {
		if st.Kind == assistantwire.AssistantMigrationConversation {
			conversation = st
		}
	}
	if len(conversation.AppliedIDs) != 1 || conversation.AppliedIDs[0] != "conv-0" {
		t.Fatalf("applied = %v, want conv-0", conversation.AppliedIDs)
	}
	if _, err := svc.Undo(context.Background(), id, ""); err != nil {
		t.Fatalf("undo partial batch: %v", err)
	}
	undone := runBatch(t, svc, id)
	if undone.State != assistantwire.AssistantMigrationBatchUndone {
		t.Fatalf("undo state = %s, steps=%+v", undone.State, undone.Steps)
	}
	if len(ports.restores) != 1 || len(ports.restores[0]) != 1 || ports.restores[0][0] != ports.nativeBatches[0] {
		t.Fatalf("restores = %v", ports.restores)
	}
}

func TestUndoPollResumesAfterRestart(t *testing.T) {
	svc, store, ports := newTestService()
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	runBatch(t, svc, id)
	if _, err := svc.Undo(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	_, err := store.UpdateSetting(context.Background(), SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, _ := l.find(id)
		b.State = assistantwire.AssistantMigrationBatchUndoing
		for _, st := range b.Steps {
			if st.Kind == assistantwire.AssistantMigrationConversation {
				st.UndoStatus = assistantwire.AssistantMigrationRunning
				st.UndoBatches = []string{"reverse-durable"}
			}
		}
		return l.marshal()
	})
	if err != nil {
		t.Fatal(err)
	}
	ports.batchResults["reverse-durable"] = []assistantwire.AssistantMigrationItem{
		{ID: "conv-0", Status: assistantwire.AssistantMigrationUndone},
	}
	restarted := New(store, ports)
	restarted.async = false
	restarted.pollInterval = time.Millisecond
	if err := restarted.Run(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	view, err := restarted.Get(context.Background(), id)
	if err != nil || view.Batch == nil {
		t.Fatal(err)
	}
	if view.Batch.State != assistantwire.AssistantMigrationBatchUndone {
		t.Fatalf("state after restarted undo = %s", view.Batch.State)
	}
}

func TestUndoWaitsForRunningForwardStep(t *testing.T) {
	svc, store, _ := newTestService()
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	_, err := store.UpdateSetting(context.Background(), SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, _ := l.find(id)
		for _, st := range b.Steps {
			if st.Kind == assistantwire.AssistantMigrationConversation {
				st.Status = assistantwire.AssistantMigrationRunning
			}
		}
		return l.marshal()
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Undo(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	b := storedBatch(t, store, id)
	if b.UndoReady || b.State != assistantwire.AssistantMigrationBatchExecuting {
		t.Fatalf("undo entered while forward step was running: ready=%v state=%s", b.UndoReady, b.State)
	}
}
