package durablehistory

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type retryOnChangedStore struct {
	*pageStore
	failOnce atomic.Bool
	reads    atomic.Int32
}

func (s *retryOnChangedStore) ConversationItems(ctx context.Context, machine, session, history string, after, through, limit int, newest bool) ([]logwire.Item, error) {
	s.reads.Add(1)
	if s.failOnce.CompareAndSwap(true, false) {
		return nil, db.ErrConversationHistoryChanged
	}
	return s.pageStore.ConversationItems(ctx, machine, session, history, after, through, limit, newest)
}

func TestHistoryPageRetriesTransientHistoryChangedWithoutPressureOrSourceFallback(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	ctx := t.Context()
	const sid = "retry-changed-chat"
	items := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Hello"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "World"},
	}
	if err := st.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "pc", SessionID: sid, History: "h1", Revision: 10, ThroughSeq: 2, Tail: true, Items: items,
	}); err != nil {
		t.Fatal(err)
	}
	wrapped := &retryOnChangedStore{pageStore: st}
	wrapped.failOnce.Store(true)
	host.SetStore(wrapped)
	host.setSession(proto.Session{SessionID: sid, Assistant: true, Rev: 10})

	raw, _ := json.Marshal(Params{SessionID: sid, Turns: 2, LazyImages: true})
	out, handled, err := c.Answer(ctx, "pc", assistantwire.DeviceSessionItems, raw)
	if err != nil || !handled {
		t.Fatalf("Answer handled=%v err=%v", handled, err)
	}
	var page Page
	if err := json.Unmarshal(out, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.Items[0].ID != "u1#0" || page.Items[1].ID != "a1#0" {
		t.Fatalf("unexpected page items: %+v", page.Items)
	}
	if got := wrapped.reads.Load(); got != 2 {
		t.Fatalf("ConversationItems reads = %d, want 2 (1 conflict + 1 retry)", got)
	}
	if calls := node.snapshot(); len(calls) != 0 {
		t.Fatalf("expected 0 node source fallbacks after retry, got %d", len(calls))
	}
	for _, msg := range host.Logs() {
		if strings.Contains(msg, "took over its bound") {
			t.Fatalf("transient ErrConversationHistoryChanged falsely logged timeout pressure: %s", msg)
		}
	}
}

func TestHistoryUserInputsActiveConversationUsesDeltaCatchUpInsteadOfFullScan(t *testing.T) {
	c, host, node, st := newDeltaFixture(t)
	ctx := t.Context()
	const sid = "active-user-inputs-chat"
	seed := []proto.Item{
		{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "First prompt"},
		{ID: "a1#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "First reply"},
	}
	if err := st.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "pc", SessionID: sid, History: "h1", Revision: 100, ThroughSeq: 2, Tail: true, Items: seed,
	}); err != nil {
		t.Fatal(err)
	}
	// Session moved to Rev 200 (active conversation) while durable history is at Rev 100.
	host.setSession(proto.Session{SessionID: sid, Assistant: true, Rev: 200})

	node.setAnswer(func(_ context.Context, p Params) (any, error) {
		if p.UserInputs {
			t.Errorf("fell back to full node user_inputs scan: %+v", p)
		}
		if p.After == nil || *p.After != 2 {
			t.Fatalf("expected incremental after_seq=2 delta call, got %+v", p)
		}
		from, to := 2, 4
		return Page{
			History: "h1",
			FromSeq: &from,
			ToSeq:   &to,
			Items: []proto.Item{
				{ID: "u2#0", Seq: 3, Role: "user", Kind: proto.KindText, Text: "Second prompt"},
				{ID: "a2#0", Seq: 4, Role: "assistant", Kind: proto.KindText, Text: "Second reply"},
			},
		}, nil
	})

	raw, _ := json.Marshal(Params{SessionID: sid, UserInputs: true, MetaOnly: true, Highlights: true})
	out, handled, err := c.Answer(ctx, "pc", assistantwire.DeviceSessionItems, raw)
	if err != nil || !handled {
		t.Fatalf("user_inputs Answer handled=%v err=%v", handled, err)
	}
	var idx proto.UserInputIndex
	if err := json.Unmarshal(out, &idx); err != nil {
		t.Fatal(err)
	}
	if idx.Total != 2 || len(idx.Inputs) != 2 || idx.Inputs[0].ID != "u1#0" || idx.Inputs[1].ID != "u2#0" {
		t.Fatalf("unexpected user input index: %+v", idx)
	}
	if len(node.deltaCalls()) != 1 || len(node.fullCalls()) != 0 {
		t.Fatalf("expected 1 delta call and 0 full calls, got delta=%d full=%d", len(node.deltaCalls()), len(node.fullCalls()))
	}
}
