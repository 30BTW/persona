package echomatch

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestRestoredStartBindings(t *testing.T) {
	var b Bindings
	input := proto.Item{Role: "user", Kind: proto.KindText, ID: "first#0", Text: "inspect the report"}
	media := proto.Item{Role: "user", Kind: proto.KindImage, ID: "first#1"}
	later := input
	later.ID = "other#0"
	page := []proto.Item{media, input, later}
	if &b.Apply(page)[0] != &page[0] {
		t.Fatal("empty bindings copied the page")
	}
	src := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "peer"}
	b.Bind("first", nil, "original", src, true)
	got := b.Apply(page)
	if got[0].ClientMsgID != "original" || got[1].ClientMsgID != "original" || got[1].Source != src || got[2].ClientMsgID != "" {
		t.Fatal("input identity did not stay on the matched line")
	}
	if page[0].ClientMsgID != "" || page[1].Source != nil || &got[0] != &b.Apply(got)[0] {
		t.Fatal("mutated original or copied a previously tagged page")
	}
	page[1].ClientMsgID = "native"
	got = b.Apply(page)
	if &got[0] != &page[0] || got[1].ClientMsgID != "native" || got[0].ClientMsgID != "" || got[0].Source != nil {
		t.Fatal("a start replaced or split an explicit native identity")
	}
}

func TestRestoredStartParts(t *testing.T) {
	var b Bindings
	b.Bind("merged", []string{"merged#0", "merged#1"}, "started", nil, true)
	b.Bind("merged", []string{"merged#2"}, "later", nil, false)
	page := []proto.Item{
		{ID: "merged#0", ClientMsgID: "native", Role: "user", Kind: proto.KindText},
		{ID: "merged#1", Role: "user", Kind: proto.KindImage},
		{ID: "merged#2", Role: "user", Kind: proto.KindText},
		{ID: "merged#3", Role: "user", Kind: proto.KindText},
	}
	got := b.Apply(page)
	if got[0].ClientMsgID != "native" || got[1].ClientMsgID != "" || got[2].ClientMsgID != "later" || got[3].ClientMsgID != "" {
		t.Fatal("a conflicting start affected another send")
	}
}

func TestApplyMemoryInjections(t *testing.T) {
	mem := []proto.TurnMemoryInjection{
		{Summary: "Prefer concise replies", Source: proto.MemoryInjectionSourceLocalKB},
	}
	page := []proto.Item{
		{ID: "u1#0", Role: "user", Kind: proto.KindImage, ClientMsgID: "c1"},
		{ID: "u1#1", Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Text: "hello"},
		{ID: "u1#2", Role: "user", Kind: proto.KindText, ClientMsgID: "c1", Text: "extra"},
		{ID: "a1#0", Role: "assistant", Kind: proto.KindText, ClientMsgID: "c1", Text: "hi"},
	}
	if &ApplyMemoryInjections(page, nil)[0] != &page[0] {
		t.Fatal("empty map copied slice")
	}
	got := ApplyMemoryInjections(page, map[string][]proto.TurnMemoryInjection{"c1": mem})
	if len(got[0].MemoryInjections) != 0 || len(got[1].MemoryInjections) != 1 || len(got[2].MemoryInjections) != 0 || len(got[3].MemoryInjections) != 0 {
		t.Fatalf("unexpected memory injection placement: %+v", got)
	}
	if len(page[1].MemoryInjections) != 0 {
		t.Fatal("mutated input slice")
	}
}

func TestRecordedTurnMemoriesStoreAndOverlay(t *testing.T) {
	var st TurnMemories
	now := time.Now()
	var env struct {
		Memories proto.TurnMemoryInjections `json:"memory_injections"`
	}
	if err := json.Unmarshal([]byte(`{"text":"snap","memory_injections":[{"summary":"Use targeted tests","source":"local_kb"}]}`), &env); err != nil {
		t.Fatal(err)
	}
	st.Record("first", "c-live", env.Memories, now)
	env.Memories[0].Summary = "changed"
	page := []proto.Item{
		{ID: "u1#0", Role: "user", Kind: proto.KindText, ClientMsgID: "c-live", Text: "status?"},
		{ID: "a1#0", Role: "assistant", Kind: proto.KindText, Text: "ok"},
	}
	got := st.Apply("first", page, now.Add(time.Second))
	if len(got[0].MemoryInjections) != 1 || got[0].MemoryInjections[0].Summary != "Use targeted tests" || got[0].MemoryInjections[0].Source != proto.MemoryInjectionSourceLocalKB {
		t.Fatalf("unexpected overlaid memories: %+v", got[0].MemoryInjections)
	}
	if len(page[0].MemoryInjections) != 0 {
		t.Fatal("mutated input slice")
	}
	// Empty re-read clears stale memories for that client_msg_id.
	st.Record("first", "c-live", nil, now.Add(2*time.Second))
	cleared := st.Apply("first", page, now.Add(3*time.Second))
	if &cleared[0] != &page[0] || len(cleared[0].MemoryInjections) != 0 {
		t.Fatalf("expected cleared entry to leave page untouched: %+v", cleared[0].MemoryInjections)
	}
}

func TestTurnMemoriesDoNotCrossSessions(t *testing.T) {
	var st TurnMemories
	now := time.Now()
	page := []proto.Item{{Role: "user", Kind: proto.KindText, ClientMsgID: "reused"}}
	st.Record("first", "reused", proto.TurnMemoryInjections{{Summary: "first session"}}, now)
	if got := st.Apply("second", page, now); len(got[0].MemoryInjections) != 0 {
		t.Fatal("a second session with the same client message ID received private memory")
	}
	st.Record("second", "reused", proto.TurnMemoryInjections{{Summary: "second session"}}, now)
	for _, scope := range []string{"first", "second"} {
		got := st.Apply(scope, page, now)
		if len(got[0].MemoryInjections) != 1 || got[0].MemoryInjections[0].Summary != scope+" session" {
			t.Fatal(scope)
		}
	}
	if got := st.Apply("first", page, now.Add(turnMemoryTTL+time.Second)); len(got[0].MemoryInjections) != 0 {
		t.Fatal("expired memory retained")
	}
	page[0].Withdrawn = true
	if got := st.Apply("second", page, now); len(got[0].MemoryInjections) != 0 {
		t.Fatal("withdrawn message annotated")
	}
}
