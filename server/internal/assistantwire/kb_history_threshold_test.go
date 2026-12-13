package assistantwire

import (
	"encoding/json"
	"testing"
)

func TestHistoryVerySlowMS(t *testing.T) {
	for _, tc := range []struct {
		value string
		valid bool
	}{
		{"-1", false}, {"0", true}, {"1", true}, {"60000", true}, {"60001", false}, {"1.5", false}, {"9223372036854775807", false},
	} {
		var cfg KBHistory
		err := json.Unmarshal([]byte(`{"sources":{"example":{"very_slow_ms":`+tc.value+`}}}`), &cfg)
		if (err == nil) != tc.valid {
			t.Errorf("very_slow_ms=%s: %v", tc.value, err)
		}
	}
}
