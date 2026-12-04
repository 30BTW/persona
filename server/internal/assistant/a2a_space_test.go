//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// spaceA2AStore is the in-memory A2A store with a track registry: a general space (qa-notes) and a second one
// (qa-other) whose conversations must stay out of each other's reach.
type spaceA2AStore struct {
	*memA2AStore
	rows []db.Track
}

func (st *spaceA2AStore) Tracks(context.Context) ([]db.Track, error) { return st.rows, nil }

// spaceA2AFixture: an assistant conversation in a space (space), another space's conversation (other), the main
// conversation (main) on the same computer, and an independent runtime peer on another computer.
func spaceA2AFixture(t *testing.T) (s *Service, h *a2aTestHub, st *spaceA2AStore, space, other, main, peer a2aRef) {
	t.Helper()
	st = &spaceA2AStore{memA2AStore: newMemA2AStore(), rows: []db.Track{
		{Slug: "qa-notes", Kind: trackKindSpace, Title: "QA notes", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-other", Kind: trackKindSpace, Title: "QA other", Template: trackTemplateSpace, Revision: 1},
		{Slug: "qa-money", Kind: trackKindSpace, Title: "QA money", Template: trackTemplateSpace, DefaultCategories: []string{categoryFinance}, Revision: 1},
	}}
	f := newFakeHub()
	h = &a2aTestHub{fakeHub: f}
	f.hello.Agents.A2A = assistantwire.A2AConfig{}
	f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
	space, other, main = a2aRef{"mac", "space-0001"}, a2aRef{"mac", "space-0002"}, a2aRef{"mac", "main-0001"}
	peer = a2aRef{"box", "runtime.peer-0001"}
	f.sessions["mac"] = []proto.Session{
		{SessionID: space.Session, Assistant: true, Space: "qa-notes", Status: proto.StatusIdle, Agent: "claude", PermissionMode: "acceptEdits"},
		{SessionID: other.Session, Assistant: true, Space: "qa-other", Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: main.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: "space-money-0001", Assistant: true, Space: "qa-money", Status: proto.StatusIdle, Agent: "claude"},
	}
	f.sessions["box"] = []proto.Session{{SessionID: peer.Session, Status: proto.StatusIdle, Agent: "pi",
		SourceKind: "runtime", Capabilities: &proto.SessionCapabilities{Send: true, Read: true}}}
	s = New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
	s.discoveredAllowAll = true
	installTestTrackKinds(s)                                     // the space kind, which the space-conversations extension supplies
	setSettings(t, s, func(v *Settings) { v.MachineID = "mac" }) // the assistant's computer, where its spaces' conversations run
	return s, h, st, space, other, main, peer
}

func spaceA2ACall(t *testing.T, s *Service, from a2aRef, tool string, args map[string]any) proto.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return s.mcpCall(t.Context(), from.Machine, from.Session, tool, raw, false)
}

// A conversation in a space uses A2A as the source of its own tasks: it lists computers and presets, starts its own
// Agent (no more permission than its own, folded under it), follows and answers it, and receives its reply.
func TestA2ASpaceConversationStartsAndFollowsItsOwnAgent(t *testing.T) {
	s, h, st, space, _, _, _ := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		return nil
	}
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, space) {
		t.Fatal("a space conversation is refused A2A tools")
	}

	res := spaceA2ACall(t, s, space, "a2a_sessions", map[string]any{"presets": true})
	if res.IsError {
		t.Fatalf("a2a_sessions presets from a space: %s", resultText(res))
	}
	var listed struct {
		Sessions  []json.RawMessage `json:"sessions"`
		Computers []a2aComputer     `json:"computers"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Sessions) != 0 {
		t.Errorf("a space conversation discovered peers: %s", resultText(res))
	}
	if len(listed.Computers) == 0 {
		t.Errorf("a space conversation sees no computers to start an Agent on: %s", resultText(res))
	}
	if res := spaceA2ACall(t, s, space, "a2a_sessions", map[string]any{}); res.IsError || strings.TrimSpace(resultText(res)) != "[]" {
		t.Errorf("a2a_sessions from a space = %s (error %v), want []", resultText(res), res.IsError)
	}

	// Its own Agent, on another computer, read-only by default.
	res = spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "launcher": "codex",
		"message_id": "space-launch-1", "text": "Draft a packing checklist for a synthetic trip."})
	if res.IsError {
		t.Fatalf("a space conversation could not start its own Agent: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatal(err)
	}
	if view.Source != space {
		t.Fatalf("launch source = %+v, want %+v", view.Source, space)
	}
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	var task *a2aTask
	waitFor(t, "space launch started", func() bool {
		var err error
		task, err = decodeA2A(st.A2AGet(ctx, view.ID))
		return err == nil && task != nil && task.Launch != nil && !task.Launch.Pending
	})
	if !task.Launch.Subagent || len(h.starts) != 1 || h.starts[0]["permission_mode"] != "plan" {
		t.Fatalf("space launch = %+v, starts = %+v", task.Launch, h.starts)
	}
	child := task.target()
	if !s.isA2ASubagent(ctx, child) {
		t.Fatal("the space conversation's Agent is not folded under it as a subagent")
	}

	// It follows its own task.
	if res := spaceA2ACall(t, s, space, "a2a_get", map[string]any{"task_id": view.ID}); res.IsError {
		t.Fatalf("a2a_get of its own task: %s", resultText(res))
	}
	if res := spaceA2ACall(t, s, space, "a2a_get", map[string]any{}); res.IsError || !strings.Contains(resultText(res), view.ID) {
		t.Fatalf("a2a_get inbox of a space conversation = %s", resultText(res))
	}

	// The Agent's answer comes back to the space conversation.
	h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: child.Session, Status: proto.StatusIdle, Agent: "codex",
		IsSubagent: true, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+view.ID+`","message_id":"child-done-1","state":"completed","text":"Checklist ready."}`)); r.IsError {
		t.Fatalf("the space conversation's Agent could not report: %s", resultText(r))
	}
	before := len(h.sentCalls())
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	sent := h.sentCalls()
	if len(sent) <= before {
		t.Fatalf("the reply was not delivered to the space conversation (sends %d → %d)", before, len(sent))
	}
	var p struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
	}
	if err := json.Unmarshal(sent[len(sent)-1].Params, &p); err != nil || p.SessionID != space.Session || !strings.Contains(p.Text, "Checklist ready.") {
		t.Fatalf("delivered %+v (%v), want the reply in %s", p, err, space.Session)
	}
}

// A conversation in a space reaches no other session: no peer read, no unsolicited message (to a peer Agent, the main
// conversation or another space's), no launch into a space's folder, and no more permission than it has.
func TestA2ASpaceConversationCannotReachOtherSessions(t *testing.T) {
	s, h, _, space, other, main, peer := spaceA2AFixture(t)
	h.fakeModel(t)
	for _, target := range []a2aRef{peer, main, other} {
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": target.Machine, "session_id": target.Session,
			"message_id": "space-peer-" + target.Session, "text": "Hello from a space."})
		if !res.IsError || !strings.Contains(resultText(res), errA2AUnavailable.Error()) {
			t.Errorf("unsolicited send from a space to %s = %s, want refused", target.Session, resultText(res))
		}
		res = spaceA2ACall(t, s, space, "a2a_read", map[string]any{"machine_id": target.Machine, "session_id": target.Session})
		if !res.IsError || !strings.Contains(resultText(res), errA2AUnavailable.Error()) {
			t.Errorf("a2a_read from a space of %s = %s, want refused", target.Session, resultText(res))
		}
	}
	for _, cwd := range []string{"/home/me/.persona/tracks/qa-notes", "/home/me/.persona/tracks/qa-other/scratch", "/home/me/.persona/health"} {
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": cwd,
			"message_id": "space-into-track-" + strings.ReplaceAll(cwd, "/", "_"), "text": "Work in a space folder."})
		if !res.IsError || !strings.Contains(resultText(res), errA2ATrackDir.Error()) {
			t.Errorf("launch into %s from a space = %s, want refused", cwd, resultText(res))
		}
	}
	for _, mode := range []string{"acceptEdits", "auto", "bypassPermissions"} {
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "permission_mode": mode,
			"message_id": "space-escalate-" + mode, "text": "Escalate."})
		if !res.IsError {
			t.Errorf("a space conversation started an Agent with %s without attestation: %s", mode, resultText(res))
		}
	}
	if len(h.starts) != 0 {
		t.Fatalf("refused requests started Agents: %+v", h.starts)
	}
}

// No other session reaches a conversation in a space through A2A: it is not discovered, read or messaged, and its
// tasks are not another space's to read or cancel.
func TestA2ASpaceConversationIsOutOfOthersReach(t *testing.T) {
	s, h, st, space, other, main, peer := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		return nil
	}
	for _, from := range []a2aRef{peer, main} {
		if res := spaceA2ACall(t, s, from, "a2a_sessions", map[string]any{}); strings.Contains(resultText(res), space.Session) {
			t.Errorf("%s discovered the space conversation: %s", from.Session, resultText(res))
		}
	}
	res := spaceA2ACall(t, s, peer, "a2a_send", map[string]any{"machine_id": space.Machine, "session_id": space.Session,
		"message_id": "peer-to-space", "text": "Hello, space."})
	if !res.IsError {
		t.Errorf("a peer messaged a space conversation: %s", resultText(res))
	}
	if res := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": space.Machine, "session_id": space.Session}); !res.IsError {
		t.Errorf("a peer read a space conversation: %s", resultText(res))
	}
	cfg := s.a2aConfig(ctx)
	if s.a2aAllowed(ctx, cfg, space) {
		t.Error("a space conversation is an addressable A2A peer")
	}

	// Its own task is its own: another space's conversation can neither see nor cancel it.
	res = spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app",
		"message_id": "space-own-1", "text": "Compare two synthetic itineraries."})
	if res.IsError {
		t.Fatalf("launch: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"a2a_get", "a2a_cancel"} {
		if res := spaceA2ACall(t, s, other, tool, map[string]any{"task_id": view.ID}); !res.IsError {
			t.Errorf("another space's %s of the task: %s", tool, resultText(res))
		}
	}
	if res := spaceA2ACall(t, s, space, "a2a_cancel", map[string]any{"task_id": view.ID}); res.IsError {
		t.Errorf("the space conversation could not cancel its own queued task: %s", resultText(res))
	}
	if task, err := decodeA2A(st.A2AGet(ctx, view.ID)); err != nil || task == nil || task.State != a2aCanceled {
		t.Errorf("task after cancel = %+v, %v", task, err)
	}
}

// The space source role, pure: a reply may go to (and wake) an open assistant conversation in a space only on a task
// it started itself; an archived one, a non-assistant session in a space folder or someone else's task is refused.
func TestA2ASpaceSourceEndpointRules(t *testing.T) {
	src := a2aRef{"mac", "space-0001"}
	own := &a2aTask{A2ARow: db.A2ARow{Owner: a2aSessionCaller(src).Owner, SourceMachine: src.Machine, SourceSession: src.Session,
		TargetMachine: "box", TargetSession: "child-0001"}, a2aBody: a2aBody{Launch: &a2aLaunch{Subagent: true}}}
	foreign := &a2aTask{A2ARow: db.A2ARow{Owner: "device:remote", SourceMachine: src.Machine, SourceSession: src.Session,
		TargetMachine: "box", TargetSession: "child-0001"}}
	open := proto.Session{SessionID: src.Session, Assistant: true, Space: "qa-notes", Status: proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Send: true, StopCause: proto.StopIdle}}
	if !a2aOwnSource(own, src) || a2aOwnSource(foreign, src) || a2aOwnSource(own, a2aRef{"mac", "other"}) {
		t.Fatal("a2aOwnSource")
	}
	if !a2aTaskSendable(open, own, src) || !a2aResumeAllowed(open, false, true) {
		t.Error("an open space conversation cannot receive its own task's reply")
	}
	if a2aTaskSendable(open, foreign, src) || a2aResumeAllowed(open, false, false) || a2aSendable(open) {
		t.Error("a space conversation receives what it did not start")
	}
	archived := open
	archived.Archived = true
	notAssistant := open
	notAssistant.Assistant = false
	for name, sess := range map[string]proto.Session{"archived": archived, "not an assistant conversation": notAssistant} {
		if a2aTaskSendable(sess, own, src) || a2aResumeAllowed(sess, false, true) {
			t.Errorf("%s: receives a reply", name)
		}
	}
	if !errors.Is(errA2ASpaceScope, errA2AUnavailable) || !errors.Is(errA2ATrackDir, errA2AUnavailable) {
		t.Error("the space refusals must stay errA2AUnavailable for callers that test it")
	}
}

// A space whose information is sensitive by default (here finance) still asks the owner before anything leaves it:
// its Agent does not start while the confirmation is unanswered, and nothing is recorded as started.
func TestA2ASensitiveSpaceLaunchWaitsForTheOwner(t *testing.T) {
	s, h, _, _, _, _, _ := spaceA2AFixture(t)
	h.fakeModel(t)
	money := a2aRef{"mac", "space-money-0001"}
	if !s.trackPolicy(t.Context(), "qa-money").ConfirmOutbound {
		t.Fatal("the finance space's hand-offs are not confirmed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"machine_id": "box", "cwd": "/code/app", "message_id": "money-launch-1",
		"text": "Summarize a synthetic monthly budget."})
	res := s.mcpCall(ctx, money.Machine, money.Session, "a2a_send", raw, false)
	// It waited for the owner's answer on the phone (none came before the deadline): not refused as out of scope.
	if got := resultText(res); !res.IsError || strings.Contains(got, errA2AUnavailable.Error()) ||
		!strings.Contains(got, "nothing was sent") && !strings.Contains(got, context.DeadlineExceeded.Error()) {
		t.Fatalf("an unconfirmed launch from a sensitive space = %s", resultText(res))
	}
	if len(h.starts) != 0 {
		t.Fatalf("an unconfirmed launch started an Agent: %+v", h.starts)
	}
}

// Synthetic directories of a test manager's assistant (the main conversation) and its tracks, as nodes list them.
const (
	rawMainCwd  = "/home/u/.persona/assistant"
	rawNotesCwd = "/home/u/.persona/tracks/qa-notes"
	rawOtherCwd = "/home/u/.persona/tracks/qa-other"
)

// nodeRows replaces the fixture's computer list with the rows a node really sends: a node knows only each
// conversation's directory, so Assistant is false and Space empty for every assistant conversation, a space's included.
func nodeRows(h *a2aTestHub, space, other, main a2aRef) {
	h.sessions["mac"] = []proto.Session{
		{SessionID: space.Session, Cwd: rawNotesCwd, Status: proto.StatusIdle, Agent: "claude", PermissionMode: "acceptEdits"},
		{SessionID: other.Session, Cwd: rawOtherCwd, Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: main.Session, Cwd: rawMainCwd, Status: proto.StatusIdle, Agent: "claude"},
	}
}

func a2aToolsListed(t *testing.T, s *Service, ref a2aRef, callerCwd string) []string {
	t.Helper()
	// As the mcp.tools node request lists them (fleet_events.go): the caller's attested directory, then the loading marks.
	ctx := withNodeCallerCwd(t.Context(), ref.Machine, ref.Session, callerCwd)
	out := s.sessionMCPToolsSince(ctx, ref.Machine, ref.Session, true, false, "")
	out["tools"] = s.withToolLoading(ctx, ref.Session, out["tools"].([]proto.Tool), true)
	var names []string
	for _, tool := range out["tools"].([]proto.Tool) {
		if assistantwire.IsA2ATool(tool.Name) {
			names = append(names, tool.Name)
			if !tool.WorkGuideTool { // what work_tools_search finds (mcpserver searchWorkTools)
				t.Errorf("%s is not a work tool of %s", tool.Name, ref.Session)
			}
		}
	}
	return names
}

// A space conversation as its node lists it (Assistant=false, its track's directory only) is still the space
// source: it lists the A2A tools, starts its own Agent and gets its reply, while it reaches no other session and the
// main conversation stays unreadable to peers.
func TestA2ASpaceConversationAsItsNodeListsIt(t *testing.T) {
	s, h, st, space, other, main, peer := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		return nil
	}
	nodeRows(h, space, other, main)
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, space) || !s.a2aInSpace(ctx, space) {
		t.Fatal("a space conversation listed by its node is refused the A2A tools")
	}
	if got := a2aToolsListed(t, s, space, rawNotesCwd); len(got) != len(assistantwire.A2AToolNames) {
		t.Fatalf("A2A tools of a space conversation = %v, want %v", got, assistantwire.A2AToolNames)
	}
	if s.a2aAllowed(ctx, cfg, space) {
		t.Error("a space conversation is an addressable peer")
	}
	res := spaceA2ACall(t, s, space, "a2a_sessions", map[string]any{})
	if res.IsError || strings.TrimSpace(resultText(res)) != "[]" {
		t.Errorf("a2a_sessions from a space = %s, want []", resultText(res))
	}
	for _, target := range []a2aRef{peer, main, other} {
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": target.Machine, "session_id": target.Session,
			"message_id": "raw-peer-" + target.Session, "text": "Hello from a space."})
		if !res.IsError {
			t.Errorf("unsolicited send from a space to %s: %s", target.Session, resultText(res))
		}
	}
	// The main conversation, listed with Assistant=false by its node, is still an assistant conversation to a peer.
	if res := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": main.Machine, "session_id": main.Session}); !res.IsError {
		t.Errorf("a peer read the main conversation: %s", resultText(res))
	}
	for _, from := range []a2aRef{peer, main} {
		if res := spaceA2ACall(t, s, from, "a2a_sessions", map[string]any{}); strings.Contains(resultText(res), space.Session) {
			t.Errorf("%s discovered the space conversation: %s", from.Session, resultText(res))
		}
	}

	res = spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "launcher": "codex",
		"message_id": "raw-launch-1", "text": "Draft a packing checklist for a synthetic trip."})
	if res.IsError {
		t.Fatalf("a space conversation could not start its own Agent: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatal(err)
	}
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	var task *a2aTask
	waitFor(t, "space launch started", func() bool {
		var err error
		task, err = decodeA2A(st.A2AGet(ctx, view.ID))
		return err == nil && task != nil && task.Launch != nil && !task.Launch.Pending
	})
	if res := spaceA2ACall(t, s, other, "a2a_get", map[string]any{"task_id": view.ID}); !res.IsError {
		t.Errorf("another space read the task: %s", resultText(res))
	}
	child := task.target()
	h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: child.Session, Status: proto.StatusIdle, Agent: "codex",
		IsSubagent: true, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+view.ID+`","message_id":"raw-done-1","state":"completed","text":"Checklist ready."}`)); r.IsError {
		t.Fatalf("report: %s", resultText(r))
	}
	before := len(h.sentCalls())
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	sent := h.sentCalls()
	if len(sent) <= before {
		t.Fatal("the reply was not delivered to the space conversation its node lists without the Assistant flag")
	}
	var p struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(sent[len(sent)-1].Params, &p); err != nil || p.SessionID != space.Session {
		t.Fatalf("delivered to %+v (%v), want %s", p, err, space.Session)
	}
}

// On its first turn a new space conversation lists its tools before its computer lists it: the directory its node
// attests with the call is enough for the A2A tools in the space source role, and nothing else gets them that way.
func TestA2ASpaceConversationFirstTurnBeforeItsComputerListsIt(t *testing.T) {
	s, h, _, space, other, main, _ := spaceA2AFixture(t)
	ctx := t.Context()
	nodeRows(h, space, other, main)
	fresh := a2aRef{"mac", "space-new-0001"} // not in any list yet
	cfg := s.a2aConfig(ctx)
	if s.a2aSpaceSourceAllowed(ctx, cfg, fresh) || s.a2aInSpace(ctx, fresh) {
		t.Fatal("an unknown session is a space source without any attested directory")
	}
	if got := a2aToolsListed(t, s, fresh, rawNotesCwd); len(got) != len(assistantwire.A2AToolNames) {
		t.Fatalf("first-turn A2A tools of a space conversation = %v, want all", got)
	}
	attested := withNodeCallerCwd(ctx, fresh.Machine, fresh.Session, rawNotesCwd)
	if !s.a2aSpaceSourceAllowed(attested, cfg, fresh) || !s.a2aInSpace(attested, fresh) || s.a2aAllowed(attested, cfg, fresh) {
		t.Fatal("a first-turn space conversation is not the space source only")
	}
	// Scoped like any space conversation: no peer discovery, no unsolicited send.
	raw, _ := json.Marshal(map[string]any{})
	if res := s.mcpCall(attested, fresh.Machine, fresh.Session, "a2a_sessions", raw, false); res.IsError || strings.TrimSpace(resultText(res)) != "[]" {
		t.Errorf("first-turn a2a_sessions = %s, want []", resultText(res))
	}
	raw, _ = json.Marshal(map[string]any{"machine_id": main.Machine, "session_id": main.Session, "message_id": "fresh-main", "text": "Hi."})
	if res := s.mcpCall(attested, fresh.Machine, fresh.Session, "a2a_send", raw, false); !res.IsError {
		t.Errorf("first-turn send to the main conversation: %s", resultText(res))
	}
	// The attested directory is the caller's own only, and only one of this manager's tracks makes a space source.
	if s.a2aSpaceSourceAllowed(withNodeCallerCwd(ctx, fresh.Machine, "someone-else", rawNotesCwd), cfg, fresh) {
		t.Error("another session's attested directory made a space source")
	}
	for _, cwd := range []string{"/code/app", "/home/u/.persona/tracks-m-0a1b/qa-notes", "/home/u/projects/tracks/qa-notes"} {
		if s.a2aSpaceSourceAllowed(withNodeCallerCwd(ctx, fresh.Machine, fresh.Session, cwd), cfg, fresh) {
			t.Errorf("attested %s made a space source", cwd)
		}
	}
	// Listed rows win over the attested directory: an archived conversation or a subagent in a track is no source.
	h.sessions["mac"] = append(h.sessions["mac"],
		proto.Session{SessionID: "space-archived-0001", Cwd: rawNotesCwd, Archived: true, Status: proto.StatusIdle, Agent: "claude"},
		proto.Session{SessionID: "space-sub-0001", Cwd: rawNotesCwd, IsSubagent: true, Status: proto.StatusIdle, Agent: "claude"})
	for _, id := range []string{"space-archived-0001", "space-sub-0001"} {
		ref := a2aRef{"mac", id}
		if s.a2aSpaceSourceAllowed(withNodeCallerCwd(ctx, ref.Machine, ref.Session, rawNotesCwd), cfg, ref) {
			t.Errorf("%s is a space source", id)
		}
	}
}
