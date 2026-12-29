package convswitch

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMigrationStartKeepsBatchAfterAdvanceWriteFailure(t *testing.T) {
	base := platformtest.NewBase(t)
	row := proto.Session{SessionID: "side", Assistant: true, MachineID: "server", Status: proto.StatusIdle}
	base.SetSessions("server", row)
	injected := errors.New("progress write failed")
	switches := batchObserver{ConversationSwitch: newStatefulSingleSwitch(), observe: func(key OperationKey) Receipt {
		base.MemStore().FailPuts(injected)
		return key.Accepted(proto.SwitchHandoff)
	}}
	component := New(chatHost{fakeHost{base}, switches})
	report, err := component.Start(t.Context(), ConversationsSwitchArgs{
		Machine: "server", TargetMachine: "box", ConversationIDs: []string{"side"},
		Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32),
	}, func(context.Context, string, string) (proto.Session, error) { return row, nil })
	base.MemStore().FailPuts(nil)
	if !errors.Is(err, injected) || report.BatchID == "" || len(report.Items) != 1 {
		t.Fatalf("start after failed progress write: %+v, %v", report, err)
	}
	state, _, err := component.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	saved := state.batch(report.BatchID)
	if saved == nil || len(saved.Items) != 1 || report.Items[0].OperationID == "" || saved.Items[0].OperationID != report.Items[0].OperationID {
		t.Fatalf("report does not identify committed operation: %+v, saved %+v", report, saved)
	}
}

func TestMigrationStartAndNativeRestoreUseProductionResolver(t *testing.T) {
	base := platformtest.NewBase(t)
	base.SetSessions("server", proto.Session{
		SessionID: "side", Assistant: true, MachineID: "server", Status: proto.StatusIdle,
	})
	switches := newStatefulSingleSwitch()
	component := New(chatHost{fakeHost: fakeHost{FakeBase: base}, switches: switches})
	var calls atomic.Int32
	resolver := func(_ context.Context, machine, id string) (proto.Session, error) {
		calls.Add(1)
		if id == "blocked" {
			return proto.Session{}, context.Canceled
		}
		return proto.Session{
			SessionID: id, Assistant: true, MachineID: machine, Status: proto.StatusIdle,
		}, nil
	}
	args := ConversationsSwitchArgs{
		Machine: "server", TargetMachine: "box", ConversationIDs: []string{"side", "blocked"},
		Launcher: proto.ExternalLauncherPrefix + strings.Repeat("a", 32),
	}
	started, err := component.Start(t.Context(), args, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if started.BatchID == "" || len(started.Items) != 2 {
		t.Fatalf("start report = %+v", started)
	}
	restored, err := component.Restore(t.Context(), started.BatchID, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if restored.RestoreOf != started.BatchID {
		t.Fatalf("restore_of = %q, want %q", restored.RestoreOf, started.BatchID)
	}
	mixedRefusal := false
	for _, item := range restored.Items {
		if item.ConversationID == "blocked" && item.Outcome == Refused {
			mixedRefusal = true
		}
	}
	if !mixedRefusal {
		t.Fatalf("restore report did not preserve the non-applied item's refusal: %+v", restored.Items)
	}
	if calls.Load() == 0 {
		t.Fatal("native restore never used the supplied production resolver")
	}
}
