package assistantwire

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestTaskAudienceJSONClosedSet(t *testing.T) {
	tests := []struct {
		name      string
		rawJSON   string
		want      TaskAudience
		wantValid bool
		wantErr   bool
	}{
		{name: "omitted", rawJSON: `{"id":"todo:1","state":"done"}`, want: TaskAudienceUnset, wantValid: true},
		{name: "empty string", rawJSON: `{"id":"todo:1","state":"done","audience":""}`, want: TaskAudienceUnset, wantValid: true},
		{name: "null", rawJSON: `{"id":"todo:1","state":"done","audience":null}`, want: TaskAudienceUnset, wantValid: true},
		{name: "human", rawJSON: `{"id":"todo:1","state":"done","audience":"human"}`, want: TaskAudienceHuman, wantValid: true},
		{name: "autonomous", rawJSON: `{"id":"todo:1","state":"done","audience":"autonomous"}`, want: TaskAudienceAutonomous, wantValid: true},
		{name: "future peer value", rawJSON: `{"id":"todo:1","state":"done","audience":"team_review"}`, want: TaskAudienceUnknown, wantValid: false},
		{name: "explicit unknown", rawJSON: `{"id":"todo:1","state":"done","audience":"unknown"}`, want: TaskAudienceUnknown, wantValid: false},
		{name: "padded known fails closed", rawJSON: `{"id":"todo:1","state":"done","audience":" autonomous "}`, want: TaskAudienceUnknown, wantValid: false},
		{name: "non-string number", rawJSON: `{"id":"todo:1","state":"done","audience":42}`, wantErr: true},
		{name: "non-string bool", rawJSON: `{"id":"todo:1","state":"done","audience":true}`, wantErr: true},
		{name: "non-string object", rawJSON: `{"id":"todo:1","state":"done","audience":{}}`, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var card TaskCard
			err := json.Unmarshal([]byte(tc.rawJSON), &card)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for %s, got %+v", tc.rawJSON, card)
				}
				return
			}
			if err != nil {
				t.Fatalf("unmarshal %s: %v", tc.rawJSON, err)
			}
			if card.Audience != tc.want {
				t.Fatalf("Audience = %q, want %q", card.Audience, tc.want)
			}
			if card.Audience.Valid() != tc.wantValid {
				t.Fatalf("Valid() = %v, want %v", card.Audience.Valid(), tc.wantValid)
			}
		})
	}

	// Empty audience must stay omitted on the wire for backward compatibility.
	unsetJSON, err := json.Marshal(TaskCard{ID: "todo:1", State: "done", Audience: TaskAudienceUnset})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unsetJSON), "audience") {
		t.Fatalf("unset audience must be omitted: %s", unsetJSON)
	}

	// Unknown or unnormalized values marshal explicitly as "unknown".
	for _, raw := range []TaskAudience{TaskAudienceUnknown, TaskAudience("future_value")} {
		data, err := json.Marshal(TaskCard{ID: "todo:1", State: "done", Audience: raw})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"audience":"unknown"`) {
			t.Fatalf("marshal %q = %s, want explicit unknown", raw, data)
		}
	}

	var nilAudience *TaskAudience
	if err := nilAudience.UnmarshalJSON([]byte(`"human"`)); err == nil {
		t.Fatal("expected error unmarshaling into nil *TaskAudience")
	}
}

func TestTaskAudienceRapidClosedDecoding(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.OneOf(
			rapid.SampledFrom([]string{"", "human", "autonomous", "unknown", "future_audience", " autonomous", "HUMAN"}),
			rapid.String(),
		).Draw(rt, "raw")
		encoded, err := json.Marshal(map[string]string{"id": "todo:1", "state": "done", "audience": raw})
		if err != nil {
			rt.Fatal(err)
		}
		var card TaskCard
		if err := json.Unmarshal(encoded, &card); err != nil {
			rt.Fatalf("unmarshal %s: %v", encoded, err)
		}
		parsed := ParseTaskAudience(raw)
		if card.Audience != parsed {
			rt.Fatalf("decoded %q != ParseTaskAudience(%q) = %q", card.Audience, raw, parsed)
		}
		switch raw {
		case "":
			if card.Audience != TaskAudienceUnset || !card.Audience.Valid() {
				rt.Fatalf("empty decoded to %q (valid=%v)", card.Audience, card.Audience.Valid())
			}
		case "human":
			if card.Audience != TaskAudienceHuman || !card.Audience.Valid() {
				rt.Fatalf("human decoded to %q (valid=%v)", card.Audience, card.Audience.Valid())
			}
		case "autonomous":
			if card.Audience != TaskAudienceAutonomous || !card.Audience.Valid() {
				rt.Fatalf("autonomous decoded to %q (valid=%v)", card.Audience, card.Audience.Valid())
			}
		default:
			if card.Audience != TaskAudienceUnknown || card.Audience.Valid() {
				rt.Fatalf("unknown %q decoded to %q (valid=%v), want explicit unknown", raw, card.Audience, card.Audience.Valid())
			}
		}
		// Round-tripping the decoded TaskCard preserves the closed contract value.
		remarshaled, err := json.Marshal(card)
		if err != nil {
			rt.Fatal(err)
		}
		var roundtrip TaskCard
		if err := json.Unmarshal(remarshaled, &roundtrip); err != nil {
			rt.Fatal(err)
		}
		if roundtrip.Audience != card.Audience {
			rt.Fatalf("round-trip changed %q to %q", card.Audience, roundtrip.Audience)
		}
	})
}
