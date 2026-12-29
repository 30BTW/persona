package db

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInteractionMetadataHistory(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Unix(1000, 0).UTC()
	ix := proto.Interaction{ID: "card", MachineID: "machine", SessionID: "session", Kind: proto.IxPermission, CreatedAt: now, TodoID: "task",
		Summary: "private-sentinel", ToolInput: json.RawMessage(`{"input":"private-sentinel"}`), Fields: []proto.Field{{Key: "private-sentinel", Secret: true}}}
	if _, err := d.pool.Exec(ctx, `INSERT INTO `+todosTable+`(id,title,direction_id) VALUES ('task','private-sentinel','direction')`); err != nil {
		t.Fatal(err)
	}
	if err := d.InsertInteraction(ctx, ix); err != nil {
		t.Fatal(err)
	}
	key := (assistantwire.Notification{Interaction: &ix}).CardOccurrence()
	a := assistantwire.CardAttempt{At: now, Channel: "hub", Status: "queued"}
	if err := d.AppendInteractionAttempt(ctx, key, a); err != nil {
		t.Fatal(err)
	}
	a.Channel, a.Status = "outbox", "dispatched"
	if err := d.AppendInteractionAttempt(ctx, key, a); err != nil {
		t.Fatal(err)
	}
	a.Channel, a.Status = "apns", "accepted"
	if err := d.AppendCardDelivery(ctx, "owner", key, a); err != nil {
		t.Fatal(err)
	}
	if err := d.AppendCardDelivery(ctx, "other", key, a); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishInteraction(ctx, ix.ID, "resolved", &proto.Resolution{Values: map[string]string{"field": "private-sentinel"}}); err != nil {
		t.Fatal(err)
	}
	ix.CreatedAt = time.Unix(1000, 1).UTC()
	if err := d.InsertInteraction(ctx, ix); err != nil {
		t.Fatal(err)
	}
	newest, err := d.InteractionMetadata(ctx, ix.ID, 1)
	if err != nil || len(newest.Interactions) != 1 || !newest.Interactions[0].CreatedAt.Equal(ix.CreatedAt) {
		t.Fatalf("limit returned the wrong nanosecond: %+v %v", newest, err)
	}
	page, err := d.InteractionMetadata(ctx, ix.ID, 10)
	if err != nil || len(page.Interactions) != 2 {
		t.Fatalf("metadata: %+v %v", page, err)
	}
	if err := d.AddCardDeliveries(ctx, "owner", page.Interactions); err != nil {
		t.Fatal(err)
	}
	current, old := page.Interactions[0], page.Interactions[1]
	if !current.CreatedAt.Equal(ix.CreatedAt) || current.Status != "pending" || len(current.Attempts) != 0 || old.Status != "resolved" || old.ResolvedAt == nil || old.DirectionID != "direction" || old.TodoID != "task" || !old.CreatedAt.Equal(now) || len(old.Attempts) != 3 || old.Attempts[0].Status != "queued" || old.Attempts[2].Status != "accepted" {
		t.Fatalf("incorrect occurrence: %+v", page)
	}
	raw, err := json.Marshal(page)
	if err != nil || strings.Contains(string(raw), "private-sentinel") {
		t.Fatal("metadata included private data")
	}
}

func TestInteractionMetadataUnknownPredecessor(t *testing.T) {
	d, ctx := open(t), t.Context()
	ix := proto.Interaction{ID: "reused", MachineID: "machine", Kind: "future_kind", CreatedAt: time.Unix(2000, 0).UTC()}
	if err := d.InsertInteraction(ctx, ix); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishInteraction(ctx, ix.ID, "future_status", nil); err != nil {
		t.Fatal(err)
	}
	ix.Kind = proto.IxQuestion
	ix.CreatedAt = ix.CreatedAt.Add(time.Nanosecond)
	if err := d.InsertInteractionOccurrence(ctx, ix); err != nil {
		t.Fatal(err)
	}
	page, err := d.InteractionMetadata(ctx, ix.ID, 2)
	if err != nil || len(page.Interactions) != 2 || page.Interactions[0].Kind != proto.IxQuestion || page.Interactions[1].Kind != "unknown" || page.Interactions[1].Status != "unknown" {
		t.Fatalf("unknown metadata blocked replacement or escaped projection: %+v %v", page, err)
	}
}
