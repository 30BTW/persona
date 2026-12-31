package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestOptionalDepth(t *testing.T) {
	for _, tc := range []struct {
		input, edit string
		present     bool
	}{
		{`{}`, "", false}, {`{"depth":null}`, "", true}, {`{"depth":""}`, "", true},
		{`{"depth":"quick"}`, "quick", true}, {`{"depth":"deep"}`, "deep", true},
	} {
		var fields TodoUpdateFields
		if err := json.Unmarshal([]byte(tc.input), &fields); err != nil {
			t.Fatal(err)
		}
		got := fields.Depth.Edit()
		if (got != nil) != tc.present || got != nil && *got != tc.edit {
			t.Errorf("wrong edit for %s", tc.input)
		}
		data, err := json.Marshal(struct {
			Depth OptionalDepth `json:"depth,omitzero"`
		}{fields.Depth})
		if err != nil || string(data) != tc.input {
			t.Errorf("round trip %s: %s, %v", tc.input, data, err)
		}
	}
	for _, input := range []string{`{"depth":"other"}`, `{"depth":true}`, `{"depth":123}`} {
		var fields TodoUpdateFields
		if json.Unmarshal([]byte(input), &fields) == nil {
			t.Errorf("accepted %s", input)
		}
	}
}
