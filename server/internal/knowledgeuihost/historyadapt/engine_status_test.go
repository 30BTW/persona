package historyadapt

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestEngineBridgeVisibility(t *testing.T) {
	for _, payload := range []struct {
		label, field, value string
		malformed           bool
	}{
		{"reason", "pressure_reason", `"marker_private"`, false},
		{"unknown status fields", "unknown", `{"marker_private":true}`, false},
		{"previous order", "cursor_batch_anchor", `"marker_private"`, false},
		{"connector pacing", "local_pace", `{"samples":{"marker_private":[2]}}`, true},
		{"reset counter", "backoff_reset_version", `"marker_private"`, true},
		{"user display", "last_stop", `{"text":"marker_private"}`, false},
		{"pacing day", "pace", `{"day":"marker_private"}`, true},
	} {
		t.Run(payload.label, func(t *testing.T) {
			p, h := directHistory(t, 4, "a")
			fields := map[string]json.RawMessage{payload.field: json.RawMessage(payload.value)}
			if err := saveStatus(p.dir, map[string]map[string]json.RawMessage{"source0": fields}); err != nil {
				t.Fatal(err)
			}
			prog := &smokeProgram{pairProgram: runProgram(t), forbidden: []string{"marker_private", "source0", "SECRET", "Alice Example", "name a"}}
			_, dispatch := New(h)
			err := dispatch(t.Context(), prog, nil)
			if payload.malformed {
				if !errors.Is(err, errStep) || h.pages != 0 {
					t.Fatalf("invalid status must not escape, pages=%d err=%v", h.pages, err)
				}
				return
			}
			if err != nil || h.pages != 1 {
				t.Fatalf("pages=%d err=%v", h.pages, err)
			}
			p.done(t, "a")
		})
	}
}
