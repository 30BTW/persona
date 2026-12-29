package bot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

const overQuestion = "Original question body for the over card"

func overCardAskParams(ref string) wire.ChannelSendParams {
	p := askParams(ref)
	p.Text = overQuestion
	return p
}

func receiptForRef(t *testing.T, recs *fakeRecords, ref string) receiptDoc {
	t.Helper()
	raw := recs.get(receiptCollection, receiptKeyOf(ref))
	if len(raw) == 0 {
		t.Fatalf("receipt for %q missing", ref)
	}
	var doc receiptDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func parseCardAck(t *testing.T, data []byte) (toast, card string) {
	t.Helper()
	var ack struct {
		Toast map[string]string `json:"toast"`
		Card  struct {
			Data json.RawMessage `json:"data"`
		} `json:"card"`
	}
	if err := json.Unmarshal(data, &ack); err != nil {
		t.Fatalf("bad callback ack %s: %v", data, err)
	}
	return ack.Toast["content"], string(ack.Card.Data)
}

func overPressResult(text string) *pressHost {
	return &pressHost{result: wire.ChannelPressResult{
		Status: wire.ChannelPressStatusOver, Text: text,
	}}
}

// The over callback answers with the ending plus the stored question body and
// no buttons, mirroring the hub's takeDown text format.
func TestOverCardKeepsQuestionBodyFromReceipt(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, overPressResult("Answered elsewhere"))

	p := overCardAskParams("ref-over-card")
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}

	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "tok", "action": "ok"}, testOwnerOpenID, res.MessageID))
	if err != nil {
		t.Fatal(err)
	}
	toast, card := parseCardAck(t, data)
	if toast != "Answered elsewhere" {
		t.Fatalf("toast = %q", toast)
	}
	if card == "" {
		t.Fatalf("over must return the preserved card, got %s", data)
	}
	if !strings.Contains(card, "Answered elsewhere") || !strings.Contains(card, overQuestion) {
		t.Fatalf("card must contain ending and original body: %s", card)
	}
	if strings.Contains(card, `"tag":"button"`) {
		t.Fatalf("card must have no buttons: %s", card)
	}
	if ups := feishu.updates(); len(ups) != 0 {
		t.Fatalf("inline over answer must not PATCH, got %d", len(ups))
	}

	// Feishu may deliver the press again, or the owner may press a stale card.
	data, err = s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "tok", "action": "ok"}, testOwnerOpenID, res.MessageID))
	if err != nil {
		t.Fatal(err)
	}
	if _, again := parseCardAck(t, data); again != card {
		t.Fatalf("a repeated press must answer with the same card, got %s", again)
	}
}

// The hub's channel.edit arriving after the over answer still produces the
// ended card, and the body stays available until that edit succeeds.
func TestEditAfterOverKeepsBodyAndRemovesButtons(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, overPressResult("gone"))

	p := overCardAskParams("ref-edit-after-over")
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "tok", "action": "ok"}, testOwnerOpenID, res.MessageID)); err != nil {
		t.Fatal(err)
	}

	if err := s.edit(context.Background(), wire.ChannelEditParams{
		MessageID: res.MessageID, Text: "gone\n\n" + overQuestion,
	}); err != nil {
		t.Fatal(err)
	}
	ups := feishu.updates()
	if len(ups) != 1 {
		t.Fatalf("edits = %d, want 1", len(ups))
	}
	if !strings.Contains(ups[0].content, overQuestion) || strings.Contains(ups[0].content, `"tag":"button"`) {
		t.Fatalf("final edit must keep the body and drop buttons: %s", ups[0].content)
	}
}

// When the hub edits first, the edit owns the final card and clears the body;
// a later over click only shows the toast and must not replace the card.
func TestEditBeforeOverLeavesFinalCardIntact(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, overPressResult("gone"))

	p := overCardAskParams("ref-edit-before-over")
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.edit(context.Background(), wire.ChannelEditParams{
		MessageID: res.MessageID, Text: "gone\n\n" + overQuestion,
	}); err != nil {
		t.Fatal(err)
	}
	if doc := receiptForRef(t, recs, p.Ref); doc.CardText != "" {
		t.Fatalf("edit must clear the stored body, got %q", doc.CardText)
	}

	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "tok", "action": "ok"}, testOwnerOpenID, res.MessageID))
	if err != nil {
		t.Fatal(err)
	}
	_, card := parseCardAck(t, data)
	if card != "" {
		t.Fatalf("after edit the over answer must be toast-only, got card %s", card)
	}
	ups := feishu.updates()
	if len(ups) != 1 {
		t.Fatalf("over after edit must not add an update, got %d", len(ups))
	}
	if !strings.Contains(ups[0].content, overQuestion) || strings.Contains(ups[0].content, `"tag":"button"`) {
		t.Fatalf("edited card must keep body and have no buttons: %s", ups[0].content)
	}
}

type failingRecords struct {
	*fakeRecords
	err error
}

func (f *failingRecords) RecordsGet(context.Context, wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	return wire.RecordsGetResult{}, f.err
}

type blockingRecords struct {
	*fakeRecords
	once    sync.Once
	started chan struct{}
}

func (b *blockingRecords) RecordsGet(ctx context.Context, _ wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return wire.RecordsGetResult{}, ctx.Err()
}

type commitFailRecords struct {
	*fakeRecords
	fail bool
}

func (c *commitFailRecords) RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	if c.fail {
		return wire.RecordsCommitResult{}, errConflict
	}
	return c.fakeRecords.RecordsCommit(ctx, batch)
}

// Old receipts without a body, read failures and read timeouts degrade to a
// toast only: no card replacement and no Feishu query.
func TestOverWithoutStoredBodyAnswersToastOnly(t *testing.T) {
	cases := []struct {
		name string
		recs func(t *testing.T) (recordsClient, func())
	}{
		{
			name: "old receipt has no body",
			recs: func(t *testing.T) (recordsClient, func()) {
				recs := newFakeRecords()
				key := receiptKeyOf("ref-old")
				doc := receiptDoc{
					Ref: "ref-old", Fingerprint: "fp", State: segSent,
					Segments: []segmentDoc{{Index: 0, Kind: "card", UUID: "u", State: segSent, MessageID: "om_old"}},
				}
				recs.seed(receiptCollection, key, mustJSON(doc))
				recs.seed(receiptCollection, messageIndexKey("om_old"), []byte(key))
				return recs, func() {}
			},
		},
		{
			name: "read failure",
			recs: func(t *testing.T) (recordsClient, func()) {
				recs := &failingRecords{fakeRecords: newFakeRecords(), err: errors.New("storage down")}
				return recs, func() {}
			},
		},
		{
			name: "read timeout",
			recs: func(t *testing.T) (recordsClient, func()) {
				base := newFakeRecords()
				block := &blockingRecords{fakeRecords: base, started: make(chan struct{})}
				return block, func() {
					select {
					case <-block.started:
					case <-time.After(time.Second):
						t.Fatal("records read never started")
					}
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			feishu := newFeishuFake(t)
			recs, waitStarted := tc.recs(t)
			s := buildService(t, feishu, newFakeRecords(), overPressResult("gone"))
			s.cfg.records = recs
			s.cfg.cardReadTimeout = 25 * time.Millisecond

			data, err := s.handlePayload(context.Background(), cardEvent(
				map[string]any{"token": "t", "action": "ok"}, testOwnerOpenID, "om_old"))
			if err != nil {
				t.Fatal(err)
			}
			waitStarted()
			_, card := parseCardAck(t, data)
			if card != "" {
				t.Fatalf("must not replace card when body unavailable, got %s", card)
			}
			if reads := feishu.messageReadCalls(); reads != 0 {
				t.Fatalf("no Feishu read allowed, got %d", reads)
			}
			if ups := feishu.updates(); len(ups) != 0 {
				t.Fatalf("no PATCH allowed, got %d", len(ups))
			}
		})
	}
}

// A send with the ask card plus attachments stores the card body and resolves
// it from the card message id.
func TestOverWithAttachmentsUsesCardBody(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, overPressResult("gone"))
	p := overCardAskParams("ref-media-card")
	p.Images = []wire.ChannelBlob{
		{Mime: "image/jpeg", Data: b64([]byte("JPEGDATA"))},
		{Name: "a.pdf", Mime: "application/pdf", Data: b64([]byte("PDFDATA"))},
	}
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, images, files := feishu.counts()
	if images != 1 || files != 1 {
		t.Fatalf("uploads image=%d file=%d", images, files)
	}

	data, err := s.handlePayload(context.Background(), cardEvent(
		map[string]any{"token": "tok", "action": "ok"}, testOwnerOpenID, res.MessageID))
	if err != nil {
		t.Fatal(err)
	}
	_, card := parseCardAck(t, data)
	if !strings.Contains(card, overQuestion) || strings.Contains(card, `"tag":"button"`) {
		t.Fatalf("attachment send must resolve the card body without buttons: %s", card)
	}
}

// pressAfterCardRecords presses the card right after its receipt and index are
// stored, while send still has attachments to dispatch.
type pressAfterCardRecords struct {
	*fakeRecords
	once  sync.Once
	press func()
}

func (r *pressAfterCardRecords) RecordsCommit(ctx context.Context, batch ext.RecordBatch) (wire.RecordsCommitResult, error) {
	res, err := r.fakeRecords.RecordsCommit(ctx, batch)
	if err == nil && len(batch.Ops) == 2 {
		r.once.Do(r.press)
	}
	return res, err
}

// A press that lands between the card and its attachments must not change the
// receipt send is writing: the attachments still go out and send succeeds.
func TestOverDuringSendLetsAttachmentsGoOut(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := &pressAfterCardRecords{fakeRecords: newFakeRecords()}
	s := buildService(t, feishu, recs.fakeRecords, overPressResult("gone"))
	s.cfg.records = recs
	p := overCardAskParams("ref-press-midway")
	p.Images = []wire.ChannelBlob{
		{Mime: "image/jpeg", Data: b64([]byte("JPEGDATA"))},
		{Name: "a.pdf", Mime: "application/pdf", Data: b64([]byte("PDFDATA"))},
	}
	var card string
	recs.press = func() {
		var cardID string
		for _, seg := range receiptForRef(t, recs.fakeRecords, p.Ref).Segments {
			if seg.MessageID != "" {
				cardID = seg.MessageID
			}
		}
		data, err := s.handlePayload(context.Background(), cardEvent(
			map[string]any{"token": "tok", "action": "ok"}, testOwnerOpenID, cardID))
		if err != nil {
			t.Fatal(err)
		}
		_, card = parseCardAck(t, data)
	}
	res, err := s.send(context.Background(), p)
	if err != nil || res.MessageID == "" {
		t.Fatalf("send after a press midway = %+v, %v", res, err)
	}
	if !strings.Contains(card, overQuestion) {
		t.Fatalf("the press must keep the question, got %s", card)
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 3 {
		t.Fatalf("messages sent = %d, want the card and two attachments", sends)
	}
	for _, seg := range receiptForRef(t, recs.fakeRecords, p.Ref).Segments {
		if seg.State != segSent {
			t.Fatalf("segment %d left %q", seg.Index, seg.State)
		}
	}
}

// A failed dispatch leaves the claim and its body durable; a restarted
// service replays the ref without resending and still finds the body.
func TestUnknownOutcomeReplayKeepsStoredBody(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := newFakeRecords()
	s := buildService(t, feishu, recs, &fakeHost{})
	feishu.setMode("500")
	p := overCardAskParams("ref-unknown-body")
	if _, err := s.send(context.Background(), p); err == nil {
		t.Fatal("500 send must return an error")
	}
	if doc := receiptForRef(t, recs, p.Ref); doc.CardText != overQuestion {
		t.Fatalf("body must be persisted with the claim, got %q", doc.CardText)
	}

	s2 := buildService(t, feishu, recs, &fakeHost{})
	if _, err := s2.send(context.Background(), p); err == nil {
		t.Fatal("unknown outcome must block resend")
	}
	if sends, _, _, _, _ := feishu.counts(); sends != 1 {
		t.Fatalf("replay must not call the platform again, sends=%d", sends)
	}
	if doc := receiptForRef(t, recs, p.Ref); doc.CardText != overQuestion {
		t.Fatalf("body must survive replay, got %q", doc.CardText)
	}
}

// Only ask cards carry the body; plain messages do not store it.
func TestPlainMessageReceiptHasNoCardBody(t *testing.T) {
	recs := newFakeRecords()
	s := buildService(t, newFeishuFake(t), recs, &fakeHost{})
	if _, err := s.send(context.Background(), sendParams("ref-plain", "hello", "")); err != nil {
		t.Fatal(err)
	}
	raw := recs.get(receiptCollection, receiptKeyOf("ref-plain"))
	if strings.Contains(string(raw), `"ct"`) {
		t.Fatalf("plain message receipt must not store card text: %s", raw)
	}
}

// A cleanup failure is logged without the question body and never fails edit.
func TestCleanupFailureLogsNoErrorBody(t *testing.T) {
	feishu := newFeishuFake(t)
	recs := &commitFailRecords{fakeRecords: newFakeRecords()}
	var logs strings.Builder
	s := buildService(t, feishu, recs.fakeRecords, &fakeHost{})
	s.cfg.records = recs
	s.cfg.logf = func(format string, args ...any) { fmt.Fprintf(&logs, format, args...) }

	p := overCardAskParams("ref-cleanup-log")
	res, err := s.send(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	recs.fail = true
	if err := s.edit(context.Background(), wire.ChannelEditParams{
		MessageID: res.MessageID, Text: "gone\n\n" + overQuestion,
	}); err != nil {
		t.Fatalf("cleanup failure must not fail edit: %v", err)
	}
	if !strings.Contains(logs.String(), "clear ended card body") {
		t.Fatalf("expected a cleanup log, got %q", logs.String())
	}
	if strings.Contains(logs.String(), overQuestion) {
		t.Fatalf("log must not contain the card body: %q", logs.String())
	}
}

// The stored body is clipped to the host's takeDown bound (1200 runes +
// ellipsis), so a long question cannot exceed the record value limit.
func TestClipOverCardTextMatchesHostBound(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		raw := rapid.StringN(0, 2*overCardTextLimit, -1).Draw(t, "text")
		got := clipOverCardText(raw)
		trimmed := strings.TrimSpace(raw)
		runes := []rune(trimmed)
		if len(runes) <= overCardTextLimit {
			if got != trimmed {
				t.Fatalf("short text must be trimmed verbatim: %q vs %q", got, trimmed)
			}
			return
		}
		if len([]rune(got)) != overCardTextLimit+1 {
			t.Fatalf("clipped length = %d runes, want %d", len([]rune(got)), overCardTextLimit+1)
		}
		if !strings.HasSuffix(got, "…") || !strings.HasPrefix(got, string(runes[:overCardTextLimit])) {
			t.Fatalf("clipped text must be the first %d runes plus ellipsis: %q", overCardTextLimit, got)
		}
	})
}
