//go:build !persona_without_external_review && !persona_core_only

package all

import "github.com/nwverse/persona/server/internal/modapi"

// External reviews module metadata: off by default via settings.ModuleOptIns; announces module.external-review when enabled.
type externalReviewMetadata struct{}

func (externalReviewMetadata) Info() modapi.Info {
	return modapi.Info{
		ID: "external-review", API: modapi.API, Origin: modapi.OriginBuiltin, Feature: "module.external-review",
		Title: "External reviews", Categories: []string{"apps"}, Tier: modapi.TierFeatured, HotReload: false,
	}
}

func (externalReviewMetadata) Register(modapi.Host) error { return nil }

func init() { modules = append(modules, externalReviewMetadata{}) }
