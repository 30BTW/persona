package missingreply

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestMissingReplyLedgerAndNoticeReload(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, cleanup, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	d, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	h := &fakeHost{FakeBase: platformtest.NewBase(t)}
	h.SetStore(d)
	h.SetHello(assistantwire.Hello{Locale: "en"})
	// One follow-up spends the budget here, also where the owner can configure it.
	if err := d.PutSetting(ctx, "assistant", map[string]any{"empty_turn_nudge_max_attempts": 1}); err != nil {
		t.Fatal(err)
	}
	const machine = "server"
	const input = "owner-1"
	const item = "u1#0"
	failedReply := i18n.T(h.Lang(ctx), "injected.answer_again_failed")
	body := assistantwire.FeedNoticeBody{Text: failedReply}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("turn from before the start", func(t *testing.T) {
		if err := d.AdoptConversation(ctx, machine, "chat-old", "segment-old", "claude", "source-one"); err != nil {
			t.Fatal(err)
		}
		if err := d.RecordOwnerTurnInput(ctx, machine, "chat-old", input, 1, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		h.page = []proto.Item{{ID: item, Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: input, Text: "owner input"}}
		c := NewWired(h, h, WithManagerStart(time.Now().Add(time.Minute)), WithHistorySource(h.HistorySource), WithQueuedFor(h.QueuedFor),
			WithHeldBy(h.HeldBy), WithAppendFeedOnce(h.AppendFeedOnce), WithSendParams(h.SendParams), WithClaimReply(h.ClaimReply))
		c.RecoverSettled(ctx, machine, proto.Session{SessionID: "chat-old", Status: proto.StatusIdle})
		if h.sends != 0 || h.claims != 0 || len(h.feed) != 0 {
			t.Fatalf("ordinary recovery handled a pre-start turn: sent=%d claims=%d notices=%d", h.sends, h.claims, len(h.feed))
		}
	})
	for _, mode := range []string{"ordinary retry exhausted", "existing notice from earlier manager"} {
		t.Run(mode, func(t *testing.T) {
			chat := "chat-" + mode
			if err := d.AdoptConversation(ctx, machine, chat, "segment-"+mode, "claude", "source-one"); err != nil {
				t.Fatal(err)
			}
			if err := d.RecordOwnerTurnInput(ctx, machine, chat, input, 1, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			rows, err := d.RecoverableTurns(ctx, machine, chat, 10)
			if err != nil || len(rows) != 1 {
				t.Fatalf("turns=%d err=%v", len(rows), err)
			}
			id := replyNoticeID(machine, chat, item)
			var published []assistantwire.FeedItem
			publish := func(_ context.Context, _ string, item assistantwire.FeedItem) {
				published = append(published, item)
			}
			if mode == "ordinary retry exhausted" {
				h.page = []proto.Item{
					{ID: item, Seq: 1, Role: "user", Kind: proto.KindText, ClientMsgID: input, Text: "owner input"},
					{ID: "u2#0", Seq: 2, Role: "user", Kind: proto.KindText, Text: prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "en"})},
					{ID: "a3#0", Seq: 3, Role: "assistant", Kind: proto.KindThinking, Text: "No response requested."},
				}
				c := NewWired(h, h, WithHistorySource(h.HistorySource), WithQueuedFor(h.QueuedFor), WithHeldBy(h.HeldBy),
					WithNoticePublisher(publish), WithAppendFeedOnce(h.AppendFeedOnce))
				c.RecoverSettled(ctx, machine, proto.Session{SessionID: chat, Status: proto.StatusIdle})
				if len(published) != 1 {
					t.Fatalf("ordinary notices broadcast=%d, want 1", len(published))
				}
			} else if err := d.AppendFeed(ctx, db.FeedRow{ID: id, Conversation: chat, At: time.Now().UTC(), Kind: assistantwire.FeedNotice, Body: raw}); err != nil {
				t.Fatal(err)
			}
			publishedBeforeRestart := len(published)
			pending, err := d.RecoverableTurns(ctx, machine, chat, 10)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "ordinary retry exhausted" && len(pending) != 0 {
				t.Errorf("ordinary notice left %d turns for the restart scan", len(pending))
			}
			// Even a stale reconciliation snapshot cannot publish conflicting content.
			if _, err := RestartNotice(h, publish)(ctx, rows[0], "interrupted", item); err != nil {
				t.Fatal(err)
			}
			if len(published) != publishedBeforeRestart {
				t.Errorf("restart broadcast a conflicting notice, count %d -> %d", publishedBeforeRestart, len(published))
			}
			reopened, err := db.Open(ctx, url, db.ManagerSet)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			feed, err := reopened.Feed(ctx, chat, time.Time{}, 10)
			if err != nil || len(feed) != 1 || feed[0].ID != id {
				t.Fatalf("reloaded feed=%v err=%v", feed, err)
			}
			var reloaded assistantwire.FeedNoticeBody
			if err := json.Unmarshal(feed[0].Body, &reloaded); err != nil || reloaded.Text != failedReply {
				t.Fatalf("reloaded text=%q want=%q err=%v", reloaded.Text, failedReply, err)
			}
			if publishedBeforeRestart > 0 {
				var live assistantwire.FeedNoticeBody
				if err := json.Unmarshal(published[0].Body, &live); err != nil || live.Text != reloaded.Text {
					t.Fatalf("live text=%q reloaded=%q err=%v", live.Text, reloaded.Text, err)
				}
			}
		})
	}
}
