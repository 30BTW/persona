package integration

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain gives the tests the run's own database when PERSONA_TEST_DATABASE_URL names one; without it those that need
// one skip.
func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }
