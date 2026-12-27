package modruntime

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/kb"
)

// SavedData asks the owners of the recordings and the Health records whether they hold any, for the modules that
// became opt-in (modapi.OptInUpgradePreserveModules). kbDir is the knowledge base's directory, which nothing has
// opened yet. A store without a database holds none.
func SavedData(store any, kbDir string) settings.ModuleUsed {
	return func(ctx context.Context, module string) (bool, error) {
		switch module {
		case "recording":
			if has, err := kb.HasRecordings(kbDir); has || err != nil {
				return has, err
			}
			if rows, ok := store.(interface {
				HasSpaceRecordings(context.Context) (bool, error)
			}); ok {
				return rows.HasSpaceRecordings(ctx)
			}
		case healthhost.ModuleID:
			if rows, ok := store.(interface {
				HasHealthRecords(context.Context) (bool, error)
			}); ok {
				return rows.HasHealthRecords(ctx)
			}
		}
		return false, nil
	}
}
