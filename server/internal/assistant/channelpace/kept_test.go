package channelpace_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSendAssistantOrKeep(t *testing.T) {
	t.Run("keeps raw message on compacting refusal and settles failed reaction", func(t *testing.T) {
		spoke, settled := 0, 0
		var keptCode string
		var keptReason assistantwire.BusyReason
		err := channelpace.SendAssistantOrKeep(
			"hub", "conv1", "raw user text", "feishu-om_1", []proto.Image{{Mime: "image/png", Data: "AA"}}, true,
			func() { spoke++ },
			func(map[string]any) bool { return false },
			func(code string, reason assistantwire.BusyReason) error {
				keptCode, keptReason = code, reason
				return nil
			},
			func(p map[string]any) (map[string]any, error) {
				p["text"] = "mutated with live snapshot"
				return p, nil
			},
			func(map[string]any) error {
				return &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "still compacting"}
			},
			func() { settled++ },
			nil,
		)
		if err != nil {
			t.Fatalf("SendAssistantOrKeep returned error: %v", err)
		}
		if spoke != 1 || settled != 1 || keptCode != assistantwire.CodeConversationCompacting || keptReason != "" {
			t.Fatalf("spoke=%d settled=%d code=%q reason=%q", spoke, settled, keptCode, keptReason)
		}
	})

	t.Run("keeps on busy with reason=compacting", func(t *testing.T) {
		var keptCode string
		var keptReason assistantwire.BusyReason
		err := channelpace.SendAssistantOrKeep(
			"hub", "conv1", "hello", "feishu-om_2", nil, true,
			nil,
			func(map[string]any) bool { return false },
			func(code string, reason assistantwire.BusyReason) error {
				keptCode, keptReason = code, reason
				return nil
			},
			func(p map[string]any) (map[string]any, error) { return p, nil },
			func(map[string]any) error {
				return &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy", Data: json.RawMessage(`{"reason":"compacting"}`)}
			},
			nil,
			nil,
		)
		if err != nil || keptCode != assistantwire.CodeConversationBusy || keptReason != assistantwire.BusyReasonCompacting {
			t.Fatalf("err=%v code=%q reason=%q", err, keptCode, keptReason)
		}
	})

	t.Run("keeps behind earlier queued message without calling messageParams or sendOnce", func(t *testing.T) {
		spoke, paramsCalled, sendCalled := 0, 0, 0
		var keptCode string
		err := channelpace.SendAssistantOrKeep(
			"hub", "conv1", "second msg", "feishu-om_3", nil, true,
			func() { spoke++ },
			func(raw map[string]any) bool {
				return raw["client_msg_id"] == "feishu-om_3"
			},
			func(code string, _ assistantwire.BusyReason) error {
				keptCode = code
				return nil
			},
			func(p map[string]any) (map[string]any, error) { paramsCalled++; return p, nil },
			func(map[string]any) error { sendCalled++; return nil },
			nil,
			nil,
		)
		if err != nil {
			t.Fatalf("err=%v", err)
		}
		if spoke != 1 || paramsCalled != 0 || sendCalled != 0 || keptCode != assistantwire.CodeUndeliveredAhead {
			t.Fatalf("spoke=%d params=%d send=%d code=%q", spoke, paramsCalled, sendCalled, keptCode)
		}
	})

	t.Run("does not keep non-compaction error", func(t *testing.T) {
		keepCalled := 0
		offline := &rpc.Error{Code: "machine_offline", Message: "offline"}
		err := channelpace.SendAssistantOrKeep(
			"hub", "conv1", "hi", "feishu-om_4", nil, true,
			nil,
			func(map[string]any) bool { return false },
			func(string, assistantwire.BusyReason) error { keepCalled++; return nil },
			func(p map[string]any) (map[string]any, error) { return p, nil },
			func(map[string]any) error { return offline },
			nil,
			nil,
		)
		if !errors.Is(err, offline) || keepCalled != 0 {
			t.Fatalf("err=%v keepCalled=%d", err, keepCalled)
		}
	})

	t.Run("falls back to original refusal if keep fails", func(t *testing.T) {
		orig := &rpc.Error{Code: assistantwire.CodeConversationCompacting, Message: "compacting"}
		err := channelpace.SendAssistantOrKeep(
			"hub", "conv1", "huge", "feishu-om_5", nil, true,
			nil,
			func(map[string]any) bool { return false },
			func(string, assistantwire.BusyReason) error { return errors.New("too big") },
			func(p map[string]any) (map[string]any, error) { return p, nil },
			func(map[string]any) error { return orig },
			nil,
			nil,
		)
		if !errors.Is(err, orig) {
			t.Fatalf("err=%v, want original compacting error", err)
		}
	})
}

func TestKeptCheckDecisionAndRunWaitingState(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	handled, res := channelpace.KeptCheckDecision(true, false, "", t0, t0.Add(5*time.Minute), i18n.En)
	if !handled || res != nil {
		t.Fatalf("waiting within RunMost = (%v, %+v), want (true, nil)", handled, res)
	}
	handled, res = channelpace.KeptCheckDecision(true, false, "", t0, t0.Add(channel.RunMost+time.Minute), i18n.En)
	if !handled || res == nil || res.End != channel.EndGaveUp {
		t.Fatalf("waiting past RunMost = (%v, %+v), want EndGaveUp", handled, res)
	}
	handled, res = channelpace.KeptCheckDecision(false, true, "conversation gone", t0, t0.Add(time.Minute), i18n.En)
	if !handled || res == nil || res.End != channel.EndError || res.Note != "conversation gone" {
		t.Fatalf("allFailed = (%v, %+v), want EndError with note", handled, res)
	}
	handled, res = channelpace.KeptCheckDecision(false, false, "", t0, t0.Add(time.Minute), i18n.En)
	if handled || res != nil {
		t.Fatalf("not kept = (%v, %+v), want (false, nil)", handled, res)
	}

	if got := channelpace.RunWaitingState(false, 0, false, false, false, true); got != "queued" {
		t.Fatalf("RunWaitingState(keptWaiting) = %q, want queued", got)
	}
	if got := channelpace.RunWaitingState(true, 0, false, false, false, true); got != "checking" {
		t.Fatalf("RunWaitingState(receiptPending) = %q, want checking", got)
	}
	if got := channelpace.RunWaitingState(false, 3, false, false, true, false); got != "" {
		t.Fatalf("RunWaitingState(active) = %q, want empty", got)
	}
}

func TestMarkKeptDeliveredClearsSeenAndKeptRunRefMatches(t *testing.T) {
	t0 := time.Date(2026, 12, 29, 3, 0, 0, 0, time.UTC)
	runs := []*channel.Run{
		{
			ID:        "fb_om_2",
			Channel:   channel.Feishu,
			ReplyTo:   "om_2",
			MachineID: "hub",
			SessionID: "conv1",
			MsgIDs:    []string{"feishu-om_1", "feishu-om_2"},
			Folded:    []channel.Folded{{ReplyTo: "om_1"}},
			Started:   t0,
			Seen:      true, // e.g. compaction turn_ended marked Seen before kept delivery
		},
	}

	deliveredAt := t0.Add(2 * time.Minute)
	ids := channelpace.MarkKeptDelivered(runs, "hub", "conv1", "feishu-om_2", deliveredAt)
	if len(ids) != 1 || ids[0] != "fb_om_2" {
		t.Fatalf("ids = %v, want [fb_om_2]", ids)
	}
	if !runs[0].DeliveredAt.Equal(deliveredAt) || runs[0].Seen {
		t.Fatalf("after MarkKeptDelivered: DeliveredAt=%v Seen=%v", runs[0].DeliveredAt, runs[0].Seen)
	}

	ch, ref, ok := channelpace.KeptRunRef(runs, "hub", "conv1", "feishu-om_1")
	if !ok || ch != channel.Feishu || ref != "om_1" {
		t.Fatalf("KeptRunRef(folded) = (%q, %q, %v), want (feishu, om_1, true)", ch, ref, ok)
	}
	ch, ref, ok = channelpace.KeptRunRef(runs, "hub", "conv1", "feishu-om_2")
	if !ok || ch != channel.Feishu || ref != "om_2" {
		t.Fatalf("KeptRunRef(primary) = (%q, %q, %v), want (feishu, om_2, true)", ch, ref, ok)
	}
}
