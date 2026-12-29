package livefeaturestest

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestPhoneToolsReadyReportOptIn(t *testing.T) {
	for _, tc := range []struct {
		wire    string
		enabled bool
	}{
		{`{}`, false},
		{`{"phone_tools_ready":true}`, true},
	} {
		var r extwire.Report
		if err := json.Unmarshal([]byte(tc.wire), &r); err != nil || r.PhoneToolsReady != tc.enabled {
			t.Fatalf("report %s: enabled = %v, err = %v", tc.wire, r.PhoneToolsReady, err)
		}
		raw, err := json.Marshal(r)
		var fields map[string]any
		if err != nil || json.Unmarshal(raw, &fields) != nil || (fields["phone_tools_ready"] == true) != tc.enabled {
			t.Fatalf("encoded report = %s (%v)", raw, err)
		}
	}
}
