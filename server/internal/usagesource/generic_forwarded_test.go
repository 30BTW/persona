package usagesource

import (
	"encoding/json"
	"testing"
)

func TestGenericForwardedMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, fields, window, wantID, wantLabel string
		wantHasSources                          bool
	}{
		{"older feed", "", "", "", "", false},
		{"legacy field type", `"account_label":42,`, "", "", "", false},
		{"display only", `"account_label":"  Writing  ",`, "", "", "Writing", false},
		{"hub snapshot", `"local":true,"account_label":"Writing",`, "", "row", "Writing", false},
		{"failed source", `"local":true,"problem":"failed",`, "", "", "", false},
		{"fallback", `"local":true,"reading_source":"rollout",`, "", "", "", false},
		{"quota protection", `"local":true,`, `"protect_percent":80,`, "", "", false},
		{"fallback balance", `"local":true,"balance":{},`, "", "", "", false},
		{"no sources field", `"local":true,`, "", "row", "", false},
		{"empty sources", `"local":true,"sources":[],`, "", "row", "", false},
		{"null sources", `"local":true,"sources":null,`, "", "row", "", false},
		{"sources", `"local":true,"sources":["Pool"],`, "", "row", "", true},
		{"blank and named sources", `"local":true,"sources":["","Pool"],`, "", "row", "", true},
		{"unnamed source", `"local":true,"sources":[""],`, "", "row", "", false},
		{"blank source", `"local":true,"sources":[" "],`, "", "row", "", false},
		{"null source", `"local":true,"sources":[null],`, "", "row", "", false},
		{"sources as text", `"local":true,"sources":"legacy",`, "", "row", "", false},
		{"sources as a number", `"local":true,"sources":123,`, "", "row", "", false},
		{"sources as objects", `"local":true,"sources":[{"name":"Pool"}],`, "", "row", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var a genericAccount
			body := `{"id":"row",` + tc.fields + `"sampled_at":"2026-01-01T00:00:00Z","windows":[{` + tc.window + `"label":"7d","used_percent":30}]}`
			if err := json.Unmarshal([]byte(body), &a); err != nil {
				t.Fatal(err)
			}
			got := a.forwarded(1)
			if tc.wantID == "" && tc.wantLabel == "" {
				if got != nil {
					t.Fatalf("unexpected metadata: %+v", got)
				}
			} else if got == nil || string(got.ID) != tc.wantID || got.AccountLabel != tc.wantLabel {
				t.Fatalf("wrong forwarded metadata: %+v", got)
			} else if got.HasSources != tc.wantHasSources {
				t.Fatalf("lost whether the row had sources: %+v", got)
			}
		})
	}
}
