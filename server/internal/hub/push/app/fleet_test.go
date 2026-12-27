package app_test

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFleetCoalescer(t *testing.T) {
	var c app.FleetCoalescer
	working := assistantwire.FleetState{Phase: "working", Working: 1, Items: []assistantwire.FleetItem{{ID: "m/a", Kind: "working"}}}
	if now, sched := c.Offer(working); now || !sched {
		t.Fatalf("first change should wait: %v %v", now, sched)
	}
	if now, sched := c.Offer(working); now || sched {
		t.Fatalf("already scheduled: %v %v", now, sched)
	}
	c.SentState(working)
	if now, sched := c.Offer(working); now || sched {
		t.Fatalf("unchanged: %v %v", now, sched)
	}
	asks := working
	asks.Phase, asks.NeedsYou = "needsYou", 1
	asks.Items = append([]assistantwire.FleetItem{{ID: "m/b", Kind: proto.IxPermission, Interaction: "ix1"}}, asks.Items...)
	if now, _ := c.Offer(asks); !now {
		t.Fatal("a new request goes out at once")
	}
	c.SentState(asks)
	less := asks
	less.Working, less.Items = 0, asks.Items[:1]
	if now, sched := c.Offer(less); now || !sched {
		t.Fatalf("no new request: %v %v", now, sched)
	}
}

func TestFleetCoalescerNeedsYouBothWays(t *testing.T) {
	var c app.FleetCoalescer
	working := assistantwire.FleetState{Phase: "working", Working: 1, Items: []assistantwire.FleetItem{{ID: "m/a", Kind: "working"}}}
	asks := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1, Working: 1,
		Items: []assistantwire.FleetItem{{ID: "m/b", Kind: proto.IxQuestion, Interaction: "ix1"}, {ID: "m/a", Kind: "working"}}}
	c.SentState(working)
	if now, _ := c.Offer(asks); !now {
		t.Fatal("a request arriving goes out at once")
	}
	c.SentState(asks)
	if now, _ := c.Offer(working); !now {
		t.Fatal("a request answered goes out at once")
	}
	c.SentState(working)
	more := working
	more.Working = 2
	if now, sched := c.Offer(more); now || !sched {
		t.Fatalf("an ordinary change waits: %v %v", now, sched)
	}
}

func TestFleetCoalescerNewCardWithFieldsOfTheSameAgent(t *testing.T) {
	var c app.FleetCoalescer
	first := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1, Items: []assistantwire.FleetItem{{ID: "m/p", Kind: proto.IxPermission, Since: 1761700000}}}
	c.SentState(first)
	second := first
	second.Items = []assistantwire.FleetItem{{ID: "m/p", Kind: proto.IxPermission, Since: 1761700042}}
	if now, sched := c.Offer(second); !now {
		t.Fatalf("a new card goes out at once: now=%v schedule=%v", now, sched)
	}
}

func TestFleetCoalescerNeedsYouCountPastTheItems(t *testing.T) {
	var c app.FleetCoalescer
	three := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 3, Items: []assistantwire.FleetItem{
		{ID: "m/a", Kind: proto.IxQuestion, Interaction: "ix1"},
		{ID: "m/b", Kind: proto.IxPermission, Interaction: "ix2"},
		{ID: "m/c", Kind: proto.IxPlan, Interaction: "ix3"},
	}}
	c.SentState(three)
	four := three
	four.NeedsYou = 4
	if now, sched := c.Offer(four); !now {
		t.Fatalf("a fourth request goes out at once: now=%v schedule=%v", now, sched)
	}
	c.SentState(four)
	if now, sched := c.Offer(three); !now {
		t.Fatalf("the fourth answered goes out at once: now=%v schedule=%v", now, sched)
	}
	c.SentState(three)
	busier := three
	busier.Working = 2
	if now, sched := c.Offer(busier); now || !sched {
		t.Fatalf("an ordinary change waits: %v %v", now, sched)
	}
}

func TestLiveActivityPayload(t *testing.T) {
	now := time.Unix(1761700000, 0)
	st := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 2, Working: 3}
	start := app.LiveActivityPayload("start", st, now)["aps"].(map[string]any)
	if start["event"] != "start" || start["attributes-type"] != "PersonaActivityAttributes" || start["timestamp"] != now.Unix() {
		t.Fatalf("start %v", start)
	}
	if start["alert"].(map[string]any)["body"] != "2 个需要你 · 3 个在工作" {
		t.Fatalf("alert %v", start["alert"])
	}
	if start["stale-date"] != now.Add(app.FleetStaleIn).Unix() || start["relevance-score"] != 1.0 {
		t.Fatalf("stale / relevance %v", start)
	}
	update := app.LiveActivityPayload("update", st, now)["aps"].(map[string]any)
	if _, ok := update["alert"]; ok {
		t.Fatal("updates do not alert: the interaction push already did")
	}
	if _, ok := update["category"]; ok {
		t.Fatal("no category on activity pushes")
	}
	end := app.LiveActivityPayload("end", st, now)["aps"].(map[string]any)
	if end["dismissal-date"] != now.Unix() {
		t.Fatalf("end %v", end)
	}
}

// The APNs content-state carries the camelCase allowBlocked marker a review/input-gated card needs; false is omitted
// so ordinary cards keep the payload byte-for-byte (#28613, docs/apple/live-activity.md).
func TestLiveActivityPayloadEncodesAllowBlocked(t *testing.T) {
	now := time.Unix(1761700000, 0)
	st := assistantwire.FleetState{Phase: "needsYou", NeedsYou: 1, Details: true, Items: []assistantwire.FleetItem{
		{ID: "m/s1", Kind: proto.IxPermission, Detail: "Bash: tone proposal", Interaction: "ix_review", InteractionCreatedAt: "2026-12-27T10:00:00Z", AllowBlocked: true},
		{ID: "m/s2", Kind: proto.IxPermission, Detail: "Bash: go test", Interaction: "ix_ok"},
	}}
	payload := app.LiveActivityPayload("update", st, now)
	state := payload["aps"].(map[string]any)["content-state"]
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	raw := string(b)
	if !bytes.Contains(b, []byte(`"allowBlocked":true`)) {
		t.Fatalf("content-state %s must encode allowBlocked true", raw)
	}
	if bytes.Contains(b, []byte(`"allowBlocked":false`)) {
		t.Fatalf("false allowBlocked must be omitted: %s", raw)
	}
	var decoded assistantwire.FleetState
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded.Items) != 2 || !decoded.Items[0].AllowBlocked || decoded.Items[1].AllowBlocked {
		t.Fatalf("decoded items = %+v", decoded.Items)
	}
}

// Hiding lock-screen details drops the interaction binding and the block marker together, as the app's tailored copy
// does; the manager's shared state is left untouched.
func TestForDeviceClearsAllowBlockedWithoutDetails(t *testing.T) {
	st := assistantwire.FleetState{Items: []assistantwire.FleetItem{{
		ID: "m/s", Kind: proto.IxPermission, Interaction: "ix", AllowBlocked: true,
	}}}
	hidden := app.ForDevice(st, app.LiveActivityPrefs{LockDetails: false}, assistantwire.FleetStats{})
	if hidden.Items[0].Interaction != "" || hidden.Items[0].AllowBlocked {
		t.Fatalf("details-off item = %+v, want no interaction and no block marker", hidden.Items[0])
	}
	shown := app.ForDevice(st, app.LiveActivityPrefs{LockDetails: true}, assistantwire.FleetStats{})
	if shown.Items[0].Interaction != "ix" || !shown.Items[0].AllowBlocked {
		t.Fatalf("details-on item = %+v, want binding and block marker kept", shown.Items[0])
	}
	if st.Items[0].Interaction != "ix" || !st.Items[0].AllowBlocked {
		t.Fatalf("manager state mutated: %+v", st.Items[0])
	}
}
