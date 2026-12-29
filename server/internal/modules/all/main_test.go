package all

import (
	"context"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

// TestMain doubles as the built-in program entry: when a manager test starts
// one of the built-in modules as a child process, this same binary is re-exec'd
// with its subcommand. It is intentionally untagged so every build tag (and a
// build without task-workspace) has exactly one entry point for the recording
// module tests that launch the built-in program.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 { // a manager in a test starts a built-in as personad does: this binary with its subcommand
		if run, ok := builtinext.LookupProgram(os.Args[1]); ok {
			if err := run(context.Background(), "test"); err != nil {
				panic(err)
			}
			return
		}
	}
	os.Exit(dbtest.Main(m))
}
