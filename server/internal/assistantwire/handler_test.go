package assistantwire

import "testing"

func TestHandoffApproverScopeAndValidDevice(t *testing.T) {
	cases := []struct {
		name          string
		approver      *HandoffApprover
		wantHandoff   bool
		wantSecretEnv bool
	}{
		{"nil", nil, false, false},
		{"empty device", &HandoffApprover{}, false, false},
		{"legacy unscoped device", &HandoffApprover{DeviceID: "dev_abc"}, true, true},
		{"scoped handoff only", &HandoffApprover{DeviceID: "dev_abc", Scoped: true, SecretHandoff: true}, true, false},
		{"scoped env only", &HandoffApprover{DeviceID: "dev_abc", Scoped: true, SecretRunEnv: true}, false, true},
		{"scoped both", &HandoffApprover{DeviceID: "dev_abc", Scoped: true, SecretHandoff: true, SecretRunEnv: true}, true, true},
		{"scoped neither", &HandoffApprover{DeviceID: "dev_abc", Scoped: true}, false, false},
		{"synthetic pair prefix", &HandoffApprover{DeviceID: "pair_deadbeef"}, false, false},
		{"synthetic peerpair prefix", &HandoffApprover{DeviceID: "peerpair_deadbeef"}, false, false},
		{"synthetic extension prefix", &HandoffApprover{DeviceID: "extension:helper"}, false, false},
		{"synthetic view prefix", &HandoffApprover{DeviceID: "view_deadbeef"}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.approver.AllowsHandoff(); got != tc.wantHandoff {
				t.Fatalf("AllowsHandoff() = %v, want %v", got, tc.wantHandoff)
			}
			if got := tc.approver.AllowsSecretRunEnv(); got != tc.wantSecretEnv {
				t.Fatalf("AllowsSecretRunEnv() = %v, want %v", got, tc.wantSecretEnv)
			}
		})
	}
}
