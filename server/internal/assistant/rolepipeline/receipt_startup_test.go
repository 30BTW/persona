package rolepipeline

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestReceiptStartupWindow(t *testing.T) {
	bound := time.Now().UTC().Add(time.Hour)
	for _, state := range []string{proto.StateIdle, proto.StateUnread, proto.StateOffline} {
		t.Run(state, func(t *testing.T) {
			p := testPipeline(t, 2)
			BindStageSession(p, assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "s1"}, bound)
			node := &reminderNode{selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p), known: true, sessions: idleSession()}, reply: proto.SessionSendReceipt{OK: true}}
			node.sessions[0].State = state
			for _, elapsed := range []time.Duration{59 * time.Second, 77 * time.Second, 2*time.Minute - time.Nanosecond} {
				node.restart(t)
				at := bound.Add(elapsed)
				cur := node.poll(t, at)
				sum := SummaryWithFacts(cur, node.sessions, at, TaskFacts{})
				if cur.ReceiptNudge != nil || len(node.keys) != 0 || sum.EffectiveState != assistantwire.RolePipelineEffectiveStateRunning {
					t.Fatalf("after %v: state=%s calls=%d reminder=%+v", elapsed, sum.EffectiveState, len(node.keys), cur.ReceiptNudge)
				}
			}
			// A real stop still gets two reminders and a final check.
			now := bound.Add(2 * time.Minute)
			for i := 1; i <= 2; i++ {
				cur := node.poll(t, now)
				n := cur.ReceiptNudge
				if cur.State != assistantwire.RolePipelineRunning || n == nil || n.Escalated || n.Count != i || node.writes != i || n.SentAt.IsZero() {
					t.Fatalf("reminder %d: state=%s writes=%d reminder=%+v", i, cur.State, node.writes, n)
				}
				now = now.Add(ReceiptNudgeDelay)
			}
			if cur := node.poll(t, now); cur.State != assistantwire.RolePipelineNeedsUser || !cur.ReceiptNudge.Escalated || len(node.keys) != 2 {
				t.Fatalf("final check: state=%s keys=%v", cur.State, node.keys)
			}
		})
	}
}

func TestReceiptStartupKeepsErrorsVisible(t *testing.T) {
	now := time.Now().UTC()
	p := testPipeline(t, 2)
	BindStageSession(p, assistantwire.RolePipelineStageSession{MachineID: "box", SessionID: "s1"}, now)
	s := idleSession()
	s[0].TurnError = "connection lost"
	if got := ObserveSessions(p, s, now); got != assistantwire.RolePipelineEffectiveStateInterrupted {
		t.Fatalf("error during startup: %s", got)
	}
	reset := now.Add(time.Hour)
	s[0].TurnErrorKind, s[0].TurnErrorResetsAt = proto.TurnErrorUsageLimit, &reset
	if got := ObserveSessions(p, s, now); got != assistantwire.RolePipelineEffectiveStateUsageLimit {
		t.Fatalf("limit during startup: %s", got)
	}
}

func TestReceiptRejectionRechecksBeforeAnotherReminder(t *testing.T) {
	now := time.Now().UTC().Add(time.Hour)
	p := stoppedStagePipeline(t, now.Add(-time.Hour))
	node := &reminderNode{selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p), known: true, sessions: idleSession()}, reply: proto.SessionSendReceipt{Delivered: "none"}}
	first := node.poll(t, now)
	n := first.ReceiptNudge
	if first.State != assistantwire.RolePipelineRunning || n == nil || n.Count != 1 || n.Escalated || n.Delivery != proto.SessionDeliveryRejected || !n.SentAt.IsZero() || !n.NextAt.Equal(now.Add(ReceiptNudgeDelay)) {
		t.Fatalf("first rejection: state=%s reminder=%+v", first.State, n)
	}
	node.restart(t)
	node.poll(t, n.NextAt.Add(-time.Nanosecond))
	node.sessions[0].State = proto.StateWorking
	if live := node.poll(t, n.NextAt); len(node.keys) != 1 || live.State != assistantwire.RolePipelineRunning || live.ReceiptNudge.Escalated {
		t.Fatalf("resumed stage: calls=%v state=%s", node.keys, live.State)
	}
	node.sessions = idleSession()
	second := node.poll(t, n.NextAt.Add(time.Minute))
	if len(node.keys) != 2 || node.keys[0] == node.keys[1] || second.ReceiptNudge.Count != 2 || second.ReceiptNudge.Escalated || node.writes != 0 {
		t.Fatalf("second rejection: calls=%v reminder=%+v", node.keys, second.ReceiptNudge)
	}
	node.restart(t)
	final := node.poll(t, second.ReceiptNudge.NextAt)
	if len(node.keys) != 2 || final.State != assistantwire.RolePipelineNeedsUser || !final.ReceiptNudge.Escalated {
		t.Fatalf("after budget: calls=%v state=%s", node.keys, final.State)
	}
}

func TestReceiptEscalationUsesRecordedCount(t *testing.T) {
	p := stoppedStagePipeline(t, time.Now())
	p.State = assistantwire.RolePipelineNeedsUser
	p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: p.Current, Round: 1, Count: 1, Max: 2, Escalated: true}
	for _, state := range []assistantwire.RolePipelineEffectiveState{assistantwire.RolePipelineEffectiveStateReceiptMissing, assistantwire.RolePipelineEffectiveStateBlocked} {
		for lang, want := range map[string]string{"en": "1 reminder attempt,", "zh-Hans": "尝试提醒 1 次", "ja": "1 回"} {
			got := humanReason(p, TaskFacts{Lang: lang}, state)
			if !strings.Contains(got, want) || strings.ContainsAny(got, "2{}") {
				t.Errorf("%s %s: %q", state, lang, got)
			}
		}
	}
	p.ReceiptNudge.Count = 2
	if got := humanReason(p, TaskFacts{Lang: "en"}, assistantwire.RolePipelineEffectiveStateBlocked); !strings.Contains(got, "2 reminder attempts,") {
		t.Fatalf("second attempt: %q", got)
	}
}
