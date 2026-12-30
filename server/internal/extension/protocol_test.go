package extension

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
)

// A program is told apart "nothing is on" from a hub that does not say, as one from before active does not (#49966).
func TestInitializeSaysThatNothingIsOn(t *testing.T) {
	for _, c := range []struct {
		name            string
		active          map[string][]string
		sent, home, day bool
	}{
		{"not said", nil, false, true, true},
		{"nothing is on", map[string][]string{}, true, false, false},
		{"one is on", map[string][]string{"ui": {"home"}}, true, true, false},
	} {
		raw, err := json.Marshal(InitializeParams{Protocol: Protocol, Active: c.active})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		var program ext.Init
		var relayed InitializeParams // a computer's node reads it and sends it on to the program there
		for _, into := range []any{&fields, &program.InitializeParams, &relayed} {
			if err := json.Unmarshal(raw, into); err != nil {
				t.Fatal(err)
			}
		}
		again, err := json.Marshal(relayed)
		if err != nil || string(again) != string(raw) {
			t.Errorf("%s: relayed as %s, want %s (%v)", c.name, again, raw, err)
		}
		if _, sent := fields["active"]; sent != c.sent {
			t.Errorf("%s: active sent = %v: %s", c.name, sent, raw)
		}
		if home, day := program.On("ui", "home"), program.On("ui", "day"); home != c.home || day != c.day {
			t.Errorf("%s: the program has home %v and day %v on, want %v and %v", c.name, home, day, c.home, c.day)
		}
	}
}
