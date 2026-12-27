package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/proto"
)

// extensionSpellingHub registers one extension with a decimal number field and a
// plain object-list field, both empty initially.
func extensionSpellingHub(t *testing.T) *Manager {
	t.Helper()
	h := extensionSettingsHub(t)
	reg := h.extensions.reg
	schema := `{"type":"object","properties":{
		"ratio":{"type":"number","title":"Ratio","default":1},
		"rows":{"type":"array","title":"Rows","maxItems":3,
			"items":{"type":"object","properties":{
				"id":{"type":"string","title":"ID"},
				"name":{"type":"string","title":"Name"}}}}}}`
	parsed, err := extension.ParseSchema(json.RawMessage(schema))
	if err != nil {
		t.Fatal(err)
	}
	m := reg.Get("example-chat")
	m.Schema = parsed
	m.Manifest.Configuration = json.RawMessage(schema)
	if err := reg.SetConfig(t.Context(), m.Record.ID, json.RawMessage(`{}`), "test"); err != nil {
		t.Fatal(err)
	}
	return h
}

// TestExtensionSettingSpellingSurvivesRestart proves the card digest and the
// replayed value use the same spelling after a JSONB-style restart: finite
// decimals expand to plain decimal notation and object keys come out sorted.
func TestExtensionSettingSpellingSurvivesRestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
	}{
		{"fraction", `{"ratio":0.5}`},
		{"exponent", `{"ratio":2.4e4}`},
		{"object list key order", `{"rows":[{"name":"b","id":"a"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h1 := extensionSpellingHub(t)
			var captured approval.Durable
			h1.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
				if op.Durable == nil {
					t.Fatal("expected a durable descriptor")
				}
				captured = *op.Durable
				return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
			}
			out, err := h1.toolPersonaSettings(ctx, "server", "s1",
				json.RawMessage(`{"action":"set","key":"extension.example-chat","value":`+tc.value+`}`))
			if err != nil || out != approval.WaitingText {
				t.Fatalf("prepare = (%q, %v), want WaitingText", out, err)
			}

			// The stored descriptor keeps the canonical identity form (5e-1, ...).
			envelope, err := json.Marshal(captured)
			if err != nil {
				t.Fatal(err)
			}
			var wire struct {
				CanonicalArgs json.RawMessage `json:"canonical_args"`
			}
			if err := json.Unmarshal(envelope, &wire); err != nil {
				t.Fatal(err)
			}
			if string(wire.CanonicalArgs) == "" || !json.Valid(wire.CanonicalArgs) {
				t.Fatalf("stored canonical args missing: %s", envelope)
			}

			restored := jsonbStyleDurableRoundTrip(t, captured)
			h2 := extensionSpellingHub(t)
			allow := true
			applied, err := h2.ExecuteDurableApproval(ctx, restored, proto.Resolution{Allow: &allow})
			if err != nil {
				t.Fatalf("ExecuteDurableApproval(%s): %v", tc.value, err)
			}
			if applied == "" {
				t.Fatal("empty apply result")
			}
		})
	}
}

// A setting that changed on another device after the card was shown is still
// refused after restart; the replay must not overwrite it.
func TestExtensionSettingSpellingDriftStillRefusedAfterRestart(t *testing.T) {
	ctx := context.Background()
	h1 := extensionSpellingHub(t)
	var captured approval.Durable
	h1.opts.AskPrepared = func(_ context.Context, _ proto.Interaction, op approval.Operation) (approval.Outcome, error) {
		captured = *op.Durable
		return approval.Outcome{Clarifying: true, Text: approval.WaitingText}, nil
	}
	if _, err := h1.toolPersonaSettings(ctx, "server", "s1",
		json.RawMessage(`{"action":"set","key":"extension.example-chat","value":{"ratio":0.5}}`)); err != nil {
		t.Fatal(err)
	}

	h2 := extensionSpellingHub(t)
	// The phone saved a different ratio while the card waited.
	if err := h2.extensions.reg.SetConfig(ctx, "example-chat", json.RawMessage(`{"ratio":9.5}`), "device:phone"); err != nil {
		t.Fatal(err)
	}
	allow := true
	_, err := h2.ExecuteDurableApproval(ctx, jsonbStyleDurableRoundTrip(t, captured), proto.Resolution{Allow: &allow})
	if err == nil || !errors.Is(err, approval.ErrStale) {
		t.Fatalf("drifted setting err = %v, want ErrStale", err)
	}
	saved := h2.extensions.reg.SavedConfig(h2.extensions.reg.Get("example-chat"))
	var got map[string]any
	if err := json.Unmarshal(saved, &got); err != nil || got["ratio"] != 9.5 {
		t.Fatalf("drifted value overwritten: %s (%v)", saved, err)
	}
}
