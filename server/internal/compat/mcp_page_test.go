package compat

import "testing"

func TestMCPRequiresWholeJSONPage(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"health_devices_query", true},
		{"health_tell_list", true},
		{"health_workout_receipt", true},
		{"owner_messages", true},
		{"phone_health_samples", true},
		{"phone_photos_recent", true},
		{"repositories_list", true},
		{"task_list", true},
		{"kb_search", false},
		{"persona_settings", false},
		{"health_tell_receive", false},
		{"health_workout_report", false},
		{"phone_health_types", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MCPRequiresWholeJSONPage(tc.name); got != tc.want {
				t.Fatalf("MCPRequiresWholeJSONPage(%q) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
