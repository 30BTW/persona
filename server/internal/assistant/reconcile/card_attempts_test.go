package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type replayAttempts map[string][]assistantwire.CardAttempt

func (l replayAttempts) AppendInteractionAttempt(_ context.Context, key string, a assistantwire.CardAttempt) error {
	l[key] = append(l[key], a)
	return nil
}

func TestCardAttemptReplay(t *testing.T) {
	var items []db.OutboxItem
	var send []assistantwire.OutboxItem
	log := replayAttempts{}
	for _, id := range []string{"first", "second", "third", "stale", "settled"} {
		n := assistantwire.Notification{ID: id, Interaction: &proto.Interaction{ID: id, CreatedAt: time.Unix(100, 0), Summary: "private-sentinel"}}
		body, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, db.OutboxItem{Kind: "push", ID: id, Body: body})
		send = append(send, assistantwire.OutboxItem{ID: id, Notification: &n})
	}
	items[4].Result = `{"ok":true}`
	local := []assistantwire.OutboxNotificationResult{{ID: "settled", Result: assistantwire.NotifyResult{OK: true}}}
	sent := send[:3]
	res, err := LegacyReplay(sent, func(it assistantwire.OutboxItem) (assistantwire.NotifyResult, error) {
		if it.ID == "second" {
			return assistantwire.NotifyResult{}, context.DeadlineExceeded
		}
		return assistantwire.NotifyResult{OK: true, Held: true, Reason: "secret_batch"}, nil
	}, t.Logf)
	if err == nil || len(res.Done) != 1 {
		t.Fatal("legacy replay did not stop")
	}
	if err := RecordReplay(t.Context(), log, items, sent, []string{"stale"}, local, res, err, true); err != nil {
		t.Fatal(err)
	}
	for i, code := range []string{"secret_batch", "timeout", "", "stale", ""} {
		rows := log[send[i].Notification.CardOccurrence()]
		if code == "" {
			if len(rows) != 0 {
				t.Fatalf("unexpected attempt for %s", send[i].ID)
			}
			continue
		}
		if len(rows) != 1 || rows[0].ErrorCode != code || rows[0].Channel != "outbox" {
			t.Errorf("item %d: %+v", i, rows)
		}
	}
	partial := assistantwire.OutboxResult{Done: []string{"second"}}
	if err := RecordReplay(t.Context(), log, items, sent[1:], nil, nil, partial, nil, false); err != nil {
		t.Fatal(err)
	}
	rows := log[sent[1].Notification.CardOccurrence()]
	if len(rows) != 2 || rows[1].Status != "unknown" || rows[1].ErrorCode != "unconfirmed" {
		t.Fatalf("missing receipt counted as delivery: %+v", rows)
	}
	tail := sent[2].Notification.CardOccurrence()
	if len(log[tail]) != 0 {
		t.Fatal("partial batch recorded an unattempted tail")
	}
	if err := RecordReplay(t.Context(), log, items, sent[2:], nil, nil, assistantwire.OutboxResult{}, nil, false); err != nil || len(log[tail]) != 0 {
		t.Fatal("paused batch recorded a new attempt")
	}
	if err := RecordReplay(t.Context(), log, items, sent[1:], nil, nil, partial, context.DeadlineExceeded, false); err != nil {
		t.Fatal(err)
	}
	if len(log[tail]) != 1 || log[tail][0].ErrorCode != "timeout" || log[sent[1].Notification.CardOccurrence()][2].ErrorCode != "unconfirmed" {
		t.Fatal("failed batch lost the distinction between acknowledged and in-flight items")
	}
}

type failingAudit struct {
	attempts int
	saved    []assistantwire.OutboxNotificationResult
	saveErr  error
}

func (f *failingAudit) AppendInteractionAttempt(context.Context, string, assistantwire.CardAttempt) error {
	f.attempts++
	if f.attempts == 1 {
		return errors.New("private-sentinel")
	}
	return nil
}

func (f *failingAudit) OutboxSaveResults(_ context.Context, results []assistantwire.OutboxNotificationResult) error {
	f.saved = append(f.saved, results...)
	return f.saveErr
}

func TestCardAttemptAuditFailureAllowsSettlement(t *testing.T) {
	var batch ReplayBatch
	for _, id := range []string{"first", "second"} {
		n := assistantwire.Notification{ID: id, Interaction: &proto.Interaction{ID: id, CreatedAt: time.Unix(100, 0)}}
		body, err := json.Marshal(n)
		if err != nil {
			t.Fatal(err)
		}
		batch.Items = append(batch.Items, db.OutboxItem{ID: id, Kind: "push", Body: body})
		batch.Sent = append(batch.Sent, assistantwire.OutboxItem{ID: id, Notification: &n})
		batch.Result.Done = append(batch.Result.Done, id)
		batch.Result.Notifications = append(batch.Result.Notifications, assistantwire.OutboxNotificationResult{ID: assistantwire.NotificationID(id), Result: assistantwire.NotifyResult{OK: true, Held: true}})
	}
	f := &failingAudit{}
	var logged string
	err := SaveOutboxResults(t.Context(), f, batch, func(msg string, args ...any) { logged = msg })
	if err != nil || f.attempts != 2 || len(f.saved) != 2 || f.saved[1].ID != "second" || logged == "" || strings.Contains(logged, "private-sentinel") {
		t.Fatalf("audit failure interrupted receipt settlement: %v, %+v", err, f)
	}
	f.saveErr = errors.New("receipt unavailable")
	if err := SaveOutboxResults(t.Context(), f, batch, nil); !errors.Is(err, f.saveErr) {
		t.Fatal("receipt persistence errors must still block settlement")
	}
}
