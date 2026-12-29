package watchstall

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_watch_stall_guard", modapi.Setting{Key: "assistant.watch_stall_guard", Meta: &modapi.SettingMeta{
		Title: "Watch stall guard",
		About: "on (the default): a command watch or parked external wait that runs past its maximum wait, or keeps returning the same reading past the no-change limit, wakes its supervisor with the elapsed time, bound and latest reading; if the supervisor does not act within the escalation window, the main conversation is told once. off: watches behave exactly as before (hit and repeated-failure wakes only). Per-watch max_wait_s / stall_after_s override the defaults; -1 disables one detector for that watch.",
		Value: "true or false (default true)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_watch_max_wait_minutes", modapi.Setting{Key: "assistant.watch_max_wait_minutes", Meta: &modapi.SettingMeta{
		Title: "Watch default maximum wait (minutes)",
		About: "Default outer bound for a command watch or parked wait, independent of the park until. 1-1440; nil or an invalid value uses 240 minutes; 0 disables the default maximum-wait detector (per-watch max_wait_s still applies).",
		Value: "integer minutes 0-1440 (default 240)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:240",
	}})
	describe.Setting("title_watch_stall_after_minutes", modapi.Setting{Key: "assistant.watch_stall_after_minutes", Meta: &modapi.SettingMeta{
		Title: "Watch unchanged-reading limit (minutes)",
		About: "A successful watch whose output hash stays unchanged for this long is reported as stalled before the maximum wait. 1-1440; nil or an invalid value uses 90 minutes; 0 disables the unchanged-reading detector by default (per-watch stall_after_s still applies).",
		Value: "integer minutes 0-1440 (default 90)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:90",
	}})
	describe.Setting("title_watch_stall_escalate_minutes", modapi.Setting{Key: "assistant.watch_stall_escalate_minutes", Meta: &modapi.SettingMeta{
		Title: "Watch stall supervisor escalation (minutes)",
		About: "How long the woken supervisor may leave a watch stall unhandled before the main conversation receives the escalation once. 1-120; nil or an invalid value uses 30 minutes.",
		Value: "integer minutes 1-120 (default 30)",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "int:30",
	}})
}
