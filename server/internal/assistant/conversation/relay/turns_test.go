package relay

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestTurnsSeparateIdleCallbacks(t *testing.T) {
	now := time.Unix(120, 0)
	idle := []proto.Session{{SessionID: "a", Status: proto.StatusDone}}
	for _, tc := range []struct {
		name string
		busy proto.Session
	}{
		{"working", proto.Session{SessionID: "a", Status: proto.StatusWorking}},
		{"starting", proto.Session{SessionID: "a", Status: proto.StatusIdle, Starting: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d turns
			d.settling("a", now, time.Second)
			d.begin("a")
			d.observe(idle, now)
			if d.end("a", true, now, time.Second) {
				t.Fatal("stale idle completed a new turn")
			}
			d.observe(idle, now)
			d.observe([]proto.Session{{SessionID: "other", Status: proto.StatusWorking}}, now)
			if got := d.remaining("a", now.Add(100*time.Millisecond)); got != 900*time.Millisecond {
				t.Fatalf("another idle callback changed the remaining wait to %s", got)
			}
			d.observe([]proto.Session{tc.busy}, now)
			d.observe(idle, now)
			if len(d.bySession) != 0 || d.remaining("a", now) != 0 {
				t.Fatal("a real turn should release without a timer")
			}
		})
	}
}

func TestTurnsFastCompletionAndDroppedStarts(t *testing.T) {
	now := time.Unix(120, 0)
	var d turns
	d.settling("a", now, time.Second)
	d.begin("a")
	d.observe([]proto.Session{{SessionID: "a", Status: proto.StatusWorking}}, now)
	d.observe([]proto.Session{{SessionID: "a", Status: proto.StatusDone}}, now)
	if !d.end("a", true, now, time.Second) || len(d.bySession) != 0 {
		t.Fatal("missed a fast turn that completed during the RPC")
	}
	d.settling("a", now, time.Second)
	d.begin("a")
	d.end("a", false, now, time.Second)
	if len(d.bySession) != 0 {
		t.Fatal("an unsent or retired head blocked the queue")
	}
	d.settling("a", now, time.Second)
	d.begin("a")
	d.end("a", true, now, time.Second)
	d.observe(nil, now.Add(time.Second))
	if len(d.bySession) != 0 || d.remaining("a", now.Add(time.Second)) != 0 {
		t.Fatal("a dropped working update stranded the next input")
	}
}

func TestTurnsBacklogHasNoSettlementCallback(t *testing.T) {
	var d turns
	now := time.Unix(120, 0)
	for i := 0; i < 3; i++ {
		d.begin("a")
		d.end("a", true, now, time.Second)
		if d.remaining("a", now) != 0 {
			t.Fatal("a normal idle backlog must drain on the next list")
		}
	}
	d.settling("a", now, time.Second)
	d.observe(nil, now.Add(time.Second))
	if len(d.settled) != 0 {
		t.Fatal("orphaned turn state was retained")
	}
}
