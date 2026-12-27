package doctor

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/memguard"
)

func TestCheckMemoryProtectionStatus(t *testing.T) {
	// Non-Linux returns ok=false (no check emitted).
	var zero memguard.ProtectionStatus
	_ = zero

	cases := []struct {
		name       string
		status     memguard.ProtectionStatus
		wantOK     bool
		wantStatus string
		wantSubstr string
	}{
		{
			name:   "not linux omitted",
			status: memguard.TestProtectionStatus(memguard.ProtectStateNotLinux, memguard.CgroupModeUnavailable, "", "", nil, 0),
			wantOK: false,
		},
		{
			name:       "cgroup v2 protected",
			status:     memguard.TestProtectionStatus(memguard.ProtectStateProtectedV2, memguard.CgroupModeV2, "26G", "28G", nil, 500),
			wantOK:     true,
			wantStatus: DoctorOK,
			wantSubstr: "cgroup v2",
		},
		{
			name:       "cgroup v1 protected",
			status:     memguard.TestProtectionStatus(memguard.ProtectStateProtectedV1, memguard.CgroupModeV1, "infinity", "252G", nil, 500),
			wantOK:     true,
			wantStatus: DoctorOK,
			wantSubstr: "cgroup v1",
		},
		{
			name:       "unprotected v2 names missing ancestors",
			status:     memguard.TestProtectionStatus(memguard.ProtectStateUnprotected, memguard.CgroupModeV2, "infinity", "28G", []string{"user.slice", "app.slice"}, 500),
			wantOK:     true,
			wantStatus: DoctorWarn,
			wantSubstr: "user.slice",
		},
		{
			name:       "unavailable kernel cgroup",
			status:     memguard.TestProtectionStatus(memguard.ProtectStateUnavailable, memguard.CgroupModeUnavailable, "", "", nil, 500),
			wantOK:     true,
			wantStatus: DoctorWarn,
			wantSubstr: "memory cgroup",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, ok := checkMemoryProtectionStatus(tc.status, i18n.En)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if c.Name != MemoryProtectionCheckName {
				t.Errorf("name = %q", c.Name)
			}
			if c.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q (detail=%q)", c.Status, tc.wantStatus, c.Detail)
			}
			if !strings.Contains(c.Detail, tc.wantSubstr) {
				t.Errorf("detail = %q, want substring %q", c.Detail, tc.wantSubstr)
			}
			if c.Status == DoctorWarn && c.Hint == "" {
				t.Errorf("warn check must include hint")
			}
		})
	}
}
