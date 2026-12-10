//go:build !assistant_shard || assistant_cards_views

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestUnattendedAssistantPermissionRoutesAndAnswers(t *testing.T) {
	for _, origin := range []string{OriginTask, OriginInbox, OriginSpawned, OriginExtension, "schedule-book", "scheduled-side-chat", "persisted-origin", "supervised-task"} {
		t.Run(origin, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, "")
			ctx := context.Background()
			to := "conv1"
			switch origin {
			case "schedule-book":
				sc := e.s.schedule().LoadSchedule(ctx)
				sc.Mu.Lock()
				sc.Tasks = append(sc.Tasks, schedule.Task{ID: "task_example", Title: "Daily report", Prompt: "inspect status", Repeat: schedule.RepeatInterval,
					EveryMinutes: 30, Enabled: true, RunMachineID: "server", RunSessionID: ix.SessionID})
				sc.Mu.Unlock()
			case "scheduled-side-chat":
				e.s.originSet(ctx, "server", ix.SessionID, OriginUser, "", "")
				sc := e.s.schedule().LoadSchedule(ctx)
				sc.Mu.Lock()
				sc.Tasks = append(sc.Tasks, schedule.Task{ID: "task_example", Title: "Daily report", Prompt: "inspect status", Repeat: schedule.RepeatInterval,
					EveryMinutes: 30, Enabled: true, MachineID: "server", SessionID: ix.SessionID})
				sc.Mu.Unlock()
			case "persisted-origin":
				e.s.originSet(ctx, "server", ix.SessionID, OriginTask, "task_example", "")
				e.s.origins.mu.Lock()
				e.s.origins.loaded, e.s.origins.m = false, nil
				e.s.origins.mu.Unlock()
			case "supervised-task":
				e.s.originSet(ctx, "server", ix.SessionID, OriginTask, "task_example", "")
				if err := e.s.linkTodoAgent(ctx, e.todo.ID, "server", ix.SessionID, "Daily report", assistantHome, "claude"); err != nil {
					t.Fatal(err)
				}
				to = "lead1"
			default:
				e.s.originSet(ctx, "server", ix.SessionID, origin, "task_example", "")
			}
			e.f.mu.Lock()
			switch origin {
			case OriginInbox:
				e.f.items[0].Source = nil
				e.f.items[0].Text = prompts.RenderInboxHandoffNote(prompts.InboxHandoffNote{Language: "English", ID: "example", Title: "Report", Note: "New information"})
			case OriginSpawned:
				e.f.items[0].Source = &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "conv1"}
			case OriginExtension:
				e.f.items[0].Source = &proto.MessageSource{Kind: proto.SourceExtension}
			}
			e.f.mu.Unlock()
			done := e.raise(ix)
			if got := e.pushesOf(ix.ID); got != 0 {
				t.Fatalf("unattended permission pushed to owner %d times", got)
			}
			e.noticeWith(to, "interaction_id="+ix.ID)
			shown := e.lastShown(ix.ID)
			if !shown.Delegating || !shown.ExpiresAt.Equal(ix.ExpiresAt) {
				t.Fatalf("unattended card lost reviewer or original expiry: %+v", shown)
			}
			// A standalone Agent's short hold must not hand unattended work back to the owner.
			e.s.askTick(ix.CreatedAt.Add(40 * time.Minute))
			if !e.lastShown(ix.ID).Delegating {
				t.Fatal("unattended card became owner work when the standalone hold elapsed")
			}
			args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true, "reason": "Reviewed the read-only investigation"}
			if _, err := runJSON(t, e.s, ix.SessionID, "interaction_answer", args); err == nil {
				t.Fatal("source approved its own permission")
			}
			if to == "conv1" {
				if _, err := runJSON(t, e.s, "lead1", "interaction_answer", args); err == nil {
					t.Fatal("unrelated leader approved the permission")
				}
			}
			args["session_id"] = "wrong-source"
			if _, err := runJSON(t, e.s, to, "interaction_answer", args); err == nil {
				t.Fatal("reviewer answered with a mismatched source")
			}
			args["session_id"] = ix.SessionID
			if _, err := runJSON(t, e.s, to, "interaction_answer", args); err != nil {
				t.Fatal(err)
			}
			got := answerOf(t, done)
			if got.Allow == nil || !*got.Allow || got.AnsweredBy != proto.AnsweredByAssistant || got.UserAllowed() || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("reviewer's answer lost authority or pushed to owner: %+v", got)
			}
		})
	}
}

func TestUnattendedPermissionRestoresAndExpiresWithoutOwner(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginTask)
	// Keep the recipient busy while restoring so the obsolete queued wake can be inspected.
	e.supervisorState(proto.StatusWorking, proto.StatusIdle)
	done := e.raise(ix)
	var old relayMsg
	waitFor(t, "unattended wake queued", func() bool {
		for _, msg := range queuedRelays(e.s, "conv1") {
			if msg.Card == ix.ID {
				old = msg
				return true
			}
		}
		return false
	})
	e.s.fleet.mu.Lock()
	e.s.fleet.interactions[ix.ID].route = nil
	e.s.fleet.mu.Unlock()
	e.s.origins.mu.Lock()
	e.s.origins.loaded, e.s.origins.m = false, nil
	e.s.origins.mu.Unlock()
	if !e.s.restoreRoute(context.Background(), ix) {
		t.Fatal("unattended permission lost its route after restart")
	}
	if _, ok := e.s.pendingStandalonePermission("conv1", old, time.Now()); ok {
		t.Fatal("obsolete wake still owns the restored card")
	}
	if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}); err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, done); got.Allow != nil || got.Outcome() != proto.OutcomeExpired || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("expiry authorized or pushed: %+v", got)
	}
}

func TestUnattendedPermissionWithoutReviewerClosesUnanswered(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginTask)
	setSettings(t, e.s, func(v *Settings) { v.Main, v.Leaders = "", nil })
	// Resolution can finish before raise observes the pending card.
	got, err := e.s.waitInteraction(context.Background(), ix)
	if err != nil || got.Allow != nil || !got.Dismiss || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("no-reviewer result = %+v, %v, pushes=%d", got, err, e.pushesOf(ix.ID))
	}
}

func TestScheduledConversationOwnerTurnKeepsImmediateApproval(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "later owner turn", true: "owner joins scheduled turn"}[queued], func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			// Keep the routine binding too: both historical markers must lose to current owner input.
			sc := e.s.schedule().LoadSchedule(context.Background())
			sc.Mu.Lock()
			sc.Tasks = append(sc.Tasks, schedule.Task{ID: "task_example", RunMachineID: "server", RunSessionID: ix.SessionID})
			sc.Mu.Unlock()
			e.f.mu.Lock()
			e.f.items = append(e.f.items,
				proto.Item{ID: "allow-attribution", Role: "user", Kind: proto.KindText, Queued: true, Source: &proto.MessageSource{Kind: proto.SourceNotice}},
				proto.Item{ID: "owner-input", ClientMsgID: "owner-message", Role: "user", Kind: proto.KindText,
					Text: "Please investigate this with me", Queued: queued})
			e.f.mu.Unlock()
			// No in-memory owner presence is needed: the transcript survives a manager restart.
			e.s.origins.mu.Lock()
			e.s.origins.loaded, e.s.origins.m = false, nil
			e.s.origins.mu.Unlock()
			done := e.raise(ix)
			waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
			e.settle()
			if e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("historical routine binding captured or pushed the owner turn: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
			}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": ix.MachineID,
				"session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}); err == nil {
				t.Fatal("main answered the owner's current turn")
			}
			allow := true
			if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)

			// The next scheduled round is unattended again in that same conversation.
			e.f.mu.Lock()
			e.f.items = e.f.items[:1]
			e.f.mu.Unlock()
			ix.ID = "ix_next_scheduled_round"
			done = e.raise(ix)
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": ix.MachineID,
				"session_id": ix.SessionID, "interaction_id": ix.ID, "allow": false, "reason": "Use a simpler diagnostic command"}); err != nil {
				t.Fatal(err)
			}
			if got := answerOf(t, done); got.Allow == nil || *got.Allow || got.AnsweredBy != proto.AnsweredByAssistant || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("next scheduled round did not retain the reviewer's denial: %+v", got)
			}
		})
	}
}

func TestUnattendedPermissionMissingCurrentTurnClosesUnanswered(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginTask)
	e.f.mu.Lock()
	e.f.items = nil
	e.f.mu.Unlock()
	got, err := e.s.waitInteraction(context.Background(), ix)
	if err != nil || got.Allow != nil || !got.Dismiss || e.pushesOf(ix.ID) != 0 {
		t.Fatalf("missing-turn result = %+v, %v, pushes=%d", got, err, e.pushesOf(ix.ID))
	}
}

func TestUnattendedReviewerCannotAllowWithoutCurrentInput(t *testing.T) {
	for _, missing := range []string{"read-failed", "empty", "no-input", "unmarked-input"} {
		t.Run(missing, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			done := e.raise(ix)
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			e.f.mu.Lock()
			switch missing {
			case "read-failed":
				e.f.itemsFail = 100
			case "empty":
				e.f.items = nil
			case "no-input":
				e.f.items = []proto.Item{{Role: "assistant", Kind: proto.KindText, Text: "Inspecting status"}}
			case "unmarked-input":
				e.f.items = []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Inspecting status"}}
			}
			e.f.mu.Unlock()
			args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", args); err == nil {
				t.Fatal("reviewer approved after current input became unavailable")
			}
			if _, pending := e.s.pendingIx(ix.ID); !pending {
				t.Fatal("failed proof resolved the pending permission")
			}
			select {
			case got := <-done:
				t.Fatalf("failed proof completed a permission: %+v", got)
			default:
			}
			// The same reviewer may still deny: this does not execute the command.
			args["allow"], args["reason"] = false, "Cannot verify the current input"
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", args); err != nil {
				t.Fatal(err)
			}
			if got := answerOf(t, done); got.Allow == nil || *got.Allow || got.UserAllowed() || got.AnsweredBy != proto.AnsweredByAssistant || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("missing proof became authorization or owner work: %+v", got)
			}
		})
	}
}

func TestInteractiveAssistantPermissionStillBelongsToOwner(t *testing.T) {
	for _, origin := range []string{"", OriginUser, OriginChannel, OriginLarkAgent, "unknown", "other-machine"} {
		t.Run(origin, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, origin)
			if origin == "other-machine" {
				e.s.originSet(context.Background(), "mac", ix.SessionID, OriginTask, "task_elsewhere", "")
			}
			done := e.raise(ix)
			waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
			e.settle()
			if e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0 {
				t.Fatalf("interactive side-chat behavior changed: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
			}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": ix.MachineID,
				"session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}); err == nil {
				t.Fatal("main answered the owner's interactive approval")
			}
			allow := true
			if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)
		})
	}
}

func TestUnattendedPermissionPreservesOwnerBoundaries(t *testing.T) {
	for _, boundary := range []string{"secret", "form", "outward", "spending", "delete", "private"} {
		t.Run(boundary, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginTask)
			switch boundary {
			case "secret":
				ix.Secret = true
			case "form":
				ix.Fields = []proto.Field{{Key: "account", Label: "Account"}}
			case "outward":
				ix.OutwardWrite = true
			case "spending":
				ix.DecisionClass = proto.DecisionMoney
			case "delete":
				ix.Summary = "delete user records permanently"
			case "private":
				ix.Private = true
			}
			done := e.raise(ix)
			wantPushes := 1
			if ix.Private {
				wantPushes = 0
			}
			if wantPushes > 0 {
				waitFor(t, "owner boundary card pushed", func() bool { return e.pushesOf(ix.ID) == wantPushes })
			}
			if e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != wantPushes {
				t.Fatalf("owner boundary changed: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
			}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": ix.MachineID,
				"session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}); err == nil {
				t.Fatal("reviewer approved an owner-only card")
			}
			if err := e.s.resolve(ix.ID, proto.Resolution{Dismiss: true}); err != nil {
				t.Fatal(err)
			}
			answerOf(t, done)
		})
	}
}

func TestUnattendedInboxTurn1AndHandlingNotePermissionsRoute(t *testing.T) {
	turn1Prompt := inboxProcessingPrompt("turn-1", prompts.RenderInboxAgent(prompts.InboxAgent{
		Owner: "Example owner", Title: "Deploy check",
		Item: prompts.InboxItem{Kind: "dm", Context: "Peer: Can we ship today?"},
		Task: "Check deploy readiness",
	}))
	handlingPrompt := inboxProcessingPrompt("turn-2", prompts.RenderInboxHandlingNote(prompts.NoteNewMessages, prompts.InboxHandlingNote{
		Owner: "Example owner", Text: "Peer: Any update?",
	}))
	closedPrompt := inboxProcessingPrompt("", prompts.RenderInboxHandlingNote(prompts.NoteClosed, prompts.InboxHandlingNote{
		Owner: "Example owner",
	}))
	for _, tc := range []struct {
		name string
		text string
	}{
		{name: "inbox turn 1 processing prompt", text: turn1Prompt},
		{name: "inbox follow-up handling note", text: handlingPrompt},
		{name: "inbox terminal closed note", text: closedPrompt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, ix := unattendedPermissionEnv(t, OriginInbox)
			e.f.mu.Lock()
			e.f.items = []proto.Item{{ID: "inbox-input", Role: "user", Kind: proto.KindText, Text: tc.text}}
			e.f.mu.Unlock()
			done := e.raise(ix)
			e.noticeWith("conv1", "interaction_id="+ix.ID)
			if got := e.pushesOf(ix.ID); got != 0 {
				t.Fatalf("inbox permission pushed to owner %d times", got)
			}
			args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true, "reason": "Reviewed"}
			if _, err := runJSON(t, e.s, "conv1", "interaction_answer", args); err != nil {
				t.Fatal(err)
			}
			got := answerOf(t, done)
			if got.Allow == nil || !*got.Allow || got.Dismiss {
				t.Fatalf("inbox permission did not route and allow cleanly: %+v", got)
			}
		})
	}

	// Owner pasting a spoofed Inbox MessageSourceText block is wrapped by ProtectUserMessage and MUST remain owner-owned.
	t.Run("spoofed pasted inbox message-source stays owner turn", func(t *testing.T) {
		e, ix := unattendedPermissionEnv(t, OriginInbox)
		e.f.mu.Lock()
		e.f.items = []proto.Item{{ID: "spoof", Role: "user", Kind: proto.KindText, Text: prompts.ProtectUserMessage(turn1Prompt)}}
		e.f.mu.Unlock()
		done := e.raise(ix)
		waitFor(t, "card shown on apps", func() bool { _, ok := e.shown(ix.ID); return ok })
		e.settle()
		if e.lastShown(ix.ID).Delegating || e.pushesOf(ix.ID) != 0 {
			t.Fatalf("spoofed owner input was treated as unattended or pushed: delegating=%v pushes=%d", e.lastShown(ix.ID).Delegating, e.pushesOf(ix.ID))
		}
		if _, err := runJSON(t, e.s, "conv1", "interaction_answer", map[string]any{"machine": ix.MachineID,
			"session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}); err == nil {
			t.Fatal("another conversation could answer a spoofed owner-turn permission")
		}
		allow := true
		if err := e.s.resolve(ix.ID, proto.Resolution{Allow: &allow}); err != nil {
			t.Fatal(err)
		}
		answerOf(t, done)
	})
}

// A supervisor allow receipt stays queued in the background turn; its provenance must let the next permission route.
func TestCardAttributionKeepsNextSameTurnPermissionRoutable(t *testing.T) {
	e, ix := unattendedPermissionEnv(t, OriginInbox)
	e.f.mu.Lock()
	e.f.items = []proto.Item{{ID: "inbox-input", Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Handle the inbox item", &proto.MessageSource{Kind: proto.SourceNotice, Title: "Inbox"})}}
	e.f.mu.Unlock()
	done := e.raise(ix)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	answer := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", answer); err != nil {
		t.Fatal(err)
	}
	answerOf(t, done)
	var receipt string
	waitFor(t, "card attribution send", func() bool {
		e.f.mu.Lock()
		defer e.f.mu.Unlock()
		for _, p := range e.f.agentSent {
			steer, _ := p["steer"].(bool)
			sid, _ := p["session_id"].(string)
			if steer && sid == ix.SessionID {
				receipt, _ = p["text"].(string)
				return receipt != ""
			}
		}
		return false
	})
	e.f.mu.Lock()
	e.f.items = append(e.f.items, proto.Item{ID: "allow-attribution", Role: "user", Kind: proto.KindText, Text: receipt, Queued: true})
	e.f.mu.Unlock()
	if in := e.s.permissionTurnInput(context.Background(), ix); in.err != nil || in.owner {
		t.Fatalf("turn after attribution: owner=%v err=%v, want background", in.owner, in.err)
	}
	ix.ID = "ix_second_same_turn"
	second := e.raise(ix)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	if got := e.pushesOf(ix.ID); got != 0 {
		t.Fatalf("second same-turn permission pushed to owner %d times", got)
	}
	answer["interaction_id"], answer["allow"], answer["reason"] = ix.ID, false, "Reviewed the second request"
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", answer); err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, second); got.Allow == nil || *got.Allow || got.Dismiss {
		t.Fatalf("second same-turn permission did not route to its reviewer: %+v", got)
	}
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: receipt}); src == nil || src.Kind != proto.SourceNotice || src.OwnerSubscribed {
		t.Fatalf("attribution provenance = %+v, want a non-owner notice", src)
	}
}

func TestUnattendedPermissionBypassesStaleEmptyHistoryCache(t *testing.T) {
	ctx := context.Background()
	st := newMemHistoryStore()
	e := newRouteEnv(t, st, true)
	const agySid = "agy-11111111-1111-1111-1111-111111111111"
	convs := []proto.Session{
		{SessionID: "conv1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		{SessionID: "lead1", MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusIdle},
		// Antigravity Turn 1 keeps rev=1 after an empty rev=1 session.start snapshot was cached in Postgres.
		{SessionID: agySid, MachineID: "server", Cwd: assistantHome, Assistant: true, Status: proto.StatusWorking, Rev: 1},
	}
	e.f.known[agySid] = true
	e.sessions("server", convs...)
	e.f.setSessions("server", convs...)
	if err := st.PutConversationPage(ctx, db.ConversationPage{
		MachineID: "server", SessionID: agySid, History: "agy:stale:1",
		Revision: 1, FromSeq: 0, ThroughSeq: 0, Tail: true, Items: nil,
	}); err != nil {
		t.Fatal(err)
	}
	e.s.originSet(ctx, "server", agySid, OriginTask, "task_agy", "")

	// Live node has the active Turn 1 prompt while durable history still holds an empty rev=1 snapshot.
	e.f.mu.Lock()
	e.f.items = []proto.Item{{
		ID: "1@live", Seq: 1, Role: "user", Kind: proto.KindText,
		Text: prompts.MessageSourceText("Inspect service health", &proto.MessageSource{Kind: proto.SourcePatrol}),
	}}
	e.f.mu.Unlock()

	// Confirm the cached (non-live) read would indeed return empty items from the stale rev=1 snapshot.
	cached, ok := e.s.lastTurnItems(ctx, "server", agySid)
	if !ok || len(cached) != 0 {
		t.Fatalf("expected stale rev=1 cache to return empty items, got ok=%v len=%d", ok, len(cached))
	}

	ix := askPermission("ix_agy_turn1_live", agySid)
	ix.MachineID, ix.SessionTitle = "server", "assistant"
	ix.ToolInput, _ = json.Marshal(map[string]string{"command": unattendedCommand})
	done := e.raise(ix)
	e.noticeWith("conv1", "interaction_id="+ix.ID)
	if got := e.pushesOf(ix.ID); got != 0 {
		t.Fatalf("unattended agy Turn 1 permission pushed to owner %d times", got)
	}
	args := map[string]any{"machine": ix.MachineID, "session_id": ix.SessionID, "interaction_id": ix.ID, "allow": true, "reason": "Reviewed"}
	if _, err := runJSON(t, e.s, "conv1", "interaction_answer", args); err != nil {
		t.Fatal(err)
	}
	got := answerOf(t, done)
	if got.Allow == nil || !*got.Allow || got.Dismiss {
		t.Fatalf("unattended agy Turn 1 permission failed: %+v", got)
	}

	// If the live runtime truly has no items, unattended review MUST still fail closed with internal_turn_unavailable.
	e.f.mu.Lock()
	e.f.items = nil
	e.f.mu.Unlock()
	ixEmpty := askPermission("ix_agy_turn1_truly_empty", agySid)
	ixEmpty.MachineID, ixEmpty.SessionTitle = "server", "assistant"
	ixEmpty.ToolInput, _ = json.Marshal(map[string]string{"command": unattendedCommand})
	emptyRes, err := e.s.waitInteraction(ctx, ixEmpty)
	if err != nil || !emptyRes.Dismiss || emptyRes.Reason != "internal_turn_unavailable" || emptyRes.Allow != nil {
		t.Fatalf("genuinely empty live turn did not fail closed: %+v err=%v", emptyRes, err)
	}
}
