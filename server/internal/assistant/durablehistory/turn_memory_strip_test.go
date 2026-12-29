package durablehistory

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type capturePutStore struct {
	*platformtest.MemStore
	slicedHistoryStore
	saved []db.ConversationPage
	item  *logwire.Item
	hist  *db.ConversationHistory
}

func (s *capturePutStore) ConversationHistory(context.Context, string, string) (*db.ConversationHistory, error) {
	return s.hist, nil
}

func (s *capturePutStore) PutConversationPage(_ context.Context, p db.ConversationPage) error {
	s.saved = append(s.saved, p)
	return nil
}

func (s *capturePutStore) ConversationItem(context.Context, string, string, string, string) (*logwire.Item, error) {
	return s.item, nil
}

func TestDurableHistoryStripsMemoryInjectionsOnWriteReadAndTurnOrigin(t *testing.T) {
	legacy := proto.TurnMemoryInjections{{Summary: "Old durable summary", Source: proto.MemoryInjectionSourceLocalKB}}

	// 1. Persisting via Remember must strip MemoryInjections before PutConversationPage.
	st := &capturePutStore{}
	c := New(fakeHost{platformtest.NewBase(t)})
	to := 2
	err := c.Remember(t.Context(), st, "box", "chat-1", nil, Params{SessionID: "chat-1"}, Page{
		History: "gen-1",
		ToSeq:   &to,
		Items: []proto.Item{
			{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "hello", MemoryInjections: legacy},
			{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "world"},
		},
	}, 1)
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if len(st.saved) != 1 || len(st.saved[0].Items) != 2 {
		t.Fatalf("saved pages = %+v, want 1 page with 2 items", st.saved)
	}
	if len(st.saved[0].Items[0].MemoryInjections) != 0 || st.saved[0].Items[0].Text != "hello" {
		t.Fatalf("Remember persisted legacy capsule: %+v", st.saved[0].Items[0])
	}

	// 2. Reading legacy stored rows via historyPage + multi-batch durableTurnOrigin strips both items and turn_origin.
	const total = 2050
	rows := make([]logwire.Item, 0, total)
	rows = append(rows, logwire.Item{
		Complete: true,
		Item:     proto.Item{ID: "u-open#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "open turn", ClientMsgID: "c1", MemoryInjections: legacy},
	})
	for seq := 2; seq <= total; seq++ {
		if seq == total {
			rows = append(rows, logwire.Item{
				Complete: true,
				Item:     proto.Item{ID: "q-tail#0", Seq: seq, Role: "user", Kind: proto.KindText, Text: "queued tail", Queued: true, ClientMsgID: "c2", MemoryInjections: legacy},
			})
			continue
		}
		rows = append(rows, logwire.Item{
			Complete: true,
			Item:     proto.Item{ID: fmt.Sprintf("a-%d#0", seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "step"},
		})
	}
	tail := total
	h := &db.ConversationHistory{
		MachineID: "box",
		SessionID: "chat-1",
		History:   "gen-1",
		Coverage:  []logwire.Range{{From: 0, Through: total}},
		TailSeq:   &tail,
	}
	page, covPartial, _, ok := c.historyPage(t.Context(), slicedHistoryStore{all: rows}, h, Params{SessionID: "chat-1", Turns: 1, LazyImages: true}, true, false)
	if !ok || covPartial {
		t.Fatalf("historyPage: ok=%v covPartial=%v", ok, covPartial)
	}
	for i, it := range page.Items {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("historyPage item[%d] leaked legacy capsule: %+v", i, it)
		}
	}
	if page.TurnOrigin == nil || !page.TurnOrigin.Complete || page.TurnOrigin.Opening == nil {
		t.Fatalf("TurnOrigin = %+v, want complete", page.TurnOrigin)
	}
	if len(page.TurnOrigin.Opening.MemoryInjections) != 0 || page.TurnOrigin.Opening.Text != "open turn" {
		t.Fatalf("TurnOrigin.Opening leaked capsule: %+v", page.TurnOrigin.Opening)
	}
	for i, it := range page.TurnOrigin.UserItems {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("TurnOrigin.UserItems[%d] leaked capsule: %+v", i, it)
		}
	}
	for i, it := range page.TurnOrigin.BriefItems {
		if len(it.MemoryInjections) != 0 {
			t.Fatalf("TurnOrigin.BriefItems[%d] leaked capsule: %+v", i, it)
		}
	}

	// 3. FinalizePage must strip MemoryInjections from both Items and TurnOrigin on live-fetched pages.
	open := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "open", MemoryInjections: legacy}
	finalized := FinalizePage(Page{
		Items: []proto.Item{open},
		TurnOrigin: &proto.TurnOrigin{
			Complete:   true,
			Opening:    &open,
			UserItems:  []proto.Item{open},
			BriefItems: []proto.Item{open},
		},
	}, Params{SessionID: "chat-1", LazyImages: true})
	if len(finalized.Items[0].MemoryInjections) != 0 || len(finalized.TurnOrigin.Opening.MemoryInjections) != 0 ||
		len(finalized.TurnOrigin.UserItems[0].MemoryInjections) != 0 || len(finalized.TurnOrigin.BriefItems[0].MemoryInjections) != 0 {
		t.Fatalf("FinalizePage leaked legacy capsule: %+v", finalized)
	}

	// 4. Single-item Answer("session.item") from durable store strips legacy MemoryInjections.
	base := platformtest.NewBase(t)
	stItem := &capturePutStore{
		MemStore: base.MemStore(),
		hist:     h,
		item:     &logwire.Item{Complete: true, Item: open},
	}
	base.SetStore(stItem)
	c2 := New(fakeHost{base})
	out, handled, err := c2.Answer(t.Context(), "box", "session.item", json.RawMessage(`{"session_id":"chat-1","item_id":"u1#0"}`))
	if err != nil || !handled {
		t.Fatalf("Answer(session.item) = (%s, %v, %v)", out, handled, err)
	}
	var got proto.Item
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal session.item: %v", err)
	}
	if len(got.MemoryInjections) != 0 || got.Text != "open" {
		t.Fatalf("Answer(session.item) leaked legacy capsule: %+v", got)
	}
}

func TestDurableHistoryMemoryStripRapid(t *testing.T) {
	maxItems := 10
	if testing.Short() {
		maxItems = 4
	}
	sources := []proto.MemoryInjectionSource{
		proto.MemoryInjectionSourceLocalKB,
		proto.MemoryInjectionSourceExtension,
		proto.MemoryInjectionSourceProjectShared,
	}
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, maxItems).Draw(rt, "n")
		items := make([]proto.Item, 0, n)
		for i := range n {
			it := proto.Item{
				ID:     fmt.Sprintf("u-%d#0", i),
				Seq:    i + 1,
				Role:   rapid.SampledFrom([]string{"user", "assistant"}).Draw(rt, fmt.Sprintf("role_%d", i)),
				Kind:   proto.KindText,
				Text:   fmt.Sprintf("body-%d", i),
				Queued: rapid.Bool().Draw(rt, fmt.Sprintf("queued_%d", i)),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("dirty_%d", i)) {
				it.MemoryInjections = proto.TurnMemoryInjections{{
					Summary: fmt.Sprintf("legacy-%d", i),
					Source:  rapid.SampledFrom(sources).Draw(rt, fmt.Sprintf("src_%d", i)),
				}}
			}
			items = append(items, it)
		}
		st := &capturePutStore{}
		c := New(fakeHost{platformtest.NewBase(t)})
		to := n
		if err := c.Remember(context.Background(), st, "box", "chat-prop", nil, Params{SessionID: "chat-prop"}, Page{
			History: "gen-prop",
			ToSeq:   &to,
			Items:   items,
		}, 1); err != nil {
			rt.Fatalf("Remember: %v", err)
		}
		for _, page := range st.saved {
			for i, it := range page.Items {
				if len(it.MemoryInjections) != 0 {
					rt.Fatalf("Remember persisted item[%d] capsule: %+v", i, it)
				}
				if it.Text != items[i].Text {
					rt.Fatalf("Remember altered item[%d] text", i)
				}
			}
		}
		open := items[0]
		finalized := FinalizePage(Page{
			Items: items,
			TurnOrigin: &proto.TurnOrigin{
				Complete:   true,
				Opening:    &open,
				UserItems:  items,
				BriefItems: items,
			},
		}, Params{SessionID: "chat-prop", LazyImages: true})
		for i, it := range finalized.Items {
			if len(it.MemoryInjections) != 0 {
				rt.Fatalf("FinalizePage item[%d] leaked capsule", i)
			}
		}
		if finalized.TurnOrigin != nil {
			if finalized.TurnOrigin.Opening != nil && len(finalized.TurnOrigin.Opening.MemoryInjections) != 0 {
				rt.Fatalf("FinalizePage TurnOrigin.Opening leaked capsule")
			}
			for i, it := range finalized.TurnOrigin.UserItems {
				if len(it.MemoryInjections) != 0 {
					rt.Fatalf("FinalizePage TurnOrigin.UserItems[%d] leaked capsule", i)
				}
			}
			for i, it := range finalized.TurnOrigin.BriefItems {
				if len(it.MemoryInjections) != 0 {
					rt.Fatalf("FinalizePage TurnOrigin.BriefItems[%d] leaked capsule", i)
				}
			}
		}
	})
}
