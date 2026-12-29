package rulebooks

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_rulebooks", modapi.Setting{Key: "assistant.rulebooks", Meta: &modapi.SettingMeta{
		Title: "Managed rulebooks",
		About: "[] (the default): none. A JSON list of managed rulebooks (docs/assistant/rulebooks.md), each {slug, title, " +
			"description, groups, max_lines, max_bytes, snapshot_max_bytes, scope, audience {roles, project, inject_snapshot}, " +
			"writers {roles, app_ui}, header_notice, materialize {enabled, machine_id, target_slug}}: small sets of rules " +
			"kept as type rule entries, curated by an extension granted assistant.entries.write and read by every owner " +
			"conversation with rulebook_read. Roles are main, leader or leader:<slug>; writers.app_ui lets the owner's own " +
			"edits on the extension's screen be stored as theirs. Never a file path",
		Value: "the whole JSON list, at most 16; [] turns them off",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "empty:list",
	}})
}
