package settings

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAutopullAppliedSummariesAlignWithAutonomous(t *testing.T) {
	idle := AutopullIdleAppliedSummary("assistant.autopull_idle_directions", true)
	if !strings.Contains(idle, "is autonomous") || !strings.Contains(idle, "auto_supervision_mode is all or outcomes") {
		t.Fatalf("AutopullIdleAppliedSummary = %q, want autonomous and auto_supervision_mode is all or outcomes", idle)
	}
	rep := AutopullReplenishAppliedSummary("assistant.autopull_replenish_idle_directions", true, "all", "assistant.autopull_idle_directions")
	if !strings.Contains(rep, "is autonomous") || !strings.Contains(rep, "auto_supervision_mode is all,") {
		t.Fatalf("AutopullReplenishAppliedSummary = %q, want autonomous and auto_supervision_mode is all", rep)
	}
	idleAbout := ManagerEntry("assistant.autopull_idle_directions", nil).About
	if !strings.Contains(idleAbout, "is autonomous") || !strings.Contains(idleAbout, "auto_supervision_mode is all or outcomes") {
		t.Fatalf("catalog autopull_idle_directions.About = %q", idleAbout)
	}
	repAbout := ManagerEntry("assistant.autopull_replenish_idle_directions", nil).About
	if !strings.Contains(repAbout, "is autonomous") || !strings.Contains(repAbout, "auto_supervision_mode is all,") {
		t.Fatalf("catalog autopull_replenish_idle_directions.About = %q", repAbout)
	}
}

type retireStore struct{ values map[string]json.RawMessage }

func (m *retireStore) Setting(_ context.Context, key string, out any) (bool, error) {
	raw, ok := m.values[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (m *retireStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	m.values[key] = raw
	return err
}

type retireHistoryStore struct {
	retireStore
	insertErr error
	records   []proto.Interaction
	outcomes  []string
}

func (m *retireHistoryStore) InsertResolvedInteraction(_ context.Context, ix proto.Interaction, _ *proto.Resolution) error {
	if m.insertErr == nil {
		m.records = append(m.records, ix)
	}
	return m.insertErr
}

func (m *retireHistoryStore) MarkResolvedInteractionOutcome(_ context.Context, _ string, _ time.Time, outcome string, _ time.Time) error {
	m.outcomes = append(m.outcomes, outcome)
	return nil
}

// The startup move rewrites only orchestration_policy, records it in the decision history first when the store keeps
// one (and saves nothing when that record fails), and changes nothing on a second run or for any other stored value.
func TestRetireStoredModelLed(t *testing.T) {
	const doc = `{"main":"main-1","autopull_idle_directions":true,"orchestration_policy":" Model_Led "}`
	newID := func() string { return "ix_retire" }
	plain := &retireStore{values: map[string]json.RawMessage{"assistant": json.RawMessage(doc), "other": json.RawMessage(`{"a":1}`)}}
	if moved, err := RetireStoredModelLed(t.Context(), plain, "assistant", newID, t.Logf); !moved || err != nil ||
		string(plain.values["assistant"]) != `{"autopull_idle_directions":true,"main":"main-1","orchestration_policy":"guided"}` ||
		string(plain.values["other"]) != `{"a":1}` {
		t.Fatalf("plain store: %v %v %s", moved, err, plain.values["assistant"])
	}
	if moved, err := RetireStoredModelLed(t.Context(), plain, "assistant", newID, t.Logf); moved || err != nil {
		t.Fatalf("second run moved %v (%v)", moved, err)
	}
	audited := &retireHistoryStore{retireStore: retireStore{values: map[string]json.RawMessage{"assistant": json.RawMessage(doc)}}}
	if moved, err := RetireStoredModelLed(t.Context(), audited, "assistant", newID, t.Logf); !moved || err != nil || len(audited.records) != 1 ||
		len(audited.outcomes) != 1 || audited.outcomes[0] != "saved" {
		t.Fatalf("audited: %v %v %+v %v", moved, err, audited.records, audited.outcomes)
	}
	var audit struct{ Operation, Setting, Before, After string }
	if ix := audited.records[0]; json.Unmarshal(ix.ToolInput, &audit) != nil || ix.ID != "ix_retire" || ix.Summary != ModelLedRetirementSummary ||
		audit.Operation != ModelLedRetirementOperation || audit.Setting != permissions.OrchestrationPolicyKey || audit.Before != " Model_Led " || audit.After != permissions.OrchestrationGuided ||
		ix.SessionTitle != "Persona" || !ix.Titles.Own {
		t.Fatalf("audit record %+v: %s", ix, ix.ToolInput)
	}
	failing := &retireHistoryStore{retireStore: retireStore{values: map[string]json.RawMessage{"assistant": json.RawMessage(doc)}}, insertErr: errors.New("down")}
	if moved, err := RetireStoredModelLed(t.Context(), failing, "assistant", newID, t.Logf); moved || err == nil || string(failing.values["assistant"]) != doc {
		t.Fatalf("a failed history write moved the value: %v %v %s", moved, err, failing.values["assistant"])
	}
	for _, other := range []string{`{"orchestration_policy":"autonomous"}`, `{"orchestration_policy":"guided"}`, `{}`} {
		st := &retireHistoryStore{retireStore: retireStore{values: map[string]json.RawMessage{"assistant": json.RawMessage(other)}}}
		if moved, err := RetireStoredModelLed(t.Context(), st, "assistant", newID, t.Logf); moved || err != nil || len(st.records) != 0 || string(st.values["assistant"]) != other {
			t.Fatalf("%s moved %v (%v)", other, moved, err)
		}
	}
	if moved, err := RetireStoredModelLed(t.Context(), &retireStore{values: map[string]json.RawMessage{}}, "assistant", newID, t.Logf); moved || err != nil {
		t.Fatalf("nothing stored: moved %v (%v)", moved, err)
	}
}
