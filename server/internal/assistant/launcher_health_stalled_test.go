//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestStalledStartKeepsTaskAndLauncherHealth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	ctx := context.Background()
	original := "agent opened but its session was not identified"
	f.failStart = fmt.Errorf("session.start: %w", &rpc.Error{Code: proto.CodeAgentStartStalled, Message: original})
	todo, err := s.createTodo(ctx, "Inspect files", "Inspect files", "conv1", "plan_stalled")
	if err != nil {
		t.Fatal(err)
	}
	task := PlanTask{Title: "Inspect files", Prompt: "Inspect files", Machine: "l4", Cwd: "/home/me/project", Launcher: "work", MachinePolicy: machineFlexible, Permission: "bypassPermissions", TodoID: todo.ID}
	p := &TaskPlan{ID: "plan_stalled", Conversation: "conv1", State: planStarted, Tasks: []PlanTask{task}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := s.savePlan(ctx, p); err != nil {
		t.Fatal(err)
	}
	s.startPlanTask(p.ID, p.Conversation, 0, task, false)
	if starts := taskStartMachines(f); len(starts) != 1 || starts[0] != "l4" {
		t.Fatalf("stalled start retried: %v", starts)
	}
	if len(f.checked) != 0 {
		t.Fatalf("stalled start checked: %v", f.checked)
	}
	if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
		t.Fatalf("stalled start counted: %+v", r)
	}
	stored, err := s.loadPlan(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := stored.Tasks[0]
	if got.Machine != task.Machine || got.Cwd != task.Cwd || got.Error != f.failStart.Error() || got.ErrorCode != proto.CodeAgentStartStalled || got.Reroute != nil {
		t.Fatalf("failed task changed: %+v", got)
	}
	if failed := todoNow(s, todo.ID); failed.DoneAt == nil || failed.StartError != f.failStart.Error() {
		t.Fatalf("failure not recorded: %+v", failed)
	}
}

func TestStalledStartReportsDoNotChangeExistingHealth(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		before := s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Err: "existing failure", Source: models.HealthSourceCheck})
		s.models().StartEnded(ctx, StartEnded{MachineID: "l4", Launcher: "work", Code: proto.CodeAgentStartStalled, Error: "stalled"})
		s.models().FollowStarts(ctx, DeviceSessions{MachineID: "l4", Sessions: []proto.Session{{SessionID: "pending", Launcher: "work", StartErrorCode: proto.CodeAgentStartStalled, StartError: "stalled"}}})
		synctest.Wait()
		if got := healthState(s, "l4", "work"); !reflect.DeepEqual(got, before) {
			t.Fatalf("stalled start changed existing health: before %+v, after %+v", before, got)
		}
		if len(f.checked) != 0 {
			t.Fatalf("stalled start checked: %v", f.checked)
		}
	})
}

func TestWorkspaceStartUnknownSaysNothingOfTheLauncher(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		before := s.models().RecordHealth(ctx, "l4", "work", models.HealthResult{Ok: true, Source: models.HealthSourceCheck})
		err := taskworkspace.Failure("operation_unknown", "start", "op-workspace", "", "/work/project")
		if !startResultUnknown(err) {
			t.Fatal("an uncertain workspace operation must not authorize a blind retry")
		}
		s.models().RecordStartFailure(ctx, "l4", "work", err)
		synctest.Wait()
		if got := healthState(s, "l4", "work"); !reflect.DeepEqual(got, before) {
			t.Fatalf("an uncertain workspace operation changed launcher health: before %+v, after %+v", before, got)
		}
		if len(f.checked) != 0 {
			t.Fatalf("an uncertain workspace operation was probed as a launcher failure: %v", f.checked)
		}
		if _, ok := s.models().LauncherHealth(ctx, "box", "work"); ok {
			t.Fatal("test setup unexpectedly created another health record")
		}
		s.models().RecordStartFailure(ctx, "box", "work", err)
		synctest.Wait()
		if r, ok := s.models().LauncherHealth(ctx, "box", "work"); ok {
			t.Fatalf("an uncertain workspace operation created a failure: %+v", r)
		}
	})
}

func TestStartFailureAndDetourShareOneProbe(t *testing.T) {
	for _, pass := range []bool{false, true} {
		for _, completed := range []bool{false, true} {
			t.Run(fmt.Sprintf("pass=%v/completed=%v", pass, completed), func(t *testing.T) {
				s, f := launcherHealthHubOn(t, newStorelessService)
				synctest.Test(t, func(t *testing.T) {
					ctx := context.Background()
					f.checks["l4/work"] = proto.LauncherCheck{OK: pass, Error: "probe failed"}
					release := make(chan struct{})
					f.onCheck = func(*fakeHub) { <-release }
					s.models().RecordStartFailure(ctx, "l4", "work", errors.New("start failed"))
					if completed {
						close(release)
						synctest.Wait()
					}
					done := make(chan bool, 1)
					go func() { _, _, moved := s.models().HealthDetour(ctx, Device{ID: "l4"}, "work"); done <- moved }()
					if !completed {
						synctest.Wait()
						s.models().HealthState().Mu.Lock()
						rc := s.models().HealthState().Recheck[models.HealthKey("l4", "work")]
						joined := rc != nil && rc.Waiters == 1
						s.models().HealthState().Mu.Unlock()
						if !joined {
							t.Fatal("detour did not join the start's reserved probe")
						}
						close(release)
					}
					moved := <-done
					synctest.Wait()
					if moved == pass {
						t.Fatalf("probe pass=%v, moved=%v", pass, moved)
					}
					if len(f.checked) != 1 {
						t.Fatalf("one failure ran %d probes: %v", len(f.checked), f.checked)
					}
					r := healthState(s, "l4", "work")
					if r.Source != models.HealthSourceCheck || (r.State == models.HealthOK) != pass {
						t.Fatalf("probe result not recorded before detour: %+v", r)
					}
				})
			})
		}
	}
}

// An older node sends only text. The new hub must retain its generic failure handling.
func TestUncodedStalledStartKeepsLegacyHealthHandling(t *testing.T) {
	s, f := launcherHealthHubOn(t, newStorelessService)
	synctest.Test(t, func(t *testing.T) {
		err := &rpc.Error{Message: "agent opened but its session was not identified"}
		if models.StartStalled(err) {
			t.Fatal("uncoded error classified by its text")
		}
		s.models().RecordStartFailure(context.Background(), "l4", "work", err)
		synctest.Wait()
		if len(f.checked) != 1 || !healthState(s, "l4", "work").Unusable() {
			t.Fatal("legacy failure handling changed")
		}
	})
}

// A start whose own wait ran out (the node's link stuck, taskStartTimeout spent) or was cancelled learned nothing of the
// launcher: no failing record, no follow-up probe, and a record already there stays as it was. A node's own timeout
// text still counts (TestLauncherHealthRoundAndDetour).
func TestStartWaitEndedSaysNothingOfTheLauncher(t *testing.T) {
	for name, err := range map[string]error{
		"deadline":         fmt.Errorf("session.start: %w", context.DeadlineExceeded),
		"canceled":         context.Canceled,
		"relayed deadline": &rpc.Error{Message: context.DeadlineExceeded.Error()},
		"relayed canceled": &rpc.Error{Message: context.Canceled.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := launcherHealthHubOn(t, newStorelessService)
			synctest.Test(t, func(t *testing.T) {
				ctx := context.Background()
				s.models().RecordStartFailure(ctx, "l4", "work", err)
				synctest.Wait()
				if r, ok := s.models().LauncherHealth(ctx, "l4", "work"); ok {
					t.Fatalf("an ended wait counted: %+v", r)
				}
				before := s.models().RecordHealth(ctx, "box", "work", models.HealthResult{Ok: true, Source: models.HealthSourceCheck})
				s.models().RecordStartFailure(ctx, "box", "work", err)
				synctest.Wait()
				if got := healthState(s, "box", "work"); !reflect.DeepEqual(got, before) {
					t.Fatalf("an ended wait changed the record: before %+v, after %+v", before, got)
				}
				if len(f.checked) != 0 {
					t.Fatalf("an ended wait was probed: %v", f.checked)
				}
			})
		})
	}
	if models.StartWaitEnded(&rpc.Error{Message: "session.start: context deadline exceeded"}) || models.StartWaitEnded(errors.New("session.start: context deadline exceeded")) {
		t.Fatal("a node's own timeout text taken for the hub's ended wait")
	}
}
