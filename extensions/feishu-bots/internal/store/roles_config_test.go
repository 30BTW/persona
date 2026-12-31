package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMeetingRoleConfigValidationAndBackwardCompatibility(t *testing.T) {
	var zero MeetingConfig
	if err := zero.Validate(); err != nil {
		t.Fatalf("zero meeting config must remain valid: %v", err)
	}
	raw, err := json.Marshal(zero)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "roles") || strings.Contains(string(raw), "egress_interval_ms") {
		t.Fatalf("zero config changed JSON shape: %s", raw)
	}

	valid := MeetingConfig{
		EgressIntervalMs: 250,
		Roles: []MeetingRoleConfig{
			{
				ID: "Minutes", DisplayName: "Minutes", SignaturePrefix: "[Minutes] ",
				EventTypes: []string{"caption", "MESSAGE", "*"}, WakeKeywords: []string{"minutes", " "},
				Priority: 2, MinIntervalMs: 1000, QueueSize: 64,
			},
			{ID: "reviewer", EventTypes: []string{"message"}},
		},
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid roles rejected: %v", err)
	}
	if valid.Roles[0].ID != "minutes" {
		t.Fatalf("role id not normalized: %q", valid.Roles[0].ID)
	}
	if len(valid.Roles[0].WakeKeywords) != 1 || valid.Roles[0].WakeKeywords[0] != "minutes" {
		t.Fatalf("wake keywords not cleaned: %+v", valid.Roles[0].WakeKeywords)
	}

	invalid := []struct {
		name string
		cfg  MeetingConfig
		want string
	}{
		{"duplicate id", MeetingConfig{Roles: []MeetingRoleConfig{{ID: "minutes"}, {ID: "minutes"}}}, "duplicate"},
		{"invalid id", MeetingConfig{Roles: []MeetingRoleConfig{{ID: "bad id!"}}}, "invalid meeting role id"},
		{"priority range", MeetingConfig{Roles: []MeetingRoleConfig{{ID: "minutes", Priority: 4}}}, "priority"},
		{"interval range", MeetingConfig{Roles: []MeetingRoleConfig{{ID: "minutes", MinIntervalMs: MaxMeetingRoleIntervalMs + 1}}}, "min_interval_ms"},
		{"queue range", MeetingConfig{Roles: []MeetingRoleConfig{{ID: "minutes", QueueSize: MaxMeetingRoleQueueSize + 1}}}, "queue_size"},
		{"event type", MeetingConfig{Roles: []MeetingRoleConfig{{ID: "minutes", EventTypes: []string{"ended"}}}}, "event type"},
		{"egress interval", MeetingConfig{EgressIntervalMs: MaxMeetingEgressIntervalMs + 1}, "egress_interval_ms"},
		{"too many roles", MeetingConfig{Roles: func() []MeetingRoleConfig {
			out := make([]MeetingRoleConfig, MaxMeetingRoles+1)
			for i := range out {
				out[i] = MeetingRoleConfig{ID: string(rune('a' + i))}
			}
			return out
		}()}, "exceeds"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate() err=%v, want substring %q", err, tc.want)
			}
		})
	}
}
