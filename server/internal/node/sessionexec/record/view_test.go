package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a reader does to an answer stays with the reader: a runtime send, and a switch that is undone with what the reader's
// View gave, leave the policy and the limits of the record as they are.
func TestAReadersChangesDoNotReachTheStore(t *testing.T) {
	was := func() wireRow { // each time of its own, so that a change of the store's cannot pass for what is wanted
		return wireRow{Launcher: "cl", Cwd: "/w", Model: "m", MCPPolicy: &recordwire.MCPPolicy{Mode: "allowlist", Servers: []string{"own"}},
			BoundaryConstraints: &proto.BoundaryConstraints{NoOutwardSend: true, WritableRoots: []string{"/w"}}}
	}
	for name, write := range map[string]func(s *Store, read View){
		"a runtime send": func(s *Store, _ View) {
			s.RememberRuntimeSend("s", recordwire.RuntimeSend{Launcher: "cl", Cwd: "/other", Known: true}, modelhttp.Source{}, nil, nil)
		},
		"an undone switch": func(s *Store, read View) { s.UndoLaunchSwitch("s", read.LaunchRestore(), true, "") },
	} {
		s := testStore(map[string]wireRow{"s": was()})
		read, _ := s.Get("s")
		read.MCPPolicy().Mode, read.MCPPolicy().Servers[0] = "inherit", "theirs"
		read.BoundaryConstraints().NoOutwardSend, read.BoundaryConstraints().WritableRoots[0] = false, "/"
		saves := 0
		s.Connect(func(string, Saved) { saves++ }, nil)
		write(s, read)
		got, _ := s.stored("s")
		want := was()
		if saves != 1 || !reflect.DeepEqual(got.MCPPolicy, want.MCPPolicy) || !reflect.DeepEqual(got.BoundaryConstraints, want.BoundaryConstraints) {
			t.Errorf("%s: %d saves, policy %+v, limits %+v", name, saves, got.MCPPolicy, got.BoundaryConstraints)
		}
	}
}

// A runtime send changes what a send establishes, on the record as it is then: what was written since the sender read it
// stays.
func TestARuntimeSendKeepsWhatWasWrittenSinceItsRead(t *testing.T) {
	s := testStore(map[string]wireRow{"s": {Launcher: "cl", Cwd: "/w", Model: "m", ModelEffort: "low", StartedAt: time.Unix(1, 0)}})
	if _, known := s.Get("s"); !known {
		t.Fatal("no record")
	}
	s.SaveModes("s", "", proto.ModePlan, "high", "", true, true)
	got, mismatch := s.RememberRuntimeSend("s", recordwire.RuntimeSend{Launcher: "cl", Cwd: "/w", Known: true, Main: true}, modelhttp.Source{Role: "main"}, nil, nil)
	now, _ := s.stored("s")
	if mismatch || now.AppMode != proto.ModePlan || now.ModelEffort != "high" || !now.IsMain || !now.RuntimeAssistant || now.ModelSource.Role != "main" {
		t.Errorf("mismatch %v, recorded %+v", mismatch, now)
	}
	if got.AppMode() != proto.ModePlan || !got.IsMain() {
		t.Errorf("the send goes on with mode %q, main %v", got.AppMode(), got.IsMain())
	}
}
