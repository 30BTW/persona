package builtinext

import (
	"io/fs"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// presentRuns gives each run its own module id: the registry and the seam list are process-wide (-count=N).
var presentRuns atomic.Int64

// Presence records one seam for the module, however often it is registered, and the seam follows the switch. It hands
// back the definitions the module registered first.
func TestBuiltinProgramModulePresentRecordsSwitchSeam(t *testing.T) {
	module := "builtinext-test-present-" + strconv.FormatInt(presentRuns.Add(1), 10)
	t.Cleanup(func() {
		builtinProgramModuleMu.Lock()
		delete(builtinProgramModulePresent, module)
		builtinProgramModuleMu.Unlock()
	})
	seamsOf := func() []moduleswitch.Seam {
		var out []moduleswitch.Seam
		for _, s := range moduleswitch.Seams() {
			if s.Module == module && s.Port == "builtinext.RegisterBuiltinProgramModulePresent" {
				out = append(out, s)
			}
		}
		return out
	}
	if programs, present := BuiltinProgramModulePresent(module); present || programs != nil || len(seamsOf()) != 0 {
		t.Fatal("a module that registered nothing is present or has a seam")
	}
	RegisterBuiltinProgramModulePresent(module, fstest.MapFS{"example/manifest.json": {Data: []byte("first")}})
	RegisterBuiltinProgramModulePresent(module, fstest.MapFS{})
	seams := seamsOf()
	if len(seams) != 1 {
		t.Fatalf("seams after two registrations = %d, want 1", len(seams))
	}
	programs, present := BuiltinProgramModulePresent(module)
	if !present {
		t.Fatal("the registered module is not present")
	}
	if raw, err := fs.ReadFile(programs, "example/manifest.json"); err != nil || string(raw) != "first" {
		t.Fatalf("the module's definitions: %q, %v", raw, err)
	}
	if !seams[0].Present(moduleswitch.Set{}) || !seams[0].Present(moduleswitch.Off("other")) {
		t.Fatal("the seam hands out nothing with the module on")
	}
	if seams[0].Present(moduleswitch.Off(module)) {
		t.Fatal("the seam still hands out the module's programs with it switched off")
	}
}
