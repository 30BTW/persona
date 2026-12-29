package pushburst

import (
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSecretBatchIsolation(t *testing.T) {
	var l Limiter
	now := time.Unix(1000, 0)
	first := proto.Interaction{ID: "first", MachineID: "machine", SessionID: "session", TodoID: "task", Kind: proto.IxPermission, ToolName: proto.SecretRunTool, ExpiresAt: now.Add(time.Hour)}
	settle, ok := l.ReserveSecret(now, "owner", first, "P0")
	if !ok || settle == nil {
		t.Fatal("first alert blocked")
	}
	settle(true)
	for _, next := range []proto.Interaction{
		{Secret: true}, {ToolName: proto.SecretHandoffTool}, {Fields: []proto.Field{{Secret: true, Key: "sample"}}},
	} {
		next.ID, next.MachineID, next.SessionID, next.TodoID, next.Kind = "next", first.MachineID, first.SessionID, first.TodoID, first.Kind
		before := next
		if _, ok := l.ReserveSecret(now.Add(time.Second), "owner", next, "P0"); ok || !reflect.DeepEqual(before, next) {
			t.Fatal("extra alert or changed approval")
		}
	}
	for _, change := range []func(*proto.Interaction){
		func(ix *proto.Interaction) { ix.MachineID = "other" },
		func(ix *proto.Interaction) { ix.SessionID = "other" },
		func(ix *proto.Interaction) { ix.TodoID = "other" },
		func(ix *proto.Interaction) { ix.SessionID = "" },
		func(ix *proto.Interaction) { ix.ToolName = "ordinary"; ix.Fields = []proto.Field{{Key: "sample"}} },
		func(ix *proto.Interaction) { ix.ExpiresAt = now.Add(time.Second) },
		func(ix *proto.Interaction) { ix.Kind = proto.IxScreen },
	} {
		ix := first
		change(&ix)
		if _, ok := l.ReserveSecret(now, "owner", ix, "P0"); !ok {
			t.Fatalf("unrelated alert blocked: %+v", ix)
		}
	}
	if _, ok := l.ReserveSecret(now, "other", first, "P0"); !ok {
		t.Fatal("different manager blocked")
	}
	if _, ok := l.ReserveSecret(now, "owner", first, "P1"); !ok {
		t.Fatal("different urgency blocked")
	}
	again, ok := l.ReserveSecret(now.Add(SecretWindow), "owner", first, "P0")
	if !ok {
		t.Fatal("window slid on suppressed requests")
	}
	settle(false)
	if _, ok := l.ReserveSecret(now.Add(SecretWindow), "owner", first, "P0"); ok {
		t.Fatal("stale release affected new alert")
	}
	again(false)
	if _, ok := l.ReserveSecret(now.Add(SecretWindow), "owner", first, "P0"); !ok {
		t.Fatal("failed selection suppressed retry")
	}
}

func TestSecretBatchConcurrent(t *testing.T) {
	var l Limiter
	var admitted atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			ix := proto.Interaction{ID: time.Unix(int64(i), 0).String(), MachineID: "machine", SessionID: "session", Secret: true}
			if settle, ok := l.ReserveSecret(time.Unix(10, 0), "owner", ix, "P0"); ok {
				admitted.Add(1)
				settle(true)
			}
		})
	}
	wg.Wait()
	if admitted.Load() != 1 {
		t.Fatal("expected one alert for concurrent requests")
	}
}
