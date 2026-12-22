package updateprogram_test

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/testhome"
)

// TestMain gives every test the run's own disposable database when PERSONA_TEST_DATABASE_URL names one, and keeps
// identity.HomeDir off the developer's real ~/.persona. Tests that need a home set PERSONA_HOME themselves.
func TestMain(m *testing.M) {
	os.Exit(testhome.Main(func() int { return dbtest.Main(m) }))
}
