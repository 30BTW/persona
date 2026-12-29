package migrate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestR2FailedAsyncConversationBlocksDefaultAfterReload(t *testing.T) {
	svc, _, ports := newTestService()
	ports.queueConversation = true
	ports.settleOnStatus = true
	ports.failOnStatus = true
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	batch := runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchPartial {
		t.Fatalf("state = %s, want partial", batch.State)
	}
	if ports.defaultMachine != "source" || ports.calls["default"] != 0 {
		t.Fatalf("default changed or CAS called: machine=%s calls=%d", ports.defaultMachine, ports.calls["default"])
	}
	for _, step := range batch.Steps {
		if step.Kind == assistantwire.AssistantMigrationDefaultMachine && step.Status != assistantwire.AssistantMigrationBlocked {
			t.Fatalf("default step status = %s, want blocked", step.Status)
		}
	}
}

func TestR2EmptyOrUnknownRestoreProofFails(t *testing.T) {
	t.Run("all refused with no reverse batch", func(t *testing.T) {
		svc, store, ports := newTestService()
		req := migrationRequest()
		plan := previewMigration(t, svc, req)
		id := confirmMigration(t, svc, req, plan)
		runBatch(t, svc, id)
		ports.restoreEmptyRefused = true
		if _, err := svc.Undo(context.Background(), id, ""); err != nil {
			t.Fatal(err)
		}
		runBatch(t, svc, id)
		b := storedBatch(t, store, id)
		for _, st := range b.Steps {
			if st.Kind == assistantwire.AssistantMigrationConversation {
				if st.UndoDone || st.UndoStatus != assistantwire.AssistantMigrationRestoreFailed {
					t.Fatalf("undo status=%s done=%v, want restore_failed", st.UndoStatus, st.UndoDone)
				}
			}
		}
	})

	t.Run("unknown reverse status", func(t *testing.T) {
		svc, store, ports := newTestService()
		req := migrationRequest()
		plan := previewMigration(t, svc, req)
		id := confirmMigration(t, svc, req, plan)
		runBatch(t, svc, id)
		if _, err := svc.Undo(context.Background(), id, ""); err != nil {
			t.Fatal(err)
		}
		ports.unknownReverse = true
		runBatch(t, svc, id)
		b := storedBatch(t, store, id)
		for _, st := range b.Steps {
			if st.Kind == assistantwire.AssistantMigrationConversation &&
				(st.UndoDone || st.UndoStatus != assistantwire.AssistantMigrationRestoreFailed) {
				t.Fatalf("undo status=%s done=%v, want restore_failed", st.UndoStatus, st.UndoDone)
			}
		}
	})
}

func TestR2UndoBarrierDrivesQueuedConversationToCompletion(t *testing.T) {
	svc, _, ports := newTestService()
	ports.queueConversation = true
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if err := svc.Run(ctx, id); err == nil {
		t.Fatal("expected the bounded first run to end while the conversation is queued")
	}
	if _, err := svc.Undo(context.Background(), id, ""); err != nil {
		t.Fatal(err)
	}
	ports.settleOnStatus = true
	batch := runBatch(t, svc, id)
	if batch.State != assistantwire.AssistantMigrationBatchUndone {
		t.Fatalf("state = %s, steps=%+v", batch.State, batch.Steps)
	}
	if len(ports.restores) != 1 {
		t.Fatalf("restore calls = %v, want one", ports.restores)
	}
}

func TestR2CandidateDigestIncludesUnselectableOtherConversation(t *testing.T) {
	svc, _, ports := newTestService()
	ports.unselectableOther = true
	req := migrationRequest()
	req.IncludeOtherConversations = true
	plan := previewMigration(t, svc, req)
	foundBlocked := false
	for _, item := range plan.Conversations {
		if item.ID == "conv-blocked" && !item.Selected {
			foundBlocked = true
		}
	}
	if !foundBlocked {
		t.Fatalf("preview omitted blocked candidate: %+v", plan.Conversations)
	}
	id := confirmMigration(t, svc, req, plan)
	b := storedBatch(t, svc.store.(*memorySettingStore), id)
	if b.PlanDigest != plan.PlanDigest {
		t.Fatalf("confirmed digest %s != preview %s", b.PlanDigest, plan.PlanDigest)
	}
}

func TestR2GetAloneWakesDurableUndoPolling(t *testing.T) {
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
	restarted.async = true
	restarted.pollInterval = time.Millisecond
	if _, err := restarted.Get(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(2 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(2 * time.Second)
	defer timeout.Stop()
	for {
		view, err := restarted.Get(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if view.Batch.State == assistantwire.AssistantMigrationBatchUndone {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("Get did not wake durable undo reconciliation")
		}
	}
}
