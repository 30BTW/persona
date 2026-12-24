package models

import (
	"context"

	"github.com/nwverse/persona/server/internal/prompts"
)

// BriefingHintsSnapshot attaches the active roles' explicit briefing granularity to a direct-profile snapshot as the
// compact one-line hint. It is a no-op when the catalog cannot be read or has no canonical non-default style, so
// callers pay for the projection only on the direct return path. It keeps the assistant root package free of the
// projection (its line counts are shrink-guarded).
func BriefingHintsSnapshot(ctx context.Context, c *Component, snap prompts.Snapshot) prompts.Snapshot {
	profile, err := c.ActiveTiers(ctx) // names and briefing styles alone: no model to resolve, no computer to read
	if err != nil || profile == nil {
		return snap
	}
	snap.SetBriefingHints(*profile)
	return snap
}
