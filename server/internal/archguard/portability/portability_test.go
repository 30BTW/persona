package portability

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// serverModule is the server module path; a standalone extension must not depend on any private server package.
const serverModule = "github.com/nwverse/persona/server/"

// TestStandardExtensionsArePortable checks every nested Go module under
// server/extensions: its full test dependency graph stays inside the module
// and the module's own tests compile and pass offline. The package runs in its
// own test binary, so the long nested-module runs keep the archguard package's
// timeout and scheduling separate.
func TestStandardExtensionsArePortable(t *testing.T) {
	t.Parallel()
	mods, err := filepath.Glob(filepath.Join("..", "..", "..", "extensions", "*", "go.mod"))
	if err != nil || len(mods) == 0 {
		t.Fatalf("find standalone standard extensions: %v, %v", mods, err)
	}
	for _, mod := range mods {
		dir := filepath.Dir(mod)
		t.Run(filepath.Base(dir), func(t *testing.T) {
			t.Parallel()
			run := func(args ...string) string {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), "go", args...)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
				}
				return string(out)
			}
			deps := run("list", "-mod=readonly", "-deps", "-test", "./...")
			if strings.Contains(deps, serverModule+"internal/") {
				t.Fatal("standalone extension depends on a private server package")
			}
			run("test", "-mod=readonly", "-count=1", "./...")
		})
	}
}
