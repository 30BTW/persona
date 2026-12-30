package strength

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
)

func TestRecordStorePlanUpdateCAS(t *testing.T) {
	store, hub, _ := newStrengthRecordStore(t)
	exercise := recordTestExercise(t, store, "Row")
	ctx := t.Context()
	original := Plan{ID: "plan-row", Revision: 3, UpdatedAt: recordNow,
		Entries: []PlanEntry{{ExerciseID: exercise.ID, Sets: 2, Reps: 8}},
	}
	key := planRecordKey(original.ID)
	seedRecord(t, hub, colPlans, key, planToDTO(original))
	at := recordNow.Add(25 * time.Hour)
	update := PlanUpdate{ID: original.ID, ExpectedRevision: 3, Entries: []PlanEntry{{ExerciseID: exercise.ID, Sets: 4, Reps: 12}}}

	preview, err := store.revisePlan(ctx, update, at, false)
	if err != nil || preview.After.Revision != 4 || preview.After.LocalDay(time.UTC) != original.LocalDay(time.UTC) {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	plans, err := store.ListPlans(ctx)
	if err != nil || len(plans) != 1 || !reflect.DeepEqual(plans[0], original) {
		t.Fatalf("preview wrote a plan: %+v, %v", plans, err)
	}
	changed, err := store.revisePlan(ctx, update, at, true)
	if err != nil || !changed.Changed() {
		t.Fatalf("update: %+v, %v", changed, err)
	}
	plans, err = store.ListPlans(ctx)
	if err != nil || len(plans) != 1 || plans[0].Revision != 4 || !plans[0].UpdatedAt.Equal(at) ||
		plans[0].LocalDay(time.UTC) != original.LocalDay(time.UTC) || !reflect.DeepEqual(plans[0].Entries, update.Entries) {
		t.Fatalf("saved plans: %+v, %v", plans, err)
	}

	update.ExpectedRevision = 4
	update.Entries[0].Sets = 5
	winner := plans[0]
	winner.Revision++
	winner.UpdatedAt = at.Add(time.Minute)
	winner.Entries[0].Sets = 7
	installCompetingWrite(t, store, hub, colPlans, key, planToDTO(winner))
	if _, err := store.revisePlan(ctx, update, at.Add(2*time.Minute), true); !errors.Is(err, ErrPlanRevision) {
		t.Fatalf("racing plan update: %v", err)
	}
	plans, err = store.ListPlans(ctx)
	if err != nil || len(plans) != 1 || !reflect.DeepEqual(plans[0], winner) {
		t.Fatalf("competing write was overwritten: %+v, %v", plans, err)
	}

	update.ExpectedRevision = winner.Revision
	exercise.setArchived(true, at)
	installCompetingWrite(t, store, hub, colExercises, exerciseRecordKey(exercise.ID), exerciseToDTO(exercise))
	if _, err := store.revisePlan(ctx, update, at.Add(3*time.Minute), true); !errors.Is(err, ErrInvalidPlan) {
		t.Fatalf("racing exercise archive: %v", err)
	}
	plans, err = store.ListPlans(ctx)
	if err != nil || len(plans) != 1 || !reflect.DeepEqual(plans[0], winner) {
		t.Fatalf("plan should remain at the winner's revision: %+v, %v", plans, err)
	}
}

// Commit the other writer after the caller has read its snapshots, before
// the host compares the caller's expected record revisions.
func installCompetingWrite(t *testing.T, store *RecordStore, hub *strengthRecordHub, collection, key string, value any) {
	t.Helper()
	record, found, err := recordio.Get(t.Context(), store.hub, collection, key)
	if err != nil || !found {
		t.Fatalf("competing write setup: found=%v, %v", found, err)
	}
	op, err := recordio.PutJSON(collection, key, record.Seq, record.SortKey, value)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(wire.RecordsCommitParams{Ops: []wire.RecordOperation{op}})
	if err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	hub.beforeCommit = func() {
		if _, err := hub.commit(raw); err != nil {
			t.Errorf("competing write: %v", err)
		}
	}
}
