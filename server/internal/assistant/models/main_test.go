package models

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/testhome"
)

// The tests that need Postgres (the key rotation's) run on a database of their own (dbtest, #583); without
// PERSONA_TEST_DATABASE_URL they skip. Run with a throw-away HOME (testhome), as the root package's tests are: nothing
// here may write the default ~/.persona.
func TestMain(m *testing.M) {
	os.Exit(testhome.Main(func() int { return dbtest.Main(m) }))
}
