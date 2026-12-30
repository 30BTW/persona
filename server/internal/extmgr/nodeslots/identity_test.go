package nodeslots_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/nodeslots"
)

func TestExtensionIdentityRevisionSurvivesPostgresTimestampPrecision(t *testing.T) {
	stamp := time.Date(2026, 11, 8, 12, 0, 0, 123456789, time.UTC)
	before := &extension.Extension{Record: extension.Record{ID: "new-name", StorageID: "old-name", UpdatedAt: stamp, InstalledAt: stamp.Add(-time.Hour)}}
	after := *before
	after.Record.UpdatedAt = stamp.Truncate(time.Microsecond)
	after.Record.InstalledAt = before.Record.InstalledAt.Truncate(time.Microsecond)
	if nodeslots.Identity(before) != nodeslots.Identity(&after) {
		t.Fatal("Postgres reload changed the node revision or installation generation")
	}
	legacy := *before
	legacy.Record.StorageID = ""
	if nodeslots.Revision(&legacy) != 0 {
		t.Fatal("same-ID legacy wire gained an identity revision")
	}
}
