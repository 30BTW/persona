package health

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func strengthPageHTTP(t *testing.T, s *Service, p strengthPageState, action string, values map[string]string, version int) wire.ActionResult {
	t.Helper()
	raw, _ := json.Marshal(p)
	return intakePageResult(t, intakePageHTTP(s, "", action, values, string(raw), version, "full"))
}
func strengthState(t *testing.T, r wire.ActionResult) strengthPageState {
	t.Helper()
	p, ok := readStrengthPage(r.View.State)
	if !ok {
		t.Fatal(r.View.State)
	}
	return p
}
func TestStrengthPagesUndoScopeAndDeleteConfirmation(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	e := createStrengthExercise(t, s, ctx, "stack")
	other := e
	other.ID = healthIntakeUUID("other-exercise")
	other.Name = "Row"
	if _, _, err := d.HealthStrengthExerciseSave(ctx, other); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	sets, err := d.HealthStrengthSetAdd(ctx, []assistantwire.StrengthSet{{ID: healthIntakeUUID("page-recent"), ExerciseID: e.ID, Weight: 40, Reps: 10, At: now}, {ID: healthIntakeUUID("page-old"), ExerciseID: e.ID, Weight: 50, Reps: 8, At: now.AddDate(0, 0, -100)}, {ID: healthIntakeUUID("page-other"), ExerciseID: other.ID, Weight: 20, Reps: 12, At: now}})
	if err != nil {
		t.Fatal(err)
	}
	p := strengthPageState{Page: "strength.exercise", Exercise: e.ID, Days: 30, Metric: "weight"}
	for _, id := range []string{sets[1].ID, sets[2].ID} {
		strengthPageHTTP(t, s, p, "undo:"+id, nil, 11)
	}
	rows, _ := d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{})
	if len(rows) != 3 {
		t.Fatal("forged undo removed another page's set")
	}
	strengthPageHTTP(t, s, p, "undo:"+sets[0].ID, nil, 1)
	rows, _ = d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{})
	if len(rows) != 2 {
		t.Fatal("listed undo failed")
	}
	p = strengthPageState{Page: "strength.overview", Days: 30, Metric: "weight", Manage: true}
	res := strengthPageHTTP(t, s, p, "", nil, 11)
	confirmed := false
	for _, sec := range res.View.Sections {
		for _, v := range sec.Items {
			if v.Action != nil && v.Action.ID == "delete:"+e.ID {
				confirmed = v.Role == "destructive" && strings.Contains(v.Action.Confirm, e.Name) && strings.Contains(v.Action.Confirm, "1")
			}
		}
	}
	if !confirmed {
		t.Fatal("delete does not name exercise and its active sets")
	}
	strengthPageHTTP(t, s, p, "delete:"+e.ID, nil, 11)
	rows, _ = d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{Exercise: e.ID})
	if len(rows) != 0 {
		t.Fatal("delete kept active sets")
	}
	all, _ := d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{Exercise: other.ID})
	if len(all) != 1 {
		t.Fatal("delete touched another exercise")
	}
}
func TestStrengthEditPageWorkingCopyCardSyncAndStale(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	e := createStrengthExercise(t, s, ctx, "stack")
	out, err := strengthCall(s, ctx, fmt.Sprintf(`{"action":"draft","sets":[{"exercise":%q,"weight":40,"reps":10}]}`, e.ID))
	if err != nil {
		t.Fatal(err)
	}
	var ids struct{ Draft, Card string }
	json.Unmarshal([]byte(out), &ids)
	p := strengthPageState{Page: "strength.edit", Draft: ids.Draft, Days: 30, Metric: "weight", Rev: 1}
	res := strengthPageHTTP(t, s, p, "set:0", map[string]string{"weight_0": "42.5", "reps_0": "9", "warmup_0": "true"}, 11)
	p = strengthState(t, res)
	res = strengthPageHTTP(t, s, p, "add", nil, 11)
	p = strengthState(t, res)
	if len(p.Work) != 2 || *p.Work[0].Weight != 42.5 {
		t.Fatal("working copy lost")
	}
	card, _ := d.AssistantView(ctx, "training", ids.Card)
	if card.Version != 1 {
		t.Fatal("unsaved edit changed card")
	}
	res = strengthPageHTTP(t, s, p, "remove:1", nil, 11)
	p = strengthState(t, res)
	res = strengthPageHTTP(t, s, p, "save", nil, 11)
	if !res.Pop {
		t.Fatal("save did not pop")
	}
	saved, _ := d.HealthStrengthDraft(ctx, ids.Draft)
	card, _ = d.AssistantView(ctx, "training", ids.Card)
	if saved.Revision != 2 || card.Version != 2 || !strings.Contains(string(card.View), "42.5 kg × 9") {
		t.Fatal("draft/card not synchronized", saved, string(card.View))
	}
	rows, _ := d.HealthStrengthSets(ctx, assistantwire.StrengthSetFilter{})
	if len(rows) != 0 {
		t.Fatal("edit confirmed sets")
	}
	stale := strengthPageHTTP(t, s, p, "save", nil, 11)
	if stale.Toast == "" || stale.Pop || strengthState(t, stale).Rev != 2 {
		t.Fatal("stale revision overwrote draft")
	}
	legacy := strengthPageHTTP(t, s, p, "", nil, 5)
	raw, _ := json.Marshal(legacy)
	if !strings.Contains(string(raw), "Update the app") || strings.Contains(string(raw), `"control"`) {
		t.Fatal("old app got controls")
	}
	if _, err = s.CardAction(ctx, assistantwire.HealthCardAction{Conversation: "training", Key: ids.Card, Version: 2, Action: "discard", ClientMsgID: "discard", Declared: true}); err != nil {
		t.Fatal(err)
	}
	settled := strengthPageHTTP(t, s, p, "", nil, 11)
	raw, _ = json.Marshal(settled)
	if !strings.Contains(string(raw), "discarded") || strings.Contains(string(raw), `"control"`) {
		t.Fatal("settled draft editable")
	}
}
func TestStrengthPagesLanguagesVersionsAndStates(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	e := createStrengthExercise(t, s, ctx, "stack")
	now := time.Now()
	d.HealthStrengthSetAdd(ctx, []assistantwire.StrengthSet{{ID: healthIntakeUUID("localization-set"), ExerciseID: e.ID, Weight: 40, Reps: 10, At: now}})
	out, err := strengthCall(s, ctx, fmt.Sprintf(`{"action":"draft","sets":[{"exercise":%q,"weight":40,"reps":10},{"exercise":%q,"weight":35,"reps":12}]}`, e.ID, e.ID))
	if err != nil {
		t.Fatal(err)
	}
	var ids struct{ Draft string }
	json.Unmarshal([]byte(out), &ids)
	for _, lang := range []string{"en", "zh-Hans", "ja"} {
		for _, version := range []int{1, 5, 6, 11} {
			for _, page := range []string{"strength.home", "strength.overview", "strength.exercise", "strength.edit"} {
				p := strengthPageState{Page: page, Exercise: e.ID, Draft: ids.Draft, Days: 30, Metric: "weight"}
				raw, _ := json.Marshal(p)
				body, _ := json.Marshal(wire.UIRequest{State: string(raw), Context: &wire.UIContext{Locale: lang, UIVersion: version}})
				res := intakePageResult(t, intakeHTTP(s, "POST", "/api/v1/assistant/health/intake/ui", string(body), "full"))
				b, _ := json.Marshal(res)
				if strings.Contains(string(b), "assistant-health_strength.") {
					t.Fatal("missing localization", string(b))
				}
			}
		}
	}
	for _, raw := range []string{`{"page":"strength.bad"}`, `{"page":"strength.exercise","exercise":"bad"}`, `{"page":"strength.edit","draft":"bad"}`, `{"page":"strength.home","days":1}`, `{"page":"strength.home","offset":-1}`} {
		if _, ok := readStrengthPage(raw); ok {
			t.Fatal("invalid state accepted", raw)
		}
	}
	// The page remains readable after removing the item; existing data is retained.
	if err := d.PutSetting(ctx, healthItemsKey, healthItemsSetting{Items: []string{}, Revision: 2}); err != nil {
		t.Fatal(err)
	}
	strengthPageHTTP(t, s, strengthPageState{Page: "strength.overview", Days: 30, Metric: "weight"}, "", nil, 11)
}

func TestStrengthPageManageChoiceCancelAndPagination(t *testing.T) {
	s, d, ctx := strengthHarness(t)
	e := createStrengthExercise(t, s, ctx, "stack")
	p := strengthPageState{Page: "strength.overview", Manage: true, Days: 30, Metric: "weight"}
	for _, edit := range []struct{ field, value string }{{"rename", "Machine press"}, {"setting", "Seat 3"}, {"rule", "per_hand"}} {
		res := strengthPageHTTP(t, s, p, edit.field+":"+e.ID, nil, 11)
		strengthPageHTTP(t, s, strengthState(t, res), "update", map[string]string{"value": edit.value}, 11)
	}
	es, err := d.HealthStrengthExercises(ctx, false)
	if err != nil || len(es) != 1 || es[0].Name != "Machine press" || es[0].Setting != "Seat 3" || es[0].WeightRule != "per_hand" {
		t.Fatal(es, err)
	}
	other := e
	other.ID = healthIntakeUUID("choice-other")
	other.Name = "Row"
	if _, _, err = d.HealthStrengthExerciseSave(ctx, other); err != nil {
		t.Fatal(err)
	}
	out, err := strengthCall(s, ctx, fmt.Sprintf(`{"action":"draft","sets":[{"exercise":%q,"weight":40,"reps":10}]}`, e.ID))
	if err != nil {
		t.Fatal(err)
	}
	var ids struct{ Draft string }
	if err = json.Unmarshal([]byte(out), &ids); err != nil {
		t.Fatal(err)
	}
	p = strengthPageState{Page: "strength.edit", Draft: ids.Draft, Rev: 1, Days: 30, Metric: "weight"}
	res := strengthPageHTTP(t, s, p, "cancel", nil, 11)
	if !res.Pop {
		t.Fatal("cancel did not pop")
	}
	draft, _ := d.HealthStrengthDraft(ctx, ids.Draft)
	if draft.Revision != 1 {
		t.Fatal("cancel wrote draft")
	}
	// Save includes the latest local control values even before their debounce fires.
	res = strengthPageHTTP(t, s, p, "save", map[string]string{"exercise_0": other.ID, "weight_0": "52.5", "reps_0": "8", "warmup_0": "true"}, 11)
	if !res.Pop {
		t.Fatal("choice save did not pop")
	}
	draft, _ = d.HealthStrengthDraft(ctx, ids.Draft)
	if !strings.Contains(string(draft.Body), other.ID) {
		t.Fatal("exercise choice not saved")
	}
	var body strengthDraftBody
	if err = json.Unmarshal(draft.Body, &body); err != nil {
		t.Fatal(err)
	}
	if *body.Sets[0].Weight != 52.5 || body.Sets[0].Reps != 8 || !body.Sets[0].Warmup {
		t.Fatal("save lost pending control values", string(draft.Body))
	}
	// More than one page of managed exercises must still fit the shared 300-item protocol bound.
	es = nil
	rows := []assistantwire.StrengthSet{}
	now := time.Now()
	for i := range 80 {
		id := healthIntakeUUID(fmt.Sprintf("many-%d", i))
		es = append(es, assistantwire.StrengthExercise{ID: id, Name: fmt.Sprintf("Exercise %d", i), WeightRule: "stack", Primary: []string{fmt.Sprintf("Muscle %d", i)}})
		rows = append(rows, assistantwire.StrengthSet{ExerciseID: id, At: now, Weight: 40, Reps: 10})
	}
	p = strengthPageState{Page: "strength.overview", Manage: true, Days: 30, Metric: "weight"}
	for _, offset := range []int{0, 30, 60, 10000} {
		p.ExercisesOffset = offset
		view := drawStrengthPage(p, es, rows, nil, nil, now, time.UTC, "en", 11, false)
		if err = wire.CheckView(&view); err != nil {
			t.Fatal(offset, err)
		}
	}
}

type memStrengthStore struct {
	*memStore
	smu       sync.Mutex
	exercises map[string]assistantwire.StrengthExercise
}

func newMemStrengthStore(t *testing.T) *memStrengthStore {
	t.Helper()
	st := &memStrengthStore{memStore: &memStore{}, exercises: map[string]assistantwire.StrengthExercise{}}
	if err := st.PutSetting(context.Background(), healthItemsKey, healthItemsSetting{Items: []string{"strength"}, Revision: 1}); err != nil {
		t.Fatal(err)
	}
	return st
}

func (m *memStrengthStore) HealthStrengthExercises(_ context.Context, _ bool) ([]assistantwire.StrengthExercise, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	out := make([]assistantwire.StrengthExercise, 0, len(m.exercises))
	for _, e := range m.exercises {
		e.Aliases = slices.Clone(e.Aliases)
		e.Primary = slices.Clone(e.Primary)
		e.Secondary = slices.Clone(e.Secondary)
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b assistantwire.StrengthExercise) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (m *memStrengthStore) HealthStrengthExerciseSave(_ context.Context, e assistantwire.StrengthExercise) (assistantwire.StrengthExercise, bool, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	// Mirror the database unique index on lower(name) only.
	for _, other := range m.exercises {
		if other.ID != e.ID && strings.EqualFold(other.Name, e.Name) {
			return assistantwire.StrengthExercise{}, false, assistantwire.ErrHealthStrengthName
		}
	}
	previous, exists := m.exercises[e.ID]
	e.CatalogKey = previous.CatalogKey
	e.Aliases = slices.Clone(e.Aliases)
	e.Primary = slices.Clone(e.Primary)
	e.Secondary = slices.Clone(e.Secondary)
	m.exercises[e.ID] = e
	return e, !exists, nil
}

func (m *memStrengthStore) HealthStrengthExerciseLink(_ context.Context, id, expected, key string) (bool, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	e, ok := m.exercises[id]
	if !ok || e.CatalogKey != expected {
		return false, nil
	}
	e.CatalogKey = key
	m.exercises[id] = e
	return true, nil
}

func (m *memStrengthStore) HealthStrengthExerciseDelete(_ context.Context, id string) (bool, error) {
	m.smu.Lock()
	defer m.smu.Unlock()
	_, ok := m.exercises[id]
	delete(m.exercises, id)
	return ok, nil
}

func (m *memStrengthStore) HealthStrengthSetAdd(_ context.Context, sets []assistantwire.StrengthSet) ([]assistantwire.StrengthSet, error) {
	return sets, nil
}
func (m *memStrengthStore) HealthStrengthSetUndo(_ context.Context, _ string) (*assistantwire.StrengthSet, bool, error) {
	return nil, false, nil
}
func (m *memStrengthStore) HealthStrengthSets(_ context.Context, _ assistantwire.StrengthSetFilter) ([]assistantwire.StrengthSet, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthWorkoutAdd(_ context.Context, _ assistantwire.StrengthWorkout) (int, error) {
	return 0, nil
}
func (m *memStrengthStore) HealthStrengthWorkout(_ context.Context, _ string) (*assistantwire.StrengthWorkout, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthWorkoutLatest(_ context.Context, _, _ time.Time) (*assistantwire.StrengthWorkout, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthDraftCreate(_ context.Context, _ assistantwire.StrengthDraft, _ assistantwire.StrengthCard) error {
	return nil
}
func (m *memStrengthStore) HealthStrengthDraft(_ context.Context, _ string) (*assistantwire.StrengthDraft, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthDraftByCard(_ context.Context, _ string) (*assistantwire.StrengthDraft, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthDrafts(_ context.Context, _ string) ([]assistantwire.StrengthDraft, error) {
	return nil, nil
}
func (m *memStrengthStore) HealthStrengthDraftEdit(_ context.Context, _ string, _ int64, _, _ json.RawMessage, _ time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil
}
func (m *memStrengthStore) HealthStrengthDraftConfirm(_ context.Context, _ string, _ int64, _ []assistantwire.StrengthSet, _, _ json.RawMessage, _ time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, []assistantwire.StrengthSet, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil, nil
}
func (m *memStrengthStore) HealthStrengthDraftDiscard(_ context.Context, _ string, _ int64, _, _ json.RawMessage, _ time.Time) (assistantwire.StrengthDraft, assistantwire.StrengthCard, error) {
	return assistantwire.StrengthDraft{}, assistantwire.StrengthCard{}, nil
}
func (m *memStrengthStore) HealthStrengthDraftMove(_ context.Context, _ string, _ int64, _ json.RawMessage, _ assistantwire.StrengthCard) (assistantwire.StrengthDraft, error) {
	return assistantwire.StrengthDraft{}, nil
}

func TestStrengthPageRenameChecksCollisionsSelfAliasAndSerialization(t *testing.T) {
	ctx := context.Background()
	st := newMemStrengthStore(t)
	s := newServiceOn(t, newFakeHub(), st)

	pressID := healthIntakeUUID("rename-press")
	rowID := healthIntakeUUID("rename-row")
	if _, _, err := st.HealthStrengthExerciseSave(ctx, assistantwire.StrengthExercise{
		ID:         pressID,
		Name:       "Bench Press",
		Aliases:    []string{"Seat press", "Chest press"},
		WeightRule: "stack",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.HealthStrengthExerciseSave(ctx, assistantwire.StrengthExercise{
		ID:         rowID,
		Name:       "Row",
		WeightRule: "stack",
	}); err != nil {
		t.Fatal(err)
	}

	// Renaming Row to another exercise's alias or whitespace-variant name must be rejected
	// instead of writing a collision that breaks future health_strength tool updates.
	for _, colliding := range []string{"Seat press", "seat   press", "Bench  Press"} {
		p := strengthPageState{Page: "strength.overview", Manage: true, Exercise: rowID, Field: "rename", Days: 30, Metric: "weight"}
		res := strengthPageHTTP(t, s, p, "update", map[string]string{"value": colliding}, 11)
		if res.Toast == "" {
			t.Fatalf("rename to %q succeeded without collision toast", colliding)
		}
		gotState := strengthState(t, res)
		if gotState.Field != "rename" || gotState.EditValue == nil || *gotState.EditValue != colliding {
			t.Fatalf("rename collision to %q did not preserve edit state: %+v", colliding, gotState)
		}
		if got := st.exercises[rowID].Name; got != "Row" {
			t.Fatalf("rename collision to %q mutated stored name to %q", colliding, got)
		}
		// Tool updates must continue working on both exercises.
		if _, err := strengthCall(s, ctx, fmt.Sprintf(`{"action":"update","id":%q,"setting":"Seat 2"}`, rowID)); err != nil {
			t.Fatalf("tool update after rejected rename %q failed: %v", colliding, err)
		}
	}

	// Renaming an exercise to one of its own aliases must strip that duplicate alias.
	p := strengthPageState{Page: "strength.overview", Manage: true, Exercise: pressID, Field: "rename", Days: 30, Metric: "weight"}
	res := strengthPageHTTP(t, s, p, "update", map[string]string{"value": "Seat   Press"}, 11)
	if res.Toast != "" {
		t.Fatalf("rename to own alias failed with toast %q", res.Toast)
	}
	updated := st.exercises[pressID]
	if updated.Name != "Seat   Press" {
		t.Fatalf("updated name = %q, want %q", updated.Name, "Seat   Press")
	}
	if !slices.Equal(updated.Aliases, []string{"Chest press"}) {
		t.Fatalf("rename to own alias left duplicate self-alias: %v", updated.Aliases)
	}
}
