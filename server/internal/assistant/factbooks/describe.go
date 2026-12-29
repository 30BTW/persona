package factbooks

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_factbooks", modapi.Setting{Key: "assistant.factbooks", Meta: &modapi.SettingMeta{
		Title: "Managed factbooks",
		About: "[] (the default): none. A JSON list of managed factbooks (docs/assistant/factbooks.md), each {slug, title, " +
			"description, scope {executor, machine, project, personal}, extension_self_write, allowed_extensions}: named " +
			"ledger scopes of type fact entries carrying a structured fact part {book, slot, kind, value, qual, vt {f,t,p,b}, " +
			"ch, fp, schema} and the tag factbook:<slug>. An extension granted assistant.entries.write may mirror and withdraw " +
			"a book's facts only when extension_self_write is true and, when allowed_extensions is set, its extension id is " +
			"listed; the hub stamps by with the authenticated extension id and trust agent. The hub stores the mirror only; " +
			"it interprets no fact semantics. Never a file path",
		Value: "the whole JSON list, at most 16; [] turns them off",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskHigh, Default: "empty:list",
	}})
}
