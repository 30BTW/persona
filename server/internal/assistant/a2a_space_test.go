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

type spaceA2AStore struct {
	*memA2AStore
	rows []db.Track
}

func (st *spaceA2AStore) Tracks(context.Context) ([]db.Track, error) { return st.rows, nil }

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
	installTestTrackKinds(s)
	setSettings(t, s, func(v *Settings) { v.MachineID = "mac" })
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

// Space conversations participate in A2A with parity (G22) and may launch subagents under <space>/work/ (G24):
// they discover and message non-sensitive peers/main/other spaces, while DenyMainRead spaces stay hidden and
// another space still cannot inspect or cancel someone else's task.
func TestA2ASpaceParityAndWorkdirRoot(t *testing.T) {
	s, h, st, space, other, main, peer := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.setItems(proto.Item{Role: "assistant", Kind: proto.KindText, Text: "Peer reply."})
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		row.Cwd, _ = args["cwd"].(string)
		return nil
	}
	cfg := s.a2aConfig(ctx)
	if !s.a2aToolAllowed(ctx, cfg, space) || !s.a2aAllowed(ctx, cfg, space) {
		t.Fatal("a space conversation is not an eligible A2A endpoint")
	}

	// Peer discovery includes main, other non-sensitive space, and runtime peer, but never DenyMainRead qa-money.
	res := spaceA2ACall(t, s, space, "a2a_sessions", map[string]any{"presets": true})
	if res.IsError {
		t.Fatalf("a2a_sessions presets: %s", resultText(res))
	}
	var listed struct {
		Sessions  []map[string]any `json:"sessions"`
		Computers []a2aComputer    `json:"computers"`
	}
	if err := json.Unmarshal([]byte(resultText(res)), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Computers) == 0 || !strings.Contains(resultText(res), peer.Session) ||
		!strings.Contains(resultText(res), main.Session) || !strings.Contains(resultText(res), other.Session) ||
		strings.Contains(resultText(res), "space-money-0001") {
		t.Fatalf("space a2a_sessions = %s", resultText(res))
	}
	// Peer and main discover qa-notes, never DenyMainRead qa-money.
	for _, from := range []a2aRef{peer, main} {
		out := resultText(spaceA2ACall(t, s, from, "a2a_sessions", map[string]any{}))
		if !strings.Contains(out, space.Session) || strings.Contains(out, "space-money-0001") {
			t.Errorf("%s a2a_sessions = %s", from.Session, out)
		}
	}

	// Space can message peer, main, and other non-sensitive spaces, and read non-assistant peers.
	for _, target := range []a2aRef{peer, main, other} {
		if r := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": target.Machine, "session_id": target.Session,
			"message_id": "space-peer-" + target.Session, "text": "Hello from qa-notes."}); r.IsError {
			t.Errorf("send from space to %s failed: %s", target.Session, resultText(r))
		}
	}
	if r := spaceA2ACall(t, s, space, "a2a_read", map[string]any{"machine_id": peer.Machine, "session_id": peer.Session}); r.IsError || !strings.Contains(resultText(r), "Peer reply.") {
		t.Errorf("space a2a_read peer = %s (err=%v)", resultText(r), r.IsError)
	}
	// Assistant conversations remain private to a2a_read (use conversation_read), and DenyMainRead space is opaque.
	if r := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": space.Machine, "session_id": space.Session}); !r.IsError || resultText(r) != errA2AReadAssistant.Error() {
		t.Errorf("peer a2a_read space = %q, want %q", resultText(r), errA2AReadAssistant)
	}
	if r := spaceA2ACall(t, s, peer, "a2a_send", map[string]any{"machine_id": "mac", "session_id": "space-money-0001", "message_id": "peer-money", "text": "Hi"}); !r.IsError {
		t.Errorf("peer messaged DenyMainRead space: %s", resultText(r))
	}
	if r := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": "mac", "session_id": "space-money-0001"}); !r.IsError || resultText(r) != errA2ANoSession.Error() {
		t.Errorf("peer a2a_read DenyMainRead = %q, want %q", resultText(r), errA2ANoSession)
	}

	// G24: launching a subagent under <space>/work/x succeeds, is visible to the caller, and delivers replies back.
	workCwd := "/home/me/.persona/tracks/qa-notes/work/sub"
	res = spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": workCwd, "launcher": "codex",
		"message_id": "space-launch-work", "text": "Draft a synthetic checklist."})
	if res.IsError {
		t.Fatalf("launch under space work/: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatal(err)
	}
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	var task *a2aTask
	waitFor(t, "space work launch started", func() bool {
		var err error
		task, err = decodeA2A(st.A2AGet(ctx, view.ID))
		return err == nil && task != nil && task.Launch != nil && !task.Launch.Pending
	})
	child := task.target()
	h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: child.Session, Cwd: workCwd, Status: proto.StatusIdle, Agent: "codex",
		IsSubagent: true, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	if r := spaceA2ACall(t, s, space, "a2a_read", map[string]any{"machine_id": child.Machine, "session_id": child.Session}); r.IsError {
		t.Errorf("space could not a2a_read its own work/ subagent: %s", resultText(r))
	}
	if out := s.describeAgentsFor(ctx, space.Machine, space.Session, "all", "", "", ""); !strings.Contains(out, child.Session) {
		t.Errorf("agents_list omitted work/ subagent %s:\n%s", child.Session, out)
	}
	// Another space cannot inspect or cancel qa-notes's own task.
	for _, tool := range []string{"a2a_get", "a2a_cancel"} {
		if r := spaceA2ACall(t, s, other, tool, map[string]any{"task_id": view.ID}); !r.IsError {
			t.Errorf("other space %s of task: %s", tool, resultText(r))
		}
	}
	if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+view.ID+`","message_id":"child-done-1","state":"completed","text":"Checklist ready."}`)); r.IsError {
		t.Fatalf("child report: %s", resultText(r))
	}
	before := len(h.sentCalls())
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	if sent := h.sentCalls(); len(sent) <= before || !strings.Contains(string(sent[len(sent)-1].Params), "Checklist ready.") {
		t.Fatalf("reply not delivered to space conversation: %d -> %d", before, len(sent))
	}
}

// G24 workdir root refusal and permission cap: assistant/space root folders and non-work subdirs stay refused.
func TestA2ASpaceWorkdirAndPermissionGuards(t *testing.T) {
	s, h, _, space, _, _, _ := spaceA2AFixture(t)
	h.fakeModel(t)
	for _, cwd := range []string{
		"/home/me/.persona/assistant",
		"/home/me/.persona/tracks/qa-notes",
		"/home/me/.persona/tracks/qa-other/scratch",
		"/home/me/.persona/health",
	} {
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": cwd,
			"message_id": "space-into-track-" + strings.ReplaceAll(cwd, "/", "_"), "text": "Work in a blocked folder."})
		if !res.IsError || !strings.Contains(resultText(res), errA2ATrackDir.Error()) {
			t.Errorf("launch into %s = %s, want errA2ATrackDir", cwd, resultText(res))
		}
	}
	if !errors.Is(errA2ATrackDir, errA2AUnavailable) {
		t.Error("errA2ATrackDir must wrap errA2AUnavailable")
	}
	for _, mode := range []string{"acceptEdits", "auto", "bypassPermissions"} {
		res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "permission_mode": mode,
			"message_id": "space-escalate-" + mode, "text": "Escalate."})
		if !res.IsError {
			t.Errorf("unattested escalation %s succeeded: %s", mode, resultText(res))
		}
	}
	if len(h.starts) != 0 {
		t.Fatalf("refused requests started Agents: %+v", h.starts)
	}
}

// A space whose information is sensitive by default (finance) still asks the owner before anything leaves it.
func TestA2ASensitiveSpaceLaunchWaitsForTheOwner(t *testing.T) {
	s, h, _, _, _, main, _ := spaceA2AFixture(t)
	h.fakeModel(t)
	money := a2aRef{"mac", "space-money-0001"}
	if !s.trackPolicy(t.Context(), "qa-money").ConfirmOutbound {
		t.Fatal("the finance space's hand-offs are not confirmed")
	}
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"launch", map[string]any{"machine_id": "box", "cwd": "/code/app", "message_id": "money-launch-1", "text": "Summarize a synthetic monthly budget."}},
		{"send_main", map[string]any{"machine_id": main.Machine, "session_id": main.Session, "message_id": "money-main-1", "text": "Share synthetic budget with main."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			raw, _ := json.Marshal(tc.args)
			res := s.mcpCall(ctx, money.Machine, money.Session, "a2a_send", raw, false)
			if got := resultText(res); !res.IsError || strings.Contains(got, errA2AUnavailable.Error()) ||
				!strings.Contains(got, "nothing was sent") && !strings.Contains(got, context.DeadlineExceeded.Error()) {
				t.Fatalf("unconfirmed %s = %s", tc.name, got)
			}
		})
	}
	if len(h.starts) != 0 {
		t.Fatalf("unconfirmed launch started an Agent: %+v", h.starts)
	}
}

const (
	rawMainCwd  = "/home/u/.persona/assistant"
	rawNotesCwd = "/home/u/.persona/tracks/qa-notes"
	rawOtherCwd = "/home/u/.persona/tracks/qa-other"
)

func nodeRows(h *a2aTestHub, space, other, main a2aRef) {
	h.sessions["mac"] = []proto.Session{
		{SessionID: space.Session, Cwd: rawNotesCwd, Status: proto.StatusIdle, Agent: "claude", PermissionMode: "acceptEdits"},
		{SessionID: other.Session, Cwd: rawOtherCwd, Status: proto.StatusIdle, Agent: "claude"},
		{SessionID: main.Session, Cwd: rawMainCwd, Status: proto.StatusIdle, Agent: "claude"},
	}
}

func a2aToolsListed(t *testing.T, s *Service, ref a2aRef, callerCwd string) []string {
	t.Helper()
	ctx := withNodeCallerCwd(t.Context(), ref.Machine, ref.Session, callerCwd)
	out := s.sessionMCPToolsSince(ctx, ref.Machine, ref.Session, true, false, "")
	out["tools"] = s.withToolLoading(ctx, ref.Session, out["tools"].([]proto.Tool), true)
	var names []string
	for _, tool := range out["tools"].([]proto.Tool) {
		if assistantwire.IsA2ATool(tool.Name) {
			names = append(names, tool.Name)
			if !tool.WorkGuideTool {
				t.Errorf("%s is not a work tool of %s", tool.Name, ref.Session)
			}
		}
	}
	return names
}

// Node-listed space conversations (Assistant=false, directory only) and first-turn unlisted sessions get all A2A
// tools, can launch subagents and receive replies, while archived and subagent rows stay excluded from peers.
func TestA2ASpaceNodeListedAndFirstTurn(t *testing.T) {
	s, h, st, space, other, main, peer := spaceA2AFixture(t)
	ctx := t.Context()
	h.fakeModel(t)
	h.startReply = func(args map[string]any, row *proto.Session) *proto.StartInstead {
		row.SessionID = args["session_id"].(string)
		return nil
	}
	nodeRows(h, space, other, main)
	cfg := s.a2aConfig(ctx)
	if got := a2aToolsListed(t, s, space, rawNotesCwd); len(got) != len(assistantwire.A2AToolNames) {
		t.Fatalf("A2A tools = %v", got)
	}
	fresh := a2aRef{"mac", "space-new-0001"}
	if got := a2aToolsListed(t, s, fresh, rawNotesCwd); len(got) != len(assistantwire.A2AToolNames) {
		t.Fatalf("first-turn A2A tools = %v", got)
	}
	// Main conversation listed with Assistant=false by its node is still private to a2a_read.
	if res := spaceA2ACall(t, s, peer, "a2a_read", map[string]any{"machine_id": main.Machine, "session_id": main.Session}); !res.IsError {
		t.Errorf("peer read main conversation: %s", resultText(res))
	}
	open := proto.Session{SessionID: space.Session, Assistant: true, Space: "qa-notes", Status: proto.StatusOffline,
		Capabilities: &proto.SessionCapabilities{Send: true, StopCause: proto.StopIdle}}
	archived := open
	archived.Archived = true
	if !a2aResumeAllowed(open, false) || a2aResumeAllowed(archived, false) {
		t.Fatal("a2aResumeAllowed should allow open space session and refuse archived")
	}
	res := spaceA2ACall(t, s, space, "a2a_send", map[string]any{"machine_id": "box", "cwd": "/code/app", "launcher": "codex",
		"message_id": "raw-launch-1", "text": "Compare two synthetic itineraries."})
	if res.IsError {
		t.Fatalf("launch: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatal(err)
	}
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	var task *a2aTask
	waitFor(t, "raw launch started", func() bool {
		var err error
		task, err = decodeA2A(st.A2AGet(ctx, view.ID))
		return err == nil && task != nil && task.Launch != nil && !task.Launch.Pending
	})
	child := task.target()
	h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: child.Session, Status: proto.StatusIdle, Agent: "codex",
		IsSubagent: true, Capabilities: &proto.SessionCapabilities{Send: true, Read: true}})
	if r := s.a2aTool(ctx, child, "a2a_report", json.RawMessage(`{"task_id":"`+view.ID+`","message_id":"raw-done-1","state":"completed","text":"Checklist ready."}`)); r.IsError {
		t.Fatalf("report: %s", resultText(r))
	}
	before := len(h.sentCalls())
	processMemA2A(t, s, st.memA2AStore, cfg, view.ID)
	if len(h.sentCalls()) <= before {
		t.Fatal("reply not delivered to node-listed space conversation")
	}
}
