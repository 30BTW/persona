package proto

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"reflect"
	"testing"
)

// OrcaBot.State keeps its named closed type instead of drifting back to a bare string.
var _ OrcaBotState = OrcaBot{}.State

func TestOrcaBotStateValid(t *testing.T) {
	for _, s := range []OrcaBotState{
		OrcaBotStateUnknown,
		OrcaBotStateIdle,
		OrcaBotStateWorking,
		OrcaBotStateBlocked,
	} {
		if !s.Valid() {
			t.Errorf("OrcaBotState(%q).Valid() = false, want true", s)
		}
	}
	for _, bad := range []OrcaBotState{"future", "done", "paused", "needs_you", "offline", "IDLE", " "} {
		if bad.Valid() {
			t.Errorf("OrcaBotState(%q).Valid() = true, want false", bad)
		}
	}
}

func TestOrcaBotStateWireBytes(t *testing.T) {
	marshalers := map[string]func(any) ([]byte, error){
		"encoding/json": json.Marshal,
		"json/v2":       func(v any) ([]byte, error) { return jsonv2.Marshal(v, json.DefaultOptionsV1()) },
	}
	unmarshalers := map[string]func([]byte, any) error{
		"encoding/json": json.Unmarshal,
		"json/v2-v1":    func(b []byte, v any) error { return jsonv2.Unmarshal(b, v, json.DefaultOptionsV1()) },
		"json/v2":       func(b []byte, v any) error { return jsonv2.Unmarshal(b, v) },
	}

	// All four known values encode byte-for-byte the same as the former bare string field and round-trip identically.
	known := []struct {
		state OrcaBotState
		wire  string
	}{
		{OrcaBotStateUnknown, `{"bot_id":"bot-1","name":"Helper"}`},
		{OrcaBotStateIdle, `{"bot_id":"bot-1","name":"Helper","state":"idle"}`},
		{OrcaBotStateWorking, `{"bot_id":"bot-1","name":"Helper","state":"working"}`},
		{OrcaBotStateBlocked, `{"bot_id":"bot-1","name":"Helper","state":"blocked"}`},
	}
	for _, tc := range known {
		bot := OrcaBot{BotID: "bot-1", Name: "Helper", State: tc.state}
		for name, marshal := range marshalers {
			got, err := marshal(bot)
			if err != nil {
				t.Fatalf("%s marshal %q: %v", name, tc.state, err)
			}
			if string(got) != tc.wire {
				t.Errorf("%s marshal %q:\n got: %s\nwant: %s", name, tc.state, got, tc.wire)
			}
		}
		for name, decode := range unmarshalers {
			var got OrcaBot
			if err := decode([]byte(tc.wire), &got); err != nil {
				t.Fatalf("%s unmarshal %s: %v", name, tc.wire, err)
			}
			if !reflect.DeepEqual(got, bot) {
				t.Errorf("%s unmarshal %s: got %+v, want %+v", name, tc.wire, got, bot)
			}
		}
	}

	// An unknown value from a newer node, an empty string, an omitted field, or null decodes as OrcaBotStateUnknown.
	unknownInputs := []string{
		`{"bot_id":"bot-1","name":"Helper","state":"future"}`,
		`{"bot_id":"bot-1","name":"Helper","state":"done"}`,
		`{"bot_id":"bot-1","name":"Helper","state":"paused"}`,
		`{"bot_id":"bot-1","name":"Helper","state":"needs_you"}`,
		`{"bot_id":"bot-1","name":"Helper","state":""}`,
		`{"bot_id":"bot-1","name":"Helper","state":null}`,
		`{"bot_id":"bot-1","name":"Helper"}`,
	}
	for _, raw := range unknownInputs {
		for name, decode := range unmarshalers {
			var fresh OrcaBot
			if err := decode([]byte(raw), &fresh); err != nil {
				t.Fatalf("%s unmarshal %s: %v", name, raw, err)
			}
			if fresh.State != OrcaBotStateUnknown {
				t.Errorf("%s unmarshal %s: State = %q, want %q", name, raw, fresh.State, OrcaBotStateUnknown)
			}
		}
	}

	// Decoding an unknown state or null into a reused struct clears any earlier working/blocked state.
	for _, raw := range []string{
		`{"bot_id":"bot-1","name":"Helper","state":"future"}`,
		`{"bot_id":"bot-1","name":"Helper","state":null}`,
	} {
		for name, decode := range unmarshalers {
			reused := OrcaBot{BotID: "bot-1", Name: "Helper", State: OrcaBotStateWorking}
			if err := decode([]byte(raw), &reused); err != nil {
				t.Fatalf("%s reused unmarshal %s: %v", name, raw, err)
			}
			if reused.State != OrcaBotStateUnknown {
				t.Errorf("%s reused unmarshal %s: State = %q, want %q", name, raw, reused.State, OrcaBotStateUnknown)
			}
		}
	}

	// Non-string JSON fails closed instead of silently becoming unknown.
	for _, bad := range []string{
		`{"bot_id":"bot-1","name":"Helper","state":123}`,
		`{"bot_id":"bot-1","name":"Helper","state":true}`,
		`{"bot_id":"bot-1","name":"Helper","state":{}}`,
	} {
		for name, decode := range unmarshalers {
			var got OrcaBot
			if err := decode([]byte(bad), &got); err == nil {
				t.Errorf("%s unmarshal %s: succeeded with %+v, want error", name, bad, got)
			}
		}
	}
}
