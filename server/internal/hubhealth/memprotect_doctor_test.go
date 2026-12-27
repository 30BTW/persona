package hubhealth

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/memguard"
)

func TestReportDoctorMemoryProtectionStatus(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    memguard.ProtectionStatus
		wantLevel string
		wantPart  string
	}{
		{"v2 protected", memguard.TestProtectionStatus(memguard.ProtectStateProtectedV2, memguard.CgroupModeV2, "26G", "28G", nil, 500), "ok", "cgroup v2"},
		{"v1 protected", memguard.TestProtectionStatus(memguard.ProtectStateProtectedV1, memguard.CgroupModeV1, "infinity", "252G", nil, 500), "ok", "cgroup v1"},
		{"unprotected v2", memguard.TestProtectionStatus(memguard.ProtectStateUnprotected, memguard.CgroupModeV2, "infinity", "28G", []string{"user.slice"}, 500), "info", "personad hub protect"},
		{"unavailable", memguard.TestProtectionStatus(memguard.ProtectStateUnavailable, memguard.CgroupModeUnavailable, "", "", nil, 500), "info", "memory cgroup"},
		{"not linux", memguard.TestProtectionStatus(memguard.ProtectStateNotLinux, memguard.CgroupModeUnavailable, "", "", nil, 0), "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			level, detail := "", ""
			reportDoctorMemoryProtectionStatus(
				tc.status, i18n.En,
				func(_, d string) { level, detail = "ok", d },
				func(_, d string) { level, detail = "problem", d },
				func(_, d string) { level, detail = "info", d },
			)
			if level != tc.wantLevel {
				t.Fatalf("level = %q, want %q (detail=%q)", level, tc.wantLevel, detail)
			}
			if tc.wantPart != "" && !strings.Contains(detail, tc.wantPart) {
				t.Fatalf("detail = %q, want substring %q", detail, tc.wantPart)
			}
		})
	}
}
