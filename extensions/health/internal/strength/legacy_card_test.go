package strength

import (
	"context"
	"testing"
	"time"
)

func TestLegacyCardActionPropagatesClientMessageAndReturnsLegacyFacts(t *testing.T) {
	store, hub, _ := newStrengthRecordStore(t)
	ctx := context.Background()
	exercise := recordTestExercise(t, store, "Legacy Card Bench")
	strength, err := New(Options{Store: store, Clock: newTestClock(recordNow), Location: time.UTC, Locale: "en"})
	if err != nil {
		t.Fatal(err)
	}
	draftID := DraftID("22222222-2222-5222-8222-222222222222")
	created := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	dto := draftDTO{
		ID: draftID, Kind: DraftWorkout, Status: DraftOpen, Revision: 1,
		Body:      draftBodyDTO{Sets: []draftSetDTO{{ExerciseID: exercise.ID, WeightKg: 40, Reps: 5}}},
		Card:      cardDTO{ID: "legacy-card", ConversationID: "legacy-conversation", MachineID: "machine", Version: 3, Revision: 1},
		CreatedAt: created, UpdatedAt: created,
		Legacy: &LegacyDraft{Kind: "workout", Open: true},
	}
	seedRecord(t, hub, colDrafts, draftRecordKey(draftID), dto)
	action := CardAction{
		CardID: "legacy-card", ConversationID: "legacy-conversation",
		CommandID: "old/client message:1", Action: SettleSave, Version: 3, Declared: true,
	}
	first, err := strength.HandleCardAction(ctx, action)
	if err != nil {
		t.Fatal(err)
	}
	canonical := legacyReceiptCommandID(string(draftID), string(action.CommandID))
	if first.Outcome != CardOutcomeDone || first.CommandID != action.CommandID || first.Version != 3 {
		t.Fatalf("first result = %+v, want done with original message facts", first)
	}
	if first.Receipt == nil || first.Receipt.CommandID != canonical ||
		first.Receipt.LegacyClientMsgID != string(action.CommandID) || first.Receipt.CardVersion != 3 {
		t.Fatalf("first receipt = %+v", first.Receipt)
	}
	receipt, err := store.Receipt(ctx, canonical)
	if err != nil || receipt == nil || receipt.LegacyClientMsgID != string(action.CommandID) {
		t.Fatalf("canonical receipt read = %+v err=%v", receipt, err)
	}

	second, err := strength.HandleCardAction(ctx, action)
	if err != nil {
		t.Fatal(err)
	}
	if second.Outcome != CardOutcomeDone || second.CommandID != action.CommandID || second.Version != 3 {
		t.Fatalf("retry result = %+v", second)
	}
	if second.Receipt == nil || second.Receipt.CommandID != canonical {
		t.Fatalf("retry lost canonical receipt facts: %+v", second.Receipt)
	}
	hub.mu.Lock()
	count := len(hub.records[colSets])
	hub.mu.Unlock()
	if count != 1 {
		t.Fatalf("sets after card retry = %d, want 1", count)
	}
}

func TestCardProjectorFunc(t *testing.T) {
	called := false
	projector := CardProjectorFunc(func(_ context.Context, projection CardProjection) error {
		called = true
		if projection.DraftID != "draft-func" {
			t.Fatalf("projection draft = %q", projection.DraftID)
		}
		return nil
	})
	if err := projector.ProjectCard(context.Background(), CardProjection{DraftID: "draft-func"}); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("function adapter was not called")
	}
}
