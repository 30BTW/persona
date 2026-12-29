package rolepipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// unguardedStageHost runs the stage before on instructions alone, in a session the next stage could reuse.
type unguardedStageHost struct{ *dispatchTestHost }

func (h unguardedStageHost) ResolvedLaunchFor(string, string) (assistantwire.ResolvedLaunchWire, bool) {
	prior := h.resolved
	prior.Todo, prior.ReadonlyMode = "t1", "prompt"
	return prior, true
}

// Protection was back when a stage claimed a new Agent, and is off again before that Agent starts (#46122). The replay
// follows the claim. Working the choice out again would now reuse the running session, which the claim cannot match, and
// the stage would wait forever.
func TestReplayKeepsTheNewAgentOfItsClaim(t *testing.T) {
	for _, tc := range []struct {
		name, now string
		retrySafe bool
	}{
		{"still protected", "sandbox", false},
		{"instructions again, never sent", "prompt", false},
		{"instructions again, refused by the computer", "prompt", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, now := t.Context(), time.Now().UTC()
			p := testPipeline(t, 2)
			p.State, p.Current = assistantwire.RolePipelineRunning, 1
			p.Stages[0].ReadOnly, p.Stages[1].ReadOnly, p.Stages[1].Worktree = true, true, false
			p.StageSessions = []assistantwire.RolePipelineStageSession{{
				MachineID: "box", SessionID: "s1", Agent: "claude", Launcher: "claude", Cwd: "/non-git", ReadOnly: true, At: now,
			}}
			starts := make(chan string, 4)
			manager := func(h DeliveryHost, setting string) ManagerHost {
				return unguardedStageHost{&dispatchTestHost{
					agent: "claude", session: "s1", active: true,
					resolved: assistantwire.ResolvedLaunchWire{
						Machine: "box", Workdir: "/non-git", Runtime: "claude", LegacyLauncher: "claude", Capability: "readonly", ReadonlyMode: setting,
					},
					ManagerHost: &managerHostAdapter{
						OnFn: func(context.Context) bool { return true }, LangFn: func(context.Context) string { return "en" },
						TitleFn: func(string) string { return "Test" }, NotesFn: func(string) string { return "" },
						UnknownFn: func(error) bool { return false }, LogfFn: t.Logf, DeliveryFn: func(string) DeliveryHost { return h },
						StartWorkerFn: func(_ context.Context, _ string, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, _ proto.StartIdempotencyKey) (proto.Session, error) {
							starts <- launch.ReadonlyMode
							return proto.Session{MachineID: "box", SessionID: "s2", Agent: "claude"}, nil
						},
					},
				}}
			}
			lost := &crashAfterStageClaim{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, crashed: errors.New("lost after save")}
			if err := HandoffStage(ctx, manager(lost, "sandbox"), "t1", p, 1); !errors.Is(err, lost.crashed) {
				t.Fatal(err)
			}
			claimed, _ := lost.load()
			if claimed.Delivery == nil || claimed.Delivery.Target.SessionID != "" || claimed.Delivery.Previous != "s1" {
				t.Fatalf("the stage did not claim a new Agent: %+v", claimed.Delivery)
			}
			worker := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(claimed)}, confirmed: make(chan struct{}, 1)}
			worker.call = func(method string, _, out any) error {
				if method != proto.MethodStartStatus {
					return errors.New("unexpected " + method)
				}
				*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown, RetrySafe: tc.retrySafe}
				return nil
			}
			if err := ReconcileDelivery(ctx, worker, claimed, now.Add(6*time.Minute), manager(worker, tc.now)); err != nil {
				t.Fatalf("replay: %v", err)
			}
			select {
			case setting := <-starts:
				if setting != tc.now {
					t.Errorf("the new Agent starts with readonly_mode %s, want the current %s", setting, tc.now)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the claimed Agent never started")
			}
		})
	}
}
