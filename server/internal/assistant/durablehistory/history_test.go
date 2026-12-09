package durablehistory

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakeHost is a Host on platformtest's base that knows of no machine, setting or logical conversation.
type fakeHost struct{ *platformtest.FakeBase }

func (fakeHost) ConversationAvailable(context.Context, string, string) error { return nil }
func (fakeHost) Eligible(context.Context, string, string) bool               { return false }
func (fakeHost) ListedSession(context.Context, string, string) (proto.Session, bool) {
	return proto.Session{}, false
}
func (fakeHost) ListedSessions(context.Context, string) ([]proto.Session, bool) { return nil, false }
func (fakeHost) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return nil, nil
}
func (fakeHost) ObserveLogical(context.Context, string, string, string, string, int, int64) error {
	return nil
}
func (fakeHost) PhysicalAliases(machine string) []string { return []string{machine} }
func (fakeHost) SameMachine(a, b string) bool            { return a == b }
func (fakeHost) Shadows(context.Context) func(string, string) bool {
	return func(string, string) bool { return false }
}

func TestNewTakesNoService(t *testing.T) {
	c := New(fakeHost{platformtest.NewBase(t)})
	if c.DB(t.Context()) != nil {
		t.Fatal("a store that keeps no pages has no durable history")
	}
	if c.Wakes() != nil {
		t.Fatal("the loop's channel exists before the first wake")
	}
	c.Wake()
	c.Wake() // a second wake while one waits is dropped, not blocked on
	if w := c.Wakes(); w == nil || len(w) != 1 {
		t.Fatalf("after two wakes the loop's channel holds %v, want one", w)
	}
	if c.Dirty("server", "main-chat") {
		t.Fatal("a conversation nothing was told of is dirty")
	}
	c.MarkChanged("server", "main-chat")
	if !c.Dirty("server", "main-chat") || c.Dirty("server", "other") {
		t.Fatal("a rewind marks exactly its own conversation dirty")
	}
}

func TestDeletedConversationRefusals(t *testing.T) {
	for _, err := range []error{db.ErrConversationDeleted, fmt.Errorf("read: %w", db.ErrConversationDeleted),
		&rpc.Error{Code: "conversation_deleted"}} {
		if !IsConversationDeleted(err) {
			t.Errorf("%v is a deleted conversation's refusal", err)
		}
	}
	if IsConversationDeleted(&rpc.Error{Code: "conversation_busy"}) || IsConversationDeleted(nil) {
		t.Error("only a deletion is a deleted conversation's refusal")
	}
}

func TestPartialPageKeepsItsItemsAndEnd(t *testing.T) {
	to := 7
	raw, _ := json.Marshal(Page{Items: []proto.Item{{ID: "a", Seq: 9}}, History: "h1", ToSeq: &to})
	var got Page
	if err := json.Unmarshal(partialHistoryPage(raw), &got); err != nil {
		t.Fatal(err)
	}
	if !got.Partial || !got.Fallback || got.History != "h1" || len(got.Items) != 1 || got.endSeq() != 9 {
		t.Fatalf("partial page %+v, want the same page marked partial and fallback, ending at 9", got)
	}
	if string(partialHistoryPage(json.RawMessage(`not json`))) != "not json" {
		t.Fatal("a page that does not decode is answered as it was")
	}
}
