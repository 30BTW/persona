package turnresume

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// newResumeConfigHarness records one owner turn and returns the store, host
// and component; tests then replace the row's snapshot/fingerprint as a
// restarted ledger would hold them.
func newResumeConfigHarness(t *testing.T, seg logwire.Segment) (*fakeTurnHost, *fakeTurnStore, *Component, *db.LogicalConversation) {
	t.Helper()
	conv := &db.LogicalConversation{
		MachineID: "m1", SessionID: "s1", Epoch: 1, Segments: []logwire.Segment{seg},
	}
	store := newFakeTurnStore(conv)
	host := &fakeTurnHost{
		store:     store,
		items:     rapidEligibleItems(rapidOwnerID),
		execution: proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"},
	}
	comp := New(host, WithFinishRestart(host.FinishRestart))
	comp.RecordOwner(t.Context(), "m1", "s1", rapidOwnerID, "check logs", nil)
	store.rows[rapidOwnerID].CreatedAt = time.Now().Add(-time.Minute)
	return host, store, comp, conv
}

func resumeSweeps(t *testing.T, comp *Component) {
	t.Helper()
	for range 2 {
		comp.Sweep(t.Context(), time.Now())
	}
}

func snapshotA() db.TurnExecutionConfig {
	model, effort := "claude-opus", "high"
	return db.TurnExecutionConfig{
		Launcher: "claude", Model: &model, Effort: &effort,
		ModelFingerprint: "model-fp-a", ProcFingerprint: "proc-fp-a",
	}
}

func TestResumeUsesRecordedExecutionConfig(t *testing.T) {
	seg := logwire.Segment{ID: "seg-1", MachineID: "m1", SessionID: "s1", State: "active", Engine: "claude", Launcher: "claude"}
	host, store, comp, conv := newResumeConfigHarness(t, seg)
	cfg := snapshotA()
	row := store.rows[rapidOwnerID]
	row.ExecutionConfig = &cfg
	row.ConfigFingerprint = turnConfigFingerprint(conv, &cfg)

	resumeSweeps(t, comp)
	if len(host.sentMethods) != 1 || host.sentMethods[0] != assistantwire.DeviceSessionSendOnce {
		t.Fatalf("sent methods = %v", host.sentMethods)
	}
	params := host.sentParams[0]
	if params["model"] != "claude-opus" || params["effort"] != "high" || params["launcher"] != "claude" {
		t.Fatalf("resume params = %+v, want recorded A/high", params)
	}
	if params["model_fingerprint"] != "model-fp-a" || params["proc_fingerprint"] != "proc-fp-a" {
		t.Fatalf("fingerprints not restored: %+v", params)
	}
	// The conversation's long-lived settings stayed unpinned.
	active, _ := conv.Active()
	if active.Model != "" || active.Effort != "" {
		t.Fatalf("segment was pinned by resume: %q/%q", active.Model, active.Effort)
	}

	// The next ordinary turn records its own resolved config independently;
	// the segment still does not change.
	modelB, effortB := "claude-sonnet", "medium"
	comp.RecordOwner(t.Context(), "m1", "s1", "msg-2", "next message", map[string]any{
		"launcher": "claude", "model": modelB, "effort": effortB,
	})
	next := store.rows["msg-2"]
	if next == nil || next.ExecutionConfig == nil || next.ExecutionConfig.Model == nil ||
		*next.ExecutionConfig.Model != modelB || *next.ExecutionConfig.Effort != effortB {
		t.Fatalf("new turn snapshot = %+v", next)
	}
	active, _ = conv.Active()
	if active.Model != "" || active.Effort != "" {
		t.Fatalf("segment pinned by new turn: %q/%q", active.Model, active.Effort)
	}
}

func TestResumeRejectsChangedConversationConfig(t *testing.T) {
	seg := logwire.Segment{ID: "seg-1", MachineID: "m1", SessionID: "s1", State: "active", Engine: "claude", Launcher: "claude"}
	host, store, comp, conv := newResumeConfigHarness(t, seg)
	cfg := snapshotA()
	row := store.rows[rapidOwnerID]
	row.ExecutionConfig = &cfg
	row.ConfigFingerprint = turnConfigFingerprint(conv, &cfg)

	// User changed the segment pick after the turn was recorded.
	conv.Segments[0].Model = "claude-opus-4-8"
	conv.Segments[0].Effort = "medium"

	resumeSweeps(t, comp)
	if len(host.sentMethods) != 0 {
		t.Fatalf("continuation sent despite changed config: %v", host.sentMethods)
	}
	got := store.rows[rapidOwnerID]
	if got.State != db.TurnNeedsManual {
		t.Fatalf("state = %q, want needs_manual", got.State)
	}
}

func TestResumePreservesProjectedEffort(t *testing.T) {
	for _, tc := range []struct {
		name    string
		effort  *string
		exec    *proto.ExecTurn
		wantKey bool
	}{
		{name: "ordinary effort", effort: strPtr("high"), exec: &proto.ExecTurn{WireModel: "wire"}, wantKey: true},
		{name: "agy folded effort absent", effort: nil, exec: &proto.ExecTurn{
			WireModel: "agy-folded", WireEffort: "",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seg := logwire.Segment{ID: "seg-1", MachineID: "m1", SessionID: "s1", State: "active", Engine: "claude", Launcher: "claude"}
			host, store, comp, conv := newResumeConfigHarness(t, seg)
			cfg := db.TurnExecutionConfig{
				Launcher: "claude", Model: strPtr("agy-model"), Effort: tc.effort,
				ModelFingerprint: "mf", ProcFingerprint: "pf", Exec: tc.exec,
			}
			row := store.rows[rapidOwnerID]
			row.ExecutionConfig = &cfg
			row.ConfigFingerprint = turnConfigFingerprint(conv, &cfg)

			resumeSweeps(t, comp)
			if len(host.sentParams) != 1 {
				t.Fatalf("sent params count = %d", len(host.sentParams))
			}
			params := host.sentParams[0]
			if params["model_fingerprint"] != "mf" || params["proc_fingerprint"] != "pf" {
				t.Fatalf("fingerprints missing: %+v", params)
			}
			if tc.wantKey {
				if params["effort"] != "high" {
					t.Fatalf("effort = %v, want high", params["effort"])
				}
			} else if _, ok := params["effort"]; ok {
				t.Fatalf("folded effort must not be re-injected: %+v", params)
			}
			if _, ok := params["exec"].(proto.ExecTurn); !ok {
				t.Fatalf("exec not restored: %+v", params["exec"])
			}
		})
	}
}

func TestResumeLegacyExecutionConfig(t *testing.T) {
	seg := logwire.Segment{
		ID: "seg-1", MachineID: "m1", SessionID: "s1", State: "active",
		Engine: "claude", Launcher: "claude", Model: "legacy-model", Effort: "low", PermissionMode: "plan",
	}
	host, store, comp, conv := newResumeConfigHarness(t, seg)
	row := store.rows[rapidOwnerID]
	row.ExecutionConfig = nil
	legacyFP := turnConfigFingerprint(conv, nil)
	row.ConfigFingerprint = legacyFP

	// New snapshot fingerprints carry the version prefix and differ from legacy.
	cfg := snapshotA()
	if string(turnConfigFingerprint(conv, &cfg)) == string(legacyFP) {
		t.Fatal("new and legacy fingerprints must differ")
	}

	resumeSweeps(t, comp)
	if len(host.sentParams) != 1 {
		t.Fatalf("sent params count = %d methods=%v", len(host.sentParams), host.sentMethods)
	}
	params := host.sentParams[0]
	if params["model"] != "legacy-model" || params["effort"] != "low" ||
		params["launcher"] != "claude" || params["permission_mode"] != "plan" {
		t.Fatalf("legacy resume params = %+v, want active segment", params)
	}
}
