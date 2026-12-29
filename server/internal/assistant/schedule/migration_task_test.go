package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func migrationTestTask(id string) Task {
	return Task{
		ID: id, Title: id, Prompt: "Check the project", Repeat: RepeatDaily, Time: "09:00", Enabled: true,
	}
}

func TestMigrationTaskSelectionAndRebindPath(t *testing.T) {
	source := "source-machine"
	selected := map[string]struct{}{"selected-conversation": {}}
	tests := []struct {
		name string
		task Task
		want int
	}{
		{name: "explicit execution machine", task: func() Task {
			task := migrationTestTask("explicit")
			task.ExecutionMachineID = source
			return task
		}(), want: migrationTaskExecution},
		{name: "selected source conversation", task: func() Task {
			task := migrationTestTask("conversation")
			task.MachineID, task.SessionID = source, "selected-conversation"
			return task
		}(), want: migrationTaskSourceConversation},
		{name: "disabled", task: func() Task {
			task := migrationTestTask("disabled")
			task.Enabled = false
			task.ExecutionMachineID = source
			return task
		}(), want: migrationTaskNotSelected},
		{name: "another execution machine", task: func() Task {
			task := migrationTestTask("other")
			task.ExecutionMachineID = "other-machine"
			return task
		}(), want: migrationTaskNotSelected},
		{name: "unselected conversation", task: func() Task {
			task := migrationTestTask("unselected")
			task.SessionID = "other-conversation"
			return task
		}(), want: migrationTaskNotSelected},
		{name: "module owned", task: func() Task {
			task := migrationTestTask("owned")
			task.ExecutionMachineID = source
			task.Owner = &taskOwner{Module: "health", Key: "sleep"}
			return task
		}(), want: migrationTaskNotSelected},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := migrationTaskSelection(test.task, source, selected); got != test.want {
				t.Fatalf("selection = %v, want %v", got, test.want)
			}
		})
	}

	conversation := migrationTestTask("conversation")
	conversation.MachineID, conversation.SessionID = source, "selected-conversation"
	if mode := migrationSnapshotRebindMode(conversation); mode != migrationTaskSourceConversation {
		t.Fatalf("conversation snapshot mode = %v", mode)
	}
	moved := migrationReboundTask(conversation, migrationTaskSourceConversation, "target-machine")
	if moved.MachineID != "target-machine" || moved.SessionID != conversation.SessionID {
		t.Fatalf("conversation rebind changed the wrong fields: %+v", moved)
	}
	explicit := migrationTestTask("explicit")
	explicit.ExecutionMachineID = source
	if mode := migrationSnapshotRebindMode(explicit); mode != migrationTaskExecution {
		t.Fatalf("execution snapshot mode = %v", mode)
	}
	moved = migrationReboundTask(explicit, migrationTaskExecution, "target-machine")
	if moved.ExecutionMachineID != "target-machine" {
		t.Fatalf("execution rebind did not move the explicit machine: %+v", moved)
	}
}

func TestMigrationTaskSnapshotValidation(t *testing.T) {
	task := migrationTestTask("job")
	fallbacks := []assistantwire.PurposeFallbackBinding{}
	model := migrationTaskModelSnapshot{Present: true, Record: models.ModelRecord{
		Revision:   4,
		Binding:    assistantwire.ModelBinding{Provider: "launcher.claude", Model: "test-model"},
		Candidates: &models.CandidateSetting{Mode: "custom"},
		Fallbacks:  &fallbacks,
		Pool:       proto.ExecutionPoolID("pool-a"),
	}}
	snapshot, err := makeMigrationTaskSnapshot(task, model)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := decodeMigrationTaskSnapshot(raw, task.ID)
	if err != nil {
		t.Fatalf("valid snapshot rejected: %v", err)
	}
	if !reflect.DeepEqual(decoded.Model, model) || decoded.task.ID != task.ID {
		t.Fatalf("snapshot did not round-trip: %+v", decoded)
	}

	wrongID := snapshot
	wrongID.TaskID = "another-job"
	if raw, _ := json.Marshal(wrongID); func() bool { _, err := decodeMigrationTaskSnapshot(raw, task.ID); return err == nil }() {
		t.Fatal("snapshot with a mismatched step id was accepted")
	}
	wrongTaskID := snapshot
	wrongTaskID.task.ID = "another-job"
	wrongTaskID.Task, _ = json.Marshal(wrongTaskID.task)
	if raw, _ := json.Marshal(wrongTaskID); func() bool { _, err := decodeMigrationTaskSnapshot(raw, task.ID); return err == nil }() {
		t.Fatal("snapshot with a mismatched task id was accepted")
	}
	trailing := append(append(json.RawMessage(nil), raw...), []byte(` {}`)...)
	if _, err := decodeMigrationTaskSnapshot(trailing, task.ID); err == nil {
		t.Fatal("snapshot with trailing JSON was accepted")
	}
	absentWithRecord := snapshot
	absentWithRecord.Model.Present = false
	if raw, _ := json.Marshal(absentWithRecord); func() bool { _, err := decodeMigrationTaskSnapshot(raw, task.ID); return err == nil }() {
		t.Fatal("absent model with nonzero record data was accepted")
	}
}

func newMigrationTestComponent(t *testing.T, tasks []Task, record *models.ModelRecord) (*Component, *casTestStore) {
	t.Helper()
	st := newCASTestStore()
	ctx := t.Context()
	if err := st.PutSetting(ctx, TasksKey, tasks); err != nil {
		t.Fatal(err)
	}
	if record != nil {
		if err := st.PutSetting(ctx, models.ModelRecordKey("task."+tasks[0].ID), *record); err != nil {
			t.Fatal(err)
		}
	}
	c := newServiceOnSK(t, readyHubST(), st)
	c.LoadSchedule(ctx)
	return c, st
}

func TestMigrationInspectOwnChatAndSelection(t *testing.T) {
	explicit := migrationTestTask("explicit")
	explicit.ExecutionMachineID = "source-machine"
	conversation := migrationTestTask("conversation")
	conversation.MachineID, conversation.SessionID = "source-machine", "conversation-1"
	ownChat := migrationTestTask("own-chat")
	ownChat.MachineID, ownChat.SessionID = "source-machine", "conversation-2"
	ownChat.Cwd = "/work/project"
	disabled := migrationTestTask("disabled")
	disabled.Enabled = false
	disabled.ExecutionMachineID = "source-machine"
	other := migrationTestTask("other")
	other.ExecutionMachineID = "other-machine"
	unselected := migrationTestTask("unselected")
	unselected.SessionID = "conversation-3"
	owned := migrationTestTask("owned")
	owned.ExecutionMachineID = "source-machine"
	owned.Owner = &taskOwner{Module: "health", Key: "sleep"}

	c, _ := newMigrationTestComponent(t, []Task{
		explicit, conversation, ownChat, disabled, other, unselected, owned,
	}, nil)
	items, err := c.MigrationInspect(t.Context(), "source-machine", []string{"conversation-1", "conversation-2"})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]assistantwire.AssistantMigrationItem{}
	for _, item := range items {
		byID[string(item.ID)] = item
	}
	if len(items) != 3 {
		t.Fatalf("inspected %d tasks, want 3: %+v", len(items), items)
	}
	for _, id := range []string{"explicit", "conversation"} {
		item := byID[id]
		if item.Status != assistantwire.AssistantMigrationReady || !item.Selected {
			t.Fatalf("%s was not selectable: %+v", id, item)
		}
	}
	blocked := byID["own-chat"]
	if blocked.Status != assistantwire.AssistantMigrationBlocked || blocked.ReasonCode != "own_chat_required" || blocked.Selected {
		t.Fatalf("own-chat task was not blocked with the required reason: %+v", blocked)
	}
}

func TestMigrationRebindRestoreRoundTripAndIdempotency(t *testing.T) {
	task := migrationTestTask("job")
	task.MachineID = "source-machine"
	task.SessionID = "conversation-1"
	task.LastSessionID = "latest-run"
	fallbacks := []assistantwire.PurposeFallbackBinding{{Provider: "launcher.claude", Model: "backup"}}
	record := &models.ModelRecord{
		Revision:   1,
		Binding:    assistantwire.ModelBinding{Provider: "launcher.claude"},
		Candidates: &models.CandidateSetting{Mode: "custom", Custom: []assistantwire.ModelBinding{{Model: "candidate"}}},
		Fallbacks:  &fallbacks,
		Pool:       proto.ExecutionPoolID("pool-a"),
	}
	c, st := newMigrationTestComponent(t, []Task{task}, record)
	ctx := t.Context()

	beforeRaw, err := c.MigrationCapture(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	before, err := decodeMigrationTaskSnapshot(beforeRaw, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw)
	if err != nil {
		t.Fatal(err)
	}
	after, err := decodeMigrationTaskSnapshot(afterRaw, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.task.MachineID != "target-machine" || after.task.SessionID != task.SessionID || after.task.LastSessionID != task.LastSessionID {
		t.Fatalf("rebind lost the conversation or runtime state: %+v", after.task)
	}
	if !reflect.DeepEqual(after.Model, before.Model) {
		t.Fatalf("rebind changed the model record: before=%+v after=%+v", before.Model, after.Model)
	}
	assertMigrationModelFieldsPreserved(t, after.Model.Record, *record)

	// A repeated forward step after a lost response returns the current target snapshot without another write.
	if _, err := c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw); err != nil {
		t.Fatalf("idempotent rebind failed: %v", err)
	}

	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatal(err)
	}
	restoredTask, ok := taskByID(c, task.ID)
	if !ok || restoredTask.MachineID != task.MachineID || restoredTask.SessionID != task.SessionID {
		t.Fatalf("task was not restored: %+v, found=%v", restoredTask, ok)
	}
	restoredRecord, err := c.host.Models().ModelRecord(ctx, "task."+task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restoredRecord.Revision != after.Model.Record.Revision+1 {
		t.Fatalf("restore revision = %d, want %d", restoredRecord.Revision, after.Model.Record.Revision+1)
	}
	assertMigrationModelFieldsPreserved(t, restoredRecord, *record)

	// The first restore advanced the revision. Retrying must accept restored content rather than the old token.
	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatalf("idempotent restore failed: %v", err)
	}
	var stored models.ModelRecord
	found, err := st.Setting(ctx, models.ModelRecordKey("task."+task.ID), &stored)
	if err != nil || !found || stored.Revision != restoredRecord.Revision {
		t.Fatalf("retry wrote the model again: found=%v record=%+v err=%v", found, stored, err)
	}
}

func assertMigrationModelFieldsPreserved(t *testing.T, got, want models.ModelRecord) {
	t.Helper()
	if !reflect.DeepEqual(got.Candidates, want.Candidates) || !reflect.DeepEqual(got.Fallbacks, want.Fallbacks) || got.Pool != want.Pool {
		t.Fatalf("model purpose fields were not preserved: got=%+v want=%+v", got, want)
	}
}

type migrationScheduleEventHost struct {
	Host
	onSchedule func()
}

func (h *migrationScheduleEventHost) Event(ctx context.Context, event map[string]any) {
	if event["type"] == "assistant_schedule" && h.onSchedule != nil {
		fn := h.onSchedule
		h.onSchedule = nil
		fn()
	}
	h.Host.Event(ctx, event)
}

func TestMigrationAfterImageAndRestorePreserveConcurrentTaskEdits(t *testing.T) {
	task := migrationTestTask("job")
	task.MachineID = "source-machine"
	task.SessionID = "conversation-1"
	task.LastSessionID = "runtime-at-commit"
	c, _ := newMigrationTestComponent(t, []Task{task}, nil)
	ctx := t.Context()
	beforeRaw, err := c.MigrationCapture(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Broadcast runs after the commit lock is released. A later user/runtime edit here must neither rewrite the
	// persisted after-image nor be rolled back as part of restoring the source machine.
	eventHost := &migrationScheduleEventHost{Host: c.host}
	c.host = eventHost
	eventHost.onSchedule = func() {
		sc := c.LoadSchedule(ctx)
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		i := sc.IndexLocked(task.ID)
		if i < 0 {
			t.Fatal("task disappeared during broadcast")
		}
		tasks := append([]Task(nil), sc.Tasks...)
		tasks[i].Title = "User edit after commit"
		tasks[i].LastSessionID = "runtime-after-commit"
		if err := c.SaveLocked(sc, tasks); err != nil {
			t.Fatal(err)
		}
	}

	afterRaw, err := c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw)
	if err != nil {
		t.Fatal(err)
	}
	after, err := decodeMigrationTaskSnapshot(afterRaw, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.task.Title != task.Title || after.task.LastSessionID != task.LastSessionID {
		t.Fatalf("after-image contains a later edit: title=%q session=%q", after.task.Title, after.task.LastSessionID)
	}
	current, ok := taskByID(c, task.ID)
	if !ok || current.Title != "User edit after commit" || current.LastSessionID != "runtime-after-commit" {
		t.Fatalf("broadcast edit was not present before restore: %+v", current)
	}

	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatal(err)
	}
	restored, ok := taskByID(c, task.ID)
	if !ok {
		t.Fatal("task disappeared during restore")
	}
	if restored.MachineID != "source-machine" || restored.Title != "User edit after commit" ||
		restored.LastSessionID != "runtime-after-commit" {
		t.Fatalf("restore did not reverse only its machine field: %+v", restored)
	}
	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatalf("idempotent restore with concurrent edits failed: %v", err)
	}
	again, _ := taskByID(c, task.ID)
	if again.Title != restored.Title || again.LastSessionID != restored.LastSessionID || again.MachineID != restored.MachineID {
		t.Fatalf("idempotent retry changed the latest task: before=%+v after=%+v", restored, again)
	}
}

func TestMigrationRestoreRejectsChangedDestination(t *testing.T) {
	task := migrationTestTask("job")
	task.MachineID = "source-machine"
	task.SessionID = "conversation-1"
	c, _ := newMigrationTestComponent(t, []Task{task}, nil)
	ctx := t.Context()
	beforeRaw, err := c.MigrationCapture(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw)
	if err != nil {
		t.Fatal(err)
	}

	sc := c.LoadSchedule(ctx)
	sc.Mu.Lock()
	i := sc.IndexLocked(task.ID)
	tasks := append([]Task(nil), sc.Tasks...)
	tasks[i].MachineID = "another-machine"
	if err := c.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		t.Fatal(err)
	}
	sc.Mu.Unlock()

	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); !errors.Is(err, models.ErrModelConflict) {
		t.Fatalf("restore error = %v, want models.ErrModelConflict", err)
	}
	current, _ := taskByID(c, task.ID)
	if current.MachineID != "another-machine" {
		t.Fatalf("conflicting destination was overwritten: %+v", current)
	}
}

type migrationCASRaceStore struct {
	*casTestStore
	beforeNextBatch func()
}

var _ settingBatchRevisionCAS = (*migrationCASRaceStore)(nil)

func (s *migrationCASRaceStore) CompareSettingsRevisions(ctx context.Context, expected map[string]int64,
	values map[string]any) (map[string]int64, bool, error) {
	if s.beforeNextBatch != nil {
		fn := s.beforeNextBatch
		s.beforeNextBatch = nil
		fn()
	}
	return s.casTestStore.CompareSettingsRevisions(ctx, expected, values)
}

func TestMigrationRestorePreservesDisjointCASUserEdit(t *testing.T) {
	task := migrationTestTask("job")
	task.MachineID = "source-machine"
	task.SessionID = "conversation-1"
	st := &migrationCASRaceStore{casTestStore: newCASTestStore()}
	ctx := t.Context()
	if err := st.PutSetting(ctx, TasksKey, []Task{task}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutSetting(ctx, models.ModelRecordKey("task."+task.ID), models.ModelRecord{Revision: 1}); err != nil {
		t.Fatal(err)
	}
	c := newServiceOnSK(t, readyHubST(), st)
	c.LoadSchedule(ctx)
	beforeRaw, err := c.MigrationCapture(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw)
	if err != nil {
		t.Fatal(err)
	}
	after, err := decodeMigrationTaskSnapshot(afterRaw, task.ID)
	if err != nil {
		t.Fatal(err)
	}

	st.beforeNextBatch = func() {
		fresh := after.task
		fresh.Title = "Committed concurrently"
		fresh.LastSessionID = "runtime-from-CAS"
		if err := st.PutSetting(ctx, TasksKey, []Task{fresh}); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatal(err)
	}
	restored, _ := taskByID(c, task.ID)
	if restored.MachineID != "source-machine" || restored.Title != "Committed concurrently" ||
		restored.LastSessionID != "runtime-from-CAS" {
		t.Fatalf("CAS merge did not preserve the disjoint user edit: %+v", restored)
	}
}

func TestMigrationRestoreAbsentModelPreservesAbsence(t *testing.T) {
	task := migrationTestTask("job")
	task.MachineID = "source-machine"
	task.SessionID = "conversation-1"
	c, st := newMigrationTestComponent(t, []Task{task}, nil)
	ctx := t.Context()
	beforeRaw, err := c.MigrationCapture(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	afterRaw, err := c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatal(err)
	}
	found, err := st.Setting(ctx, models.ModelRecordKey("task."+task.ID), &models.ModelRecord{})
	if err != nil {
		t.Fatal(err)
	}
	if found {
		t.Fatal("restore materialized a model record that was absent before migration")
	}
	if err := c.MigrationRestore(ctx, task.ID, beforeRaw, afterRaw); err != nil {
		t.Fatalf("idempotent restore with an absent model failed: %v", err)
	}
}

func TestMigrationRebindRejectsStaleModelRevision(t *testing.T) {
	task := migrationTestTask("job")
	task.ExecutionMachineID = "source-machine"
	c, st := newMigrationTestComponent(t, []Task{task}, nil)
	ctx := t.Context()
	beforeRaw, err := c.MigrationCapture(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	changed := models.ModelRecord{Revision: 1, Binding: assistantwire.ModelBinding{Model: "changed"}}
	if err := st.PutSetting(ctx, models.ModelRecordKey("task."+task.ID), changed); err != nil {
		t.Fatal(err)
	}
	_, err = c.MigrationRebind(ctx, task.ID, "target-machine", beforeRaw)
	if !errors.Is(err, models.ErrModelConflict) {
		t.Fatalf("stale model rebind error = %v, want models.ErrModelConflict", err)
	}
	current, _ := taskByID(c, task.ID)
	if current.ExecutionMachineID != "source-machine" {
		t.Fatalf("stale rebind changed the task: %+v", current)
	}
}
