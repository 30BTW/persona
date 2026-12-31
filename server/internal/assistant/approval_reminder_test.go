//go:build !assistant_shard || assistant_approvals_asks

package assistant

import (
	"context"
	"encoding/json"
	"testing"
	"testing/synctest"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// reminded raises ix on the chat s1 of the computer mac, which rings once, has during happen, and counts the alerts after every delay.
func reminded(t *testing.T, ix proto.Interaction, want int, during func(ft *fleetTest)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		ft := newFleetTestNoStore(t)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ix.MachineID, ix.SessionID, ix.ExpiresAt = "mac", "s1", time.Now().Add(max(time.Duration(ix.SeenTTLSeconds)*time.Second, 10*time.Minute)).UTC()
		ix.SeenTTLSeconds = 0
		done := make(chan proto.Resolution, 1)
		go func() { r, _ := ft.s.waitInteraction(ctx, ix); done <- r }()
		synctest.Wait()
		if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 1 {
			t.Fatalf("initial pushes = %d, want 1", len(got))
		}
		during(ft)
		elapse(pendingReminderDelay + time.Second)
		if got := ft.pushesOf(assistantwire.NotifyInput, 2, 0); len(got) != want {
			t.Fatalf("pushes after reminder delay = %d, want %d: %+v", len(got), want, got)
		}
		// Advance past another delay window to verify at most one reminder fires.
		elapse(pendingReminderDelay + time.Minute)
		if again := ft.pushesOf(assistantwire.NotifyInput, 3, 0); len(again) != want {
			t.Fatalf("pushes after extra wait = %d, want %d", len(again), want)
		}
		cancel()
		<-done
	})
}

// blockedChats blocks one bot's chats, whatever the folder rules say.
type blockedChats struct{ AgentDirs }

func (blockedChats) BlockedBotChat(machine, session, _ string) (proto.BotRef, bool) {
	return proto.BotRef{ID: "b1", Name: "Helper"}, machine == "mac" && session == "s1"
}

func TestPendingApprovalReminderPush(t *testing.T) {
	const long = 2 * 60 * 60 // seconds the card is up; 0: ten minutes, less than the delay
	command := proto.Interaction{ID: "ix_remind", Kind: proto.IxPermission, OutwardWrite: true, ToolName: "Bash", SeenTTLSeconds: long}
	question := proto.Interaction{ID: "ix_remind", Kind: proto.IxQuestion, ToolName: "ask_user", ToolInput: json.RawMessage(`{"why_owner":"priority"}`), SeenTTLSeconds: long}
	t.Run("unanswered permission card reminds once", func(t *testing.T) { reminded(t, command, 2, func(*fleetTest) {}) })
	t.Run("resolved card before delay sends no reminder", func(t *testing.T) {
		reminded(t, command, 1, func(ft *fleetTest) {
			allow := true
			if err := ft.s.resolve("ix_remind", proto.Resolution{Allow: &allow}); err != nil {
				t.Fatalf("resolve: %v", err)
			}
		})
	})
	t.Run("short-lived card expiring before delay does not remind", func(t *testing.T) {
		short := command
		short.SeenTTLSeconds = 0
		reminded(t, short, 1, func(*fleetTest) {})
	})
	t.Run("muted session suppresses reminder", func(t *testing.T) {
		reminded(t, question, 1, func(ft *fleetTest) { ft.s.setMutes(assistantwire.Mutes{Sessions: []string{"mac/s1"}}) })
	})
	t.Run("a bot whose folder was blocked meanwhile has no reminder", func(t *testing.T) {
		reminded(t, question, 1, func(ft *fleetTest) {
			ft.s.agentDirs = blockedChats{ft.s.agentDirs}
			ft.s.refreshPendingCards()
			card, _ := ft.s.pendingIx("ix_remind")
			if told := ft.s.pendingInteractions(); len(told) != 1 || !told[0].Bot.Blocked || told[0].ToolInput != nil || card.ToolInput == nil {
				t.Errorf("told %+v of %+v", told, card)
			}
		})
	})

	t.Run("prepared card entering keepWaiting arms reminder on extended deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ft := newFleetTestNoStore(t)
			preparedTestConversation(ft)

			// Initial expiry (10m) is shorter than pendingReminderDelay (30m), so only keepWaiting's 24h deadline arms the reminder.
			done := startShortPrepared(t, ft, "ix_remind_waiting", 10*time.Minute, func(context.Context, proto.Resolution) (string, error) {
				return "applied", nil
			})
			if got := ft.pushesOf(assistantwire.NotifyInput, 1, 0); len(got) != 1 {
				t.Fatalf("initial pushes = %d, want 1", len(got))
			}
			elapse(10*time.Minute + time.Second)
			res := awaitPreparedTest(t, done)
			if res.err != nil || !res.out.Clarifying || res.out.Text != approvalops.WaitingText {
				t.Fatalf("waitPreparedCard = (%+v, %v), want clarifying waiting result", res.out, res.err)
			}
			elapse(pendingReminderDelay + time.Second)
			if got := ft.pushesOf(assistantwire.NotifyInput, 2, 0); len(got) != 2 {
				t.Fatalf("pushes after keepWaiting = %d, want 2 (initial + 1 reminder): %+v", len(got), got)
			}
			allow := false
			if err := ft.s.resolve("ix_remind_waiting", proto.Resolution{Allow: &allow}); err != nil {
				t.Fatalf("resolve: %v", err)
			}
			synctest.Wait()
		})
	})
}
