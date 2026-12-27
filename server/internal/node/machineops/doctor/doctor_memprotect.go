package doctor

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/memguard"
)

// MemoryProtectionCheckName is the stable check name for Linux systemd memory protection in `personad node doctor`.
const MemoryProtectionCheckName = "linux-memory-protection"

// CheckMemoryProtection inspects Linux systemd memory protection read-only for `personad node doctor`.
// On non-Linux systems it returns ok=false so macOS/Windows reports stay unchanged.
func CheckMemoryProtection(ctx context.Context, lang i18n.Lang) (Check, bool) {
	return checkMemoryProtectionStatus(memguard.InspectProtection(ctx), lang)
}

func checkMemoryProtectionStatus(st memguard.ProtectionStatus, lang i18n.Lang) (Check, bool) {
	if st.State() == memguard.ProtectStateNotLinux {
		return Check{}, false
	}
	c := Check{Name: MemoryProtectionCheckName, Items: []string{}}
	switch st.State() {
	case memguard.ProtectStateProtectedV2:
		c.Status = DoctorOK
		c.Detail = i18n.T(lang, "node-doctor.memory_protection_ok_v2", i18n.Args{
			"slice": st.AgentSlice(),
			"high":  orUnset(st.Limits().MemoryHigh()),
			"max":   orUnset(st.Limits().MemoryMax()),
		})
	case memguard.ProtectStateProtectedV1:
		c.Status = DoctorOK
		c.Detail = i18n.T(lang, "node-doctor.memory_protection_ok_v1", i18n.Args{
			"slice": st.AgentSlice(),
			"score": st.AgentOOMScoreAdj(),
		})
	case memguard.ProtectStateUnavailable:
		c.Status = DoctorWarn
		c.Detail = i18n.T(lang, "node-doctor.memory_protection_unavailable")
		c.Hint = i18n.T(lang, "node-doctor.memory_protection_unavailable_hint")
	case memguard.ProtectStateNoUserSystem:
		c.Status = DoctorWarn
		c.Detail = i18n.T(lang, "node-doctor.memory_protection_no_systemd", i18n.Args{
			"mode": st.CgroupMode(),
		})
		c.Hint = i18n.T(lang, "node-doctor.memory_protection_no_systemd_hint")
	default:
		c.Status = DoctorWarn
		missing := st.MissingAncestors()
		c.Items = missing
		missingText := strings.Join(missing, i18n.T(lang, "node-doctor.list_separator"))
		if missingText == "" {
			missingText = "systemd drop-ins"
		}
		if st.CgroupMode() == memguard.CgroupModeV1 {
			c.Detail = i18n.T(lang, "node-doctor.memory_protection_unprotected_v1", i18n.Args{
				"missing": missingText,
				"score":   st.AgentOOMScoreAdj(),
			})
		} else {
			c.Detail = i18n.T(lang, "node-doctor.memory_protection_unprotected_v2", i18n.Args{
				"missing": missingText,
			})
		}
		c.Hint = i18n.T(lang, "node-doctor.memory_protection_hint")
	}
	return c, true
}

func orUnset(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
