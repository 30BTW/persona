package healthhost

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type combinedMigrationInspector struct {
	water     *assistantwire.WaterExtension
	readState bool
}

func (f *combinedMigrationInspector) InspectHealthMigrationTarget(context.Context) (MigrationInstallation, error) {
	return MigrationInstallation{}, nil
}

func (f *combinedMigrationInspector) WaterExtension(_ context.Context, readState bool) (*assistantwire.WaterExtension, error) {
	f.readState = readState
	return f.water, nil
}

func TestMigrationWaterStateDefaultsToInstallationInspector(t *testing.T) {
	inspector := &combinedMigrationInspector{water: &assistantwire.WaterExtension{Enabled: true}}
	service, err := NewMigrationService("manager", new(db.DB), inspector, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	state, err := service.legacyWaterState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !state.Installed || !state.Enabled || inspector.readState {
		t.Fatalf("water state=%+v readState=%v; want installed/enabled metadata without file contents", state, inspector.readState)
	}
}
