package recordinghost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// Without a module provided there is no layer; with one, New makes it for each host unless the switch has it off;
// providing twice panics.
func TestProvide(t *testing.T) {
	saved := port
	t.Cleanup(func() { port = saved })
	port = moduleswitch.NewPort[provider]("recordinghosttest")
	var on moduleswitch.Set
	if InBuild(on) {
		t.Fatal("in the build without a module")
	}
	if _, ok := New(on, nil, nil); ok || RoomMaterial(on) != nil {
		t.Fatal("a layer or a reader without a module")
	}
	made := 0
	material := func(recordingwire.Core) RoomMaterialReader { return nil }
	Provide("rec", func(Host, *Knobs) Layer { made++; return nil }, material)
	if RoomMaterial(on) == nil || RoomMaterial(moduleswitch.Off("rec")) != nil {
		t.Fatal("the reader does not follow the module's switch")
	}
	if _, ok := New(on, nil, nil); !ok || made != 1 || !InBuild(on) {
		t.Fatalf("made %d", made)
	}
	if _, ok := New(moduleswitch.Off("rec"), nil, nil); ok || made != 1 || InBuild(moduleswitch.Off("rec")) {
		t.Fatalf("made %d", made)
	}
	var _ func(Layer) Capture = Layer.Capture
	defer func() {
		if recover() == nil {
			t.Fatal("provided twice without a panic")
		}
	}()
	Provide("rec", func(Host, *Knobs) Layer { return nil }, material)
}
