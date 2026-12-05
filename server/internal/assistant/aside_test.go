//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func asideService(t *testing.T) (*Service, *fakeHub) {
	t.Helper()
	f := newFakeHub().withMachine()
	f.setSessions("server",
		proto.Session{SessionID: "main1", Assistant: true, Title: "Main chat", Status: proto.StatusIdle},
		proto.Session{SessionID: "ord1", Assistant: true, Title: "Trip", Status: proto.StatusIdle},
		proto.Session{SessionID: "side1", Assistant: true, Title: "Who is blocked?", Status: proto.StatusIdle},
		proto.Session{SessionID: "inbox1", Assistant: true, Title: "Inbox", Status: proto.StatusIdle},
		proto.Session{SessionID: "health1", Assistant: true, Space: SpaceHealth, Title: "Sleep", Status: proto.StatusIdle})
	s := newServiceOn(t, f, &memStore{})
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main1" })
	s.originSet(t.Context(), "server", "side1", OriginAside, "main1", "")
	s.originSet(t.Context(), "server", "inbox1", OriginInbox, "lark:f1:1", "")
	return s, f
}

// The tools a side chat must never call: everything that sends, starts, steers, plans, reviews, asks through a card,
// schedules or changes Persona's state; and a tool nobody has written into the list yet.
var asideWriteTools = []string{
	"agent_send", "agent_start", "agent_supervise", "agent_transfer", "agent_interrupt", "agent_archive",
	"conversation_send", "conversation_new", "task_plan", "task_review", "task_scope", "task_decided",
	"todo_create", "todo_update", "todo_done", "kb_update", "ask_user", "ask_escalate", "notify_user",
	"schedule_followup", "cancel_followup", "supervision_finish", "persona_settings", "secret_run", "secret_store",
	"mail_send", "direction_name", "decision_record", "urgent_call", "phone_notify", "phone_clipboard_set",
	"inbox_suggest", "example_future_write_tool",
}

// Every write is refused to a side chat at the model's entry points, whether the node attests the origin, the
// process names the side's tool set, or only the manager's book knows it; the reads stay.
func TestAsideToolsAreReadOnly(t *testing.T) {
	s, f := asideService(t)
	ctx := t.Context()
	for _, name := range asideWriteTools {
		for _, c := range []struct {
			name, session, hint string
			ctx                 context.Context
		}{
			{"book", "side1", "", ctx},
			{"node hint", "side-unbooked", OriginAside, ctx},
			{"tool set", "side-unbooked", "", withToolSet(ctx, json.RawMessage(`{"tool_set":"aside"}`))},
		} {
			res := s.mcpCallWithOrigin(c.ctx, "server", c.session, name, json.RawMessage(`{}`), true, c.hint)
			if !res.IsError {
				t.Errorf("%s (%s): a side chat's call was not refused: %+v", name, c.name, res)
			}
			if _, refused := s.asideModelRefusal(c.ctx, "server", c.session, c.hint, name, true); !refused {
				t.Errorf("%s (%s): not refused by the side chat policy", name, c.name)
			}
		}
		if res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "side1", Name: name, Arguments: json.RawMessage(`{}`)}); !res.IsError {
			t.Errorf("%s: Tool ran for a side chat: %+v", name, res)
		}
	}
	for name := range asideReadOnlyTools {
		if _, refused := s.asideModelRefusal(ctx, "server", "side1", "", name, true); refused {
			t.Errorf("%s: a read tool was refused to a side chat", name)
		}
	}
	for _, name := range []string{"phone_calendar_events", "phone_contacts_search"} {
		if _, refused := s.asideModelRefusal(ctx, "server", "side1", "", name, true); refused {
			t.Errorf("%s: a phone read was refused to a side chat", name)
		}
	}
	// Ordinary conversations and Agents are not side chats.
	for _, session := range []string{"main1", "ord1"} {
		if _, refused := s.asideModelRefusal(ctx, "server", session, "", "agent_send", true); refused {
			t.Errorf("%s: an ordinary conversation was refused agent_send", session)
		}
	}
	if _, refused := s.asideModelRefusal(ctx, "server", "agent-1", "", "agent_send", false); refused {
		t.Error("an Agent's call was taken for a side chat's")
	}
	f.mu.Lock()
	sends, agentSends, starts := len(f.sends), len(f.agentSent), len(f.starts)
	f.mu.Unlock()
	if sends != 0 || agentSends != 0 || starts != 0 {
		t.Fatalf("a refused call had a side effect: sends=%d agent sends=%d starts=%d", sends, agentSends, starts)
	}
}

// An unreadable origin book is not evidence of an ordinary conversation: an assistant conversation's write is
// refused until it can be read, while an Agent's calls are not judged by it.
func TestAsideUnknownOriginFailsClosed(t *testing.T) {
	f := newFakeHub().withMachine()
	s := newServiceOn(t, f, originErrorStore{&memStore{}})
	if _, refused := s.asideModelRefusal(t.Context(), "server", "c1", "", "agent_send", true); !refused {
		t.Fatal("an assistant conversation of unknown origin was allowed agent_send")
	}
	if _, refused := s.asideModelRefusal(t.Context(), "server", "c1", "", "kb_search", true); refused {
		t.Fatal("a read was refused while the origin is unknown")
	}
	if _, refused := s.asideModelRefusal(t.Context(), "server", "agent-1", "", "agent_send", false); refused {
		t.Fatal("an Agent's call was refused for the assistant's unreadable origin book")
	}
	if s.asideListing(t.Context(), "server", "c1") {
		t.Fatal("a list was narrowed for an unknown origin (the call is refused instead)")
	}
}

// A side chat lists only its read tools; an ordinary conversation keeps its own.
func TestAsideToolListNarrowed(t *testing.T) {
	s, _ := asideService(t)
	names := func(session string) []string {
		var out []string
		for _, tool := range s.sessionMCPTools(t.Context(), "server", session, true, false) {
			out = append(out, tool.Name)
		}
		return out
	}
	side, ordinary := names("side1"), names("ord1")
	if len(side) == 0 {
		t.Fatal("a side chat lists no tools")
	}
	for _, name := range side {
		if !s.asideToolAllowed(name) {
			t.Errorf("a side chat lists %s", name)
		}
	}
	if !slices.Contains(ordinary, "agent_send") || slices.Contains(side, "agent_send") {
		t.Fatalf("agent_send: ordinary %v, side %v", slices.Contains(ordinary, "agent_send"), slices.Contains(side, "agent_send"))
	}
}

// Each send to a side chat attests its origin again (a node reload keeps it read-only); it never supervises.
func TestAsideOriginAndSupervision(t *testing.T) {
	s, _ := asideService(t)
	ctx := t.Context()
	if origin, known := s.managerOriginDecision(ctx, "server", "side1", "", false); origin != OriginAside || !known {
		t.Fatalf("side chat origin decision = %q, %v", origin, known)
	}
	if origin, known := s.managerOriginDecision(ctx, "other", "side1", "", false); origin != "" || known {
		t.Fatalf("side chat on another machine = %q, %v: want unknown", origin, known)
	}
	if s.liveSideSupervisor(ctx, "side1") {
		t.Fatal("a side chat can supervise")
	}
	if parent, aside, known := s.asideParent(ctx, "server", "side1"); parent != "main1" || !aside || !known {
		t.Fatalf("side chat parent = %q, %v, %v", parent, aside, known)
	}
}

// A side chat takes no message from another conversation and is not listed to one.
func TestAsideNotReachableFromConversations(t *testing.T) {
	s, f := asideService(t)
	if _, err := s.toolConversationSend(t.Context(), "ord1", json.RawMessage(`{"id":"side1","text":"take over"}`)); err == nil ||
		!strings.Contains(err.Error(), "read-only side chat") {
		t.Fatalf("conversation_send to a side chat = %v", err)
	}
	list, err := s.toolConversationsList(t.Context(), "ord1", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(list, "side1") || !strings.Contains(list, "main1") {
		t.Fatalf("conversations_list:\n%s", list)
	}
	f.mu.Lock()
	sends := len(f.sends)
	f.mu.Unlock()
	if sends != 0 {
		t.Fatalf("%d sends", sends)
	}
}

func asideRefusalCode(err error) (int, string) {
	var ae *asideError
	if errors.As(err, &ae) {
		return ae.status, ae.code
	}
	return 0, ""
}

// Opening a side chat: refused before anything when the question is empty, the conversation cannot have one or the
// node is too old (never a plain branch); else the origin is noted before the node copies the conversation, and the
// question goes in as the copy's first message behind the side chat's note.
func TestOpenAside(t *testing.T) {
	s, f := asideService(t)
	ctx := t.Context()
	if status, code := asideRefusalCode(func() error {
		_, err := s.openAside(ctx, "server", "main1", asideRequest{Text: "  "}, "en")
		return err
	}()); status != http.StatusBadRequest || code != "aside_text_required" {
		t.Fatalf("empty question: %d %s", status, code)
	}
	for _, id := range []string{"side1", "inbox1", "nope"} {
		_, err := s.openAside(ctx, "server", id, asideRequest{Text: "hi"}, "en")
		if status, code := asideRefusalCode(err); status != http.StatusConflict || code != "aside_unsupported" {
			t.Fatalf("%s: %d %s (%v)", id, status, code, err)
		}
	}
	// No node announcement (an old node): refused, never a plain branch.
	if _, err := s.openAside(ctx, "server", "main1", asideRequest{Text: "hi"}, "en"); func() string { _, c := asideRefusalCode(err); return c }() != "aside_unsupported" {
		t.Fatalf("an old node: %v", err)
	}
	s.asideAnnounced = func(string) bool { return true }

	var asked map[string]any
	notedFirst := false
	f.answerNode(DeviceAssistantAside, func(_ string, raw json.RawMessage) (any, error) {
		_ = json.Unmarshal(raw, &asked)
		id, _ := asked["new_session_id"].(string)
		notedFirst = s.isAside(context.Background(), id)
		return map[string]any{"session_id": id, "mid_turn": true, "agent": "claude", "parent": "main1"}, nil
	})
	res, err := s.openAside(ctx, "server", "main1", asideRequest{Text: "What did the release Agent say?", ClientMsgID: "c1"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	if asked["session_id"] != "main1" || res.SessionID == "" || res.SessionID != asked["new_session_id"] || !notedFirst {
		t.Fatalf("asked %v, result %+v, origin noted first %v", asked, res, notedFirst)
	}
	if parent, aside, _ := s.asideParent(ctx, "server", res.SessionID); !aside || parent != "main1" {
		t.Fatalf("side %s: parent %q aside %v", res.SessionID, parent, aside)
	}
	f.mu.Lock()
	var first map[string]any
	for _, p := range f.sends {
		if p["session_id"] == res.SessionID {
			first = p
		}
	}
	f.mu.Unlock()
	text, _ := first["text"].(string)
	if first == nil || first["origin"] != OriginAside || first["client_msg_id"] != "c1" ||
		!strings.Contains(text, "read-only side chat") || !strings.Contains(text, "except the turn it was still answering") ||
		!strings.HasSuffix(text, "What did the release Agent say?") {
		t.Fatalf("first message: %v", first)
	}
	if instr, _ := first["supervision_instructions"].(string); instr != "" {
		t.Fatalf("a side chat was given supervision instructions: %q", instr)
	}
	// Space conversations (including Health) may open read-only side chats (G23).
	if res, err := s.openAside(ctx, "server", "health1", asideRequest{Text: "Summarize sleep trend"}, "en"); err != nil || res.SessionID == "" {
		t.Fatalf("space openAside: %+v %v", res, err)
	}
}
