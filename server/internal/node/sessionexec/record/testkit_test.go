package record

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/testkit"
)

// sampleRow is a record as a test writes it down: every stored field by the name the stored format gives it, and the
// three that only this node knows.
type sampleRow struct {
	wireRow
	paneRun              *time.Time
	contentTaintCleared  bool
	orcaBackendWorkspace bool
}

func (r sampleRow) row() row {
	v := decodeRow(r.wireRow)
	v.pane.paneRun, v.pane.orcaBackendWorkspace, v.access.contentTaintCleared = r.paneRun, r.orcaBackendWorkspace, r.contentTaintCleared
	return v
}

func sampleOf(v row) sampleRow {
	return sampleRow{wireRow: encodeRow(v), paneRun: v.pane.paneRun, orcaBackendWorkspace: v.pane.orcaBackendWorkspace, contentTaintCleared: v.access.contentTaintCleared}
}

// localFields are the fields of sampleRow that are not stored.
var localFields = []string{"paneRun", "contentTaintCleared", "orcaBackendWorkspace"}

func requireSample(t testing.TB, got, want sampleRow) {
	t.Helper()
	testkit.SameFields(t, &got.wireRow, &want.wireRow)
	if got.contentTaintCleared != want.contentTaintCleared || got.orcaBackendWorkspace != want.orcaBackendWorkspace ||
		(got.paneRun == nil) != (want.paneRun == nil) || got.paneRun != nil && !got.paneRun.Equal(*want.paneRun) {
		t.Errorf("local fields = %v %v %v, want %v %v %v", got.paneRun, got.contentTaintCleared, got.orcaBackendWorkspace,
			want.paneRun, want.contentTaintCleared, want.orcaBackendWorkspace)
	}
}

// testStore is a store that takes ids beginning with wait- for a Codex's that waits, and those with cursor- for a Cursor pane's.
func testStore(rows ...map[string]wireRow) *Store {
	waiting := func(id string) bool { return strings.HasPrefix(id, "wait-") }
	s := New(waiting, func(id string) bool { return waiting(id) || strings.HasPrefix(id, "cursor-") })
	for _, some := range rows {
		for id, w := range some {
			s.rows[id] = decodeRow(w)
		}
	}
	return s
}

// stored is session id's record as the hub would have it.
func (s *Store) stored(id string) (wireRow, bool) {
	v, ok := s.readRow(id)
	return encodeRow(v), ok
}

func savedOf(id string, w wireRow) Saved { return Saved{session: id, saved: decodeRow(w)} }

func viewOf(id string, w wireRow) View { return View{id: id, row: decodeRow(w)} }

func snapshotOf(id string, w wireRow) *Snapshot { return &Snapshot{of: id, was: decodeRow(w)} }

func rowsOf(ws map[string]wireRow) map[string]row {
	rows := map[string]row{}
	for id, w := range ws {
		rows[id] = decodeRow(w)
	}
	return rows
}

var noTime time.Time

// noGrants is the report grants of panes nobody has any for.
type noGrants struct{}

func (noGrants) Bind(string, string, string, bool, time.Duration) bool { return true }
func (noGrants) RebindPane(string, string, string)                     {}
func (noGrants) RevokePane(string)                                     {}
func (noGrants) Save()                                                 {}

// placedAt is a pane book in which holder runs in the pane and the session asked about is at pane at.
func placedAt(holder, at string) ObservePlacement {
	return func(_, _ string, _ func() time.Time, found func(string, string, time.Time)) {
		found(holder, at, time.Time{})
	}
}
