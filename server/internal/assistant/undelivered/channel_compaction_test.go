package undelivered

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Feishu/channel owner messages refused during context compaction are kept in assistant.undelivered
// with ChannelOwner preserved across reloads, queued FIFO behind earlier messages, woken once
// compaction settles, and delivered with ChannelOwner=true.
func TestKeepForChannelCompactionDeliversFIFOAfterSettle(t *testing.T) {
	c, h := newBook(t)

	var mu sync.Mutex
	var paramCalls []assistantwire.SendParams
	var sentIDs []string

	h.messageParams = func(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
		mu.Lock()
		paramCalls = append(paramCalls, p)
		mu.Unlock()
		out := map[string]any{}
		for k, v := range p.Params {
			out[k] = v
		}
		return out, nil
	}
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		m, _ := params.(map[string]any)
		id, _ := m["client_msg_id"].(string)
		mu.Lock()
		sentIDs = append(sentIDs, id)
		mu.Unlock()
		return nil, nil
	})

	imgs := []proto.Image{{Mime: "image/png", Data: "AAAA"}}
	if err := c.KeepForChannel(context.Background(), "server", "conv1", "first during compact", "feishu-om_1", imgs, true, "en", assistantwire.CodeConversationCompacting, ""); err != nil {
		t.Fatalf("KeepForChannel(1): %v", err)
	}

	// Second message arriving while the first waits sees KeepsBehind and queues behind it.
	if !c.KeepsBehind(context.Background(), assistantwire.SendParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "second during compact", "client_msg_id": "feishu-om_2"},
	}) {
		t.Fatal("expected KeepsBehind=true while first channel message waits on compaction")
	}
	if err := c.KeepForChannel(context.Background(), "server", "conv1", "second during compact", "feishu-om_2", nil, true, "en", assistantwire.CodeUndeliveredAhead, ""); err != nil {
		t.Fatalf("KeepForChannel(2): %v", err)
	}

	// Status reports waiting while compaction is in flight.
	waiting, allFailed, failedErr := c.RunMessageStatus(context.Background(), "conv1", []string{"feishu-om_1", "feishu-om_2"})
	if !waiting || allFailed || failedErr != "" {
		t.Fatalf("RunMessageStatus while waiting = (%v, %v, %q), want (true, false, \"\")", waiting, allFailed, failedErr)
	}

	// Simulate manager restart: reload from persisted store and verify ChannelOwner + images survive.
	reloaded := New(h, nil)
	if !reloaded.HasEntry(context.Background(), "conv1", "feishu-om_1") {
		t.Fatal("reloaded book lost feishu-om_1")
	}
	q, _ := reloaded.Views(context.Background())
	if len(q["conv1"]) != 2 || !q["conv1"][0].ChannelOwner || q["conv1"][0].images() != 1 {
		t.Fatalf("reloaded rows = %+v", q["conv1"])
	}

	// Compaction still running: no premature delivery.
	reloaded.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionRunning},
	}}})
	reloaded.undeliveredPass(context.Background(), time.Now().Add(15*time.Second))
	mu.Lock()
	gotEarly := len(sentIDs)
	mu.Unlock()
	if gotEarly != 0 {
		t.Fatalf("delivered %d messages while compaction was still running", gotEarly)
	}

	// Compaction settles: both messages deliver in strict FIFO order in one pass with ChannelOwner=true.
	reloaded.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}})
	reloaded.undeliveredPass(context.Background(), time.Now())

	mu.Lock()
	defer mu.Unlock()
	if len(sentIDs) != 2 || sentIDs[0] != "feishu-om_1" || sentIDs[1] != "feishu-om_2" {
		t.Fatalf("sentIDs = %v, want [feishu-om_1 feishu-om_2]", sentIDs)
	}
	if len(paramCalls) != 2 || !paramCalls[0].ChannelOwner || !paramCalls[1].ChannelOwner {
		t.Fatalf("paramCalls ChannelOwner not preserved: %+v", paramCalls)
	}
	h.record.Lock()
	settled := append([]assistantwire.ConversationSent(nil), h.reactions...)
	h.record.Unlock()
	if len(settled) != 2 || settled[0].Outcome != assistantwire.ConversationDelivered || settled[1].Outcome != assistantwire.ConversationDelivered {
		t.Fatalf("settled = %+v, want two ConversationDelivered callbacks", settled)
	}
	waiting, allFailed, failedErr = reloaded.RunMessageStatus(context.Background(), "conv1", []string{"feishu-om_1", "feishu-om_2"})
	if waiting || allFailed || failedErr != "" {
		t.Fatalf("RunMessageStatus after delivery = (%v, %v, %q), want (false, false, \"\")", waiting, allFailed, failedErr)
	}
}

func TestDropWaitingRecallsQueuedChannelMessageBeforeCompactionEnds(t *testing.T) {
	c, h := newBook(t)

	var mu sync.Mutex
	var sent []string
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			m, _ := params.(map[string]any)
			id, _ := m["client_msg_id"].(string)
			mu.Lock()
			sent = append(sent, id)
			mu.Unlock()
		}
		return nil, nil
	})

	if err := c.KeepForChannel(context.Background(), "server", "conv1", "recall me", "feishu-om_recall", nil, true, "en", assistantwire.CodeConversationCompacting, ""); err != nil {
		t.Fatal(err)
	}
	if !c.DropWaiting(context.Background(), "conv1", "feishu-om_recall") {
		t.Fatal("DropWaiting returned false for waiting unattempted message")
	}
	if c.HasEntry(context.Background(), "conv1", "feishu-om_recall") {
		t.Fatal("message still present after DropWaiting")
	}

	// Compaction finishes afterwards: recalled message must never be sent.
	c.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}})
	c.undeliveredPass(context.Background(), time.Now())

	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 0 {
		t.Fatalf("recalled message was sent after compaction: %v", sent)
	}
	h.record.Lock()
	settled := append([]assistantwire.ConversationSent(nil), h.reactions...)
	h.record.Unlock()
	if len(settled) != 1 || settled[0].Outcome != assistantwire.ConversationFailed || settled[0].ClientMsgID != "feishu-om_recall" {
		t.Fatalf("settled = %+v", settled)
	}
}

func TestDropWaitingRefusesInDoubtMessage(t *testing.T) {
	c, _ := newBook(t)
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "in doubt", "client_msg_id": "feishu-om_doubt"},
		Lang:   "en", Code: assistantwire.CodeDeliveryUnknown, TriedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if c.DropWaiting(context.Background(), "conv1", "feishu-om_doubt") {
		t.Fatal("DropWaiting must not drop an in-doubt message whose TriedAt is set")
	}
	if !c.HasEntry(context.Background(), "conv1", "feishu-om_doubt") {
		t.Fatal("in-doubt message should remain tracked")
	}
}

func TestRunMessageStatusReportsAllFailedOnlyWhenNoneDelivered(t *testing.T) {
	c, h := newBook(t)
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			return nil, &rpc.Error{Code: proto.CodeNotFound, Message: "session gone", Data: json.RawMessage(`{"delivered":"none"}`)}
		}
		return nil, nil
	})
	if err := c.KeepForChannel(context.Background(), "server", "conv1", "gone msg", "feishu-om_gone", nil, true, "en", assistantwire.CodeConversationCompacting, ""); err != nil {
		t.Fatal(err)
	}
	c.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}})
	c.undeliveredPass(context.Background(), time.Now())

	// Single-message run: all failed -> surfaces error immediately.
	waiting, allFailed, failedErr := c.RunMessageStatus(context.Background(), "conv1", []string{"feishu-om_gone"})
	if waiting || !allFailed || failedErr == "" {
		t.Fatalf("RunMessageStatus(single failed) = (%v, %v, %q), want (false, true, non-empty)", waiting, allFailed, failedErr)
	}

	// Folded run where an earlier message was already delivered (absent from undelivered):
	// do not report allFailed so the run still reads the delivered message's answer.
	waiting, allFailed, _ = c.RunMessageStatus(context.Background(), "conv1", []string{"feishu-om_earlier_delivered", "feishu-om_gone"})
	if waiting || allFailed {
		t.Fatalf("RunMessageStatus(mixed delivered+failed) = (%v, %v), want (false, false)", waiting, allFailed)
	}
}
