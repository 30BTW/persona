//go:build !assistant_shard || assistant_inbox

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// larkDM is the Feishu plugin's thing for a private chat with new messages from Alice: last is the newest position,
// lines the context's message lines (as the plugin writes them).
func larkDM(feed, start, last string, count int, at time.Time, lines ...string) connector.InboxThing {
	block, _ := json.Marshal(InboxLark{AccountID: 1, FeedID: feed, StartPosition: start})
	ctx := "飞书私聊（Alice）的新消息："
	for _, l := range lines {
		ctx += "\n[11-05 10:00] Alice：" + l
	}
	return connector.InboxThing{Thread: "chat:" + feed, Kind: KindDM, Title: "Alice", Sender: "Alice", Preview: lines[len(lines)-1],
		Context: ctx, At: at, Last: last, Extra: &connector.ThingExtra{Source: "lark", Account: "feishu", AccountName: "飞书",
			Count: count, RuleTier: record.TierAction, Lark: block}}
}

func larkItem(h *inboxHub, feed string) *record.InboxItem {
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	for _, it := range h.Service.inbox.look().Items() {
		if it.Lark != nil && it.Lark.FeedID == feed && it.Open() {
			return it
		}
	}
	return nil
}

// A Feishu DM from arrival to the reply: one received entry a batch (how many, who, the messages, where the batch
// starts), the triage with its tier, reason and urgency, the second batch, the reply sent.
func TestInboxChainFromArrivalToReply(t *testing.T) {
	ctx := context.Background()
	_, model := newTriageModel(t, "ok", `{"tier":"action","summary":"Alice 问报价","reason":"私聊直接提问","urgent":true}`)
	lark := &extensionLark{}
	h, _ := admitHub(t, model, lark)
	now := time.Now().Add(-time.Minute)
	lark.things = []connector.InboxThing{larkDM("f1", "100", "102", 3, now, "在吗", "客户催报价了", "周五前能给报价吗？")}
	collectAndAdmit(h)
	it := larkItem(h, "f1")
	if it == nil {
		t.Fatal("no item")
	}
	h.Service.inbox.Hold()
	got := it.Listed()
	h.Service.inbox.Release()
	if len(got.Chain) != 2 || got.Chain[0].Kind != record.ChainReceived || got.Chain[1].Kind != record.ChainTriaged {
		t.Fatalf("chain: %+v", got.Chain)
	}
	r := got.Chain[0]
	if r.Count != 3 || r.Sender != "Alice" || r.Text != "收到 3 条新消息 · Alice" || r.Link == nil || r.Link.Type != record.LinkSource ||
		r.Link.Position != "100" || len(r.Messages) != 3 || r.Messages[2].Text != "周五前能给报价吗？" || r.ID != "c1" {
		t.Fatalf("received: %+v", r)
	}
	if tr := got.Chain[1]; tr.Text != "分拣：需要你（急）" || tr.Detail != "需要你 · 私聊直接提问" || tr.Link != nil {
		t.Fatalf("triaged: %+v", tr)
	}
	if !got.Urgent || got.Status != StatusAction {
		t.Fatalf("urgent %v, status %q", got.Urgent, got.Status)
	}

	// Two more messages: one entry for the batch, starting after what was there.
	lark.things = []connector.InboxThing{larkDM("f1", "100", "104", 5, now.Add(30*time.Second), "在吗", "客户催报价了", "周五前能给报价吗？", "顺便", "合同也看下")}
	collectAndAdmit(h)
	waitTriage(h)
	h.Service.inbox.Hold()
	kinds := chainKinds(it)
	second := it.Chain[2]
	h.Service.inbox.Release()
	if len(kinds) != 3 || kinds[2] != record.ChainReceived {
		t.Fatalf("after the second batch (same tier: no new triaged entry): %v", kinds)
	}
	if second.Count != 2 || second.Link.Position != "103" || len(second.Messages) != 2 || second.Messages[0].Text != "顺便" {
		t.Fatalf("second batch: %+v", second)
	}

	if _, err := h.Service.replyInbox(ctx, it.ID, "周四给你"); err != nil {
		t.Fatal(err)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	last := it.Chain[len(it.Chain)-1]
	if last.Kind != ChainSent || last.Text != "发了飞书消息" || last.Link == nil || last.Link.Position != "104" || it.DoneBy != "replied" {
		t.Fatalf("sent: %+v, done by %q", last, it.DoneBy)
	}
}

func waitTriage(h *inboxHub) {
	h.Service.inbox.triaging.Lock()
	h.Service.inbox.triaging.Unlock() //nolint:staticcheck // waiting for the pass
}

// A reply the user wrote in Feishu itself files the item and says so; reading elsewhere or filing records "Done".
func TestInboxChainSelfReplyAndDone(t *testing.T) {
	_, model := newTriageModel(t, "ok", `{"tier":"action","summary":"Alice 问","reason":"私聊"}`)
	lark := &extensionLark{}
	h, _ := admitHub(t, model, lark)
	now := time.Now().Add(-time.Minute)
	lark.things = []connector.InboxThing{larkDM("f2", "1", "1", 1, now, "在吗")}
	collectAndAdmit(h)
	it := larkItem(h, "f2")
	done := larkDM("f2", "1", "1", 1, now, "在吗")
	done.Done = connector.DoneReplied
	lark.things = []connector.InboxThing{done}
	collectAndAdmit(h)
	h.Service.inbox.Hold()
	kinds, by, text := chainKinds(it), it.DoneBy, it.Chain[len(it.Chain)-1].Text
	h.Service.inbox.Release()
	if by != "replied" || kinds[len(kinds)-1] != record.ChainSelfReplied || text != "你在飞书里回复了" {
		t.Fatalf("self reply: by %q, %v %q", by, kinds, text)
	}

	lark.things = []connector.InboxThing{larkDM("f3", "1", "1", 1, now, "在吗")}
	collectAndAdmit(h)
	other := larkItem(h, "f3")
	if code, _ := inboxCall(t, h.routes(), "POST", "/api/v1/inbox/"+other.ID+"/done", `{"done":true}`); code != 200 {
		t.Fatal(code)
	}
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if e := other.Chain[len(other.Chain)-1]; e.Kind != record.ChainDone || e.Text != "你标了已处理" {
		t.Fatalf("done: %+v", e)
	}
}

// Items stored before chains list received and triaged from their fields, and keep them when something is added.
func TestInboxChainSynthesizedForOldItems(t *testing.T) {
	at := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	old := &record.InboxItem{ID: "mail:a:t:7", Source: "mail", Kind: record.KindMail, Title: "合同", Sender: "法务", Count: 2, Last: "8",
		StartedAt: at, UpdatedAt: at.Add(time.Hour), Tier: record.TierAction, Reason: "要你确认", Mail: &record.InboxMail{AccountID: "a", UIDs: []uint32{7, 8}}}
	c := old.Listed()
	if len(c.Chain) != 2 || c.Chain[0].Text != "收到 2 封邮件 · 法务" || c.Chain[0].Link.UID != 7 || c.Chain[1].Detail != "需要你 · 要你确认" ||
		c.Status != StatusAction {
		t.Fatalf("synthesized: %+v status %q", c.Chain, c.Status)
	}
	b := newInbox()
	b.look().Items()[old.ID] = old
	b.NoteSentLocked(old, at.Add(2*time.Hour))
	if k := chainKinds(old); len(k) != 3 || k[0] != record.ChainReceived || k[1] != record.ChainTriaged || k[2] != ChainSent || old.Chain[2].ID != "c3" {
		t.Fatalf("kept: %v %+v", k, old.Chain)
	}
	if old.Chain[2].Link.UID != 8 {
		t.Fatalf("a mail reply answers the newest: %+v", old.Chain[2].Link)
	}
}

// A mail batch after triage: the new mails only, linked at the first new one.
func TestInboxChainMail(t *testing.T) {
	now := time.Now()
	date := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	a := assistantwire.InboxMailAccount{ID: "a1", Email: "me@example.com"}
	b := newInbox()
	b.sources.Mail(a, []assistantwire.InboxMailSummary{{UID: 3, Subject: "周报", From: MailAddress{Name: "李四"}, Snippet: "第一封", Date: date(-2 * time.Hour)}}, now)
	var it *record.InboxItem
	for _, x := range b.look().Items() {
		it = x
		b.NoteTierLocked(x)
	}
	b.sources.Mail(a, []assistantwire.InboxMailSummary{
		{UID: 3, Subject: "周报", From: MailAddress{Name: "李四"}, Snippet: "第一封", Date: date(-2 * time.Hour)},
		{UID: 5, Subject: "Re: 周报", From: MailAddress{Email: "wang@example.com"}, Snippet: "补充", Date: date(-time.Hour)},
	}, now)
	if len(it.Chain) != 3 {
		t.Fatalf("chain: %+v", it.Chain)
	}
	e := it.Chain[2]
	if e.Count != 1 || e.Link.UID != 5 || len(e.Messages) != 1 || e.Messages[0].Sender != "wang@example.com" || e.Messages[0].Text != "补充" ||
		e.Text != "收到 1 封邮件 · wang@example.com" {
		t.Fatalf("second batch: %+v", e)
	}
}

// Messages that join an event being handled follow it: its tier and words stay whatever the model says of the batch.
func TestInboxMergeFollowsHandledEvent(t *testing.T) {
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	ev := &record.InboxItem{ID: "lark:ev1", Source: "lark", Title: "报价", Summary: "客户要报价", Tier: record.TierAction, Last: "m1", Count: 1,
		Handling: &InboxHandling{Owner: record.HandlingOwner, State: record.HandlingWaiting}, Group: &InboxGroup{Connector: "lark", Thread: "chat:g"}}
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[ev.ID] = ev
	h.Service.inbox.Release()
	c := assistantwire.InboxSource{ID: "lark", Name: "飞书"}
	thing := connector.InboxThing{ID: ev.ID, Thread: "chat:g", Kind: KindGroup, Title: "x", Last: "m2", At: time.Now()}
	putEvent(h.Service, c, "chat:g", source.Plan(ev.ID, "m2").Worded("闲聊", "无关", "").Ranked(TierNoise, "", false), thing, true)
	h.Service.inbox.Hold()
	defer h.Service.inbox.Release()
	if ev.Tier != record.TierAction || ev.Title != "报价" || ev.Summary != "客户要报价" || ev.Count != 2 {
		t.Fatalf("the event moved: %+v", ev)
	}
	if k := chainKinds(ev); k[len(k)-1] != record.ChainReceived {
		t.Fatalf("chain: %v", k)
	}
}

// A connector's item that grew out of another source's item relates the two, both ways.
func TestInboxRelatedAcrossAtoms(t *testing.T) {
	b := newHeldInbox()
	mail := &record.InboxItem{ID: "mail:1", Source: "mail", Title: "评审材料", Mail: &record.InboxMail{AccountID: "a", Thread: "t"}}
	chat := &record.InboxItem{ID: "lark:1", Source: "lark", Title: "王五", Lark: &InboxLark{FeedID: "f"}}
	same := &record.InboxItem{ID: "lark:2", Source: "lark", Title: "王五", Lark: &InboxLark{FeedID: "f"}}
	b.look().Items()[mail.ID], b.look().Items()[chat.ID], b.look().Items()[same.ID] = mail, chat, same
	b.OfferParent(chat, &record.InboxParent{Kind: ledger.ParentInbox, ID: mail.ID, By: ledger.ParentByConnector})
	if len(chat.Related) != 1 || chat.Related[0] != (record.InboxRelated{ID: "mail:1", Title: "评审材料", Source: "mail"}) || len(mail.Related) != 1 {
		t.Fatalf("related: %+v / %+v", chat.Related, mail.Related)
	}
	b.OfferParent(same, &record.InboxParent{Kind: ledger.ParentInbox, ID: chat.ID, By: ledger.ParentByContinues})
	if len(same.Related) != 0 {
		t.Fatalf("the same atom is not related: %+v", same.Related)
	}
}

// The chain keeps the newest chainMax entries, their ids going on.
func TestInboxChainKeepsTheNewest(t *testing.T) {
	b := newInbox()
	it := &record.InboxItem{ID: "x", Lark: &InboxLark{FeedID: "f"}, Last: "1"}
	b.bare().NoteReceived(it, source.Seen{}, nil)
	for range chainMax + 5 {
		b.NoteSentLocked(it, time.Now())
	}
	if len(it.Chain) != chainMax || it.Chain[len(it.Chain)-1].ID != "c56" {
		t.Fatalf("%d entries, last %s", len(it.Chain), it.Chain[len(it.Chain)-1].ID)
	}
	if i18n.T(i18n.En, "assistant-inbox_chain.received_from", i18n.Args{"count": 1, "sender": "A"}) != "1 new message · A" {
		t.Fatal("en plural")
	}
}

func chainMergeItem(at time.Time) *record.InboxItem {
	return &record.InboxItem{ID: "merge", Source: "chat", Kind: KindGroup, Title: "Topic", Sender: "Alice", Count: 1, Last: "1",
		StartedAt: at, UpdatedAt: at, Connector: &InboxConnector{Thread: "thread", URL: "https://example.com/first"}}
}

func chainMergeMessages(from, to int) []InboxChainMessage {
	out := make([]InboxChainMessage, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, InboxChainMessage{Sender: "Alice", Text: fmt.Sprintf("message-%d", i)})
	}
	return out
}

func TestInboxChainMergedReceivedInvalidatesList(t *testing.T) {
	h := newInboxHub(t)
	if err := h.Service.inboxReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	it := chainMergeItem(at)
	h.Service.inbox.Hold()
	h.Service.inbox.look().Items()[it.ID] = it
	h.Service.inbox.bare().NoteReceived(it, source.Seen{}, chainMergeMessages(1, 1))
	h.Service.inbox.Release()

	listed := func() record.InboxItem {
		t.Helper()
		raws, _, _, ok := h.Service.inbox.ListBytes(inboxListing(true), false, nil)
		if !ok {
			t.Fatal("list encoding failed")
		}
		for _, raw := range raws {
			var got record.InboxItem
			if json.Unmarshal(raw, &got) == nil && got.ID == it.ID {
				return got
			}
		}
		t.Fatal("item missing from list")
		return record.InboxItem{}
	}
	if got := listed(); len(got.Chain) != 1 || got.Chain[0].Count != 1 {
		t.Fatalf("before merge: %+v", got.Chain)
	}

	h.Service.inbox.Hold()
	prev := source.SeenOf(it)
	it.Count, it.Last, it.UpdatedAt = 2, "2", at.Add(time.Minute)
	h.Service.inbox.bare().NoteReceived(it, prev, chainMergeMessages(2, 2))
	h.Service.inbox.Release()
	if got := listed(); len(got.Chain) != 1 || got.Chain[0].Count != 2 || len(got.Chain[0].Messages) != 2 {
		t.Fatalf("list kept the entry before the merge: %+v", got.Chain)
	}
}
