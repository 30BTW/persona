//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDirectionClearFirstContext(t *testing.T) {
	ctx := t.Context()
	s, _, _ := clearTestFixture(t, proto.StatusIdle, true)
	todo, err := s.createTodo(ctx, "Latest direction work", "", "lead-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.createTodo(ctx, "Other direction work", "", "side-chat", ""); err != nil {
		t.Fatal(err)
	}
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	s.directions.mu.Lock()
	if !s.directionsLocked(ctx) {
		s.directions.mu.Unlock()
		t.Fatal("direction settings unavailable")
	}
	s.directions.m["lead-chat"] = &direction{Notes: "Latest direction instruction"}
	s.directions.mu.Unlock()
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{
		{Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "Respect the current decision", At: time.Now(), Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "Other project decision", At: time.Now(), Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"other-project"}, Personal: true}},
	}}
	s.live.mu.Lock()
	s.live.snap = &prompts.Snapshot{Tasks: []prompts.SnapshotTask{{Title: "Old cached direction work", Owner: prompts.SnapshotOwner{Origin: "lead-chat"}}}}
	s.live.at = time.Now()
	s.live.mu.Unlock()
	answer, ok, err := s.NodeAnswer(ctx, "server", "assistant.context", json.RawMessage(`{"session_id":"empty-chat","recovery_id":"previous-context"}`))
	if err != nil || !ok {
		t.Fatalf("first context: %+v %t %v", answer, ok, err)
	}
	out := answer.(ContextResult)
	for _, want := range []string{"Latest direction work", "Latest direction instruction", "Respect the current decision"} {
		if !strings.Contains(out.Text, want) {
			t.Fatalf("first context omitted %q: %+v", want, out)
		}
	}
	for _, absent := range []string{"Old cached direction work", "Other direction work", "Other project decision"} {
		if strings.Contains(out.Text, absent) {
			t.Fatalf("first context included %q: %+v", absent, out)
		}
	}
	if out.Recovery != "" {
		t.Fatalf("first context included compaction recovery: %+v", out)
	}
	if stored, found := s.todoNow(todo.ID); !found || stored.Origin != "lead-chat" {
		t.Fatalf("clear moved direction work: %+v", stored)
	}
}
