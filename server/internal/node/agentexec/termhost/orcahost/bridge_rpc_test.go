package orcahost_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// rpcBridgeLocal extends bookBridgeLocal with Bash tool summary extraction and StartID validation, matching the
// production bridge local adapter without needing *Node.
type rpcBridgeLocal struct {
	bookBridgeLocal
	h *rpcBridge
}

func (l *rpcBridgeLocal) PublishBotHomes(homes *orcahost.BotHomes) { l.h.homes.Store(homes) }

func (l *rpcBridgeLocal) ToolSummary(name string, input json.RawMessage) string {
	if name == "Bash" {
		var p struct {
			Command string `json:"command"`
		}
		if json.Unmarshal(input, &p) == nil && p.Command != "" {
			return p.Command
		}
	}
	return ""
}

func (l *rpcBridgeLocal) StartID(requested string) string {
	return orca.StartID(requested, func() string { return "generatedstartid" })
}

// rpcBridge runs orcahost.NewBridge over an in-memory net.Pipe directly against a fake Orca, recording every session
// snapshot, launcher push, interaction card, cancel, and mode_set audit event without constructing a *Node.
type rpcBridge struct {
	peer      *rpc.Peer
	bridge    *orcahost.Bridge
	mu        sync.Mutex
	rows      map[string]*orcawire.SessionRow
	launchers map[string]proto.Launcher
	asked     []proto.Interaction
	cancels   []string
	modeSets  []proto.ModeSetEvent
	resolve   func(proto.Interaction) proto.Resolution
	homes     atomic.Pointer[orcahost.BotHomes]
	seen      func([]proto.Session) // onRows
	local     *rpcBridgeLocal
}

// folded are the rows last pushed as the node lists them: a bot's runs under its Home Chat.
func (h *rpcBridge) folded() []proto.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.foldedLocked()
}

func (h *rpcBridge) foldedLocked() []proto.Session {
	list := make([]proto.Session, 0, len(h.rows))
	for _, row := range h.rows {
		s := proto.Session{SessionID: string(row.SessionID), Title: row.Title, Cwd: row.Cwd, Status: row.Status, Host: proto.EngineOrca, UpdatedAt: row.UpdatedAt}
		if row.Bot != nil {
			s.SetBot(&proto.BotRef{ID: proto.BotID(row.Bot.ID), Name: row.Bot.Name, Home: row.Bot.Home, Untitled: row.Bot.Untitled})
		}
		list = append(list, s)
	}
	orcahost.LinkBotRuns(list, h.homes.Load())
	return list
}

// onRows has fn see every list from now on, as folded gives it, when it is pushed.
func (h *rpcBridge) onRows(fn func([]proto.Session)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen = fn
}

func startRPCBridge(t *testing.T, client *orcart.Client, bookPath string, poll, tabs, bots time.Duration,
	resolve func(proto.Interaction) proto.Resolution) *rpcBridge {
	t.Helper()
	bridgeEnd, nodeEnd := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	if resolve == nil {
		resolve = func(proto.Interaction) proto.Resolution { <-release; return proto.Resolution{Dismiss: true} }
	}
	h := &rpcBridge{
		peer:      rpc.New("n", nodeEnd),
		rows:      map[string]*orcawire.SessionRow{},
		launchers: map[string]proto.Launcher{},
		resolve:   resolve,
	}
	h.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "runtime.hello":
			return map[string]any{"ok": true}, nil
		case "interaction.create":
			var p struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			if err := json.Unmarshal(params, &p); err != nil {
				return nil, err
			}
			h.mu.Lock()
			h.asked = append(h.asked, p.Interaction)
			fn := h.resolve
			h.mu.Unlock()
			return fn(p.Interaction), nil
		default:
			return map[string]any{"ok": true}, nil
		}
	}
	h.peer.OnEvent = func(event string, params json.RawMessage) {
		switch event {
		case "runtime.sessions":
			var push struct {
				Sessions []*orcawire.SessionRow `json:"sessions"`
			}
			if json.Unmarshal(params, &push) == nil {
				h.mu.Lock()
				next := make(map[string]*orcawire.SessionRow, len(push.Sessions))
				for _, row := range push.Sessions {
					next[string(row.SessionID)] = row
				}
				h.rows = next
				if h.seen != nil {
					h.seen(h.foldedLocked())
				}
				h.mu.Unlock()
			}
		case "runtime.launchers":
			var push struct {
				Launchers []proto.Launcher `json:"launchers"`
			}
			if json.Unmarshal(params, &push) == nil {
				h.mu.Lock()
				next := make(map[string]proto.Launcher, len(push.Launchers))
				for _, l := range push.Launchers {
					next[l.Name] = l
				}
				h.launchers = next
				h.mu.Unlock()
			}
		case "interaction.cancel":
			var p struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(params, &p) == nil && p.ID != "" {
				h.mu.Lock()
				h.cancels = append(h.cancels, p.ID)
				h.mu.Unlock()
			}
		case proto.EventModeSet:
			var e proto.ModeSetEvent
			if json.Unmarshal(params, &e) == nil {
				h.mu.Lock()
				h.modeSets = append(h.modeSets, e)
				h.mu.Unlock()
			}
		}
	}
	nodeDone, bridgeDone := make(chan error, 1), make(chan error, 1)
	go func() { nodeDone <- h.peer.Serve(ctx, nodeEnd) }()
	local := &rpcBridgeLocal{bookBridgeLocal: bookBridgeLocal{book: orca.OpenBook(bookPath)}, h: h}
	bridge := orcahost.NewBridge(client, bridgeEnd, local, t.Logf)
	h.bridge, h.local = bridge, local
	go func() { bridgeDone <- bridge.Run(ctx, "test", "inst", poll, tabs, bots) }()
	t.Cleanup(func() {
		close(release)
		cancel()
		_ = bridgeEnd.Close()
		_ = nodeEnd.Close()
		<-bridgeDone
		<-nodeDone
	})
	return h
}

func (h *rpcBridge) call(t *testing.T, method string, params any) (json.RawMessage, error) {
	t.Helper()
	var out json.RawMessage
	err := h.peer.Call(t.Context(), method, params, &out)
	return out, err
}

func (h *rpcBridge) row(id string) (*orcawire.SessionRow, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, ok := h.rows[id]
	return r, ok
}

func (h *rpcBridge) launchersMap() map[string]proto.Launcher {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make(map[string]proto.Launcher, len(h.launchers))
	for k, v := range h.launchers {
		out[k] = v
	}
	return out
}

func rpcErrCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

func startChatsBridge(t *testing.T, o *orcaisotest.Chats, resolve func(proto.Interaction) proto.Resolution) *rpcBridge {
	t.Helper()
	h := startRPCBridge(t, &orcart.Client{MetaPath: o.Fake.MetaPath}, "", 50*time.Millisecond, 50*time.Millisecond, time.Hour, resolve)
	waitUntil(t, "the chat listed", func() bool { _, ok := h.row(orcaisotest.ChatUUID); return ok })
	return h
}

// Before the transcript is on disk the bridge answers session.items from Orca's journal with a page the hub can read:
// history is a string (the journal's epoch; the hub's itemSpan), never a bool (#4886).
func TestOrcaBridgeItemsBeforeTranscriptDecodeAsSpan(t *testing.T) {
	o := orcaisotest.NewChats(t)
	h := startChatsBridge(t, o, nil)
	raw, err := h.call(t, "session.items", map[string]any{"session_id": orcaisotest.ChatUUID})
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items   []json.RawMessage `json:"items"`
		History string            `json:"history,omitempty"`
		ToSeq   *int              `json:"to_seq,omitempty"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("hub can't read %s: %v", raw, err)
	}
	if len(page.Items) != 0 || page.History != "orca:ep-1.items4" || page.ToSeq == nil || *page.ToSeq != 0 {
		t.Fatalf("page %s", raw)
	}
}

// The bridge's refusals keep the codes the node and the apps act on, and carry a reason the hub words in the user's
// language; Orca's own words go with a refusal.
func TestOrcaBridgeErrorsCarryReasons(t *testing.T) {
	o := orcaisotest.NewChats(t)
	h := startChatsBridge(t, o, nil)
	o.Fake.Handle("agentSession.send", func(map[string]any) any {
		return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_busy", "message": "The chat is busy."}}
	})
	_, err := h.call(t, "session.send", map[string]any{"session_id": orcaisotest.ChatUUID, "text": "x", "client_msg_id": "m-r"})
	if err == nil || !strings.Contains(err.Error(), "The chat is busy.") {
		t.Fatalf("refusal %v", err)
	}
	_, err = h.call(t, "session.interrupt", map[string]any{"session_id": "5d2c7a10-3b4e-4f6a-8c9d-0e1f2a3b4c5d"})
	if err == nil {
		t.Fatal("an unknown chat interrupted")
	}
}

// The detail is the tool's input as JSON, as Orca 1.4.246 sends a Bash approval.
const orcaApproval = `[{"itemId":"it-1","revision":2,"body":{"kind":"approval","title":"Allow Bash?",
"detail":"{\n  \"command\": \"rm -rf build\",\n  \"description\": \"Remove the build\"\n}",
"options":[{"id":"allow","label":"Allow"},{"id":"allowForSession","label":"Allow for this session"},{"id":"deny","label":"Deny"}],
"resolution":{"state":"pending"}}}]`

// Orca's pending approval is a Claude permission card on the phone; "always" answers with Orca's for-this-session
// option, at the prompt's revision.
func TestOrcaBridgeApprovalCard(t *testing.T) {
	o := orcaisotest.NewChats(t)
	allow := true
	h := startChatsBridge(t, o, func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Allow: &allow, Always: true}
	})
	o.Set("blocked", orcaApproval)
	waitUntil(t, "the answer in Orca", func() bool { return len(o.Answered("agentSession.respondToApproval")) > 0 })
	h.mu.Lock()
	ix := h.asked[0]
	h.mu.Unlock()
	if ix.Kind != proto.IxPermission || ix.ToolName != "Bash" || ix.Summary != "rm -rf build" || ix.SessionID != orcaisotest.ChatUUID ||
		ix.Agent != "" || !strings.Contains(string(ix.ToolInput), `"description":"Remove the build"`) {
		t.Fatalf("card %+v", ix)
	}
	got := o.Answered("agentSession.respondToApproval")[0]
	if got["optionId"] != "allowForSession" || got["itemId"] != "it-1" || got["expectedRevision"] != float64(2) {
		t.Fatalf("answer %v", got)
	}
	o.Set("working", "[]")
	polls := o.Fake.Count("worktree.ps")
	waitUntil(t, "three refreshes after approval cleared", func() bool { return o.Fake.Count("worktree.ps") >= polls+3 })
	if n := len(o.Answered("agentSession.respondToApproval")); n != 1 {
		t.Errorf("answered %d times", n)
	}
}

// #3828: a subagent's approval blocks the row while the main agent works on (waiting for the subagent): the chat is
// blocked and the approval reaches the phone as a card of that subagent.
func TestOrcaBridgeSubagentApprovalCard(t *testing.T) {
	o := orcaisotest.NewChats(t)
	h := startChatsBridge(t, o, nil)
	o.With(func(o *orcaisotest.Chats) { o.Main = "working" })
	o.Set("blocked", strings.Replace(orcaApproval, `"revision":2,`, `"revision":2,"agentId":"sub-1",`, 1))
	waitUntil(t, "the subagent's card", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.asked) > 0 })
	h.mu.Lock()
	ix := h.asked[0]
	h.mu.Unlock()
	if ix.AgentID != "sub-1" || ix.SessionID != orcaisotest.ChatUUID || ix.Kind != proto.IxPermission {
		t.Fatalf("card %+v", ix)
	}
	if s, _ := h.row(orcaisotest.ChatUUID); s == nil || s.Status != proto.StatusBlocked {
		t.Fatalf("status %+v, want blocked", s)
	}
}

// A card answered in Orca first leaves the phone.
func TestOrcaBridgeWithdrawsAnsweredCards(t *testing.T) {
	o := orcaisotest.NewChats(t)
	h := startChatsBridge(t, o, nil)
	o.Set("blocked", orcaApproval)
	waitUntil(t, "the card", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.asked) > 0 })
	o.Set("working", "[]") // answered on the computer
	waitUntil(t, "the card withdrawn", func() bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		return len(h.cancels) == 1 && h.cancels[0] == h.asked[0].ID
	})
	if n := len(o.Answered("agentSession.respondToApproval")); n != 0 {
		t.Errorf("answered %d times", n)
	}
}

// A question's answers go back as Orca's question and option ids, a multi-select's labels joined with ", ", words
// that match no option as the written answer.
func TestOrcaBridgeQuestionCard(t *testing.T) {
	o := orcaisotest.NewChats(t)
	h := startChatsBridge(t, o, func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which tests?": "Unit, E2E", "Where?": "staging-2"}}
	})
	o.Set("blocked", `[{"itemId":"q-1","revision":1,"body":{"kind":"question","question":"Which tests?","options":[],
"questions":[{"id":"qa","question":"Which tests?","multiSelect":true,"options":[{"id":"u","label":"Unit"},{"id":"e","label":"E2E"}]},
{"id":"qb","question":"Where?","multiSelect":false,"options":[{"id":"s","label":"staging"}]}],"resolution":{"state":"pending"}}}]`)
	waitUntil(t, "the answer in Orca", func() bool { return len(o.Answered("agentSession.respondToQuestion")) > 0 })
	h.mu.Lock()
	ix := h.asked[0]
	h.mu.Unlock()
	if ix.Kind != proto.IxQuestion || len(ix.Questions) != 2 || !ix.Questions[0].MultiSelect || ix.Questions[0].Options[1].Label != "E2E" {
		t.Fatalf("card %+v", ix)
	}
	got, _ := json.Marshal(o.Answered("agentSession.respondToQuestion")[0]["answers"])
	if want := `[{"optionIds":["u","e"],"questionId":"qa"},{"optionIds":[],"other":"staging-2","questionId":"qb"}]`; string(got) != want {
		t.Fatalf("answers %s, want %s", got, want)
	}
}

// An answer Orca turns down is not lost: while Orca still waits on the approval, it goes on the phone again as a new
// card, which says in Orca's words why the last answer was not taken; the next answer goes to Orca.
func TestOrcaBridgeOffersARefusedAnswerAgain(t *testing.T) {
	o := orcaisotest.NewChats(t)
	allow := true
	h := startChatsBridge(t, o, func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow} })
	o.Fake.Handle("agentSession.respondToApproval", func(map[string]any) any {
		if len(o.Answered("agentSession.respondToApproval")) == 1 {
			return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_revision_stale",
				"message": "The request changed; answer it again."}}
		}
		return map[string]any{"ok": true, "value": map[string]any{}}
	})
	o.Set("blocked", orcaApproval)
	waitUntil(t, "the second card", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.asked) >= 2 })
	waitUntil(t, "the second answer in Orca", func() bool { return len(o.Answered("agentSession.respondToApproval")) >= 2 })
	h.mu.Lock()
	first, second := h.asked[0], h.asked[1]
	h.mu.Unlock()
	if first.ID == second.ID || first.Reason != "" || second.Reason != "The request changed; answer it again." ||
		second.Kind != proto.IxPermission || second.ToolName != "Bash" {
		t.Fatalf("cards %+v / %+v", first, second)
	}
	o.Set("working", "[]")
	polls := o.Fake.Count("worktree.ps")
	waitUntil(t, "a few more refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+3 })
	if n := len(o.Answered("agentSession.respondToApproval")); n != 2 {
		t.Errorf("answered %d times", n)
	}
}

// A question of five parts keeps all five answers: every one goes to Orca, none is cut off.
func TestOrcaBridgeKeepsEveryAnswer(t *testing.T) {
	o := orcaisotest.NewChats(t)
	var qs []string
	answers := map[string]string{}
	for i := range 5 {
		q := "Question " + string(rune('A'+i)) + "?"
		qs = append(qs, `{"id":"q`+string(rune('a'+i))+`","question":"`+q+`","multiSelect":false,"options":[{"id":"y","label":"Yes"}]}`)
		answers[q] = "Yes"
	}
	_ = startChatsBridge(t, o, func(proto.Interaction) proto.Resolution { return proto.Resolution{Answers: answers} })
	o.Set("blocked", `[{"itemId":"q-5","revision":1,"body":{"kind":"question","question":"Question A?","options":[],"questions":[`+
		strings.Join(qs, ",")+`],"resolution":{"state":"pending"}}}]`)
	waitUntil(t, "the answer in Orca", func() bool { return len(o.Answered("agentSession.respondToQuestion")) > 0 })
	got := o.Answered("agentSession.respondToQuestion")[0]["answers"].([]any)
	if len(got) != 5 {
		t.Fatalf("%d answers: %v", len(got), got)
	}
}

func TestOrcaPlanModeChoiceIsAudited(t *testing.T) {
	o := orcaisotest.NewChats(t)
	yes := true
	h := startChatsBridge(t, o, func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Approve: &yes, Mode: "bypassPermissions", ModeActor: &proto.ModeActor{Kind: "device", DeviceID: "d1", DeviceName: "Phone"}}
	})
	plan := strings.Replace(orcaApproval, `"title":"Allow Bash?"`, `"title":"Approve plan?","subject":{"kind":"plan","text":"Inspect the project."}`, 1)
	o.Set("blocked", plan)
	waitUntil(t, "the mode audit", func() bool { h.mu.Lock(); defer h.mu.Unlock(); return len(h.modeSets) > 0 })
	h.mu.Lock()
	events := append([]proto.ModeSetEvent(nil), h.modeSets...)
	h.mu.Unlock()
	if len(events) != 1 || events[0].SessionID != orcaisotest.ChatUUID || events[0].From != "acceptEdits" || events[0].To != "bypassPermissions" || events[0].Actor.DeviceID != "d1" {
		t.Fatalf("audit: %+v", events)
	}
	set := o.Fake.Params("agentSession.setOption")
	if len(set) != 1 || set[0]["value"] != "full-access" {
		t.Fatalf("mode not applied: %+v", set)
	}
}
