// Package settings handles assistant settings operations and their approval previews.
//
//persona:layer application
package settings

import (
	"context"
	"iter"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Host supplies the assistant's profile transactions and launcher inventory.
type Host interface {
	labsHost
	tierHost
}

type labsHost interface {
	EnsureSettingsReadable(context.Context) error
	UpdateLabsSeen(context.Context, func([]string) ([]string, error)) ([]string, error)
	BroadcastLabsSeen(context.Context, assistantwire.LabsSeenEvent)
}

type tierHost interface {
	platform.Base
	ReadTierProfiles(context.Context) (int64, []assistantwire.ModelProfile, error)
	ListTierProfiles(context.Context) (string, []assistantwire.ModelProfile, error)
	// SaveTierProfiles edits the catalog under its write lock and records the returned history paths.
	SaveTierProfiles(context.Context, func(int64, []assistantwire.ModelProfile, time.Time) ([]string, error)) (string, error)
	CheckEditedTiers(tiers map[string]assistantwire.ModelTier, edited string, before *assistantwire.ModelTier) error
	ManagedTierLaunchers(context.Context) iter.Seq2[string, bool]
	ComputerTierLaunchers(ctx context.Context, refresh bool) []string
	TierPermissionModes(ctx context.Context, launcher string) []string
}
