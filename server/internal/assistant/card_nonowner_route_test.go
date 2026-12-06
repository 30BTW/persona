//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Source 1 (agent_permission): non-six-class tool permissions from an unsupervised agent go to the main
// conversation instead of pushing to the owner, while six-class permissions (secret/form, outward/delete
// approval) still push to the owner. The main conversation's own ordinary permission goes to an independent
// background reviewer when configured (TestSupervisingConversationsRouteTheirOwnInternalCards).
func TestAgentPermissionNonOwnerRoutedAndSixClassesStillPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor = "bg1" })
	now := time.Now().UTC()

	// Unsupervised agent permission -> main conversation (conv1), no owner push.
	unsupervised := proto.Interaction{
		ID: "ix_perm_unsupervised", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	uDone := e.raise(unsupervised)
	e.noticeWith("conv1", "interaction_id="+unsupervised.ID)
	if !e.lastShown(unsupervised.ID).Delegating {
		t.Fatal("unsupervised permission was not marked delegating")
	}

	// Main conversation's own internal tool permission actively wakes the independent reviewer.
	mainOwn := proto.Interaction{
		ID: "ix_perm_main_own", MachineID: "server", SessionID: "conv1",
		Kind: proto.IxPermission, ToolName: "Read", Summary: "/tmp/report.md",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	mDone := e.raise(mainOwn)
	waitFor(t, "main permission routed to independent reviewer", func() bool { return hasRelayFrom(e.s, "bg1", cardAgentPermission, "interaction_id="+mainOwn.ID) })

	// Six-class permission (delete/outward action) -> still pushed to the owner.
	outward := proto.Interaction{
		ID: "ix_perm_outward", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "delete user records permanently",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	oDone := e.raise(outward)
	waitFor(t, "six-class permission pushed to owner", func() bool { return e.pushesOf(outward.ID) == 1 })

	// Six-class secret/form permission -> still pushed to the owner.
	secretIx := proto.Interaction{
		ID: "ix_perm_secret", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "enter password", Secret: true,
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	sDone := e.raise(secretIx)
	waitFor(t, "secret permission pushed to owner", func() bool { return e.pushesOf(secretIx.ID) == 1 })

	e.settle()
	if n := e.pushesOf(unsupervised.ID); n != 0 {
		t.Fatalf("unsupervised non-owner permission pushed %d times", n)
	}
	if !hasRelayFrom(e.s, "bg1", cardAgentPermission, "interaction_id="+mainOwn.ID) {
		t.Fatal("main own permission was not handed to the background supervisor")
	}
	if !e.lastShown(mainOwn.ID).Delegating {
		t.Fatal("main own permission is not shown as held by a supervisor")
	}
	// The six-class outward permission and the main conversation's own one count under agent_permission; the
	// unsupervised agent's does not (handed to main), and the secret is agent_secret_form.
	waitFor(t, "agent_permission ledger recorded", func() bool {
		return cardsToday(t, e.s)[cardAgentPermission].N == 1
	})

	allow := true
	for _, pair := range []struct {
		id string
		ch <-chan proto.Resolution
	}{
		{unsupervised.ID, uDone}, {mainOwn.ID, mDone}, {outward.ID, oDone}, {secretIx.ID, sDone},
	} {
		if err := e.s.resolve(pair.id, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, pair.ch)
	}
}

// busyMain lists the main conversation as working, then waits until the session lists handed in so far have been taken
// in. Each list's SessionsChanged runs later on the fleet's queue with the list it came with, so newRouteEnv's idle
// one could otherwise drain conv1's queue after a card was put in it, delivering the card the test means to hold.
func busyMain(t *testing.T, e *routeEnv) {
	t.Helper()
	e.supervisorState(proto.StatusWorking, proto.StatusIdle)
	waitFleetOrder(t, e.s)
}

func TestStandalonePermissionWaitsForBusyMain(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	busyMain(t, e)
	ix := askPermission("ix_standalone_busy", "standalone-agent")
	ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
	worker := proto.Session{SessionID: ix.SessionID, MachineID: ix.MachineID, Cwd: "/code/work", Status: proto.StatusBlocked}
	e.sessions(ix.MachineID, worker)
	e.f.setSessions(ix.MachineID, worker)

	done := e.raise(ix)
	waitFor(t, "permission queued for the busy main conversation", func() bool {
		return len(queuedRelays(e.s, "conv1")) == 1
	})
	if q := queuedRelays(e.s, "conv1"); !q[0].Internal {
		t.Fatal("the routed permission relay is not marked internal")
	}
	if n := len(e.f.noticesTo("conv1")); n != 0 {
		t.Fatalf("busy conversation received %d messages", n)
	}
	e.supervisorState(proto.StatusIdle, proto.StatusIdle)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID,
		"allow": false, "reason": "The agent can proceed without this tool"}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", args); err == nil {
		t.Fatal("an unrelated leader could answer the permission")
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", args); err != nil {
		t.Fatalf("main conversation could not answer its permission: %v", err)
	}
	if got := answerOf(t, done); got.Allow == nil || *got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("agent received %+v, want denial by the assistant", got)
	}
	waitFor(t, "permission relay removed after delivery", func() bool { return len(queuedRelays(e.s, "conv1")) == 0 })
	e.s.askTick(ix.ExpiresAt)
	e.s.drainHeldRelays(context.Background(), ix.ExpiresAt)
	if n := len(e.f.noticesTo("conv1")); n != 1 {
		t.Fatalf("main conversation received %d messages, want one", n)
	}
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("answered permission pushed %d times", n)
	}
}

func TestStandalonePermissionReturnsToAppWhenMainIsUnavailable(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	e.sessions("server")
	e.f.setSessions("server")
	ix := askPermission("ix_standalone_unavailable", "standalone-agent")
	ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
	done := e.raise(ix)
	waitFor(t, "permission queued for the unavailable main conversation", func() bool {
		return len(queuedRelays(e.s, "conv1")) == 1
	})
	at := ix.CreatedAt.Add(45 * time.Minute)
	e.s.askTick(at)
	if e.lastShown(ix.ID).Delegating {
		t.Fatal("unhandled permission is still held by the unavailable conversation")
	}
	if _, ok := e.s.routedTo(ix.ID, "conv1", true); ok {
		t.Fatal("main conversation can still answer after the app took over")
	}
	e.s.drainHeldRelays(context.Background(), at)
	if q := queuedRelays(e.s, "conv1"); len(q) != 0 {
		t.Fatalf("unavailable conversation still has %d queued messages", len(q))
	}
	e.supervisorState(proto.StatusIdle, proto.StatusIdle)
	allow := false
	if err := e.s.resolveApproved(context.Background(), ix.ID, proto.Resolution{Allow: &allow}, nil); err != nil {
		t.Fatalf("the app could not answer the card: %v", err)
	}
	if got := answerOf(t, done); got.Allow == nil || *got.Allow {
		t.Fatalf("agent received %+v, want denial from the app", got)
	}
	if n := len(e.f.noticesTo("conv1")); n != 0 {
		t.Fatalf("recovered conversation received %d stale messages", n)
	}
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("permission fallback pushed %d times", n)
	}
}

func TestStandalonePermissionGoesStraightToApp(t *testing.T) {
	for _, private := range []bool{false, true} {
		name := "short-lived"
		if private {
			name = "private"
		}
		t.Run(name, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askPermission("ix_standalone_app", "standalone-agent")
			ix.ToolInput = json.RawMessage(`{"command":"git status"}`)
			ix.Private = private
			if !private {
				ix.ExpiresAt = ix.CreatedAt.Add(superviseTick)
			}
			done := e.raise(ix)
			waitFor(t, "permission shown in its agent's chat", func() bool {
				_, shown := e.shown(ix.ID)
				return shown
			})
			if got := e.lastShown(ix.ID); got.Delegating || got.Private != private {
				t.Fatalf("app received Delegating=%t Private=%t", got.Delegating, got.Private)
			}
			if _, ok := e.s.routedTo(ix.ID, "conv1", true); ok {
				t.Fatal("main conversation can answer a card sent directly to the app")
			}
			if n := e.pushesOf(ix.ID); n != 0 {
				t.Fatalf("card pushed %d times", n)
			}
			if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)
		})
	}
}

// A connector-gate outward-write permission card pushes to the owner with approval behavior unchanged
// and is recorded in the card ledger as category 3 (outbound_write) rather than category 0 (agent_permission).
// Non-permission cards ignore any spoofed OutwardWrite flag.
func TestConnectorGateOutwardWritePushesToOwnerAndCountsAsCategory3(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	raiseNode := func(ix proto.Interaction) <-chan proto.Resolution {
		out := make(chan proto.Resolution, 1)
		go func() {
			res, _ := e.s.nodeInteraction(context.Background(), ix)
			out <- res
		}()
		e.waitPendingID(ix.ID)
		return out
	}

	mainOutward := proto.Interaction{
		ID: "ix_gate_main", MachineID: "server", SessionID: "conv1", SessionTitle: "Main",
		Kind: proto.IxPermission, ToolName: "Feishu", Summary: "Send chat message",
		OutwardWrite: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		GatedCommand: &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, LineCount: 1},
	}
	mainDone := raiseNode(mainOutward)
	waitFor(t, "main connector gate outward write pushed", func() bool { return e.pushesOf(mainOutward.ID) == 1 })

	agentOutward := proto.Interaction{
		ID: "ix_gate_agent", MachineID: "mac", SessionID: "standalone-agent", SessionTitle: "Task Chat",
		Kind: proto.IxPermission, ToolName: "Feishu", Summary: "Update group settings",
		OutwardWrite: true, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	agentDone := raiseNode(agentOutward)
	waitFor(t, "agent connector gate outward write pushed", func() bool { return e.pushesOf(agentOutward.ID) == 1 })

	spoofedQuestion := askQuestion("ix_spoofed_q", "standalone-q")
	spoofedQuestion.OutwardWrite = true
	spoofedQuestion.GatedCommand = mainOutward.GatedCommand
	qDone := raiseNode(spoofedQuestion)
	waitFor(t, "non-permission card still routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+spoofedQuestion.ID)
	})

	e.settle()
	if n := e.pushesOf(spoofedQuestion.ID); n != 0 {
		t.Fatalf("spoofed question pushed %d times", n)
	}
	if got := e.lastShown(spoofedQuestion.ID); got.OutwardWrite || got.GatedCommand != nil {
		t.Fatalf("nodeInteraction did not strip permission metadata on question card: %+v", got)
	}
	if got := e.lastShown(mainOutward.ID).GatedCommand; got == nil || got.Risk != proto.GatedCommandWrite || got.LineCount != 1 {
		t.Fatalf("nodeInteraction did not preserve gated command facts on permission card: %+v", got)
	}
	if hasRelayFrom(e.s, "conv1", cardOutboundWrite, "interaction_id="+agentOutward.ID) {
		t.Fatal("connector gate outward write was diverted from owner")
	}

	waitFor(t, "outbound_write ledger recorded", func() bool {
		return cardsToday(t, e.s)[cardOutboundWrite].N == 2
	})
	today := cardsToday(t, e.s)
	if c := today[cardOutboundWrite]; c.Category != cardCatOutward || c.N != 2 {
		t.Fatalf("outbound_write ledger = %+v, want category %d count 2", c, cardCatOutward)
	}
	if c := today[cardAgentPermission]; c.N != 0 {
		t.Fatalf("agent_permission ledger = %+v, want 0", c)
	}
	report := cardLedgerReport(time.Now().In(e.s.location(context.Background())).Format(time.DateOnly),
		e.s.cardsOn(context.Background(), time.Now().In(e.s.location(context.Background())).Format(time.DateOnly)))
	if !strings.Contains(report, "3 outward as the owner: 2 — outbound_write×2\n") || !strings.Contains(report, "None of the six (each one a bug): 0.") {
		t.Fatalf("unexpected ledger report:\n%s", report)
	}

	allow := true
	if err := e.s.resolve(mainOutward.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, mainDone)
	if err := e.s.resolve(agentOutward.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, agentDone)
	if err := e.s.resolve(spoofedQuestion.ID, proto.Resolution{Answers: map[string]string{spoofedQuestion.Questions[0].Question: "main"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, qDone)
}

// Antigravity's ACP permission title and Skill instruction arguments are local data, not evidence
// of an outward action. Their sanitized production shapes take the non-owner route without a push
// or an agent_permission ledger entry; form/secret/owner-proposal precedence is pinned in TestUserApproval.
func TestLocalNonActionPermissionsUseNonOwnerRoute(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		name string
		ix   proto.Interaction
	}{
		{"antigravity draft mentioning deletion", proto.Interaction{
			ID: "ix_local_agy_delete", MachineID: "mac", SessionID: "agy-local-draft", Kind: proto.IxPermission,
			ToolName: "File /work/draft.md", ToolInput: []byte(`{"TargetFile":"/work/draft.md","CodeContent":"删除该字段"}`), // i18n-ignore: synthetic Antigravity file payload
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}},
		{"antigravity draft mentioning a comment", proto.Interaction{
			ID: "ix_local_agy_comment", MachineID: "mac", SessionID: "agy-local-review", Kind: proto.IxPermission,
			ToolName: "File /work/review.md", ToolInput: []byte(`{"Path":"/work/review.md","Content":"Replay the comment"}`),
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}},
		{"Skill instructions with a negated send", proto.Interaction{
			ID: "ix_local_skill", MachineID: "mac", SessionID: "standalone-skill", Kind: proto.IxPermission,
			ToolName: "Skill", ToolInput: []byte(`{"skill":"agent-browser","args":"只读检查、不发送邮件、不改设置"}`), // i18n-ignore: synthetic skill arguments
			CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			if got := userApproval(tc.ix); got != "" {
				t.Fatalf("local non-action is owner-only: %s", got)
			}
			answered := e.raise(tc.ix)
			e.noticeWith("conv1", "interaction_id="+tc.ix.ID)
			e.settle()
			if n := e.pushesOf(tc.ix.ID); n != 0 {
				t.Fatalf("local non-action pushed to the owner %d times", n)
			}
			if c := cardsToday(t, e.s)[cardAgentPermission]; c.N != 0 {
				t.Fatalf("agent_permission ledger = %+v, want 0", c)
			}
			allow := true
			if err := e.s.resolve(tc.ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, answered)
		})
	}
}

// Ordinary supervisor permissions wake an independent reviewer, including main's
// own permission; the reviewer answers as the assistant and never as the user.
func TestSupervisingConversationsRouteTheirOwnInternalCards(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) { v.BackgroundSupervisor = "bg1" })
	for _, source := range []string{"lead1", "conv1", "bg1"} {
		ix := askPermission("ix_own_"+source, source)
		ix.MachineID = "server"
		ix.ToolInput = json.RawMessage(`{"command":"ls /tmp | head"}`)
		done := e.raise(ix)
		to := "conv1"
		if source == "conv1" {
			to = "bg1"
		}
		waitFor(t, "independent reviewer", func() bool {
			return hasRelayFrom(e.s, to, cardAgentPermission, "interaction_id="+ix.ID)
		})
		no := false
		if _, err := runJSON(t, e.s, to, "interaction_answer", map[string]any{"machine": "server", "session_id": source,
			"interaction_id": ix.ID, "allow": no, "reason": "Reviewed the read-only command"}); err != nil {
			t.Fatal(err)
		}
		got := answerOf(t, done)
		if got.Allow == nil || *got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
			t.Fatalf("answer = %+v", got)
		}
		if e.pushesOf(ix.ID) != 0 {
			t.Fatal("internal supervisor permission pushed to owner")
		}
	}
}

// Source 2 (agent_question): non-six-class questions and parsed non-user terminal dialogs from an
// unsupervised agent go to the main conversation without pushing to the owner, while six-class cards
// (elicitation/form, folder trust, delete risk) still push to the owner.
func TestAgentQuestionNonOwnerRoutedAndSixClassesStillPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	// Unsupervised ordinary IxQuestion -> main conversation, no push.
	q := askQuestion("ix_q_unsupervised", "standalone-q")
	qDone := e.raise(q)
	waitFor(t, "unsupervised question routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+q.ID)
	})
	for _, msg := range laterFor(e.s, "conv1") {
		if msg.From == cardAgentQuestion && !msg.Internal {
			t.Fatal("the routed question relay is not marked internal")
		}
	}

	// Unsupervised ordinary parsed IxScreen (e.g. default permission mode prompt) -> main conversation, no push.
	scr := proto.Interaction{
		ID: "scr_auto_mode", MachineID: "mac", SessionID: "standalone-scr",
		Kind: proto.IxScreen, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Make auto mode your default permission mode?",
			Rev:      "r1",
			Options: []screen.Option{
				{Key: "1", Label: "Yes, set auto mode", Keys: []string{"enter"}},
				{Key: "2", Label: "No, keep manual mode", Keys: []string{"down", "enter"}},
			},
		},
	}
	scrDone := e.raise(scr)
	waitFor(t, "unsupervised screen routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+scr.ID)
	})

	// Six-class IxScreen (folder trust) -> still pushed to the owner.
	trust := proto.Interaction{
		ID: "scr_trust_folder", MachineID: "mac", SessionID: "standalone-trust",
		Kind: proto.IxScreen, CreatedAt: now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: "Quick safety check: Is this a project you trust?",
			Rev:      "r2",
			Options: []screen.Option{
				{Key: "1", Label: "Yes, I trust this folder", Keys: []string{"enter"}},
				{Key: "2", Label: "No, exit", Keys: []string{"down", "enter"}},
			},
		},
	}
	trustDone := e.raise(trust)
	waitFor(t, "folder trust screen pushed to owner", func() bool { return e.pushesOf(trust.ID) == 1 })

	// Six-class IxElicitation -> still pushed to the owner when elicitation clients are reachable.
	e.s.fleet.mu.Lock()
	e.s.fleet.clients.Elicitation = true
	e.s.fleet.mu.Unlock()
	elicit := proto.Interaction{
		ID: "ix_elicit", MachineID: "mac", SessionID: "standalone-elicit",
		Kind: proto.IxElicitation, Summary: "Sign in form",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	elicitDone := e.raise(elicit)
	waitFor(t, "elicitation pushed to owner", func() bool { return e.pushesOf(elicit.ID) == 1 })

	e.settle()
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("unsupervised non-owner question pushed %d times", n)
	}
	if n := e.pushesOf(scr.ID); n != 0 {
		t.Fatalf("unsupervised non-owner screen pushed %d times", n)
	}

	for _, pair := range []struct {
		id  string
		res proto.Resolution
		ch  <-chan proto.Resolution
	}{
		{q.ID, proto.Resolution{Answers: map[string]string{"用哪个分支？": "main"}}, qDone},
		{scr.ID, proto.Resolution{Option: "2"}, scrDone},
		{trust.ID, proto.Resolution{Option: "2"}, trustDone},
		{elicit.ID, proto.Resolution{Action: "decline"}, elicitDone},
	} {
		if err := e.s.resolve(pair.id, pair.res); err != nil {
			t.Fatal(err)
		}
		answerOf(t, pair.ch)
	}
}

func TestInternalAgentQuestionFailsClosedWithoutReviewer(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) {
		v.Main, v.BackgroundSupervisor, v.Leaders = "", "", []string{"lead1"}
	})
	ix := askQuestion("ix_no_reviewer_question", "standalone-q")
	ix.ToolName = "AskUserQuestion"
	done := e.raise(ix)
	waitFor(t, "no-reviewer question held in the app", func() bool {
		_, shown := e.shown(ix.ID)
		return shown && len(workEventsOf(e.s, "ask_internal_unavailable")) == 1
	})
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("no-reviewer question pushed to the owner")
	}
	if got := e.lastShown(ix.ID); got.Delegating {
		t.Fatal("no-reviewer question still looks held by a supervisor")
	}
	if _, pending := e.s.pendingIx(ix.ID); !pending {
		t.Fatal("no-reviewer question disappeared from the app")
	}
	events := workEventsOf(e.s, "ask_internal_unavailable")
	if len(events) != 1 || events[0]["reason"] != "reviewer_unavailable" {
		t.Fatalf("no-reviewer audit = %+v", events)
	}
	if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

func TestManualAgentQuestionWithoutAssistantKeepsOwnerPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	setSettings(t, e.s, func(v *Settings) {
		v.Main, v.BackgroundSupervisor, v.Leaders = "", "", nil
	})
	ix := askQuestion("ix_manual_no_assistant", "standalone-q")
	ix.ToolName = "AskUserQuestion"
	done := e.raise(ix)
	waitFor(t, "manual question owner push", func() bool { return e.pushesOf(ix.ID) == 1 })
	if got := e.lastShown(ix.ID); got.Delegating {
		t.Fatal("a manual question should not look held by a supervisor")
	}
	if events := workEventsOf(e.s, "ask_internal_unavailable"); len(events) != 0 {
		t.Fatalf("a manual question should not be marked internally unavailable: %+v", events)
	}
	if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

func TestCloseUnavailableInternalReviewerFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, to, home, reason string
	}{
		{name: "empty target", to: "", home: "server", reason: "reviewer_unavailable"},
		{name: "empty home", to: "reviewer1", home: "", reason: "reviewer_unavailable"},
		{name: "self loop", to: "standalone-q", home: "server", reason: "reviewer_self"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newRouteEnv(t, nil, true)
			ix := askQuestion("ix_unavailable_reviewer", "standalone-q")
			ix.ToolName = "AskUserQuestion"
			e.s.record(ix)
			e.hold(ix)
			e.s.fleet.mu.Lock()
			done := e.s.fleet.interactions[ix.ID].done
			e.s.fleet.mu.Unlock()
			if !e.s.closeUnavailableInternalReviewer(ix, cardAgentQuestion, tc.to, tc.home) {
				t.Fatal("unavailable reviewer was not recognized")
			}
			select {
			case r := <-done:
				t.Fatalf("unavailable reviewer completed the question instead of holding it: %+v", r)
			default:
			}
			if e.pushesOf(ix.ID) != 0 {
				t.Fatal("unavailable-reviewer question pushed to the owner")
			}
			if got := e.lastShown(ix.ID); got.Delegating {
				t.Fatal("unavailable-reviewer question still looks held by a supervisor")
			}
			events := workEventsOf(e.s, "ask_internal_unavailable")
			if len(events) != 1 || events[0]["reason"] != tc.reason {
				t.Fatalf("unavailable reviewer audit = %+v", events)
			}
			if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			<-done
		})
	}
}

// Source 3 (agent_reply): reply reminders go to the task's supervisor (when supervised) or to the
// main conversation (when unsupervised), and never push to the owner.
func TestAgentReplyGoesToSupervisorOrMainNotOwner(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	ended := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)

	supervised := proto.Session{
		SessionID: "worker-1", Title: "受督办任务", Cwd: "/code/app",
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: ended,
		Asks: "要继续跑全量吗？", AwaitsReply: true,
	}
	unsupervised := proto.Session{
		SessionID: "standalone-reply", Title: "独立对话", Cwd: "/code/other",
		Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: ended,
		Asks: "选方案 A 还是 B？", AwaitsReply: true,
	}
	if err := e.s.remindReply("mac", supervised); err != nil {
		t.Fatal(err)
	}
	if err := e.s.remindReply("mac", unsupervised); err != nil {
		t.Fatal(err)
	}

	if !hasRelayFrom(e.s, "lead1", cardAgentReply, "session_id=worker-1") {
		t.Fatalf("supervised reply reminder did not go to supervisor lead1: %+v", laterFor(e.s, "lead1"))
	}
	if !hasRelayFrom(e.s, "conv1", cardAgentReply, "session_id=standalone-reply") {
		t.Fatalf("unsupervised reply reminder did not go to main conv1: %+v", laterFor(e.s, "conv1"))
	}
	for _, n := range e.f.pushed() {
		if n.Kind == assistantwire.NotifyReply {
			t.Fatalf("agent_reply was still pushed to the owner: %+v", n)
		}
	}
	if c := cardsToday(t, e.s)[cardAgentReply]; c.N != 0 {
		t.Fatalf("agent_reply ledger = %+v, want 0", c)
	}
}

// Source 4 (extension_approval): non-six-class extension approvals (such as internal maintenance tools)
// go to the main conversation without pushing to the owner, while six-class extension approvals
// (outbound writes such as mail_send, or secret/form cards) still push to the owner.
func TestExtensionApprovalNonOwnerRoutedAndSixClassesStillPush(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	now := time.Now().UTC()

	// Non-six-class extension approval (like enkeep_rerun) -> main conversation, no owner push.
	extIx := proto.Interaction{
		ID: "ix_ext_rerun", MachineID: "mac", SessionID: "",
		Kind: proto.IxPermission, ToolName: "enkeep_rerun", SessionTitle: "Persona",
		Summary: "Rerun extraction for 2026-10-27", ToolInput: json.RawMessage(`{"from":"2026-10-27"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	extDone := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.askHub(context.Background(), extIx)
		extDone <- r
	}()
	waitFor(t, "non-owner extension approval routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardExtensionApproval, "interaction_id="+extIx.ID)
	})

	// Six-class outbound extension approval (mail_send, kind 3) -> still pushed to the owner.
	mailIx := proto.Interaction{
		ID: "ix_ext_mail", MachineID: "mac", SessionID: "",
		Kind: proto.IxPermission, ToolName: "mail_send", SessionTitle: "Persona",
		Summary: "Send email to external recipient", ToolInput: json.RawMessage(`{"to":["a@example.com"]}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	mailDone := make(chan proto.Resolution, 1)
	go func() {
		r, _ := e.s.askHub(context.Background(), mailIx)
		mailDone <- r
	}()
	waitFor(t, "outbound mail_send pushed to owner", func() bool { return e.pushesOf(mailIx.ID) == 1 })

	e.settle()
	if n := e.pushesOf(extIx.ID); n != 0 {
		t.Fatalf("non-owner extension approval pushed %d times", n)
	}
	waitFor(t, "outbound_write ledger recorded", func() bool {
		return cardsToday(t, e.s)[cardOutboundWrite].N == 1
	})
	if c := cardsToday(t, e.s)[cardExtensionApproval]; c.N != 0 {
		t.Fatalf("extension_approval ledger = %+v, want 0", c)
	}

	allow := true
	if err := e.s.resolve(extIx.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, extDone)
	if err := e.s.resolve(mailIx.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, mailDone)
}

// Source 5 (schedule_failed): failed non-briefing scheduled runs go to their originating supervisor
// or the main conversation instead of pushing to the owner, while a briefing fallback (a six-class
// owner-subscribed briefing) still pushes to the owner.
func TestScheduleFailedGoesToSupervisorOrMainAndBriefFallbackStillPushes(t *testing.T) {
	s, f := newQuietService(t)
	setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
	ctx := context.Background()

	// Unowned one-off follow-up fails -> main conversation (conv1), no owner push.
	s.schedule().OneOffFailed(ctx,
		schedule.Task{ID: "fu_main", Title: "Check batch", Repeat: schedule.RepeatOnce},
		schedule.ScheduleRun{ID: "run_1", Error: "machine offline"},
	)
	if !hasRelayFrom(s, "conv1", cardScheduleFailed, "fu_main") {
		t.Fatalf("unowned schedule_failed did not go to main conv1: %+v", laterFor(s, "conv1"))
	}

	// Leader-owned one-off follow-up fails -> leader (lead1), no owner push.
	s.schedule().OneOffFailed(ctx,
		schedule.Task{ID: "fu_lead", Title: "Leader patrol", Repeat: schedule.RepeatOnce, SessionID: "lead1"},
		schedule.ScheduleRun{ID: "run_2", Error: "upstream 503"},
	)
	if !hasRelayFrom(s, "lead1", cardScheduleFailed, "fu_lead") {
		t.Fatalf("leader schedule_failed did not go to lead1: %+v", laterFor(s, "lead1"))
	}

	// Verify no owner push and card_ledger has 0 schedule_failed.
	if p := f.pushed(); len(p) != 0 {
		t.Fatalf("schedule_failed still pushed to the owner: %+v", p)
	}
	if c := cardsToday(t, s)[cardScheduleFailed]; c.N != 0 {
		t.Fatalf("schedule_failed ledger = %+v, want 0", c)
	}

	// Six-class briefing fallback (owner-subscribed briefing failed to start) still pushes.
	briefTask := schedule.Task{ID: "brief_1", Title: "Morning briefing", Repeat: schedule.RepeatDaily, Facts: true}
	now := time.Now()
	s.briefReportStart(ctx, briefTask, now)
	s.briefNotStarted(ctx, briefTask,
		schedule.ScheduleRun{ID: "run_3", RefID: briefTask.ID, Due: now, Error: "machine offline"},
		false,
	)
	if !s.modules.Loaded("briefing") {
		if c := cardsToday(t, s)[cardBriefFallback]; c.N != 0 || len(f.pushed()) != 0 || s.briefTaskRunCount() != 0 {
			t.Fatalf("briefing hooks without their module produced a fallback: ledger=%+v pushes=%d runs=%d", c, len(f.pushed()), s.briefTaskRunCount())
		}
		return
	}
	waitFor(t, "brief_fallback pushed to owner", func() bool {
		return cardsToday(t, s)[cardBriefFallback].N == 1
	})
}

func ownerQuestionScreenCard(id, session, question string) proto.Interaction {
	now := time.Now().UTC()
	return proto.Interaction{
		ID: id, MachineID: "mac", SessionID: session, Kind: proto.IxScreen,
		// A question that only talks about sending must not be counted as an outward send.
		DecisionClass: proto.DecisionOutward,
		CreatedAt:     now, ExpiresAt: now.Add(time.Hour),
		Dialog: &screen.Dialog{
			Question: question, Rev: "r-owner",
			Options: []screen.Option{
				{Key: "1", Label: "Keep it", Keys: []string{"1"}},
				{Key: "2", Label: "Change it", Keys: []string{"2"}},
			},
		},
	}
}

func (e *routeEnv) ownerRingID(session string) string {
	e.s.ownerQuestionMu.Lock()
	defer e.s.ownerQuestionMu.Unlock()
	if e.s.ownerQuestionRings == nil {
		return ""
	}
	return e.s.ownerQuestionRings["mac\x00"+session].id
}

// An Agent question in a turn the owner started, with no task supervising the session, stays with the owner.
// It is counted as owner_turn_question (kind 2), not as kind 0, and the same ask rings once. The main conversation
// does not answer it. A second, different tool call still rings.
func TestOwnerTurnQuestionStaysClassifiedAndPushesOnce(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, ownerInput())
	const session = "direct-1"
	const ask = "Which branch should we use?"
	list := append([]proto.Session{}, e.agents...)
	list = append(list, proto.Session{SessionID: session, MachineID: "mac", Title: "Direct", Cwd: "/code/direct", Status: proto.StatusBlocked, UpdatedAt: time.Now().UTC()})
	e.sessions("mac", list...)
	e.f.setSessions("mac", list...)

	// The terminal dialog is pushed first. Its text mentions sending a message and carries DecisionOutward; the
	// ledger still uses the emission source, kind 2, not an outward send and not kind 0.
	screenCard := ownerQuestionScreenCard("scr_mac_"+session+"_r", session, ask+" — 停了再发消息，要不要自动继续？")
	e.raise(screenCard)
	waitFor(t, "owner screen pushed and classified", func() bool {
		c := cardsToday(t, e.s)[cardOwnerTurnQuestion]
		return e.pushesOf(screenCard.ID) == 1 && c.N == 1 && c.Category == cardCatOwnerKnows
	})
	if e.lastShown(screenCard.ID).Delegating {
		t.Fatal("the owner's question is held by a reviewer")
	}
	for _, to := range []string{"conv1", "lead1"} {
		if hasRelayFrom(e.s, to, cardAgentQuestion, "interaction_id="+screenCard.ID) || hasRelayFrom(e.s, to, cardOwnerTurnQuestion, "interaction_id="+screenCard.ID) {
			t.Fatalf("the owner's question was relayed to %s", to)
		}
	}
	if c := cardsToday(t, e.s)[cardAgentQuestion]; c.N != 0 {
		t.Fatalf("agent_question ledger = %+v, want 0", c)
	}
	if c := cardsToday(t, e.s)[cardOutboundWrite]; c.N != 0 {
		t.Fatalf("outbound_write ledger = %+v, want 0", c)
	}

	// The hook card for the same ask replaces the terminal dialog and must not ring again. Wait until that hook
	// owns the ring before raising the duplicate: raise returns once the card is pending, which is before announce.
	q := ownerTurnAsk("ix_owner_q", session, "toolu_1", ask)
	done := e.raise(q)
	waitFor(t, "the hook took the open ask", func() bool {
		return e.ownerRingID(session) == q.ID && e.pushesOf(screenCard.ID, q.ID) == 1
	})
	again := ownerTurnAsk("ix_owner_q_again", session, "toolu_1", "A different wording of the same call")
	e.raise(again)
	waitFor(t, "the duplicate hook did not ring", func() bool {
		return e.ownerRingID(session) == again.ID && e.pushesOf(screenCard.ID, q.ID, again.ID) == 1
	})
	if c := cardsToday(t, e.s)[cardOwnerTurnQuestion]; c.N != 1 || c.Category != cardCatOwnerKnows {
		t.Fatalf("owner_turn_question ledger = %+v, want kind 2 once", c)
	}
	if c := cardsToday(t, e.s)[cardOutboundWrite]; c.N != 0 {
		t.Fatalf("outbound_write ledger = %+v, want 0", c)
	}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{
		"machine": "mac", "session_id": session, "interaction_id": q.ID,
		"answers": map[string]string{ask: "Yes"}, "reason": "main would answer",
	}); err == nil || !strings.Contains(err.Error(), "only they answer") {
		t.Fatalf("main conversation answer: %v", err)
	}

	// A different tool call is a different question and rings once on its own.
	other := ownerTurnAsk("ix_owner_q_other", session, "toolu_2", "What should we do after lunch?")
	otherDone := e.raise(other)
	waitFor(t, "the other question pushed", func() bool {
		return e.pushesOf(other.ID) == 1 && cardsToday(t, e.s)[cardOwnerTurnQuestion].N == 2
	})

	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{ask: "Yes"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
	_ = e.s.resolve(again.ID, proto.Resolution{Answers: map[string]string{"A different wording of the same call": "No"}})
	if err := e.s.resolve(other.ID, proto.Resolution{Answers: map[string]string{"What should we do after lunch?": "Yes"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, otherDone)
}

// A question from an Agent an open task supervises still goes to that supervisor and is not pushed,
// even when the latest turn reads as the owner's.
func TestSupervisedAgentQuestionStillGoesToSupervisor(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, ownerInput())
	q := ownerTurnAsk("ix_worker_q", "worker-1", "toolu_worker", "Which branch should we use?")
	done := e.raise(q)
	notice := e.noticeWith("lead1", "interaction_id="+q.ID)
	if !strings.Contains(notice, "signal=ask") {
		t.Fatalf("supervised question was not handed to its supervisor:\n%s", notice)
	}
	if !e.lastShown(q.ID).Delegating {
		t.Fatal("supervised question is not held for its supervisor")
	}
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("supervised question pushed %d times", n)
	}
	if c := cardsToday(t, e.s)[cardOwnerTurnQuestion]; c.N != 0 {
		t.Fatalf("supervised question counted as owner_turn_question: %+v", c)
	}
	if c := cardsToday(t, e.s)[cardAgentQuestion]; c.N != 0 {
		t.Fatalf("supervised question counted on the owner: %+v", c)
	}
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{
		"machine": "mac", "session_id": "worker-1", "interaction_id": q.ID,
		"answers": map[string]string{q.Questions[0].Question: "Yes"}, "reason": "supervisor answers",
	}); err != nil {
		t.Fatalf("supervisor could not answer: %v", err)
	}
	if got := answerOf(t, done); got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("resolution = %+v, want the supervisor's answer", got)
	}
}

// A turn the hub started is not the owner's. The question is relayed and not pushed.
func TestHubTurnQuestionStillRoutesToMain(t *testing.T) {
	e := newRouteEnv(t, nil, true)
	withTurn(t, e, supervisionInput())
	q := ownerTurnAsk("ix_hub_q", "standalone-q", "toolu_hub", "Which branch should we use?")
	done := e.raise(q)
	waitFor(t, "hub-started question routed to main", func() bool {
		return hasRelayFrom(e.s, "conv1", cardAgentQuestion, "interaction_id="+q.ID)
	})
	if n := e.pushesOf(q.ID); n != 0 {
		t.Fatalf("hub-started question pushed %d times", n)
	}
	if c := cardsToday(t, e.s)[cardOwnerTurnQuestion]; c.N != 0 {
		t.Fatalf("hub-started question counted as owner_turn_question: %+v", c)
	}
	if err := e.s.resolve(q.ID, proto.Resolution{Answers: map[string]string{q.Questions[0].Question: "Yes"}}); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
}

// A routed internal card review wake is delivered as a supervision turn (never a user-facing @Persona notice):
// it carries message_source.kind=supervision and hold_pushes=true, installs a supervision hold so the reviewer
// can close quietly with supervision_finish(visibility="silent") without triggering a phone push, and leaves
// explicit ask_escalate pushes and routing authority unchanged.
func TestInternalCardReviewWakeIsSupervisionSilentAndNeverPushes(t *testing.T) {
	e := newRouteEnvWith(t, nil, true, func(convs []proto.Session) {
		convs[0].Agent = "claude"
	})
	fastDone(e.fleetTest)
	ctx := t.Context()
	now := time.Now().UTC()

	ix := proto.Interaction{
		ID: "ix_review_silent", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "git status",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	worker := proto.Session{SessionID: ix.SessionID, MachineID: ix.MachineID, Cwd: "/code/work", Status: proto.StatusBlocked}
	e.sessions(ix.MachineID, worker)
	e.f.setSessions(ix.MachineID, worker)
	done := e.raise(ix)
	sentText := e.noticeWith("conv1", "interaction_id="+ix.ID)
	if !strings.Contains(sentText, `supervision_finish`) {
		t.Fatalf("routed card wake missing silent-finish instruction:\n%s", sentText)
	}

	// Verify delivered RPC params: supervision message_source (not notice/Persona) and hold_pushes=true.
	p := e.f.lastSend(t)
	if p[holdPushesParam] != true {
		t.Fatalf("hold_pushes = %v, want true", p[holdPushesParam])
	}
	src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: sentText})
	if src == nil || src.Kind != proto.SourceSupervision {
		t.Fatalf("delivered message source = %+v, want supervision", src)
	}
	if in := prompts.ParseInjected(sentText); !prompts.IsRoutedCardInjected(in) || in.Level != "triage" {
		t.Fatalf("ParseInjected = %+v, want triage internal card review", in)
	}
	if !e.s.supervising("conv1") {
		t.Fatal("routed card wake did not install a supervision hold on conv1")
	}

	// Reviewer answers the card and closes quietly with supervision_finish(visibility="silent").
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{
		"machine": "mac", "session_id": ix.SessionID, "interaction_id": ix.ID,
		"allow": true, "reason": "read-only git status",
	}); err != nil {
		t.Fatalf("interaction_answer failed: %v", err)
	}
	if got := answerOf(t, done); got.Allow == nil || !*got.Allow || got.AnsweredBy != proto.AnsweredByAssistant {
		t.Fatalf("unexpected resolution: %+v", got)
	}
	receipt, err := runJSON(t, e.s, "conv1", "supervision_finish", map[string]any{
		"visibility": "silent", "summary": "Allowed read-only git status.",
	})
	if err != nil || !strings.Contains(receipt, `"visibility":"silent"`) {
		t.Fatalf("supervision_finish failed: %q, %v", receipt, err)
	}

	// Verify CompletedSilentSupervisionRound recognizes the completed internal review round.
	roundItems := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: sentText},
		{ID: "t1", Seq: 2, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "call_finish", ToolName: "mcp__persona__supervision_finish"},
		{ID: "r1", Seq: 3, Role: "user", Kind: proto.KindToolResult, ToolUseID: "call_finish", Text: receipt},
	}
	if !transcript.CompletedSilentSupervisionRound(roundItems) {
		t.Fatal("CompletedSilentSupervisionRound = false, want true for silent internal card review")
	}

	// Finishing the reviewer's turn normally must NOT trigger a NotifyDone phone push, even with reply text.
	work := proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Agent: "claude", Status: proto.StatusWorking, UpdatedAt: time.Now()}
	e.sessions("server", work)
	e.f.setSessions("server", work)
	finished := work
	finished.Status, finished.LastText = proto.StatusDone, "Allowed the command."
	e.sessions("server", finished)
	e.f.setSessions("server", finished)
	if pushes := e.fleetTest.pushesOf(assistantwire.NotifyDone, 1, 250*time.Millisecond); len(pushes) != 0 {
		t.Fatalf("internal card review turn triggered NotifyDone push: %+v", pushes)
	}
	if n := e.pushesOf(ix.ID); n != 0 {
		t.Fatalf("internal card review pushed card %d times, want 0", n)
	}
	_ = ctx
}

// Explicit ask_escalate from an internal card review turn still hands the card to the user and pushes it
// according to escalation rules, while the internal review turn itself does not send a duplicate NotifyDone push.
func TestInternalCardReviewExplicitEscalateStillPushesCard(t *testing.T) {
	e := newRouteEnvWith(t, nil, true, func(convs []proto.Session) {
		convs[0].Agent = "claude"
	})
	fastDone(e.fleetTest)
	now := time.Now().UTC()

	ix := proto.Interaction{
		ID: "ix_review_escalate", MachineID: "mac", SessionID: "standalone-agent",
		Kind: proto.IxPermission, ToolName: "Bash", Summary: "terraform apply",
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	done := e.raise(ix)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	if e.pushesOf(ix.ID) != 0 {
		t.Fatal("routed card pushed before explicit escalation")
	}

	// Non-reviewer cannot answer or escalate the card.
	if _, err := runJSON(t, e.s, "lead1", "interaction_answer", map[string]any{
		"machine": "mac", "session_id": ix.SessionID, "interaction_id": ix.ID,
		"allow": true, "reason": "wrong reviewer",
	}); err == nil {
		t.Fatal("non-reviewer was allowed to answer routed card")
	}

	// Reviewer explicitly escalates to the user with why_owner="irreversible".
	if _, err := runJSON(t, e.s, "conv1", "ask_escalate", map[string]any{
		"interaction_id": ix.ID, "why_owner": "irreversible",
		"reason": "Modifies production infrastructure.", "recommend": "Confirm target workspace first.",
	}); err != nil {
		t.Fatalf("ask_escalate failed: %v", err)
	}
	waitFor(t, "escalated card pushed to user", func() bool { return e.pushesOf(ix.ID) == 1 })
	if shown := e.lastShown(ix.ID); shown.Delegating || shown.Delegate == nil {
		t.Fatalf("escalated card not handed to owner: %+v", shown)
	}

	// Reviewer finishes the internal review turn silently; no NotifyDone push fires.
	if _, err := runJSON(t, e.s, "conv1", "supervision_finish", map[string]any{
		"visibility": "silent", "summary": "Escalated terraform apply to owner.",
	}); err != nil {
		t.Fatalf("supervision_finish after ask_escalate failed: %v", err)
	}
	work := proto.Session{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Agent: "claude", Status: proto.StatusWorking, UpdatedAt: time.Now()}
	e.sessions("server", work)
	e.f.setSessions("server", work)
	finished := work
	finished.Status, finished.LastText = proto.StatusDone, "Escalated."
	e.sessions("server", finished)
	e.f.setSessions("server", finished)
	if pushes := e.fleetTest.pushesOf(assistantwire.NotifyDone, 1, 250*time.Millisecond); len(pushes) != 0 {
		t.Fatalf("escalated card review turn triggered NotifyDone push: %+v", pushes)
	}

	allow := true
	if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, done); !got.UserAllowed() {
		t.Fatalf("owner could not answer escalated card: %+v", got)
	}
}
