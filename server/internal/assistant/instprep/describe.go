package instprep

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_extension_instructions_mode", modapi.Setting{Key: ModeKey, Meta: &modapi.SettingMeta{
		Title: i18n.T(i18n.Default, "assistant-settings_tool.title_extension_instructions_mode"),
		About: "inline (the default): keep every extension's instructions inline in CLAUDE.md and AGENTS.md, byte-for-byte unchanged. " +
			"indexed (opt-in): keep extension blocks up to 512 UTF-8 bytes inline, materialize larger blocks to 1-hop managed skill reference files " +
			"(.claude/skills/persona-ext-guides/references/ and .agents/skills/persona-ext-guides/references/), and leave compact index lines in CLAUDE.md and AGENTS.md. " +
			"Older nodes and write/conflict errors fall back automatically to full inline instructions; switching back to inline removes the managed reference directory",
		Value: `"inline" (default) or "indexed"`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureExperimental,
		Risk: assistantwire.SettingRiskMedium, Default: "choice:inline",
	}})
}
