package logicalhistorytest

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// OfflineRead reads a machine's local session list, including offline placeholders.
type OfflineRead func(string) ([]proto.Session, map[string]bool, bool, error)

func (read OfflineRead) rows(t *testing.T, want int) []proto.Session {
	t.Helper()
	rows, _, ok, err := read("mac")
	if err != nil || !ok || len(rows) != want {
		t.Fatalf("offline read returned %d rows, want %d, ok=%t, err=%v", len(rows), want, ok, err)
	}
	return rows
}

// CheckSpaceBatch checks the query budget and cached privacy of eight offline roots.
func (read OfflineRead) CheckSpaceBatch(t *testing.T, reads func() int32, fail func()) {
	t.Helper()
	hasPrivate := func(row proto.Session) bool {
		return row.LogicalPlaceholder && row.SessionID == "a" && row.Space == "private"
	}
	start := time.Now()
	for range 2 {
		if !slices.ContainsFunc(read.rows(t, 8), hasPrivate) {
			t.Fatal("offline read omitted the private placeholder")
		}
	}
	t.Logf("two full reads: %d space queries in %v", reads(), time.Since(start))
	if n := reads(); n > 4 {
		t.Fatalf("got %d space queries, want at most one per projection and decoration", n)
	}
	fail()
	rows, _, _, err := read("mac")
	if err != nil || !slices.ContainsFunc(rows, hasPrivate) {
		t.Fatalf("a failed lookup for another root hid a cached private space: %v", err)
	}
}

// WithRecordedSpaces records every segment before the first read. That lets an
// unexpected publisher finish from cache instead of stalling the virtual clock.
func (read OfflineRead) WithRecordedSpaces(t *testing.T, roots []db.LogicalConversation, spaces map[string]string) {
	t.Helper()
	for _, root := range roots {
		for _, segment := range root.Segments {
			spaces[segment.SessionID] = ""
		}
	}
	read.rows(t, len(roots))
}
