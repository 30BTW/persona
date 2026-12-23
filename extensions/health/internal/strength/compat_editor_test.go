package strength

import (
	"context"
	"encoding/json"
	"testing"
)

func TestCompatEditorSetAddRemoveSavePreservesWork(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)
	const benchID = "00000000-0000-4000-8000-000000000021"
	const squatID = "00000000-0000-4000-8000-000000000022"
	env.store.seedExercise(Exercise{ID: benchID, Name: "Compat bench", WeightRule: "each set counts"})
	env.store.seedExercise(Exercise{ID: squatID, Name: "Compat squat", WeightRule: "each set counts"})
	env.seedPageDraft("draft-compat",
		DraftSet{ExerciseID: benchID, WeightKg: 60, Reps: 10},
		DraftSet{ExerciseID: squatID, WeightKg: 80, Reps: 5},
	)

	open := actionOK(t, ctx, env.strength, "en", `{"page":"strength.overview"}`,
		"compat.draft_open", map[string]string{"id": "draft-compat"}, writeAccess())
	var state pageState
	if err := json.Unmarshal([]byte(open.View.State), &state); err != nil {
		t.Fatal(err)
	}
	if state.Page != "strength.edit" || len(state.Work) != 2 {
		t.Fatalf("open state = %+v", state)
	}

	set := actionOK(t, ctx, env.strength, "en", open.View.State, "compat.set", map[string]string{
		"index": "0", "weight_0": "62.5", "reps_0": "12",
	}, writeAccess())
	if err := json.Unmarshal([]byte(set.View.State), &state); err != nil {
		t.Fatal(err)
	}
	if state.Work[0].Weight == nil || *state.Work[0].Weight != 62.5 || state.Work[0].Reps != 12 {
		t.Fatalf("set working copy was not updated: %+v", state.Work[0])
	}
	draft, err := env.store.Draft(ctx, "draft-compat")
	if err != nil || draft.Revision != 1 || draft.Body.Sets[0].WeightKg != 60 {
		t.Fatalf("set must not persist before Save: %+v, %v", draft, err)
	}

	add := actionOK(t, ctx, env.strength, "en", set.View.State, "compat.add", nil, writeAccess())
	if err := json.Unmarshal([]byte(add.View.State), &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Work) != 3 || state.Work[2].Exercise != squatID {
		t.Fatalf("add did not duplicate the last row: %+v", state.Work)
	}

	remove := actionOK(t, ctx, env.strength, "en", add.View.State, "compat.remove",
		map[string]string{"index": "2"}, writeAccess())
	if err := json.Unmarshal([]byte(remove.View.State), &state); err != nil {
		t.Fatal(err)
	}
	if len(state.Work) != 2 {
		t.Fatalf("remove left %d rows, want 2", len(state.Work))
	}

	saved := actionOK(t, ctx, env.strength, "en", remove.View.State, "compat.save", nil, writeAccess())
	if !saved.Pop {
		t.Fatal("successful legacy Save must pop the editor")
	}
	draft, err = env.store.Draft(ctx, "draft-compat")
	if err != nil {
		t.Fatal(err)
	}
	if draft.Status != DraftOpen || draft.Revision != 2 || len(draft.Body.Sets) != 2 ||
		draft.Body.Sets[0].WeightKg != 62.5 || draft.Body.Sets[0].Reps != 12 ||
		draft.Body.Sets[1].WeightKg != 80 || draft.Body.Sets[1].Reps != 5 {
		t.Fatalf("saved draft = %+v", draft)
	}
}
