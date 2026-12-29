package migrate

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestR3GetRecoversUndoBarrierWithUnknownUnstartedConversation(t *testing.T) {
	svc, store, ports := newTestService()
	req := migrationRequest()
	plan := previewMigration(t, svc, req)
	id := confirmMigration(t, svc, req, plan)
	_, err := store.UpdateSetting(context.Background(), SettingKey, func(raw json.RawMessage) (json.RawMessage, error) {
		l, err := decodeLedger(raw)
		if err != nil {
			return nil, err
		}
		b, _ := l.find(id)
		b.UndoRequested = true
		b.UndoReady = false
		b.State = assistantwire.AssistantMigrationBatchExecuting
		for _, st := range b.Steps {
			if st.Kind == assistantwire.AssistantMigrationConversation {
				st.Status = assistantwire.AssistantMigrationRunning
				st.NativeBatches = nil
			}
		}
		return l.marshal()
	})
	if err != nil {
		t.Fatal(err)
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
		if view.Batch.State == assistantwire.AssistantMigrationBatchUndoPartial {
			for _, step := range view.Batch.Steps {
				if step.Kind == assistantwire.AssistantMigrationConversation && step.Status != assistantwire.AssistantMigrationInDoubt {
					t.Fatalf("conversation status = %s, want in_doubt", step.Status)
				}
			}
			return
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatal("undo barrier remained blocked after restart")
		}
	}
}
