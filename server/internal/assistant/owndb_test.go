package assistant

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/dbpools/pooltest"
	"github.com/nwverse/persona/server/internal/db"
)

// freshOnly names the tests (and so their subtests) that asked for freshDatabases.
var freshOnly sync.Map

// freshDatabases has newMigratedDatabase give t and its subtests new copies of the template, dropped when they end,
// instead of databases other tests gave back (dbtest.Copy): for a test that changes a database's structure on purpose
// (a trigger or a constraint that makes a write fail, a table it renames or drops, the move to a database of the
// manager's own), so that its database is never handed on, even when it undid the change.
func freshDatabases(t *testing.T) {
	t.Helper()
	freshOnly.Store(t.Name(), true)
	t.Cleanup(func() { freshOnly.Delete(t.Name()) })
}

// wantsFresh says whether t or a test it runs under asked for freshDatabases.
func wantsFresh(t testing.TB) bool {
	for name := t.Name(); ; {
		if _, ok := freshOnly.Load(name); ok {
			return true
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			return false
		}
		name = name[:i]
	}
}

// newMigratedDatabase returns a private migrated copy. Schema-changing tests never recycle it.
func newMigratedDatabase(t testing.TB, sets db.Sets) string {
	t.Helper()
	return pooltest.Migrated(t, sets, wantsFresh(t))
}

// managerDB is a database of the test's own with the manager's migrations, closed when the test ends.
func managerDB(t testing.TB) *db.DB {
	t.Helper()
	database, err := db.Open(t.Context(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	return database
}

func execIn(t *testing.T, url, q string) {
	t.Helper()
	c, err := pgx.Connect(context.Background(), url+"&application_name=persona-test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	if _, err := c.Exec(context.Background(), q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func countIn(t *testing.T, url, q string) int {
	t.Helper()
	c, err := pgx.Connect(context.Background(), url+"&application_name=persona-test")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(context.Background())
	var n int
	if err := c.QueryRow(context.Background(), q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}
