package agentdelivery

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestParseCompactDeliveryEventAndFormatting(t *testing.T) {
	if _, ok := ParseCompactDeliveryEvent(json.RawMessage(`{"session_id":""}`)); ok {
		t.Fatal("empty session_id must not parse")
	}
	ev, ok := ParseCompactDeliveryEvent(json.RawMessage(`{"session_id":"s1","client_msg_id":"m1","delivered":false,"error":"no compaction record"}`))
	if !ok || ev.SessionID != "s1" || ev.ClientMsgID != "m1" || ev.Delivered || ev.Error != "no compaction record" {
		t.Fatalf("unexpected parsed event: %+v, ok=%v", ev, ok)
	}
	if got := CompactDeliveryFailureDetail("no compaction record"); got != "Held message compaction/delivery failed: no compaction record" {
		t.Fatalf("detail = %q", got)
	}
	if got := CompactDeliveryFailureDetail(""); got != "Held message compaction/delivery failed." {
		t.Fatalf("empty error detail = %q", got)
	}
	if got := CompactDeliveryFailureKey("", "s1"); got != "compact-delivery-failed:s1" {
		t.Fatalf("fallback key = %q", got)
	}
	if got := CompactDeliveryFailureKey("m1", "s1"); got != "compact-delivery-failed:m1" {
		t.Fatalf("msg key = %q", got)
	}
	for _, tc := range []struct {
		queued, compactAfterTurn bool
		want                     string
	}{
		{false, false, "Handoff h1 confirmed for t1"},
		{true, false, "Handoff h1 queued for t1"},
		{true, true, "compact after the turn"},
	} {
		got := HandoffSendReceipt("h1", "t1", "Target", "Codex", tc.queued, tc.compactAfterTurn)
		if !strings.Contains(got, tc.want) {
			t.Fatalf("receipt(%v,%v) = %q, want %q", tc.queued, tc.compactAfterTurn, got, tc.want)
		}
	}
}

func TestRapidCompactDeliveryBookModel(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var book CompactDeliveryBook
		model := map[[3]string]string{}
		steps := rapid.IntRange(1, 160).Draw(rt, "steps")
		machines := []string{"m1", "m2"}
		sessions := []string{"s1", "s2"}
		msgs := []string{"", "msg-a", "msg-b"}

		for i := 0; i < steps; i++ {
			machine := rapid.SampledFrom(machines).Draw(rt, "machine")
			session := rapid.SampledFrom(sessions).Draw(rt, "session")
			msgID := rapid.SampledFrom(msgs).Draw(rt, "msgID")
			k := [3]string{machine, session, msgID}
			if rapid.Bool().Draw(rt, "remember") {
				detail := rapid.StringN(1, 20, 40).Draw(rt, "detail")
				book.Remember(machine, session, msgID, detail)
				if msgID != "" {
					model[k] = detail
				}
			} else {
				got, ok := book.Take(machine, session, msgID)
				want, wantOK := model[k]
				if msgID == "" {
					want, wantOK = "", false
				}
				if ok != wantOK || got != want {
					t.Fatalf("Take(%v) = (%q, %v), want (%q, %v)", k, got, ok, want, wantOK)
				}
				delete(model, k)
			}
		}
	})
}
