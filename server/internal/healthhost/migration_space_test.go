package healthhost

import (
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Keys, sort keys and values all count, and the last byte that fits still goes in.
func TestMigrationSpaceCountsWhatRecordsStore(t *testing.T) {
	const records = 1 << 14
	value := make([]byte, extension.RecordSpaceBytes/records-20)
	ops := make([]plannedMigrationOp, records)
	for i := range ops {
		ops[i].op = db.HealthMigrationSeedOp{Key: "0123456789", SortKey: []byte("0123456789"), Value: value}
	}
	if err := checkMigrationSpace(ops); err != nil {
		t.Fatalf("exactly full = %v", err)
	}
	ops[7].op.SortKey = []byte("0123456789+")
	err := checkMigrationSpace(ops)
	if !errors.Is(err, extension.ErrStorageQuota) || migrationErrorClass(err) != "storage_quota" || !strings.Contains(i18n.Localize(err, i18n.ZhHans), "中止迁移") {
		t.Fatalf("one byte over = %v", err)
	}
}
