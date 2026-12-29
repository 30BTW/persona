package integration_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
)

// The API shows a group's defaults, refuses a value out of range or of another type, saves the rest and keeps it when a
// later request changes something else.
func TestIdleAndKeepaliveSettingsThroughTheAPI(t *testing.T) {
	for _, tc := range []struct {
		name          string
		unset, saved  map[string]any
		edit          string
		refusedBodies []string
	}{
		{"Antigravity idle compaction",
			map[string]any{"agy_idle_auto_compact": true, "agy_idle_auto_compact_minutes": 10.0, "agy_idle_auto_compact_tokens": 200000.0},
			map[string]any{"agy_idle_auto_compact": false, "agy_idle_auto_compact_minutes": 15.0, "agy_idle_auto_compact_tokens": 250000.0},
			`{"agy_idle_auto_compact":false,"agy_idle_auto_compact_minutes":15,"agy_idle_auto_compact_tokens":250000}`,
			[]string{`{"agy_idle_auto_compact":"false"}`, `{"agy_idle_auto_compact_minutes":0}`, `{"agy_idle_auto_compact_minutes":1441}`,
				`{"agy_idle_auto_compact_tokens":9999}`, `{"agy_idle_auto_compact_tokens":10000001}`}},
		{"cache keepalive",
			map[string]any{"cache_keepalive": false, "cache_keepalive_minutes": 55.0, "cache_keepalive_max": 24.0},
			map[string]any{"cache_keepalive": false, "cache_keepalive_minutes": 30.0, "cache_keepalive_max": 12.0},
			`{"cache_keepalive":false,"cache_keepalive_minutes":30,"cache_keepalive_max":12}`,
			[]string{`{"cache_keepalive_minutes":0}`, `{"cache_keepalive_minutes":56}`, `{"cache_keepalive_max":0}`, `{"cache_keepalive_max":145}`,
				`{"cache_keepalive":"false"}`, `{"cache_keepalive_minutes":1.5}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := newBatchService(t, newBatchTestHub("en", false), &platformtest.MemStore{})
			call := func(method, body string, want int) map[string]any {
				t.Helper()
				response := assistantHTTPRequest(t, service, method, "/api/v1/assistant", "assistant", "full", body)
				if response.Code != want {
					t.Fatalf("%s %s: %d %s, want %d", method, body, response.Code, response.Body, want)
				}
				return members(t, response.Body.Bytes())
			}
			check := func(step string, got, want map[string]any) {
				t.Helper()
				for key, value := range want {
					if !reflect.DeepEqual(got[key], value) {
						t.Errorf("%s: %s = %v, want %v", step, key, got[key], value)
					}
				}
			}
			for _, body := range tc.refusedBodies {
				call(http.MethodPut, body, http.StatusBadRequest)
			}
			check("unset", call(http.MethodGet, "", http.StatusOK), tc.unset)
			check("saved", call(http.MethodPut, tc.edit, http.StatusOK), tc.saved)
			call(http.MethodPut, `{"notes":"another setting"}`, http.StatusOK)
			check("after another edit", call(http.MethodGet, "", http.StatusOK), tc.saved)
		})
	}
}
