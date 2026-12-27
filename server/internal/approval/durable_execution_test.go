package approval

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The stored envelope is the pre-change form: canonical numbers such as 9e2 and
// 1e1 stay exactly as they were. Only the bytes handed to an executor change.
const durableStoredEnvelopeWithIntegers = `{"version":1,"family":"extmgr.subscription","tool_name":"subscription_save","canonical_args":{"action":"update","interval_seconds":9e2,"revision":1e1},"meta":{"expected_revision":1e1,"target_id":"sub_1"},"machine_id":"mac","session_id":"s1","decision_class":"owner_knows","interaction_id":"ix_1","idempotency_token":"prep:ix_1","created_at":"2026-12-03T06:00:00Z","expires_at":"2026-12-03T07:00:00Z"}`

// PostgreSQL JSONB prints those same numbers without exponent notation. Reading
// this form must canonicalize them back for storage, then expand them for execution.
const durableJSONBReadEnvelopeWithIntegers = `{"version":1,"family":"extmgr.subscription","tool_name":"subscription_save","canonical_args":{"action":"update","interval_seconds":900,"revision":10},"meta":{"expected_revision":10,"target_id":"sub_1"},"machine_id":"mac","session_id":"s1","decision_class":"owner_knows","interaction_id":"ix_1","idempotency_token":"prep:ix_1","created_at":"2026-12-03T06:00:00Z","expires_at":"2026-12-03T07:00:00Z"}`

func durableIntegerFixture(t *testing.T) Durable {
	t.Helper()
	created := time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)
	d, err := NewDurable(FamilyExtSubscription, "subscription_save",
		json.RawMessage(`{"action":"update","revision":10,"interval_seconds":900}`))
	if err != nil {
		t.Fatalf("NewDurable: %v", err)
	}
	d, err = d.WithMeta(map[string]any{"target_id": "sub_1", "expected_revision": 10})
	if err != nil {
		t.Fatalf("WithMeta: %v", err)
	}
	return d.WithOrigin("mac", "s1").
		WithPolicy(proto.DecisionOwnerKnows, false, false).
		WithOccurrence("ix_1", created, created.Add(time.Hour)).
		WithIdempotencyToken("prep:ix_1")
}

func TestDurableStoredEnvelopeStaysByteIdentical(t *testing.T) {
	raw, err := json.Marshal(durableIntegerFixture(t))
	if err != nil {
		t.Fatalf("MarshalJSON: %v", err)
	}
	if string(raw) != durableStoredEnvelopeWithIntegers {
		t.Fatalf("stored envelope changed:\n got %s\nwant %s", raw, durableStoredEnvelopeWithIntegers)
	}
}

func TestAlreadyStoredDurableWithIntegerScientificNotationExecutesWithoutMigration(t *testing.T) {
	for name, envelope := range map[string]string{
		"canonical form": durableStoredEnvelopeWithIntegers,
		"jsonb readback": durableJSONBReadEnvelopeWithIntegers,
	} {
		t.Run(name, func(t *testing.T) {
			var d Durable
			if err := json.Unmarshal([]byte(envelope), &d); err != nil {
				t.Fatalf("UnmarshalJSON: %v", err)
			}
			var args struct {
				Action   string `json:"action"`
				Revision int64  `json:"revision"`
				Interval int    `json:"interval_seconds"`
			}
			if err := json.Unmarshal(d.CanonicalArgs(), &args); err != nil {
				t.Fatalf("decode execution args %s: %v", d.CanonicalArgs(), err)
			}
			if args.Action != "update" || args.Revision != 10 || args.Interval != 900 {
				t.Fatalf("execution args = %+v", args)
			}
			var meta struct {
				TargetID         string `json:"target_id"`
				ExpectedRevision int64  `json:"expected_revision"`
			}
			if err := json.Unmarshal(d.Meta(), &meta); err != nil {
				t.Fatalf("decode execution meta %s: %v", d.Meta(), err)
			}
			if meta.TargetID != "sub_1" || meta.ExpectedRevision != 10 {
				t.Fatalf("execution meta = %+v", meta)
			}

			// Re-saving either readback form writes the same canonical identity.
			raw, err := json.Marshal(d)
			if err != nil {
				t.Fatalf("re-marshal: %v", err)
			}
			if string(raw) != durableStoredEnvelopeWithIntegers {
				t.Fatalf("old record was rewritten:\n got %s\nwant %s", raw, durableStoredEnvelopeWithIntegers)
			}
		})
	}
}

func TestDurableExecutionNumberSpellingDoesNotChangeAuthorization(t *testing.T) {
	now := time.Date(2026, 12, 3, 6, 30, 0, 0, time.UTC)
	resolution := proto.Resolution{Allow: new(bool), AnsweredBy: proto.AnsweredByAssistant, Reason: "autonomous"}
	*resolution.Allow = true
	for name, input := range map[string]string{
		"canonical": `{"count":1e1,"nested":{"interval_seconds":9e2}}`,
		"plain":     `{"count":10,"nested":{"interval_seconds":900}}`,
	} {
		ix := proto.Interaction{
			Kind: proto.IxPermission, ToolName: "subscription_save", ToolInput: json.RawMessage(input),
			ExpiresAt: now.Add(time.Hour), DecisionClass: proto.DecisionOwnerKnows,
		}
		if !proto.AutonomousAllowed(ix, resolution, now) {
			t.Errorf("%s input was not autonomously allowed", name)
		}
		maintenance := ix
		maintenance.ToolName = "enkeep_rerun"
		maintenance.DecisionClass = ""
		maintenance.ToolInput = json.RawMessage(`{"force":true,"count":` + map[string]string{"canonical": "1e1", "plain": "10"}[name] + `}`)
		if !proto.MaintenanceAllowed(maintenance, resolution, now) {
			t.Errorf("%s input was not allowed for maintenance", name)
		}
	}
}

func TestDurableExecutionNumbersExpandOnlyBoundedIntegers(t *testing.T) {
	d, err := NewDurable(FamilyExtConnector, "sample_write", json.RawMessage(
		`{"n":10,"negative":-15,"ninety_hundred":900,"decimal":1.5,"huge":1e1000000}`))
	if err != nil {
		t.Fatalf("NewDurable: %v", err)
	}
	d, err = d.WithMeta(map[string]any{"count": 15, "ratio": 0.5})
	if err != nil {
		t.Fatalf("WithMeta: %v", err)
	}
	if got, want := string(d.CanonicalArgs()),
		`{"decimal":1.5,"huge":1e1000000,"n":10,"negative":-15,"ninety_hundred":900}`; got != want {
		t.Fatalf("execution args = %s, want %s", got, want)
	}
	if got, want := string(d.Meta()), `{"count":15,"ratio":5e-1}`; got != want {
		t.Fatalf("execution meta = %s, want %s", got, want)
	}
}
