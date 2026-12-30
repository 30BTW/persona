package workspacetargettest

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/modapi"
)

type workspaceSpace interface {
	WorkspaceSpace(modapi.InstallationProviderStatus) (string, bool)
}

type claimedSpace struct {
	modapi.ClaimedModulePolicy
	workspaceSpace
}

// WithWorkspaceSpace uses a production space policy with a test ownership record.
func WithWorkspaceSpace(claim, spacePolicy modapi.ClaimedModulePolicy) modapi.ClaimedModulePolicy {
	return claimedSpace{claim, spacePolicy.(workspaceSpace)}
}

func RegisterTrack(t *testing.T, store *db.DB, installed *extension.Extension, slug string) connector.SpaceBinding {
	t.Helper()
	row := &installed.Record
	row.InstalledAt = time.Unix(1700000000, 0)
	row.UpdatedAt = row.InstalledAt
	installation := db.ExtensionInstallationScope(row.StorageKey(), row.InstalledAt)
	kind := installed.Manifest.TrackKinds()[0].ID
	if err := store.InsertTrack(t.Context(), db.Track{Slug: slug, Kind: kind, Template: "space", BoundExtension: row.ID, BoundInstallation: installation}); err != nil {
		t.Fatal(err)
	}
	return connector.NewSpaceBinding(slug, kind, row.ID, installation)
}
