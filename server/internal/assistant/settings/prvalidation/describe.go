package prvalidation

import (
	"github.com/nwverse/persona/server/internal/assistant/settings/describe"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// What persona_settings says about this package's settings, and their defaults.
func init() {
	describe.Setting("title_require_delivery_pr", modapi.Setting{Key: CatalogRequireDeliveryPRKey, Meta: &modapi.SettingMeta{
		Title: "Require a delivery PR before task acceptance",
		About: "true (the default): completion contracts that expect a delivery PR block task acceptance when no delivery PR is bound " +
			"and the task shows signs of code delivery. false: allows accepting tasks without a bound delivery PR, useful for " +
			"non-PR workflows or repositories whose code host is not tracked as a delivery PR. Applies from the next review on.",
		Value: "true or false",
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "bool:true",
	}})
	describe.Setting("title_pr_url_prefixes", modapi.Setting{Key: CatalogPRURLPrefixesKey, Meta: &modapi.SettingMeta{
		Title: "Allowed custom PR/MR URL prefixes",
		About: "Empty by default: kind \"pr\" criterion artifacts and unlinked delivery_pr values only accept standard GitHub pull request URLs. " +
			"Add one or more HTTP(S) URL prefixes (for example, [\"https://code.example.com/\"]) to accept pull or merge request URLs " +
			"from self-hosted or internal code hosts under those prefixes. Applies immediately.",
		Value: `JSON array of http:// or https:// URL prefixes (or [] to clear)`,
		Scope: assistantwire.SettingScopeAccount, Exposure: assistantwire.SettingExposureAdvanced,
		Risk: assistantwire.SettingRiskMedium, Default: "empty:list",
	}})
}
