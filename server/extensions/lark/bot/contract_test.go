package bot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func cardEventChat(value map[string]any, operator, messageID, chatID string) []byte {
	ev := map[string]any{
		"schema": "2.0",
		"header": map[string]any{"event_type": "card.action.trigger", "app_id": testAppID},
		"event": map[string]any{
			"operator": map[string]any{"open_id": operator},
			"action":   map[string]any{"tag": "button", "value": value},
			"context": map[string]any{
				"open_message_id": messageID, "open_chat_id": chatID,
			},
		},
	}
	b, _ := json.Marshal(ev)
	return b
}

func TestBlankRefRejectedBeforeReceipt(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	_, err := s.send(context.Background(), sendParams("   ", "hi", ""))
	if err == nil {
		t.Fatal("blank ref must be rejected")
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 0 {
		t.Fatalf("platform calls = %d, want 0", sends)
	}
	if raw := recs.get(receiptCollection, receiptKeyOf("   ")); len(raw) != 0 {
		t.Fatal("no receipt key should be created for a blank ref")
	}
}

func TestPressFailureAcksNormallyForAppHint(t *testing.T) {
	host := &pressHost{err: errors.New("host down")}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_1"))
	if err != nil {
		t.Fatalf("press failure must not return an error (would redeliver): %v", err)
	}
	if !strings.Contains(string(data), "Persona App") {
		t.Fatalf("expected App hint toast, got %s", data)
	}
}

func TestPressChatVerification(t *testing.T) {
	feishu := newFeishuFake(t)
	host := &pressHost{result: wire.ChannelPressResult{Status: "answered"}}
	id := &fakeIdentity{owner: testOwnerOpenID, ownerChat: "oc_dm", groups: map[string]bool{}}
	s := buildService(t, feishu, newFakeRecords(), host)
	s.cfg.identity = id

	value := map[string]any{"token": "t", "action": "allow"}

	// Enabled private owner chat is allowed.
	if _, err := s.handlePayload(context.Background(), cardEventChat(value, testOwnerOpenID, "om1", "oc_dm")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 1 {
		t.Fatalf("DM press calls = %d", len(host.calls))
	}

	// An unknown group chat without host policy is denied, even for the owner.
	if _, err := s.handlePayload(context.Background(), cardEventChat(value, testOwnerOpenID, "om2", "oc_other")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 1 {
		t.Fatalf("disabled group press must not reach host, calls = %d", len(host.calls))
	}

	// A group the host enables is allowed.
	id.groups["oc_group_1"] = true
	if _, err := s.handlePayload(context.Background(), cardEventChat(value, testOwnerOpenID, "om3", "oc_group_1")); err != nil {
		t.Fatal(err)
	}
	if len(host.calls) != 2 {
		t.Fatalf("enabled group press calls = %d", len(host.calls))
	}
}

func TestOverRemovesCardButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	host := &pressHost{result: wire.ChannelPressResult{Status: wire.ChannelPressStatusOver, Text: "answered elsewhere"}}
	s := buildService(t, feishu, newFakeRecords(), host)
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_card"))
	if err != nil {
		t.Fatal(err)
	}
	if ups := feishu.updates(); len(ups) != 0 {
		t.Fatalf("over must answer inline without PATCH, got %d updates", len(ups))
	}
	var ack struct {
		Toast map[string]string `json:"toast"`
		Card  struct {
			Data json.RawMessage `json:"data"`
		} `json:"card"`
	}
	if err := json.Unmarshal(data, &ack); err != nil {
		t.Fatal(err)
	}
	if len(ack.Card.Data) == 0 {
		t.Fatalf("ack must carry the replacement card: %s", data)
	}
	if strings.Contains(string(ack.Card.Data), `"tag":"button"`) {
		t.Fatalf("replacement card still has buttons: %s", ack.Card.Data)
	}
	if !strings.Contains(string(ack.Card.Data), "answered elsewhere") {
		t.Fatalf("card text not updated: %s", ack.Card.Data)
	}
}

// A finished question without host text says so, instead of claiming that the press failed.
func TestOverWithoutTextSaysTheQuestionEnded(t *testing.T) {
	host := &pressHost{result: wire.ChannelPressResult{Status: wire.ChannelPressStatusOver}}
	s := buildService(t, newFeishuFake(t), newFakeRecords(), host)
	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "t", "action": "allow"}, testOwnerOpenID, "om_card"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), s.message("card_ended")) || strings.Contains(string(data), s.message("press_failed")) {
		t.Fatalf("unexpected answer for a finished question: %s", data)
	}
}

func TestFirstAskCardRefusalIsNoButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.failCardSend = true
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := askParams("ref-nobuttons")
	_, err := s.send(context.Background(), p)
	var pe *ext.Error
	if !errors.As(err, &pe) || pe.Code != wire.ChannelErrorCodeNoButtons {
		t.Fatalf("want no_buttons error, got %v", err)
	}
}

func TestUnknownCardFailureIsNotNoButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.setMode("500")
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	_, err := s.send(context.Background(), askParams("ref-unknown-card"))
	if err == nil {
		t.Fatal("expected error")
	}
	var pe *ext.Error
	if errors.As(err, &pe) && pe.Code == wire.ChannelErrorCodeNoButtons {
		t.Fatalf("unknown outcome must not be no_buttons: %v", err)
	}
}

func TestPartialSuccessNotNoButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.failImageSend = true
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := askParams("ref-partial")
	p.Images = []wire.ChannelBlob{{Mime: "image/jpeg", Data: b64([]byte("x"))}}
	_, err := s.send(context.Background(), p)
	var pe *ext.Error
	if errors.As(err, &pe) && pe.Code == wire.ChannelErrorCodeNoButtons {
		t.Fatalf("later segment failure after card sent must not be no_buttons: %v", err)
	}
}

func askParams(ref string) wire.ChannelSendParams {
	p := sendParams(ref, "question", "")
	p.Kind = "ask"
	p.Ask = &wire.ChannelAsk{Token: "tok", Actions: []wire.MessagingAction{{ID: "ok", Title: "OK"}}}
	return p
}

func TestRestartResumesOnlyPendingSegments(t *testing.T) {
	for _, state := range []string{segPending, segSending, segUnknown} {
		t.Run(state, func(t *testing.T) {
			feishu := newFeishuFake(t)
			recs := newFakeRecords()
			s := buildService(t, feishu, recs, &fakeHost{})
			p := sendParams("ref-restart", "body", "")
			plans, err := s.planSegments(p)
			if err != nil {
				t.Fatal(err)
			}
			segs := newSegmentDocs(plans)
			for i := range segs {
				segs[i].State = state
			}
			doc := &receiptDoc{Ref: p.Ref, Fingerprint: fingerprintOfOrFail(t, p), Segments: segs, At: time.Now()}
			recs.seed(receiptCollection, receiptKeyOf(p.Ref), mustJSON(doc))

			// A new process shares the durable records but has empty in-memory locks.
			s2 := buildService(t, feishu, recs, &fakeHost{})
			_, err = s2.send(context.Background(), p)
			if state == segPending {
				if err != nil {
					t.Fatalf("pending segment should resume: %v", err)
				}
				if sends, _, _, _, _ := feishu.counts(); sends != 1 {
					t.Fatalf("sends = %d, want 1", sends)
				}
			} else {
				if err == nil {
					t.Fatalf("%s must block resend after restart", state)
				}
				if sends, _, _, _, _ := feishu.counts(); sends != 0 {
					t.Fatalf("sends = %d, want 0 for %s", sends, state)
				}
			}
		})
	}
}

func TestEditWithoutIndexFailsClosed(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	// A durable receipt exists but no message-id index (index is now written in the same transaction).
	doc := &receiptDoc{
		Ref: "ref-old", Fingerprint: "fp", State: segSent,
		Segments: []segmentDoc{{Index: 0, Kind: "card", UUID: "u", State: segSent, MessageID: "om_old_card"}},
	}
	recs.seed(receiptCollection, receiptKeyOf("ref-old"), mustJSON(doc))

	if err := s.edit(context.Background(), wire.ChannelEditParams{MessageID: "om_old_card", Text: "done"}); err == nil {
		t.Fatal("missing index must fail rather than scan or default to text")
	}
	if ups := feishu.updates(); len(ups) != 0 {
		t.Fatalf("no update call allowed without kind, got %d", len(ups))
	}
}

func TestTopicReplyStaysInThread(t *testing.T) {
	feishu := newFeishuFake(t)
	feishu.threads["om_topic"] = "ot_1"
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := sendParams("ref-topic", "answer", "om_topic")
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	if len(feishu.replyCalls) != 1 {
		t.Fatalf("replies = %d", len(feishu.replyCalls))
	}
	if got, _ := feishu.replyCalls[0].body["reply_in_thread"].(bool); !got {
		t.Fatalf("topic reply must set reply_in_thread=true: %+v", feishu.replyCalls[0].body)
	}

	// A normal anchor keeps the prior behavior.
	feishu2 := newFeishuFake(t)
	s2 := buildService(t, feishu2, newFakeRecords(), &fakeHost{})
	if _, err := s2.send(context.Background(), sendParams("ref-normal", "answer", "om_plain")); err != nil {
		t.Fatal(err)
	}
	if got, _ := feishu2.replyCalls[0].body["reply_in_thread"].(bool); got {
		t.Fatalf("normal reply must not enter a thread: %+v", feishu2.replyCalls[0].body)
	}
}

func fingerprintOfOrFail(t *testing.T, p wire.ChannelSendParams) string {
	t.Helper()
	fp, err := fingerprintOf(p)
	if err != nil {
		t.Fatal(err)
	}
	return fp
}

func TestCompletedRefReplayMakesNoPlatformRequest(t *testing.T) {
	feishu := newFeishuFake(t)
	s := buildService(t, feishu, newFakeRecords(), &fakeHost{})
	p := sendParams("ref-replay-done", "body", "om_topic")
	feishu.threads["om_topic"] = "ot_1"
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	sends, replies, _, _, _ := feishu.counts()
	if sends != 0 || replies != 1 {
		t.Fatalf("first reply counts send=%d reply=%d", sends, replies)
	}
	if _, err := s.send(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	sends2, replies2, _, _, _ := feishu.counts()
	if sends2 != 0 || replies2 != 1 {
		t.Fatalf("replay made new requests send=%d reply=%d", sends2, replies2)
	}
	if got := feishu.threadLookups(); got != 1 {
		t.Fatalf("thread lookup calls = %d, want 1 (none on replay)", got)
	}
}
