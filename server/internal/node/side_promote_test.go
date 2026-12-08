package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSidePromotionPreservesConversation(t *testing.T) {
	n, dir, parent := forkFixture(t)
	id, err := n.fork(t.Context(), parent, "")
	if err != nil {
		t.Fatal(err)
	}
	n.markSide(id, parent)
	path := filepath.Join(dir, id+".jsonl")
	before, _ := os.ReadFile(path)
	if _, err := request(t, n, "session.side_promote", map[string]any{"session_id": id}); err != nil {
		t.Fatal(err)
	}
	st, _ := n.state.get(id)
	if st.SideOf != "" || !st.SidePromoted {
		t.Fatalf("not promoted: %+v", st)
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Fatal("promotion changed the transcript")
	}
	if _, err := n.promoteSide(t.Context(), id, false); err != nil {
		t.Fatalf("retry failed: %v", err)
	}
	if _, err := n.promoteSide(t.Context(), parent, false); rpcCode(err) != "side_unsupported" {
		t.Fatalf("ordinary session accepted: %v", err)
	}
	if links := n.state.sideLinks(); links[id] != "" {
		t.Fatalf("still linked: %v", links)
	}
}

func TestAsidePromotionRefusesBusyAndWrongKind(t *testing.T) {
	n, _, parent := forkFixture(t)
	id, err := n.fork(t.Context(), parent, "")
	if err != nil {
		t.Fatal(err)
	}
	n.markSide(id, parent)
	n.state.update(id, func(st *sessionState) bool {
		st.Origin, st.OriginKnown, st.RuntimeAssistant = originAside, true, true
		return true
	})
	if _, err := n.promoteSide(t.Context(), id, false); rpcCode(err) != "side_unsupported" {
		t.Fatalf("Agent route accepted an Assistant side: %v", err)
	}
	n.procs[id] = &assistantProc{id: id, busy: true}
	if _, err := n.promoteSide(t.Context(), id, true); rpcCode(err) != "conversation_busy" {
		t.Fatalf("busy promotion: %v", err)
	}
	delete(n.procs, id)
	st, _ := n.state.get(id)
	if st.Origin != originAside || st.SideOf != parent {
		t.Fatalf("refusal changed origin/link: %+v", st)
	}
	if _, err := n.promoteSide(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	st, _ = n.state.get(id)
	if st.Origin != "user" || st.SideOf != "" || st.IsMain {
		t.Fatalf("ordinary chat state: %+v", st)
	}
}
