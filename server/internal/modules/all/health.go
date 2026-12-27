//go:build !persona_without_health && !persona_core_only

package all

import "github.com/nwverse/persona/server/internal/modapi"

// healthMetadata preserves the module.health feature flag, opt-in default, and
// catalog metadata after retiring the legacy in-process Health module
// (server/internal/modules/health). Live Health runs through the claimed
// standalone extensions/health package; Core retains permanent read-only
// history, authority, and X5-A claim migration.
type healthMetadata struct{}

func (healthMetadata) Info() modapi.Info {
	return modapi.Info{
		ID:         "health",
		API:        modapi.API,
		Origin:     modapi.OriginBuiltin,
		Default:    modapi.DefaultOff,
		Title:      "Health",
		Categories: []string{"apps"},
		Tier:       modapi.TierFeatured,
		HotReload:  true, // no code of its own: the switch only gates the claimed extension, which reads it live
		Feature:    "module.health",
		HostTarget: &modapi.HostTarget{Kind: modapi.HostTargetExtension, ID: "health"},
	}
}

func (healthMetadata) Register(modapi.Host) error { return nil }

func init() { modules = append(modules, healthMetadata{}) }
