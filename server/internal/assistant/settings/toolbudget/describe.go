package toolbudget

import (
	"strconv"

	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	for _, name := range Names {
		describe.Localized("title_"+name, "about_"+name, "value_"+name,
			modapi.Setting{Key: CatalogKey(name), Meta: &modapi.SettingMeta{
				Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
				Risk: assistantwire.SettingRiskMedium, Default: assistantwire.SettingDefaultID("int:" + strconv.Itoa(fallback(name))),
			}})
	}
}
