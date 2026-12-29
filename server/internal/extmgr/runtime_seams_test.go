package extmgr

import (
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// notingRuntime is a module runtime that withholds one extension and notes what the manager told it.
type notingRuntime struct {
	RuntimeSeams
	withheld string
	changed  []string
}

var errWithheldForTest = errors.New("not now")

func (r *notingRuntime) Withheld(id string) error {
	if id == r.withheld {
		return errWithheldForTest
	}
	return nil
}
func (r *notingRuntime) PackageChanged(id string)                 { r.changed = append(r.changed, id) }
func (r *notingRuntime) BindRun(string, *host.Spec)               {}
func (r *notingRuntime) RevokeRun(string, uint64)                 {}
func (r *notingRuntime) Start() (admission func() (func(), bool)) { return nil }
func (r *notingRuntime) Close()                                   {}

// A built-in its module withholds stays off, says why, and gives its slot to no package; the owner's switch is kept.
func TestAWithheldBuiltinStaysOff(t *testing.T) {
	standards := builtinext.StandardExtensions(moduleswitch.Set{})
	i := slices.IndexFunc(standards, func(d builtinext.StandardExtension) bool { return d.EnabledByDefault && !d.DisableBuiltinHandoff })
	if i < 0 {
		t.Skip("this build has no standard built-in")
	}
	id := standards[i].Subcommand
	for _, runtime := range []*notingRuntime{{withheld: id}, {}, nil} {
		h := newTestManagerWithModules(t, moduleswitch.Set{})
		if runtime != nil {
			h.opts.Runtime = runtime
		}
		withheld := runtime != nil && runtime.withheld != ""
		reg := extension.NewRegistry(t.TempDir(), nil, nil, 0)
		if err := h.addStandardBuiltin(reg, standards[i]); err != nil {
			t.Fatal(err)
		}
		if p := reg.Get(id); p == nil || p.Record.Enabled == withheld || reg.CanHandoffBuiltin(id) == withheld {
			t.Errorf("withheld %v: %+v, hand-off %v", withheld, p, reg.CanHandoffBuiltin(id))
		}
		if err := reg.CheckEnable(t.Context(), id, true); errors.Is(err, errWithheldForTest) != withheld {
			t.Errorf("withheld %v: switching it on answers %v", withheld, err)
		}
	}
}

// The module hears of every extension as it is loaded and each time it is applied; one it withholds does not run,
// whatever its row says.
func TestTheRuntimeHearsOfEveryPackage(t *testing.T) {
	h, _ := extensionTestHub(t)
	runtime := &notingRuntime{withheld: "held"}
	h.opts.Runtime = runtime
	startTestExtensions(t, h, ExtensionConfig{ID: "held", Name: "Held", Kind: "voice", Socket: "/nonexistent/held.sock"},
		ExtensionConfig{ID: "free", Name: "Free", Kind: "voice", Socket: "/nonexistent/free.sock"})
	loaded := runtime.changed
	for _, id := range []string{"held", "free"} {
		if !slices.Contains(loaded, id) {
			t.Errorf("%s was loaded and the runtime was not told: %v", id, loaded)
		}
		runtime.changed = nil
		h.extensions.apply(t.Context(), id)
		if !slices.Equal(runtime.changed, []string{id}) {
			t.Errorf("applying %s told %v", id, runtime.changed)
		}
		hp := h.extensions.get(id)
		if runs := hp != nil && hp.proc != nil; runs != (id == "free") {
			t.Errorf("%s runs %v", id, runs)
		}
		if p := h.extensions.reg.Get(id); p == nil || !p.Record.Enabled {
			t.Errorf("%s: the owner's switch was changed: %+v", id, p)
		}
	}
}
