package node

import (
	"context"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Black-box PrepareLocalUsage tests live in ./usagezst/usageintegration; this file keeps tests that need unexported node hooks.
func TestLocalUsageOpencodeUnavailable(t *testing.T) {
	for _, name := range []string{"missing sqlite3", "unreadable database"} {
		t.Run(name, func(t *testing.T) {
			home := zsttest.LocalUsageHome(t)
			db := filepath.Join(home, "opencode.db")
			t.Setenv("PERSONA_OPENCODE_DB", db)
			zsttest.WriteLocalUsageFile(t, db, "invalid database contents")
			if name == "missing sqlite3" {
				lookups := installMissingSQLite(t)
				defer func() {
					if lookups.Load() == 0 {
						t.Error("the SQLite reader did not check for sqlite3")
					}
				}()
			} else if _, err := exec.LookPath("sqlite3"); err != nil {
				t.Skip("no sqlite3:", err)
			}
			now := time.Now()
			if got, err := testReadLocalUsage(t.Context(), now.Add(-time.Hour), now, nil); err != nil || len(got) != 0 {
				t.Fatalf("unavailable OpenCode returned %d steps and error %v", len(got), err)
			}
		})
	}
}

func testReadLocalUsage(ctx context.Context, start, end time.Time, tracks []string) ([]tokenuse.Record, error) {
	_, scan, err := PrepareLocalUsage(tracks)
	if err != nil {
		return nil, err
	}
	return scan(ctx, start, end)
}
