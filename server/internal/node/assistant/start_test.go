package assistant

import (
	"os/exec"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/wireids"
)

// startSteps is what a start did outside the process.
type startSteps struct{ launched, installed, opened int }

func (s *startSteps) Launched(string, *Runner)  { s.launched++ }
func (s *startSteps) Installed(*Process)        { s.installed++ }
func (s *startSteps) OpenThread(*Process) error { s.opened++; return nil }
func (s *startSteps) ThreadOpened(*Process)     { s.opened++ }

// A runner that could not start its program ran nothing: nobody is told of a process, so nothing can end one that never
// was, and the request stays without one.
func TestAStartThatRanNothingChangesNothing(t *testing.T) {
	var o Owner
	var steps startSteps
	l := NewLaunch(agentexec.ProcessStart{Agent: "claude", Cmd: exec.Command("claude")}, modelswitch.Execution{}, nil, NewRunner("c1", "", nil), &steps)
	target, err := o.Bind("", Input{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := target.Start(t.Context(), agentexec.LaunchPlan{}, agentexec.StartParams{SessionID: wireids.SessionID("c1"), Dir: t.TempDir()}, l); err == nil {
		t.Fatal("a runner without a process started one")
	}
	if steps != (startSteps{}) || target.Ref() != (Ref{}) || o.Count() != 0 {
		t.Fatalf("after a start that ran nothing: steps %+v, process %v, %d conversations", steps, target.Ref(), o.Count())
	}
}
