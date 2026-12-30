package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type decisionItemsHub struct {
	*permTestHub
	items     map[string][]proto.Item
	hookReads int
	sends     []json.RawMessage
}

func newDecisionItemsHub() *decisionItemsHub {
	return &decisionItemsHub{permTestHub: newPermTestHub(), items: map[string][]proto.Item{}}
}

func (h *decisionItemsHub) setItems(sid string, items ...proto.Item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.items[sid] = items
}

func (h *decisionItemsHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	if p.Method == assistantwire.DeviceSessionSend || p.Method == assistantwire.DeviceSessionSendOnce {
		h.mu.Lock()
		h.sends = append(h.sends, p.Params)
		h.mu.Unlock()
	}
	if p.Method == assistantwire.DeviceSessionItems {
		var args struct {
			SessionID string `json:"session_id"`
			Turns     int    `json:"turns"`
			Lazy      bool   `json:"lazy_images"`
		}
		_ = json.Unmarshal(p.Params, &args)
		h.mu.Lock()
		if args.Turns == 1 && args.Lazy && len(h.items[args.SessionID]) > 0 {
			h.hookReads++
		}
		items := append([]proto.Item(nil), h.items[args.SessionID]...)
		h.mu.Unlock()
		return json.Marshal(map[string]any{"items": items})
	}
	return h.permTestHub.DeviceCall(ctx, p)
}

type decisionEnv struct {
	hub     *decisionItemsHub
	svc     *assistant.Service
	db      *db.DB
	todoID  string
	session string
}

func newDecisionEnv(t *testing.T) decisionEnv {
	t.Helper()
	hub := newDecisionItemsHub()
	hub.hello.DoneDelayMS = 50
	svc, database := setupPermService(t, hub)
	const sid = "rev00001"
	now := time.Now().UTC()
	hub.setSessions("box", proto.Session{
		SessionID: sid, MachineID: "box", Agent: "claude", Launcher: "claude",
		Cwd: "/code/app", Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	})
	if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{
		"machine": "box", "session_id": sid, "text": "Review code",
		"task": map[string]any{"title": "Review", "done_when": []string{"findings posted"}},
	}); err != nil {
		t.Fatalf("agent_send: %v", err)
	}
	code, body := resumeHTTPJSON(t, svc, http.MethodGet, "/api/v1/todos", nil)
	if code != 200 {
		t.Fatalf("todos: %d %s", code, body)
	}
	var list struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(body, &list); err != nil || len(list.Todos) != 1 {
		t.Fatalf("one todo wanted: %s", body)
	}
	todoID := list.Todos[0].ID
	res := svc.Tool(t.Context(), assistant.ToolCall{
		MachineID: "server", SessionID: "conv1", Name: "task_review",
		Arguments: json.RawMessage(`{"todo_id":"` + todoID + `","verdict":"needs_user","why_owner":"irreversible","prior_decision":"none","new_context":"review found a writable fix","headline":"Choose next step","recommend":"Repair","cost_of_waiting":"Blocked","options":[{"label":"Repair","leads_to":"Edit code"},{"label":"Inspect","leads_to":"Keep reading"}]}`),
	})
	if res.IsError {
		t.Fatalf("task_review: %+v", res)
	}
	return decisionEnv{hub: hub, svc: svc, db: database, todoID: todoID, session: sid}
}

type decisionLedgerEntry struct {
	AcceptedAt time.Time `json:"accepted_at"`
	DueAt      time.Time `json:"due_at,omitempty"`
	AgentReply *struct {
		Handled bool `json:"handled,omitempty"`
	} `json:"agent_reply,omitempty"`
}

func (e decisionEnv) ledger(t *testing.T) decisionLedgerEntry {
	t.Helper()
	var asks map[string]decisionLedgerEntry
	ok, err := e.db.Setting(t.Context(), "assistant.acceptance", &asks)
	if err != nil {
		t.Fatalf("read acceptance: %v", err)
	}
	if _, found := asks[e.todoID]; !ok || !found {
		t.Fatal("decision missing from ledger")
	}
	return asks[e.todoID]
}

func (e decisionEnv) waitPaused(t *testing.T) {
	t.Helper()
	waitSettleUntil(t, "decision pause", 5*time.Second, func() bool {
		got := e.ledger(t)
		return got.AgentReply != nil
	})
}

// waitDecisionStaysOpen polls until timeout and fails if the decision pauses in the window:
// event handling is asynchronous, so a single read immediately after Notify is not enough.
func waitDecisionStaysOpen(t *testing.T, e decisionEnv, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	tk := time.NewTicker(10 * time.Millisecond)
	defer tk.Stop()
	for {
		if got := e.ledger(t); got.AgentReply != nil || !got.AcceptedAt.IsZero() {
			t.Fatalf("decision paused while it should stay open: %+v", got)
		}
		if !time.Now().Before(deadline) {
			return
		}
		<-tk.C
	}
}

func forwardedEnvelope() string {
	return inboxcontext.ForwardEnvelope("github", "gh:1", "reviewer", "CI failed", "Please re-check.",
		"todo_1", "https://example/repo/pull/1", "pull_request")
}

// hubEventServer is a hub that lets the test push one-way events to the manager connection.
func hubEventServer(t *testing.T, push func(*rpc.Peer)) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		conn := bus.NewConn(r.Context(), ws)
		peer := rpc.New("test-hub", conn)
		peer.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == assistantwire.MethodHello {
				var hello assistantwire.Hello
				hello.Owner, hello.Locale, hello.Assistant.MachineID = "Owner", "en", "server"
				return hello, nil
			}
			return map[string]any{"ok": true}, nil
		}
		go push(peer)
		_ = peer.Serve(r.Context(), conn)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func startDecisionBus(t *testing.T, svc *assistant.Service, hubURL string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	b := assistant.NewBusHub(assistant.BusOptions{Hub: hubURL, Token: "test-only", Backoff: 10 * time.Millisecond})
	done := make(chan struct{})
	go func() { defer close(done); _ = b.Run(ctx, svc) }()
	if err := b.Wait(ctx); err != nil {
		t.Fatalf("BusHub.Wait: %v", err)
	}
	t.Cleanup(func() { cancel(); <-done })
}

func pushUserSpoke(t *testing.T, peer *rpc.Peer, sender assistantwire.UserSpokeSender, session, text string) {
	t.Helper()
	params := assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "box", SessionID: session},
		Text:       text,
		Sender:     sender,
	}
	if err := peer.Notify(assistantwire.EventUserSpoke, params); err != nil {
		t.Fatalf("notify user_spoke: %v", err)
	}
}

// The hub-authenticated owner event reaches the decision gate with the identity in context.
// An automated-looking body from an attested sender is the owner quoting it; /compact still
// must not pause the default.
func TestAttestedUserSpokeCompactDoesNotPauseDecision(t *testing.T) {
	e := newDecisionEnv(t)
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	pushUserSpoke(t, peer, assistantwire.UserSpokeSenderPerson, e.session, "/compact")
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
}

func TestAttestedOwnerPastePausesDecision(t *testing.T) {
	e := newDecisionEnv(t)
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	pushUserSpoke(t, peer, assistantwire.UserSpokeSenderPerson, e.session, forwardedEnvelope())
	e.waitPaused(t)
}

func TestUnattestedAutomatedSpokeDoesNotPauseDecision(t *testing.T) {
	e := newDecisionEnv(t)
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	// Sender=other: the manager's text provenance gate still rejects the envelope.
	pushUserSpoke(t, peer, assistantwire.UserSpokeSenderOther, e.session, forwardedEnvelope())
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
}

func TestAutomatedInputHookDoesNotPauseDecision(t *testing.T) {
	checkDecisionHook(t, forwardedEnvelope())
}

func checkDecisionHook(t *testing.T, text string) {
	t.Helper()
	e := newDecisionEnv(t)
	raw, _ := json.Marshal(map[string]any{"session_id": e.session, "event": "UserPromptSubmit", "prompt_source": "user"})
	submit := func() {
		if !e.svc.NodeEvent("box", "hook.event", raw) {
			t.Fatal("hook event rejected")
		}
	}
	e.hub.setItems(e.session, proto.Item{ID: "m", Seq: 1, Role: "user", Kind: proto.KindText, TS: time.Now(), Text: text})
	// Hook decisions run in order. A second read of the same prompt means the
	// first check returned before we replace the transcript with owner input.
	submit()
	submit()
	waitSettleUntil(t, "second ordered hook read", 5*time.Second, func() bool {
		e.hub.mu.Lock()
		defer e.hub.mu.Unlock()
		return e.hub.hookReads >= 2
	})
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
	e.hub.setItems(e.session, proto.Item{ID: "owner", Seq: 2, Role: "user", Kind: proto.KindText, TS: time.Now(), Text: "Please limit the rollout."})
	submit()
	e.waitPaused(t)
}

func TestAutomatedInputTurnEndDoesNotWithdrawDecision(t *testing.T) {
	checkDecisionTurn(t, forwardedEnvelope())
}

func checkDecisionTurn(t *testing.T, text string) {
	t.Helper()
	t.Run("automated", func(t *testing.T) { checkDecisionTurnInput(t, proto.Item{Text: text}, false) })
	t.Run("owner", func(t *testing.T) { checkDecisionTurnInput(t, proto.Item{Text: "Please limit the rollout."}, true) })
}

// checkDecisionTurnInput ends a turn that input opened with a done closeout: only the owner's own words withdraw the
// decision. input carries what the transcript line adds to the text, such as the send's client_msg_id.
func checkDecisionTurnInput(t *testing.T, input proto.Item, owner bool) {
	t.Helper()
	e := newDecisionEnv(t)
	ref := assistant.SessionRef{MachineID: "box", SessionID: e.session}
	e.svc.TurnStarted(t.Context(), ref)
	now := time.Now().UTC()
	answer := "<closeout status=\"done\">\nverified: Saved the draft.\n</closeout>"
	e.hub.setSessions("box", proto.Session{
		SessionID: e.session, MachineID: "box", Agent: "claude", Launcher: "claude",
		Cwd: "/code/app", Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now, LastText: answer,
	})
	input.ID, input.Role, input.Kind, input.TS = "m", "user", proto.KindText, now
	e.hub.setItems(e.session,
		input,
		proto.Item{ID: "a", Role: "assistant", Kind: proto.KindText, TS: now.Add(time.Nanosecond), Text: answer},
		proto.Item{ID: "end", Kind: "turn_duration", TS: now.Add(2 * time.Nanosecond)},
	)
	before := len(readTodoReceipts(t, e.db, e.todoID))
	e.svc.TurnEnded(t.Context(), ref)
	// The task writes its receipt after decisionReplyTurnEnded, including
	// when the input was ignored. This also waits out the settle timer.
	waitSettleUntil(t, "new turn receipt", 5*time.Second, func() bool {
		return len(readTodoReceipts(t, e.db, e.todoID)) > before
	})
	if owner {
		got := e.ledger(t)
		if got.AgentReply == nil || !got.AgentReply.Handled || got.AcceptedAt.IsZero() {
			t.Fatalf("owner closeout did not withdraw decision: %+v", got)
		}
		return
	}
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
}

const (
	appSendID = "7d5b0b0e-5c0f-4f3e-9a55-2f1f3c9b7a10" // the random UUID an app gives the owner's message
	hubSendID = "7d5b0b0e-5c0f-5f3e-9a55-2f1f3c9b7a10" // the name-derived UUID the manager gives its own notice
)

// The apps' sends to a task's Agent reach the transcript with their client_msg_id and without the author=user mark, which
// only the assistant's own conversations add.
func TestOwnerQuotedNoticeTurnEndWithdrawsDecision(t *testing.T) {
	checkDecisionTurnInput(t, proto.Item{Text: forwardedEnvelope(), ClientMsgID: appSendID}, true)
}

func TestOwnerQuotedNoticeHookPausesDecision(t *testing.T) {
	e := newDecisionEnv(t)
	e.hub.setItems(e.session, proto.Item{ID: "m", Seq: 1, Role: "user", Kind: proto.KindText, TS: time.Now(),
		Text: forwardedEnvelope(), ClientMsgID: appSendID})
	raw, _ := json.Marshal(map[string]any{"session_id": e.session, "event": "UserPromptSubmit", "prompt_source": "user"})
	if !e.svc.NodeEvent("box", "hook.event", raw) {
		t.Fatal("hook event rejected")
	}
	e.waitPaused(t)
}

// A notice an older manager sent has its id and no recorded source.
func TestLegacyNoticeWithIDDoesNotWithdrawDecision(t *testing.T) {
	for _, tc := range []struct{ name, id, text string }{
		{"inbox", hubSendID, forwardedEnvelope()},
		{"wait", taskapp.AgentWaitMessageID("todo", time.Now(), "wait"), taskapp.AgentWaitWakeText("check", "hit", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDecisionTurnInput(t, proto.Item{Text: tc.text, ClientMsgID: tc.id}, false)
		})
	}
}

func TestServiceCallAddsNoticeSource(t *testing.T) {
	e := newDecisionEnv(t)
	for _, tc := range []struct{ title, text string }{
		{"Inbox", forwardedEnvelope()},
		{"Wait until", taskapp.AgentWaitWakeText("check", "hit", "")},
		{"PR event", "[Persona PR Event — automated hub notification, not a user instruction]\nTask: T"},
	} {
		t.Run(tc.title, func(t *testing.T) {
			params := map[string]any{"session_id": e.session, "text": tc.text}
			if err := e.svc.Call(t.Context(), "box", assistantwire.DeviceSessionSend, params, nil); err != nil {
				t.Fatal(err)
			}
			e.hub.mu.Lock()
			defer e.hub.mu.Unlock()
			for _, raw := range e.hub.sends {
				var send struct {
					Text   string              `json:"text"`
					Source proto.MessageSource `json:"message_source"`
				}
				if err := json.Unmarshal(raw, &send); err != nil {
					t.Fatal(err)
				}
				if send.Text == prompts.MessageSourceText(tc.text, &send.Source) {
					if send.Source.Kind != proto.SourceNotice || send.Source.Title != tc.title {
						t.Fatalf("wrong outgoing source: %+v", send.Source)
					}
					return
				}
			}
			t.Fatal("notification never reached device")
		})
	}
}

// Supervisor/direction conversation: the same authenticated identity applies; /compact does
// not hand the card back.
func TestAttestedCompactInSupervisorConversationDoesNotHandBack(t *testing.T) {
	e := newDecisionEnv(t)
	// The fixture's task is supervised by conv1 on the server machine.
	peerCh := make(chan *rpc.Peer, 1)
	url := hubEventServer(t, func(p *rpc.Peer) { peerCh <- p })
	startDecisionBus(t, e.svc, url)
	peer := <-peerCh
	// A /compact maintenance command in the supervisor chat must not hand the card back...
	params := assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: "conv1"},
		Text:       "/compact",
		Sender:     assistantwire.UserSpokeSenderPerson,
	}
	if err := peer.Notify(assistantwire.EventUserSpoke, params); err != nil {
		t.Fatal(err)
	}
	waitDecisionStaysOpen(t, e, 500*time.Millisecond)
	// ...and a real option choice in the same supervisor chat does: proves the reverse
	// supervision lookup was hit rather than silently finding no candidates.
	choice := assistantwire.UserSpokeParams{
		SessionRef: assistantwire.SessionRef{MachineID: "server", SessionID: "conv1"},
		Text:       "Repair",
		Sender:     assistantwire.UserSpokeSenderPerson,
	}
	if err := peer.Notify(assistantwire.EventUserSpoke, choice); err != nil {
		t.Fatal(err)
	}
	e.waitPaused(t)
}

// The event id survives a retry, while an owner quoting the same update has an app id.
func TestScopedInboxUpdateKeepsOwnerDecisionOpen(t *testing.T) {
	text := prompts.RenderExternalInboxUpdate(prompts.ExternalInboxUpdate{Language: "English", Event: hubSendID, Summary: "Review the release notes."})
	e := newDecisionEnv(t)
	params := inboxcontext.ForwardParams(e.session, text, hubSendID)
	if err := e.svc.Call(t.Context(), "box", assistantwire.DeviceSessionSend, params, nil); err != nil {
		t.Fatal(err)
	}
	e.hub.mu.Lock()
	sends := append([]json.RawMessage(nil), e.hub.sends...)
	e.hub.mu.Unlock()
	var notice proto.Item
	for _, raw := range sends {
		var send struct {
			ID     string               `json:"client_msg_id"`
			Text   string               `json:"text"`
			Source *proto.MessageSource `json:"message_source"`
		}
		if err := json.Unmarshal(raw, &send); err != nil {
			t.Fatal(err)
		}
		if send.ID == hubSendID {
			notice = proto.Item{Text: send.Text, ClientMsgID: send.ID, Source: send.Source}
		}
	}
	if notice.Source == nil || notice.Source.Kind != proto.SourceNotice || notice.Source.Title != "Inbox" || notice.Text != prompts.MessageSourceText(text, notice.Source) {
		t.Fatal("missing Inbox provenance on the device request")
	}
	t.Run("recorded", func(t *testing.T) { checkDecisionTurnInput(t, notice, false) })
	t.Run("source block only", func(t *testing.T) {
		checkDecisionTurnInput(t, proto.Item{Text: notice.Text, ClientMsgID: hubSendID}, false)
	})
	t.Run("older scoped delivery", func(t *testing.T) { checkDecisionTurnInput(t, proto.Item{Text: text, ClientMsgID: hubSendID}, false) })
	t.Run("owner quotes update", func(t *testing.T) {
		checkDecisionTurnInput(t, proto.Item{Text: notice.Text, ClientMsgID: appSendID}, true)
	})
	t.Run("owner reply", func(t *testing.T) {
		checkDecisionTurnInput(t, proto.Item{Text: "Please limit the rollout.", ClientMsgID: appSendID}, true)
	})
}
