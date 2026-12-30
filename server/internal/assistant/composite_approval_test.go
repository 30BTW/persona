package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/assistant/settings/standing"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance/acceptancetest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/decisioncard"
)

type compositeDecisionStore struct {
	*outboundMemoryStore
	todoStore // nil: only decision methods and GetTodo are invoked on the in-memory fixture
	decMu     sync.Mutex
	decisions []db.TodoDecisionRow
}

var _ todoStore = (*compositeDecisionStore)(nil)

func (st *compositeDecisionStore) GetTodo(context.Context, string) (*db.TodoRow, error) {
	return nil, nil
}

func (st *compositeDecisionStore) InsertTodoDecision(_ context.Context, row db.TodoDecisionRow) (bool, error) {
	st.decMu.Lock()
	defer st.decMu.Unlock()
	st.decisions = append(st.decisions, row)
	return true, nil
}

func (st *compositeDecisionStore) ListTodoDecisions(_ context.Context, todoID string, _ bool) ([]db.TodoDecisionRow, error) {
	st.decMu.Lock()
	defer st.decMu.Unlock()
	var out []db.TodoDecisionRow
	for _, row := range st.decisions {
		if row.TodoID == todoID {
			out = append(out, row)
		}
	}
	return out, nil
}

func (st *compositeDecisionStore) lastDecisionID() string {
	st.decMu.Lock()
	defer st.decMu.Unlock()
	if len(st.decisions) == 0 {
		return ""
	}
	return st.decisions[len(st.decisions)-1].ID
}

// compositeTestConnector implements CapOutboundSend returning a verified group ChatScope for larkcli/bot sends, recording every dispatched send safely under mu.
type compositeTestConnector struct {
	mu   sync.Mutex
	sent []connector.OutboundSend
}

func (*compositeTestConnector) ID() string   { return "larkcli" }
func (*compositeTestConnector) Name() string { return "Lark via lark-cli" }
func (*compositeTestConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapOutboundSend}}
}
func (*compositeTestConnector) PrepareOutbound(_ context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
	return connector.OutboundPrepareResult{
		Supported: true,
		Options: []connector.OutboundOption{{
			OptionKey:      "bot",
			Label:          "Bot (lark-cli)",
			Identity:       connector.OutboundIdentityBot,
			ChatScope:      connector.OutboundChatScopeGroup,
			ResolvedName:   "Example Group",
			ResolvedTarget: req.Target,
		}},
	}, nil
}
func (c *compositeTestConnector) SendOutbound(_ context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, req)
	return connector.OutboundSendResult{
		Outcome:    connector.OutboundOutcomeSent,
		MessageRef: "om_example_sent",
	}, nil
}

// legacyOnlyCompositeConnector implements only legacy CapInbox Reply (no CapOutboundSend), used to verify fail-closed fallback when prepareOutboundOptions returns empty options.
type legacyOnlyCompositeConnector struct {
	mu  sync.Mutex
	got []connector.InboxReply
}

func (*legacyOnlyCompositeConnector) ID() string   { return "larkcli" }
func (*legacyOnlyCompositeConnector) Name() string { return "Lark via lark-cli" }
func (*legacyOnlyCompositeConnector) Manifest() connector.Manifest {
	return connector.Manifest{Capabilities: []connector.Capability{connector.CapInbox}, Kinds: []string{KindDM, KindDoc}}
}
func (*legacyOnlyCompositeConnector) Collect(context.Context) ([]connector.InboxThing, error) {
	return nil, nil
}
func (c *legacyOnlyCompositeConnector) Reply(_ context.Context, r connector.InboxReply) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.got = append(c.got, r)
	return nil
}

type compositeTestEnv struct {
	s      *Service
	f      *fakeHub
	st     *outboundMemoryStore
	conn   *compositeTestConnector
	todo   Todo
	worker TodoAgent
	posts  func() []string
	notes  func() []string
}

func newCompositeTestEnv(t *testing.T, lang i18n.Lang) *compositeTestEnv {
	t.Helper()
	s, f, todo, posts, notes := conclusionService(t, false)
	f.mu.Lock()
	f.hello.Locale = string(lang)
	f.mu.Unlock()
	st := &outboundMemoryStore{inboxMemStore: newInboxMemStore()}
	s.setStore(func() Store { return st })
	setSettings(t, s, func(v *Settings) { v.Main = "conv1" })
	conn := &compositeTestConnector{}
	f.inbox.svc = s
	f.inbox.conns = []connector.Connector{conn}
	waitsForReview(t, s, f, todo.ID, "Ready for owner decision.")
	cur := todoNow(s, todo.ID)
	worker := lastAgent(cur)
	if worker.SessionID == "" {
		t.Fatal("supervised task has no linked worker agent")
	}
	return &compositeTestEnv{
		s:      s,
		f:      f,
		st:     st,
		conn:   conn,
		todo:   cur,
		worker: worker,
		posts:  posts,
		notes:  notes,
	}
}

func (e *compositeTestEnv) auditRows() []db.SentAsUser {
	e.st.auditMu.Lock()
	defer e.st.auditMu.Unlock()
	return append([]db.SentAsUser(nil), e.st.audit...)
}

func (e *compositeTestEnv) sentOutbound() []connector.OutboundSend {
	e.conn.mu.Lock()
	defer e.conn.mu.Unlock()
	return append([]connector.OutboundSend(nil), e.conn.sent...)
}

func (e *compositeTestEnv) ownerMessageSendEventCount() int {
	e.s.work.mu.Lock()
	defer e.s.work.mu.Unlock()
	n := 0
	for _, ev := range e.s.work.testEvents {
		if ev.Kind == ruleMessageSendEvent {
			n++
		}
	}
	return n
}

func (e *compositeTestEnv) offerGroupMessage(t *testing.T, target, text, recommend string) {
	t.Helper()
	reviewTask(t, e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
		"verdict":         "needs_user",
		"why_owner":       "visible_to_others",
		"headline":        "Post group update?",
		"recommend":       recommend,
		"cost_of_waiting": "Update waits.",
		"options": []map[string]any{
			{
				"label":    "Send notice",
				"leads_to": "Bot posts update.",
				"follow_up_message": map[string]any{
					"channel": "larkcli", "identity": "bot", "target": target, "text": text,
				},
			},
			{"label": "Skip", "leads_to": "Do not post."},
		},
	})
}

func (e *compositeTestEnv) approveGroupMessage(t *testing.T, target, text string) {
	t.Helper()
	e.offerGroupMessage(t, target, text, "Send notice")
	if res, err := e.s.chooseOption(context.Background(), e.todo.ID, "", "Send notice"); err != nil || !res.taken {
		t.Fatalf("chooseOption = %+v, %v", res, err)
	}
}

func (e *compositeTestEnv) assertMessageSendPopsCard(t *testing.T, machine, session string, payload map[string]any) proto.Interaction {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, callErr := e.s.toolMessageSend(context.Background(), machine, session, raw)
		done <- callErr
	}()
	card, ok := awaitCard(e.s)
	if !ok {
		t.Fatal("expected message_send to pop a confirmation card, but none appeared")
	}
	if card.ToolName != "message_send" {
		t.Fatalf("card tool = %q, want message_send", card.ToolName)
	}
	no := false
	if _, err := e.s.Action(context.Background(), Action{
		Op:            "answer",
		InteractionID: card.ID,
		Answer:        standingJSON(t, proto.Resolution{Allow: &no}),
	}); err != nil {
		t.Fatalf("deny confirmation card %s failed: %v", card.ID, err)
	}
	select {
	case callErr := <-done:
		if callErr == nil {
			t.Fatal("expected denied confirmation card to return an error")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("toolMessageSend did not return after denying confirmation card")
	}
	return card
}

// TestCompositeOneShotHappyPathCardPreviewAndSingleUse covers both recommendation layouts and the never-default notice: task_review reorders the recommendation; Feishu and Web/App preview the exact channel, bot, target and text before approval. The approved exact send writes its audit with a zero rule streak; a second identical send asks again (single-use).
func TestCompositeOneShotHappyPathCardPreviewAndSingleUse(t *testing.T) {
	needsLarkLayer(t)
	const (
		targetGroup = "oc_example_group"
		approvedMsg = "Release build v1.2 passed checks and is ready for review."
	)

	t.Run("recommended option reordered in lockstep, card preview, one-shot send, 0 rule streak, and single-use consumption", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		decStore := &compositeDecisionStore{outboundMemoryStore: e.st}
		e.s.setStore(func() Store { return decStore })

		beforePosts := len(e.posts())
		// Put recommended option SECOND to verify OptionFollowUps reorders in lockstep with Options.
		reviewTask(t, e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict":         "needs_user",
			"why_owner":       "visible_to_others",
			"headline":        "Notify release group that v1.2 is ready?",
			"recommend":       "Approve & notify group",
			"cost_of_waiting": "Group waits for the readiness notice.",
			"options": []map[string]any{
				{
					"label":    "Hold notice",
					"leads_to": "Keep build staged without posting to the group.",
				},
				{
					"label":    "Approve & notify group",
					"leads_to": "Post the readiness notice to the release group via bot.",
					"follow_up_message": map[string]any{
						"channel":  "larkcli",
						"identity": "bot",
						"target":   targetGroup,
						"text":     approvedMsg,
					},
				},
			},
		})

		// Verify Feishu card renders the preview transparently BEFORE approval.
		cards := e.posts()
		if len(cards) <= beforePosts {
			t.Fatal("expected a decision card to be posted")
		}
		cardJSON := cards[len(cards)-1]
		card, panelTitles, panelBody := decisioncard.ParseCollapsiblePanels(t, cardJSON)
		if len(panelTitles) == 0 {
			t.Fatalf("expected collapsible preview panel on decision card: %s", cardJSON)
		}
		if !strings.Contains(panelTitles[0], "Preview bot message") {
			t.Fatalf("panel title = %q, want bot message preview title", panelTitles[0])
		}
		plainBody := html.UnescapeString(panelBody)
		for _, want := range []string{"Approve & notify group", "larkcli", "Bot", targetGroup, approvedMsg} {
			if !strings.Contains(plainBody, want) {
				t.Errorf("collapsible preview missing %q:\n%s", want, plainBody)
			}
		}
		// Verify M3b preview collapsible panel carries visible border + chevron icon and valid overflow actions.
		decisioncard.AssertStyledDecisionPanelAndCardLimits(t, cardJSON, true)
		// Pre-button markdown stays within the decoupled first-screen budget.
		preButtonRunes := 0
		for _, el := range card.Body.Elements {
			if el["tag"] == "column_set" || el["tag"] == "action" {
				break
			}
			if el["tag"] == "markdown" {
				if content, ok := el["content"].(string); ok {
					preButtonRunes += decisioncard.VisibleCardMarkdownRunes(content)
				}
			}
		}
		if preButtonRunes > decisionCardFirstScreenMaxRunes {
			t.Fatalf("pre-button markdown = %d runes, exceeds %d", preButtonRunes, decisionCardFirstScreenMaxRunes)
		}
		if !strings.Contains(cardJSON, "Includes one-shot bot send to "+targetGroup) {
			t.Errorf("decision card missing visible follow-up notice for %s:\n%s", targetGroup, cardJSON)
		}

		// Verify Web/App todoAsks projection also exposes exact preview & marks risk open.
		asks := e.s.todoAsks(context.Background())
		askView, ok := asks[e.todo.ID]
		if !ok {
			t.Fatal("missing todoAsk projection")
		}
		if askView.Risk != assistantwire.OwnerAskRiskOpen {
			t.Fatalf("askView.Risk = %q, want %q", askView.Risk, assistantwire.OwnerAskRiskOpen)
		}
		for _, want := range []string{targetGroup, approvedMsg, "larkcli"} {
			if !strings.Contains(askView.Question, want) || !strings.Contains(askView.FollowUpPreview, want) || askView.Headline == "" || strings.Contains(askView.Headline+askView.Detail, want) {
				t.Errorf("todoAsk question %q, follow_up_preview %q, headline + detail %q: want preview %q in the question and apart (#23229)", askView.Question, askView.FollowUpPreview, askView.Headline+askView.Detail, want)
			}
		}

		// Before owner clicks Approve, message_send MUST still pop a confirmation card.
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel":         "larkcli",
			"target":          targetGroup,
			"text":            approvedMsg,
			"idempotency_key": "before-approval",
		})
		if len(e.sentOutbound()) != 0 {
			t.Fatalf("expected 0 sends before approval, got %d", len(e.sentOutbound()))
		}

		// Owner manually approves the recommended option on the card.
		res, err := e.s.chooseOption(context.Background(), e.todo.ID, "", "Approve & notify group")
		if err != nil || !res.taken {
			t.Fatalf("chooseOption = %+v, %v", res, err)
		}
		wantDecisionID := decStore.lastDecisionID()
		if !strings.HasPrefix(wantDecisionID, "dec_") {
			t.Fatalf("expected recorded manual decision ID, got %q", wantDecisionID)
		}

		// Clear any test events before testing M3a interaction on the composite auto-send.
		e.s.work.mu.Lock()
		e.s.work.testEvents = nil
		e.s.work.mu.Unlock()

		// Downstream message_send with exact parameters succeeds WITHOUT popping a 2nd card.
		out, err := e.s.toolMessageSend(context.Background(), e.worker.MachineID, e.worker.SessionID, standingJSON(t, map[string]any{
			"channel":         "larkcli",
			"target":          targetGroup,
			"text":            approvedMsg,
			"idempotency_key": "first-approved-send",
		}))
		if err != nil || out != `{"sent":true}` {
			t.Fatalf("approved composite message_send = %q, %v; want sent=true", out, err)
		}
		if got := e.sentOutbound(); len(got) != 1 || got[0].Text != approvedMsg || got[0].Target != targetGroup || got[0].OptionKey != "bot" {
			t.Fatalf("sent outbound = %+v", got)
		}

		// M3a interaction: consuming a composite_one_shot auto-send MUST record 0 owner_message_send streak events.
		if n := e.ownerMessageSendEventCount(); n != 0 {
			t.Fatalf("composite_one_shot auto-send recorded %d owner_message_send events, want 0", n)
		}

		// Verify SentAsUser audit trail clearly records composite_one_shot + decision_id + todo_id.
		audits := e.auditRows()
		if len(audits) != 1 {
			t.Fatalf("audit rows = %d, want 1", len(audits))
		}
		var letThrough map[string]any
		if err := json.Unmarshal(audits[0].LetThrough, &letThrough); err != nil {
			t.Fatalf("unmarshal LetThrough: %v", err)
		}
		if letThrough["kind"] != outboundvoice.KindCompositeOneShot {
			t.Errorf("LetThrough.kind = %q, want %q", letThrough["kind"], outboundvoice.KindCompositeOneShot)
		}
		if letThrough["decision_id"] != wantDecisionID {
			t.Errorf("LetThrough.decision_id = %q, want %q", letThrough["decision_id"], wantDecisionID)
		}
		if letThrough["todo_id"] != e.todo.ID {
			t.Errorf("LetThrough.todo_id = %q, want %q", letThrough["todo_id"], e.todo.ID)
		}
		if letThrough["outcome"] != "sent" {
			t.Errorf("LetThrough.outcome = %q, want sent", letThrough["outcome"])
		}
		if authID, _ := letThrough["authorization_id"].(string); !strings.HasPrefix(authID, "cos_") {
			t.Errorf("LetThrough.authorization_id = %q, want cos_ prefix", letThrough["authorization_id"])
		}
		var targetMeta map[string]string
		if err := json.Unmarshal(audits[0].Target, &targetMeta); err != nil {
			t.Fatalf("unmarshal Target: %v", err)
		}
		if targetMeta["chat"] != targetGroup || targetMeta["identity"] != "bot" {
			t.Errorf("Target = %+v, want chat=%s identity=bot", targetMeta, targetGroup)
		}

		// Second identical message_send (new idempotency_key) MUST pop confirmation card (single-use consumed!).
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel":         "larkcli",
			"target":          targetGroup,
			"text":            approvedMsg,
			"idempotency_key": "second-must-confirm",
		})
		if len(e.sentOutbound()) != 1 {
			t.Fatalf("second send should not have bypassed confirmation; sent=%d", len(e.sentOutbound()))
		}
	})

	for _, recommend := range []string{"Send notice", "Skip"} {
		t.Run("saved check recommending "+recommend, func(t *testing.T) {
			e := newCompositeTestEnv(t, i18n.En)
			e.offerGroupMessage(t, targetGroup, approvedMsg, recommend)
			acceptancetest.Edit(e.s.accept, e.todo.ID, func(a *acceptance.Ask) { a.Check = "sched_check_1" })
			if res, err := e.s.chooseOption(t.Context(), e.todo.ID, "", "Send notice"); err != nil || !res.taken {
				t.Fatalf("check choice = %+v, %v", res, err)
			}
			request := map[string]any{"channel": "larkcli", "target": targetGroup, "text": approvedMsg, "idempotency_key": "saved-check"}
			if _, err := e.s.toolMessageSend(t.Context(), e.worker.MachineID, e.worker.SessionID, standingJSON(t, request)); err != nil || len(e.sentOutbound()) != 1 {
				t.Fatalf("saved follow-up: %v, %v", e.sentOutbound(), err)
			}
			request["idempotency_key"] = "second-check"
			e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, request)
		})
	}

	t.Run("non-recommended option approval issues grant only when that option is chosen", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.ZhHans)
		reviewTask(t, e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict":         "needs_user",
			"why_owner":       "visible_to_others",
			"headline":        "是否先暂停并在群里同步延期？",
			"recommend":       "继续等待",
			"cost_of_waiting": "延后同步发布窗口。",
			"options": []map[string]any{
				{
					"label":    "继续等待",
					"leads_to": "暂不发群消息，等待 CI 恢复。",
				},
				{
					"label":    "同步延期到群",
					"leads_to": "由机器人向项目群发送延期说明。",
					"follow_up_message": map[string]any{
						"channel":  "larkcli",
						"identity": "bot",
						"target":   targetGroup,
						"text":     "今日构建延后至明早发布。",
					},
				},
			},
		})
		res, err := e.s.chooseOption(context.Background(), e.todo.ID, "", "同步延期到群")
		if err != nil || !res.taken {
			t.Fatalf("chooseOption = %+v, %v", res, err)
		}
		// Supervisor conversation ("conv1") on hub machine ("server") can also send the approved message.
		out, err := e.s.toolMessageSend(context.Background(), "server", "conv1", standingJSON(t, map[string]any{
			"channel":         "larkcli",
			"target":          targetGroup,
			"text":            "今日构建延后至明早发布。\r\n", // CRLF/whitespace normalization matches exact text
			"idempotency_key": "sup-send-1",
		}))
		if err != nil || out != `{"sent":true}` {
			t.Fatalf("supervisor composite send = %q, %v", out, err)
		}
		if len(e.sentOutbound()) != 1 {
			t.Fatalf("sent outbound = %d, want 1", len(e.sentOutbound()))
		}
	})

	t.Run("priority decision with follow_up_message on recommend displays never_default notice", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		beforePosts := len(e.posts())
		reviewTask(t, e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict":         "needs_user",
			"why_owner":       "priority",
			"headline":        "Announce priority shift in release group?",
			"recommend":       "Announce now",
			"cost_of_waiting": "Group stays on prior plan.",
			"options": []map[string]any{
				{
					"label":    "Announce now",
					"leads_to": "Bot posts priority update to group.",
					"follow_up_message": map[string]any{
						"channel": "larkcli", "identity": "bot", "target": targetGroup, "text": "Priority updated to Track B.",
					},
				},
				{"label": "Defer", "leads_to": "Keep current priority for now."},
			},
		})
		ask, ok := e.s.accept.Ask(e.todo.ID)
		if !ok {
			t.Fatal("missing ask")
		}
		if !ask.Deadline.IsZero() || ask.Reversible {
			t.Fatalf("expected zero deadline and reversible=false when recommend has follow_up_message; got deadline=%v reversible=%v", ask.Deadline, ask.Reversible)
		}
		wantNever := i18n.T(i18n.En, "assistant-reports.decision_never_default")
		cards := e.posts()
		if len(cards) <= beforePosts || !strings.Contains(cards[len(cards)-1], wantNever) {
			t.Fatalf("expected Feishu card to show %q when recommend carries follow_up_message:\n%s", wantNever, cards[len(cards)-1])
		}
		lines := strings.Join(decisionLines(i18n.En, time.UTC, &ask, false), "\n")
		if !strings.Contains(lines, wantNever) {
			t.Fatalf("expected decisionLines to include %q:\n%s", wantNever, lines)
		}
	})
}

// TestCompositeOneShotPreparedOutboundGroupAndDMGuard verifies strict fail-closed ChatScope enforcement: ONLY verified OutboundChatScopeGroup via CapOutboundSend auto-sends; empty/unknown/DM scopes, PrepareOutbound failures, legacy connectors with empty prepOptions, disabled bot options, and legacy connectorReply calls ALL fail closed.
func TestCompositeOneShotPreparedOutboundGroupAndDMGuard(t *testing.T) {
	needsLarkLayer(t)
	const (
		targetGroup = "oc_example_group"
		msgText     = "Canary rollout complete."
	)

	cases := []struct {
		name      string
		prepareFn func(context.Context, connector.OutboundPrepare) (connector.OutboundPrepareResult, error)
		legacy    bool
		wantAuto  bool
	}{
		{
			name: "group chat bot enabled auto-sends without second card",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "bot",
						Label:          "Bot (lark-cli)",
						Identity:       connector.OutboundIdentityBot,
						ChatScope:      connector.OutboundChatScopeGroup,
						ResolvedName:   "Example Group",
						ResolvedTarget: targetGroup,
					}},
				}, nil
			},
			wantAuto: true,
		},
		{
			name: "different resolved group requires approval",
			prepareFn: func(ctx context.Context, req connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				req.Target = "oc_other_group"
				return (&compositeTestConnector{}).PrepareOutbound(ctx, req)
			},
		},
		{
			name: "empty ChatScope fails closed to confirmation card",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "bot",
						Label:          "Bot (lark-cli)",
						Identity:       connector.OutboundIdentityBot,
						ChatScope:      "",
						ResolvedTarget: targetGroup,
					}},
				}, nil
			},
			wantAuto: false,
		},
		{
			name: "unknown ChatScope fails closed to confirmation card",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "bot",
						Label:          "Bot (lark-cli)",
						Identity:       connector.OutboundIdentityBot,
						ChatScope:      connector.OutboundChatScopeUnknown,
						ResolvedTarget: targetGroup,
					}},
				}, nil
			},
			wantAuto: false,
		},
		{
			name: "PrepareOutbound error fails closed to confirmation card",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{}, errors.New("chat metadata lookup unavailable")
			},
			wantAuto: false,
		},
		{
			name:     "empty prepOptions (legacy connector without CapOutboundSend) fails closed to confirmation card",
			legacy:   true,
			wantAuto: false,
		},
		{
			name: "owner DM scope blocks composite one-shot and pops card",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "bot",
						Label:          "Bot (lark-cli)",
						Identity:       connector.OutboundIdentityBot,
						ChatScope:      connector.OutboundChatScopeOwnerDM,
						ResolvedTarget: targetGroup,
					}},
				}, nil
			},
			wantAuto: false,
		},
		{
			name: "bot DM scope blocks composite one-shot and pops card",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{{
						OptionKey:      "bot",
						Label:          "Bot (lark-cli)",
						Identity:       connector.OutboundIdentityBot,
						ChatScope:      connector.OutboundChatScopeBotDM,
						ResolvedTarget: targetGroup,
					}},
				}, nil
			},
			wantAuto: false,
		},
		{
			name: "disabled bot with enabled user never promotes to user",
			prepareFn: func(_ context.Context, _ connector.OutboundPrepare) (connector.OutboundPrepareResult, error) {
				return connector.OutboundPrepareResult{
					Supported: true,
					Options: []connector.OutboundOption{
						{
							OptionKey:         "bot",
							Label:             "Bot (lark-cli)",
							Identity:          connector.OutboundIdentityBot,
							ChatScope:         connector.OutboundChatScopeGroup,
							Disabled:          true,
							UnavailableReason: "The bot is not in this chat.",
						},
						{
							OptionKey:      "user",
							Label:          "Me (lark-cli)",
							Identity:       connector.OutboundIdentityUser,
							ChatScope:      connector.OutboundChatScopeGroup,
							ResolvedTarget: targetGroup,
						},
					},
				}, nil
			},
			wantAuto: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newCompositeTestEnv(t, i18n.En)
			var stub *stubSenderConnector
			var legacyConn *legacyOnlyCompositeConnector
			if tc.legacy {
				legacyConn = &legacyOnlyCompositeConnector{}
				e.f.inbox.conns = []connector.Connector{legacyConn}
			} else {
				stub = &stubSenderConnector{
					id: "larkcli", name: "Lark via lark-cli",
					prepareFn: tc.prepareFn,
					sendFn: func(ctx context.Context, req connector.OutboundSend) (connector.OutboundSendResult, error) {
						if outboundvoice.AllowsDispatch(ctx, "larkcli", req.OptionKey, true) {
							t.Error("one-shot grant lost its host-only restriction before dispatch")
						}
						return connector.OutboundSendResult{
							Outcome:    connector.OutboundOutcomeSent,
							MessageRef: "om_prepared_1",
						}, nil
					},
				}
				e.f.inbox.conns = []connector.Connector{stub}
			}

			e.approveGroupMessage(t, targetGroup, msgText)

			payload := map[string]any{
				"channel":         "larkcli",
				"target":          targetGroup,
				"text":            msgText,
				"idempotency_key": "scope-" + tc.name,
			}
			if tc.wantAuto {
				out, err := e.s.toolMessageSend(context.Background(), e.worker.MachineID, e.worker.SessionID, standingJSON(t, payload))
				if err != nil || out != `{"sent":true}` {
					t.Fatalf("toolMessageSend = %q, %v; want sent=true", out, err)
				}
				sent := stub.sentList()
				if len(sent) != 1 || sent[0].OptionKey != "bot" {
					t.Fatalf("stub sent = %+v, want 1 bot send", sent)
				}
				audits := e.auditRows()
				if len(audits) != 1 || !strings.Contains(string(audits[0].LetThrough), `"kind":"composite_one_shot"`) {
					t.Fatalf("unexpected audit rows: %+v", audits)
				}
				return
			}

			e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, payload)
			if stub != nil && len(stub.sentList()) != 0 {
				t.Fatalf("blocked case sent %d messages", len(stub.sentList()))
			}
			if legacyConn != nil {
				legacyConn.mu.Lock()
				got := len(legacyConn.got)
				legacyConn.mu.Unlock()
				if got != 0 {
					t.Fatalf("legacy connector unexpectedly auto-sent %d messages", got)
				}
			}
		})
	}

	t.Run("legacy connectorReply refuses composite_one_shot approval directly", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		legacyConn := &legacyOnlyCompositeConnector{}
		e.f.inbox.conns = []connector.Connector{legacyConn}
		ctx := context.WithValue(context.Background(), approvaldurable.OutboundApprovalKey{}, approvaldurable.OutboundApproval{
			ID:       "cos_forged",
			Kind:     outboundvoice.KindCompositeOneShot,
			Scenario: "assistant_message",
			Identity: "bot",
		})
		_, err := e.s.ConnectorReply(ctx, "larkcli", connectorMessage(targetGroup, msgText), "send-1")
		if !isOutboundScopeChanged(err) {
			t.Fatalf("ConnectorReply(composite_one_shot) err = %v, want scope_changed", err)
		}
	})
}

// TestCompositeOneShotP0SecurityRejections verifies unbreakable P0 invariants at schema validation (including duplicate labels), grant issuance, and message_send consumption.
func TestCompositeOneShotP0SecurityRejections(t *testing.T) {
	needsLarkLayer(t)

	invalidFollowUps := []struct {
		name string
		msg  map[string]any
	}{
		{"identity user rejected", map[string]any{"channel": "larkcli", "identity": "user", "target": "oc_example_group", "text": "Hello"}},
		{"empty identity rejected", map[string]any{"channel": "larkcli", "identity": "", "target": "oc_example_group", "text": "Hello"}},
		{"send-as-user rejected", map[string]any{"channel": "larkcli", "identity": "send-as-user", "target": "oc_example_group", "text": "Hello"}},
		{"non-larkcli channel rejected", map[string]any{"channel": "slack", "identity": "bot", "target": "oc_example_group", "text": "Hello"}},
		{"empty channel rejected", map[string]any{"channel": "", "identity": "bot", "target": "oc_example_group", "text": "Hello"}},
		{"wildcard empty target rejected", map[string]any{"channel": "larkcli", "identity": "bot", "target": "", "text": "Hello"}},
		{"wildcard star target rejected", map[string]any{"channel": "larkcli", "identity": "bot", "target": "*", "text": "Hello"}},
		{"DM open_id target rejected", map[string]any{"channel": "larkcli", "identity": "bot", "target": "ou_example_user", "text": "Hello"}},
		{"message_id target rejected", map[string]any{"channel": "larkcli", "identity": "bot", "target": "om_example_msg", "text": "Hello"}},
		{"empty text rejected", map[string]any{"channel": "larkcli", "identity": "bot", "target": "oc_example_group", "text": "   "}},
	}

	for _, tc := range invalidFollowUps {
		t.Run("schema/"+tc.name, func(t *testing.T) {
			e := newCompositeTestEnv(t, i18n.En)
			_, err := reviewErr(e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
				"verdict":         "needs_user",
				"why_owner":       "visible_to_others",
				"headline":        "Send update?",
				"recommend":       "Send",
				"cost_of_waiting": "Update waits.",
				"options": []map[string]any{
					{"label": "Send", "leads_to": "Notify chat.", "follow_up_message": tc.msg},
					{"label": "Wait", "leads_to": "Do nothing."},
				},
			})
			if err == nil {
				t.Fatalf("expected task_review to reject invalid follow_up_message (%s), but it succeeded", tc.name)
			}
		})
	}

	t.Run("schema/duplicate option labels rejected", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		_, err := reviewErr(e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict":         "needs_user",
			"why_owner":       "visible_to_others",
			"headline":        "Send update?",
			"recommend":       "Proceed",
			"cost_of_waiting": "Update waits.",
			"options": []map[string]any{
				{
					"label":    "Proceed",
					"leads_to": "Notify group.",
					"follow_up_message": map[string]any{
						"channel": "larkcli", "identity": "bot", "target": "oc_example_group", "text": "Approved.",
					},
				},
				{"label": "Proceed", "leads_to": "Proceed without sending."},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "distinct") {
			t.Fatalf("expected duplicate option label rejection, got %v", err)
		}
	})

	t.Run("deadline reversible=true rejected when recommended option has follow_up_message", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		_, err := reviewErr(e.s, e.todo.ID, map[string]any{"prior_decision": "none in fixture", "new_context": "new fixture context",
			"verdict":         "needs_user",
			"why_owner":       "priority",
			"headline":        "Send update?",
			"recommend":       "Send",
			"deadline":        "4h",
			"reversible":      true,
			"cost_of_waiting": "Update waits.",
			"options": []map[string]any{
				{
					"label":    "Send",
					"leads_to": "Notify chat.",
					"follow_up_message": map[string]any{
						"channel": "larkcli", "identity": "bot", "target": "oc_example_group", "text": "Build green.",
					},
				},
				{"label": "Wait", "leads_to": "Do nothing."},
			},
		})
		if err == nil || !strings.Contains(err.Error(), "follow_up_message") {
			t.Fatalf("expected reversible deadline refusal, got %v", err)
		}
	})

	t.Run("direct grant issuance rejects forged non-bot or non-group messages", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		forged := []*assistantwire.CompositeBotMessage{
			{Channel: "larkcli", Identity: "user", Target: "oc_example_group", Text: "Forged user send"},
			{Channel: "larkcli", Identity: "", Target: "oc_example_group", Text: "Forged empty identity"},
			{Channel: "other", Identity: "bot", Target: "oc_example_group", Text: "Forged channel"},
			{Channel: "larkcli", Identity: "bot", Target: "ou_example_user", Text: "Forged DM"},
			{Channel: "larkcli", Identity: "bot", Target: "", Text: "Forged wildcard"},
			{Channel: "larkcli", Identity: "bot", Target: "oc_example_group", Text: "   "},
		}
		for _, m := range forged {
			ask := &acceptance.Ask{
				Conclusion:      true,
				Outcome:         acceptance.OutcomeDecide,
				AskedAt:         time.Now().UTC(),
				Options:         []DecisionOption{{Label: "Send", LeadsTo: "Send"}},
				OptionFollowUps: []*assistantwire.CompositeBotMessage{m},
			}
			if e.s.issueCompositeOneShot(context.Background(), e.todo, ask, 0, "dec_forged") {
				t.Fatalf("forged message %+v unexpectedly minted a grant", m)
			}
		}
	})

	t.Run("outbound_identity=user never consumes bot composite grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		const msgText = "Bot-only approved status."
		e.approveGroupMessage(t, "oc_example_group", msgText)
		if err := e.st.PutSetting(context.Background(), standing.IdentityKey, "user"); err != nil {
			t.Fatal(err)
		}
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel":         "larkcli",
			"target":          "oc_example_group",
			"text":            msgText,
			"idempotency_key": "user-identity-must-confirm",
		})
		if len(e.sentOutbound()) != 0 {
			t.Fatalf("send-as-user bypassed confirmation; sent=%d", len(e.sentOutbound()))
		}
	})
}

// TestCompositeOneShotParameterAndScopeMismatch verifies that mismatched text, target, unpreviewed mentions, unrelated sessions, empty machine when HubMachine is set, or released/detached workers do not auto-send or burn the valid grant.
func TestCompositeOneShotParameterAndScopeMismatch(t *testing.T) {
	needsLarkLayer(t)
	const (
		targetGroup = "oc_example_group"
		approvedMsg = "Stage-1 verification passed."
	)

	e := newCompositeTestEnv(t, i18n.En)
	e.approveGroupMessage(t, targetGroup, approvedMsg)

	// Each mismatch must ask the owner without spending the approved send.
	request := func(key string) map[string]any {
		return map[string]any{"channel": "larkcli", "target": targetGroup, "text": approvedMsg, "idempotency_key": key}
	}
	for field, changed := range map[string]any{
		"text":           "Stage-1 verification passed (plus extra unauthorized text).",
		"target":         "oc_other_group",
		"mentions":       []map[string]string{{"user_id": "all", "name": "All"}},
		"source_account": "2",
		"channel":        "other",
	} {
		payload := request("mismatch-" + field)
		payload[field] = changed
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, payload)
	}
	e.assertMessageSendPopsCard(t, "box", "unrelated-session", request("mismatch-session"))
	e.assertMessageSendPopsCard(t, "", "", request("mismatch-sessionless"))
	e.assertMessageSendPopsCard(t, "", "conv1", request("mismatch-empty-machine"))
	if sent := e.sentOutbound(); len(sent) != 0 {
		t.Fatalf("out-of-scope request sent %+v", sent)
	}

	// The unconsumed genuine grant still honors the exact approved parameters once.
	out, err := e.s.toolMessageSend(context.Background(), e.worker.MachineID, e.worker.SessionID, standingJSON(t, request("exact-match-after-mismatches")))
	if err != nil || out != `{"sent":true}` {
		t.Fatalf("exact match after mismatches failed: %q, %v", out, err)
	}
	if len(e.sentOutbound()) != 1 {
		t.Fatalf("sent outbound = %d, want 1", len(e.sentOutbound()))
	}
}

// TestCompositeOneShotPrivacyReviewBlocksAutoSend verifies that outbound_privacy screening still runs on composite one-shot grants and forces an explicit Private confirmation card whenever sensitive content is flagged.
func TestCompositeOneShotPrivacyReviewBlocksAutoSend(t *testing.T) {
	needsLarkLayer(t)
	const (
		targetGroup  = "oc_example_group"
		sensitiveMsg = "Attached lab results and medical diagnosis summary for review."
	)
	e := newCompositeTestEnv(t, i18n.En)
	if err := e.st.PutSetting(context.Background(), outboundPrivacyKey, privacyRules); err != nil {
		t.Fatal(err)
	}
	e.approveGroupMessage(t, targetGroup, sensitiveMsg)

	card := e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
		"channel":         "larkcli",
		"target":          targetGroup,
		"text":            sensitiveMsg,
		"idempotency_key": "privacy-flagged-send",
	})
	if !card.Private {
		t.Fatalf("expected privacy-flagged composite send card to have Private=true: %+v", card)
	}
	if !strings.Contains(card.Summary, "personal information") {
		t.Fatalf("expected privacy review warning in card summary, got:\n%s", card.Summary)
	}
	if len(e.sentOutbound()) != 0 {
		t.Fatalf("privacy-flagged send must not auto-send; sent=%d", len(e.sentOutbound()))
	}
}

type rejectAnsweredRound struct{ Store }

func (st rejectAnsweredRound) PutSetting(ctx context.Context, key string, value any) error {
	if key == acceptancetest.Key {
		for _, a := range value.(map[string]*acceptance.Ask) {
			if !a.AcceptedAt.IsZero() {
				return errors.New("answer not saved")
			}
		}
	}
	return st.Store.PutSetting(ctx, key, value)
}

// TestCompositeOneShotNonHumanPathsNeverIssueGrant ensures timeout auto-take defaults, AI task_decided calls, chat-text acceptReply (pass words & option text), Web/App Brief 1-click accept (without explicit option), batch decisions, briefing buttons, and extension requests (including whitespace-padded header) never mint composite grants.
func TestCompositeOneShotNonHumanPathsNeverIssueGrant(t *testing.T) {
	needsLarkLayer(t)
	const (
		targetGroup = "oc_example_group"
		msgText     = "Automated or non-preview path must never mint a grant."
	)

	assertNeedsCard := func(t *testing.T, e *compositeTestEnv, key string) {
		t.Helper()
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": key,
		})
		if sent := e.sentOutbound(); len(sent) != 0 {
			t.Fatalf("unexpected outbound send: %+v", sent)
		}
	}
	for _, tc := range []struct{ name, check, recommend string }{
		{"decision", "", "Send notice"},
		{"other option", "", "Skip"},
		{"recurring check", "sched_check_1", "Send notice"},
		{"other check option", "sched_check_1", "Skip"},
	} {
		t.Run("unsaved "+tc.name, func(t *testing.T) {
			e := newCompositeTestEnv(t, i18n.En)
			e.offerGroupMessage(t, targetGroup, msgText, tc.recommend)
			acceptancetest.Edit(e.s.accept, e.todo.ID, func(a *acceptance.Ask) { a.Check = tc.check })
			e.s.setStore(func() Store { return rejectAnsweredRound{e.st} })
			result, err := e.s.chooseOption(t.Context(), e.todo.ID, "", "Send notice")
			ask, ok := e.s.accept.Ask(e.todo.ID)
			if !errors.Is(err, acceptance.ErrStore) || result.taken || !ok || !ask.AcceptedAt.IsZero() || ask.Answer != nil {
				t.Errorf("unsaved choice = %+v, %v, accepted at %v", result, err, ask.AcceptedAt)
			}
			assertNeedsCard(t, e, "unsaved-choice")
		})
	}

	t.Run("outside decision", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		ask, _ := e.s.accept.Ask(e.todo.ID)
		ask.OutsideID = "outside"
		if e.s.issueCompositeOneShot(t.Context(), e.todo, &ask, 0, "decision") {
			t.Fatal("outside decision issued a grant")
		}
		assertNeedsCard(t, e, "outside")
	})

	t.Run("auto-taken timeout default (ByDefault=true) never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		acceptancetest.Edit(e.s.accept, e.todo.ID, func(a *acceptance.Ask) {
			a.Reversible = true
			a.Deadline = time.Now().UTC().Add(-time.Minute)
		})
		if res, err := e.s.acceptTryAs(t.Context(), e.todo.ID, "", true); err != nil || !res.taken {
			t.Fatalf("automatic decision = %+v, %v", res, err)
		}
		assertNeedsCard(t, e, "default-no-grant")
	})

	t.Run("AI task_decided tool call never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		args, _ := json.Marshal(map[string]any{
			"todo_id": e.todo.ID,
			"option":  "Send notice",
			"said":    "Owner said go ahead in chat",
		})
		if _, err := e.s.runTool(context.Background(), "server", "conv1", "task_decided", args); err != nil {
			t.Fatalf("task_decided: %v", err)
		}
		assertNeedsCard(t, e, "task-decided-no-grant")
	})

	t.Run("acceptReply passWord (ok/好的) never issues grant", func(t *testing.T) {
		for _, word := range []string{"ok", "好的"} {
			t.Run(word, func(t *testing.T) {
				e := newCompositeTestEnv(t, i18n.En)
				e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
				ask, ok := e.s.accept.Ask(e.todo.ID)
				if !ok || ask.MessageID == "" {
					t.Fatalf("missing card message ID on ask: %+v", ask)
				}
				if !e.s.acceptReply(context.Background(), "om_reply_"+word, word, false, ask.MessageID) {
					t.Fatal("expected acceptReply to handle card reply")
				}
				assertNeedsCard(t, e, "accept-reply-"+word)
			})
		}
	})

	t.Run("acceptReply option-text on recurring check never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		acceptancetest.Edit(e.s.accept, e.todo.ID, func(a *acceptance.Ask) { a.Check = "sched_check_1" })
		msgID := askOf(e.s, e.todo.ID).MessageID
		if !e.s.acceptReply(context.Background(), "om_reply_opt", "Send notice", false, msgID) {
			t.Fatal("expected acceptReply to handle recurring check option text")
		}
		assertNeedsCard(t, e, "accept-reply-check-opt")
	})

	t.Run("POST /api/v1/todos/{id}/accept without explicit option (Brief 1-click) never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		ask, ok := e.s.accept.Ask(e.todo.ID)
		if !ok {
			t.Fatal("missing ask")
		}
		body, _ := json.Marshal(map[string]string{
			"asked_at": ask.AskedAt.UTC().Format(timeKeyLayout),
		})
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+e.todo.ID+"/accept", strings.NewReader(string(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("brief 1-click accept = %d: %s", rec.Code, rec.Body.String())
		}
		assertNeedsCard(t, e, "brief-1click-no-grant")
	})

	t.Run("POST /api/v1/todos/{id}/accept WITH explicit option issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		ask, ok := e.s.accept.Ask(e.todo.ID)
		if !ok {
			t.Fatal("missing ask")
		}
		body, _ := json.Marshal(map[string]string{
			"asked_at": ask.AskedAt.UTC().Format(timeKeyLayout),
			"option":   "Send notice",
		})
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+e.todo.ID+"/accept", strings.NewReader(string(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("explicit option accept = %d: %s", rec.Code, rec.Body.String())
		}
		out, err := e.s.toolMessageSend(context.Background(), e.worker.MachineID, e.worker.SessionID, standingJSON(t, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "explicit-opt-sends",
		}))
		if err != nil || out != `{"sent":true}` {
			t.Fatalf("explicit option composite send = %q, %v", out, err)
		}
	})

	t.Run("batch confirm endpoint never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		body, _ := json.Marshal(map[string]any{
			"items": []map[string]any{{
				"todo_id": e.todo.ID,
				"option":  "Send notice",
			}},
		})
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/decisions/batch", strings.NewReader(string(body))))
		if rec.Code != http.StatusOK {
			t.Fatalf("batch confirm = %d: %s", rec.Code, rec.Body.String())
		}
		assertNeedsCard(t, e, "batch-no-grant")
	})

	t.Run("briefing card button never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		ask, ok := e.s.accept.Ask(e.todo.ID)
		if !ok {
			t.Fatal("missing ask")
		}
		host := larkHost{channelData: channelData{s: e.s}}
		press := &botcard.CardAction{}
		press.Action.Value = map[string]any{
			"a":        "accept",
			"id":       e.todo.ID,
			"asked_at": ask.AskedAt.UTC().Format(timeKeyLayout),
		}
		kind, _ := host.AcceptAction(context.Background(), press)
		if kind != "success" {
			t.Fatalf("briefing AcceptAction kind = %q, want success", kind)
		}
		assertNeedsCard(t, e, "briefing-no-grant")
	})

	t.Run("HTTP accept with trimmed extension header never issues grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.offerGroupMessage(t, targetGroup, msgText, "Send notice")
		ask, ok := e.s.accept.Ask(e.todo.ID)
		if !ok {
			t.Fatal("missing ask")
		}
		body, _ := json.Marshal(map[string]string{
			"asked_at": ask.AskedAt.UTC().Format(timeKeyLayout),
			"option":   "Send notice",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+e.todo.ID+"/accept", strings.NewReader(string(body)))
		req.Header.Set(ExtensionHeader, "  ext_example  ")
		rec := httptest.NewRecorder()
		e.s.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("accept = %d: %s", rec.Code, rec.Body.String())
		}
		assertNeedsCard(t, e, "ext-no-grant")
	})
}

// TestCompositeOneShotRevocationLifecycleAndConcurrentRace tests grant TTL expiration, Round 2 askConclusion revocation, deleteTodo revocation, manual Todo.Cancelled() revocation, released/detached worker rejection, and strict atomic single-use under races.
func TestCompositeOneShotRevocationLifecycleAndConcurrentRace(t *testing.T) {
	needsLarkLayer(t)
	const (
		targetGroup = "oc_example_group"
		msgText     = "Atomic single-use group update."
	)

	t.Run("expired TTL grant is rejected", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		e.s.oneShot.SetClock(func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		})
		e.approveGroupMessage(t, targetGroup, msgText)
		clockMu.Lock()
		now = now.Add(approvaldurable.CompositeOneShotTTL + time.Second)
		clockMu.Unlock()

		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "expired-grant",
		})
		if len(e.sentOutbound()) != 0 {
			t.Fatalf("expired grant sent %d messages", len(e.sentOutbound()))
		}
	})

	t.Run("Round 2 askConclusion revokes unused Round 1 grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.approveGroupMessage(t, targetGroup, msgText)
		// Round 2 raises a new decision ask for the same task without consuming Round 1's grant.
		e.s.askConclusion(context.Background(), todoNow(e.s, e.todo.ID), conclusionInput{
			Outcome:   acceptance.OutcomeDecide,
			Headline:  "Round 2 changed direction — keep staged?",
			Recommend: "Keep staged",
			Decision: reviewDecision{
				WhyOwner:      whyPriority,
				Headline:      "Round 2 changed direction — keep staged?",
				Recommend:     "Keep staged",
				CostOfWaiting: "No rush.",
				Options: []DecisionOption{
					{Label: "Keep staged", LeadsTo: "Do not notify."},
					{Label: "Close task", LeadsTo: "End without notification."},
				},
			},
		})
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "round2-revoked-grant",
		})
	})

	t.Run("task_review cancelled revokes unused grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.approveGroupMessage(t, targetGroup, msgText)
		reviewTask(t, e.s, e.todo.ID, map[string]any{
			"verdict": "cancelled",
			"note":    "Superseded by another plan.",
		})
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "cancelled-review-grant",
		})
	})

	t.Run("manual Todo.Cancelled() rejects and revokes unused grant", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.approveGroupMessage(t, targetGroup, msgText)
		now := time.Now().UTC()
		e.s.todos.mu.Lock()
		if cur := e.s.todos.todos[e.todo.ID]; cur != nil {
			cur.CancelledAt = &now
			cur.DoneAt = &now
			cur.DoneBy = db.DoneByCancelled
		}
		e.s.todos.mu.Unlock()
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "manual-cancelled-grant",
		})
	})

	t.Run("deleteTodo revokes unused grant and missing todo fails closed", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.approveGroupMessage(t, targetGroup, msgText)
		if err := e.s.deleteTodo(context.Background(), e.todo.ID); err != nil {
			t.Fatalf("deleteTodo: %v", err)
		}
		e.assertMessageSendPopsCard(t, "server", "conv1", map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "deleted-todo-grant",
		})
	})

	t.Run("released/detached worker cannot consume grant from previous todo", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.approveGroupMessage(t, targetGroup, msgText)
		now := time.Now().UTC()
		e.s.todos.mu.Lock()
		delete(e.s.todos.activeBySession, [2]string{e.worker.MachineID, e.worker.SessionID})
		if cur := e.s.todos.todos[e.todo.ID]; cur != nil {
			for i := range cur.Agents {
				if cur.Agents[i].SessionID == e.worker.SessionID {
					cur.Agents[i].ReleasedAt = &now
				}
			}
		}
		e.s.todos.mu.Unlock()
		e.assertMessageSendPopsCard(t, e.worker.MachineID, e.worker.SessionID, map[string]any{
			"channel": "larkcli", "target": targetGroup, "text": msgText, "idempotency_key": "released-worker-grant",
		})
	})

	t.Run("concurrent matching sends consume single-use grant atomically", func(t *testing.T) {
		e := newCompositeTestEnv(t, i18n.En)
		e.approveGroupMessage(t, targetGroup, msgText)

		const workers = 6
		start := make(chan struct{})
		var sentCount atomic.Int32
		var cardDenied atomic.Int32
		var wg sync.WaitGroup

		stopDenier := make(chan struct{})
		var denierWG sync.WaitGroup
		denierWG.Add(1)
		go func() {
			defer denierWG.Done()
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopDenier:
					return
				case <-ticker.C:
					no := false
					for _, ix := range e.s.pendingQuestions() {
						if ix.ToolName == "message_send" {
							_, _ = e.s.Action(context.Background(), Action{
								Op:            "answer",
								InteractionID: ix.ID,
								Answer:        standingJSON(t, proto.Resolution{Allow: &no}),
							})
						}
					}
				}
			}
		}()

		for i := range workers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				payload := standingJSON(t, map[string]any{
					"channel":         "larkcli",
					"target":          targetGroup,
					"text":            msgText,
					"idempotency_key": "race-key-" + string(rune('a'+idx)),
				})
				out, err := e.s.toolMessageSend(context.Background(), e.worker.MachineID, e.worker.SessionID, payload)
				if err == nil && out == `{"sent":true}` {
					sentCount.Add(1)
				} else {
					cardDenied.Add(1)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(stopDenier)
		denierWG.Wait()

		if sentCount.Load() != 1 {
			t.Fatalf("concurrent sends succeeded = %d, want exactly 1", sentCount.Load())
		}
		if cardDenied.Load() != workers-1 {
			t.Fatalf("concurrent sends denied via card = %d, want %d", cardDenied.Load(), workers-1)
		}
		if len(e.sentOutbound()) != 1 {
			t.Fatalf("connector delivered %d sends, want exactly 1", len(e.sentOutbound()))
		}
	})
}

var _ connectorwire.OutboundChatScope = connector.OutboundChatScopeGroup
