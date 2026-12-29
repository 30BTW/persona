package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type AGYDecisionFixture struct {
	OnNode             func(string, func(string, json.RawMessage) (any, error))
	OnWake             func(func(string, json.RawMessage) (any, error))
	List               func(...proto.Session)
	Answer             func() (int, string)
	Receipt            func() *agentdelivery.DecisionAnswerReceipt
	Blocked            func() bool
	Restart            func()
	Fault              *WakeFault
	SupervisorAnswer   func(*testing.T)
	SetLink            func(*testing.T, string, bool)
	LinkState          func(string) (time.Time, bool)
	RollbackLink       func(string, time.Time)
	ServeHTTP          http.HandlerFunc
	TodoID             string
	OtherTask          func(*testing.T) string
	SetTaskLink        func(*testing.T, string, string, bool)
	ClaimTaskLink      func(*testing.T, string, string)
	StaleRelinkAttempt func(*testing.T, string, proto.Session, func()) error
	SupervisorMessages func() []string
	Retry              func() error
	Sweep              func()
}

func CheckAGYDecisionIdentity(t *testing.T, setup func(*testing.T, string) AGYDecisionFixture) {
	t.Helper()
	const machine, pane = "box", "agy-w1-p1"
	const entityA = "agy-188d8b74-0e65-4660-8392-be7c5d414db4"
	const entityB = "agy-a2b3ecc0-39e7-4b55-99f4-63505a7b4cd5"
	row := func(primary, alias string) proto.Session {
		s := proto.Session{MachineID: machine, Agent: "agy", Cwd: "/code/example", SessionID: primary,
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now()}
		if alias != "" {
			s.SetAliases([]string{alias})
		}
		return s
	}
	check := func(t *testing.T, h AGYDecisionFixture, code int, blocked bool) {
		t.Helper()
		if status, body := h.Answer(); status != code || h.Blocked() != blocked {
			t.Fatalf("answer status %d (need %d) blocked=%v (need %v): %s", status, code, h.Blocked(), blocked, body)
		}
		if receipt := h.Receipt(); receipt == nil || receipt.ProbeSession != pane || string(receipt.Resume.Entity) != entityA {
			t.Fatalf("original address or conversation changed: %+v", receipt)
		}
	}
	t.Run("wake-after-primary-alias-flip", func(t *testing.T) {
		h := setup(t, pane)
		stopped := row(entityA, pane)
		stopped.Status, stopped.State = proto.StatusOffline, ""
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
		live := row(pane, entityA)
		live.Status, live.State = proto.StatusWorking, proto.StateWorking
		h.List(stopped)
		wire := InstallWakeNode(t, machine, live, false, "wake", nil, h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
		check(t, h, http.StatusAccepted, true)
		if !h.Fault.Cut.Load() || wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 0 {
			t.Fatalf("before restart: wake RPCs=%d launches=%d sends=%d", wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
		}
		h.Restart()
		check(t, h, http.StatusAccepted, true)
		wire.Seen.Store(true)
		check(t, h, http.StatusOK, false)
		if wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 || wire.Echoes.Load() != 1 {
			t.Fatalf("primary flip: wake RPCs=%d launches=%d sends=%d probes=%d", wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load(), wire.Echoes.Load())
		}
	})
	for _, primary := range []struct {
		name    string
		session proto.Session
	}{{"pane", row(pane, entityA)}, {"native", row(entityA, pane)}} {
		t.Run("direct-answer-pane-rebound/"+primary.name, func(t *testing.T) {
			h := setup(t, pane)
			h.List(primary.session)
			var sends, probes atomic.Int32
			var key atomic.Pointer[string]
			for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
				h.OnNode(method, func(computer string, raw json.RawMessage) (any, error) {
					var p proto.SessionEchoParams
					attempt := sends.Add(1)
					if err := json.Unmarshal(raw, &p); err != nil || computer != machine || string(p.SessionID) != entityA ||
						p.ClientMsgID == "" || attempt != 1 {
						t.Errorf("direct answer targeted another entity or was resent: %s %s", computer, raw)
					}
					id := string(p.ClientMsgID)
					key.Store(&id)
					return proto.SessionSendReceipt{OK: true, Queued: true}, nil
				})
			}
			h.OnNode(proto.MethodSessionEchoStatus, func(computer string, raw json.RawMessage) (any, error) {
				var p proto.SessionEchoParams
				want := key.Load()
				if err := json.Unmarshal(raw, &p); err != nil || computer != machine || string(p.SessionID) != entityA ||
					want == nil || string(p.ClientMsgID) != *want {
					t.Errorf("direct answer queried another recipient or key: %s %s", computer, raw)
				}
				probes.Add(1)
				return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
			})
			check(t, h, http.StatusAccepted, true)
			h.List(row(pane, entityB), row(entityA, ""))
			h.Restart()
			check(t, h, http.StatusAccepted, true)
			if h.Receipt().Delivery != "pending" || probes.Load() != 0 || sends.Load() != 1 {
				t.Fatalf("rebound pane: probes=%d total sends=%d", probes.Load(), sends.Load())
			}
			original := row(entityA, pane)
			original.Status, original.State = proto.StatusWorking, proto.StateWorking
			h.List(original)
			check(t, h, http.StatusOK, false)
			if probes.Load() != 1 || sends.Load() != 1 {
				t.Fatalf("original entity: probes=%d total sends=%d", probes.Load(), sends.Load())
			}
		})
	}
	t.Run("supervisor-answer-awaits-original-pane-binding", func(t *testing.T) {
		h := setup(t, pane)
		// The chosen pane reports A but a second row also claims its address.
		h.List(row(pane, entityA), row(entityB, pane))
		var sends, wakes, probes atomic.Int32
		var expectedKey atomic.Pointer[string]
		for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
			h.OnNode(method, func(computer string, raw json.RawMessage) (any, error) {
				var msg proto.SessionEchoParams
				if attempt := sends.Add(1); json.Unmarshal(raw, &msg) != nil || computer != machine || string(msg.SessionID) != entityA ||
					expectedKey.Load() == nil || string(msg.ClientMsgID) != *expectedKey.Load() || attempt != 1 {
					t.Errorf("changed original binding or delivery count: %s %s (attempt %d)", computer, raw, attempt)
				}
				return proto.SessionSendReceipt{OK: true}, nil
			})
		}
		h.OnWake(func(string, json.RawMessage) (any, error) {
			wakes.Add(1)
			return nil, errors.New("unexpected wake for live task")
		})
		h.OnNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			probes.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})
		h.SupervisorAnswer(t)
		r := h.Receipt()
		if r == nil || r.Observed == nil || r.Observed.ID == "" || r.Observed.AskID == "" ||
			r.DecisionAskedAt.IsZero() || r.DecisionBlock == "" || r.ProbeMachine != machine ||
			r.ProbeSession != pane || r.ProbeID == "" || !r.BindingPending || r.ProbeLinkedAt.IsZero() || string(r.Resume.Entity) != entityA ||
			r.ProbePhase != proto.SessionDeliveryPrepared || r.RelayText == "" || r.Delivery != agentdelivery.Verifying ||
			!h.Blocked() || sends.Load()+wakes.Load()+probes.Load() != 0 {
			t.Fatalf("unresolved answer was not persisted safely: %+v", r)
		}
		original := *r
		h.Restart()
		other := row("agy-w1-p2", entityB)
		h.List(other) // only the other, newly linked seat is visible
		h.SetLink(t, other.SessionID, true)
		if err := h.Retry(); err != nil {
			t.Fatal(err)
		}
		if got := h.Receipt(); !got.SameAttempt(&original) || !h.Blocked() || sends.Load()+wakes.Load()+probes.Load() != 0 {
			t.Fatalf("restarted answer changed target, round or blocker: %+v", got)
		}
		expectedKey.Store(&original.ProbeID)
		native := row(entityA, pane)
		native.Status, native.State = proto.StatusWorking, proto.StateWorking
		h.List(native, other)
		if err := h.Retry(); err != nil {
			t.Fatal(err)
		}
		if got := h.Receipt(); got == nil || got.BindingPending || got.Delivery != "sent" || got.ProbeID != original.ProbeID ||
			got.ProbeSession != pane || string(got.Resume.Entity) != entityA || h.Blocked() || sends.Load() != 1 || wakes.Load()+probes.Load() != 0 {
			t.Fatalf("the original pane did not settle once: %+v", got)
		}
	})
	for _, scenario := range []string{"released-exact-address", "shared-active-row", "ambiguous-unlisted-address", "relinked-unbound-pane", "relinked-pane-with-candidate"} {
		t.Run(scenario, func(t *testing.T) {
			h := setup(t, pane)
			zero := noAGYEffects(t, h)
			want := pane
			switch scenario {
			case "released-exact-address":
				h.SetLink(t, entityA, true)
				h.SetLink(t, entityA, false)
				companion := row(entityA, pane)
				companion.SetAliases([]string{pane, entityB})
				h.List(companion)
			case "shared-active-row":
				want = "agy-w1-p2"
				h.SetLink(t, want, true)
				ambiguous := row(entityA, pane)
				ambiguous.SetAliases([]string{pane, want, entityB})
				h.List(ambiguous)
			case "ambiguous-unlisted-address":
				h.List(row(entityA, pane), row(entityB, pane))
			case "relinked-unbound-pane":
				h.List(row(pane, ""))
			case "relinked-pane-with-candidate":
				h.List(row(pane, entityA), row(entityB, pane))
			}
			h.SupervisorAnswer(t)
			original := h.Receipt()
			if original == nil || original.ProbeSession != want || original.ProbeMachine != machine ||
				original.ProbeID == "" || original.ProbeLinkedAt.IsZero() || original.DecisionAskedAt.IsZero() ||
				original.DecisionBlock == "" || original.Observed == nil || !original.BindingPending || !h.Blocked() {
				t.Fatalf("selected original membership was not retained: %+v", original)
			}
			h.Restart()
			if scenario == "relinked-unbound-pane" {
				h.List(row(pane, entityB)) // A unique name alone is no proof, even before membership changes.
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
			}
			if strings.HasPrefix(scenario, "relinked-") {
				h.SetLink(t, pane, false)
				h.SetLink(t, pane, true)
				h.Restart()
			}
			if scenario == "relinked-pane-with-candidate" {
				h.List(row(entityA, pane)) // Even matching evidence cannot revive a released link generation.
			}
			if err := h.Retry(); err != nil {
				t.Fatal(err)
			}
			wantReceipt := *original
			if strings.HasPrefix(scenario, "relinked-") {
				wantReceipt.OwnershipBlocked = true
			}
			if got := h.Receipt(); !got.SameAttempt(&wantReceipt) || !h.Blocked() || zero.Load() != 0 {
				t.Fatalf("restart changed or used the original link: %+v, node effects=%d", got, zero.Load())
			}
			if strings.HasPrefix(scenario, "relinked-") {
				if msgs := h.SupervisorMessages(); len(msgs) != 0 {
					t.Fatalf("relinked AGY scenario must not hand back to supervisor: %v", msgs)
				}
			}
		})
	}
	for _, check := range []struct{ name, entity string }{{"unbound", ""}, {"original-candidate", entityA}} {
		t.Run("stopped-pane-local-refusal-hands-back/"+check.name, func(t *testing.T) {
			h := setup(t, pane)
			effects := noAGYEffects(t, h)
			stopped := row(pane, "")
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			if check.entity != "" {
				stopped.SetAliases([]string{entityA})
				ambiguous := row(entityB, pane)
				ambiguous.Status, ambiguous.State, ambiguous.Capabilities = stopped.Status, stopped.State, stopped.Capabilities
				h.List(stopped, ambiguous)
			} else {
				h.List(stopped)
			}
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("unbound wake: HTTP %d %s", code, body)
			}
			original := h.Receipt()
			if original == nil || !original.BindingPending || string(original.Resume.Entity) != check.entity || !original.Resume.Required ||
				original.ProbeLinkedAt.IsZero() || original.ProbeID == "" || effects.Load() != 0 {
				t.Fatalf("unbound recall did not reserve the original ask: %+v", original)
			}
			h.Restart()
			refused := row(entityA, pane)
			refused.Status, refused.State = proto.StatusOffline, ""
			refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
			h.List(refused)
			for range 2 {
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
			}
			r := h.Receipt()
			if r == nil || r.Delivery != "none" || r.ProbeID != original.ProbeID || r.ProbeSession != pane ||
				string(r.Resume.Entity) != check.entity || !r.ProbeLinkedAt.Equal(original.ProbeLinkedAt) || r.BindingPending || effects.Load() != 0 {
				t.Fatalf("local refusal did not settle the original answer without waking it: %+v, node effects=%d", r, effects.Load())
			}
			for range 2 {
				messages := h.SupervisorMessages()
				if len(messages) != 1 || !strings.Contains(messages[0], r.Answer) {
					t.Fatalf("supervisor didn't receive the original decision exactly once: %v", messages)
				}
			}
		})
	}
	t.Run("released-agy-controlled-relink/wake", func(t *testing.T) {
		h := setup(t, pane)
		oldAt, active := h.LinkState(pane)
		if !active || oldAt.IsZero() {
			t.Fatalf("expected initial active link, got active=%v at=%v", active, oldAt)
		}
		h.SetLink(t, pane, false)
		stopped := row(entityA, pane)
		stopped.Status, stopped.State = proto.StatusOffline, ""
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
		live := row(pane, entityA)
		live.Status, live.State = proto.StatusWorking, proto.StateWorking
		h.List(stopped)
		wire := InstallWakeNode(t, machine, live, false, "wake", nil, h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
		check(t, h, http.StatusAccepted, true)
		newAt, active := h.LinkState(pane)
		if !active || newAt.IsZero() || newAt.Truncate(time.Microsecond).Equal(oldAt.Truncate(time.Microsecond)) {
			t.Fatalf("controlled relink did not commit a new active generation: old=%v new=%v active=%v", oldAt, newAt, active)
		}
		if r := h.Receipt(); !r.ProbeLinkedAt.Equal(newAt.Truncate(time.Microsecond)) || r.BindingPending {
			t.Fatalf("controlled relink persisted stale generation: receipt=%+v newAt=%v", r, newAt)
		}
		if !h.Fault.Cut.Load() || wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 0 {
			t.Fatalf("before restart: wake RPCs=%d launches=%d sends=%d", wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
		}
		h.Restart()
		check(t, h, http.StatusAccepted, true)
		wire.Seen.Store(true)
		check(t, h, http.StatusOK, false)
		if wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 || wire.Echoes.Load() != 1 {
			t.Fatalf("controlled relink wake did not deliver once: wake RPCs=%d launches=%d sends=%d probes=%d", wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load(), wire.Echoes.Load())
		}
	})
	t.Run("released-agy-controlled-relink/refusal-handback", func(t *testing.T) {
		h := setup(t, pane)
		oldAt, _ := h.LinkState(pane)
		h.SetLink(t, pane, false)
		effects := noAGYEffects(t, h)
		refused := row(entityA, pane)
		refused.Status, refused.State = proto.StatusOffline, ""
		refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
		h.List(refused)
		if code, body := h.Answer(); code != http.StatusOK {
			t.Fatalf("controlled relink refusal status = %d: %s", code, body)
		}
		r := h.Receipt()
		if r == nil || r.Delivery != "none" || r.ProbeSession != pane || string(r.Resume.Entity) != entityA ||
			r.ProbeLinkedAt.IsZero() || r.ProbeLinkedAt.Equal(oldAt.Truncate(time.Microsecond)) || r.BindingPending || effects.Load() != 0 {
			t.Fatalf("controlled relink refusal did not hand back under new generation: %+v oldAt=%v effects=%d", r, oldAt, effects.Load())
		}
		if _, active := h.LinkState(pane); active {
			t.Fatal("controlled relink refusal did not roll back its committed generation")
		}
		for range 2 {
			messages := h.SupervisorMessages()
			if len(messages) != 1 || !strings.Contains(messages[0], r.Answer) {
				t.Fatalf("supervisor didn't receive refusal handback once: %v", messages)
			}
		}
		// Verify generation-scoped rollback never releases a newer generation.
		h.SetLink(t, pane, true)
		gen2, active := h.LinkState(pane)
		if !active || gen2.IsZero() {
			t.Fatalf("expected active relinked generation: active=%v at=%v", active, gen2)
		}
		h.RollbackLink(pane, r.ProbeLinkedAt)
		if after, stillActive := h.LinkState(pane); !stillActive || !after.Truncate(time.Microsecond).Equal(gen2.Truncate(time.Microsecond)) {
			t.Fatalf("stale generation rollback clobbered newer generation: active=%v after=%v gen2=%v", stillActive, after, gen2)
		}
		h.RollbackLink(pane, gen2)
		if _, stillActive := h.LinkState(pane); stillActive {
			t.Fatal("matching generation rollback did not release link")
		}
	})
	t.Run("unlisted-native-agy-refusal-hands-back-after-restart", func(t *testing.T) {
		h := setup(t, entityA)
		effects := noAGYEffects(t, h)
		h.List() // empty inventory on first answer
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("unlisted native answer status = %d: %s", code, body)
		}
		original := h.Receipt()
		if original == nil || !original.BindingPending || original.Resume.Required ||
			original.ProbeSession != entityA || string(original.Resume.Entity) != entityA ||
			original.ProbePhase != proto.SessionDeliveryPrepared || original.ProbeLinkedAt.IsZero() || original.ProbeID == "" ||
			effects.Load() != 0 {
			t.Fatalf("unlisted native answer did not record direct prepared intent: %+v", original)
		}
		h.Restart()
		refused := row(entityA, "")
		refused.Status, refused.State = proto.StatusOffline, ""
		refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
		h.List(refused)
		for range 2 {
			if err := h.Retry(); err != nil {
				t.Fatal(err)
			}
		}
		r := h.Receipt()
		if r == nil || r.Delivery != "none" || r.ProbeID != original.ProbeID || r.ProbeSession != entityA ||
			string(r.Resume.Entity) != entityA || !r.ProbeLinkedAt.Equal(original.ProbeLinkedAt) || r.BindingPending || effects.Load() != 0 {
			t.Fatalf("unlisted native refusal did not hand back under original key: %+v effects=%d", r, effects.Load())
		}
		for range 2 {
			messages := h.SupervisorMessages()
			if len(messages) != 1 || !strings.Contains(messages[0], r.Answer) {
				t.Fatalf("supervisor didn't receive unlisted native handback once: %v", messages)
			}
		}
	})
	t.Run("unlisted-native-agy-relinked-generation-stays-pending", func(t *testing.T) {
		h := setup(t, entityA)
		effects := noAGYEffects(t, h)
		h.List()
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("unlisted native answer status = %d: %s", code, body)
		}
		original := *h.Receipt()
		h.SetLink(t, entityA, false)
		h.SetLink(t, entityA, true)
		h.Restart()
		refused := row(entityA, "")
		refused.Status, refused.State = proto.StatusOffline, ""
		refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
		h.List(refused)
		if err := h.Retry(); err != nil {
			t.Fatal(err)
		}
		original.OwnershipBlocked = true
		if got := h.Receipt(); !got.SameAttempt(&original) || !h.Blocked() || effects.Load() != 0 {
			t.Fatalf("relinked native generation must not hand back: %+v effects=%d", got, effects.Load())
		}
		if msgs := h.SupervisorMessages(); len(msgs) != 0 {
			t.Fatalf("relinked native generation must not deliver to supervisor: %v", msgs)
		}
	})
	t.Run("unlisted-native-agy-resumable-offline-retry-resumes", func(t *testing.T) {
		h := setup(t, entityA)
		noAGYEffects(t, h)
		h.List()
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("unlisted native answer status = %d: %s", code, body)
		}
		original := h.Receipt()
		if original == nil || !original.BindingPending || original.Resume.Required ||
			original.ProbeSession != entityA || string(original.Resume.Entity) != entityA ||
			original.ProbePhase != proto.SessionDeliveryPrepared || original.ProbeID == "" {
			t.Fatalf("unlisted native answer did not record direct prepared intent: %+v", original)
		}
		h.Restart()
		stopped := row(entityA, "")
		stopped.Status, stopped.State = proto.StatusOffline, ""
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
		h.List(stopped)
		live := row(entityA, "")
		live.Status, live.State = proto.StatusWorking, proto.StateWorking
		wire := InstallWakeNode(t, machine, live, false, "wake", nil, h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
		if err := h.Retry(); err != nil {
			t.Fatalf("resumable offline retry: %v", err)
		}
		got := h.Receipt()
		if got == nil || got.ProbeID != original.ProbeID || !got.Resume.Required || !got.Resume.Submitted ||
			got.BindingPending || got.Delivery == "sent" || wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 {
			t.Fatalf("stopped resumable AGY target did not enter owner-answer resume: receipt=%+v calls=%d wakes=%d sends=%d",
				got, wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
		}
		wire.Seen.Store(true)
		if err := h.Retry(); err != nil {
			t.Fatalf("resumed delivery retry: %v", err)
		}
		got = h.Receipt()
		if got == nil || got.Delivery != "sent" || !got.Resume.Required || got.BindingPending ||
			got.ProbeID != original.ProbeID || wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 {
			t.Fatalf("resumable AGY retry stayed pending: receipt=%+v calls=%d wakes=%d sends=%d",
				got, wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
		}
	})
	// P1-2: Controlled relink that saves a binding-pending intent retains its committed generation across restart.
	for _, outcome := range []string{"wake-after-restart", "refusal-handback-after-restart"} {
		t.Run("released-agy-controlled-relink/binding-pending-"+outcome, func(t *testing.T) {
			h := setup(t, pane)
			oldAt, _ := h.LinkState(pane)
			h.SetLink(t, pane, false)
			stopped := row(pane, entityA)
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			ambiguous := row(entityB, pane)
			ambiguous.Status, ambiguous.State, ambiguous.Capabilities = stopped.Status, stopped.State, stopped.Capabilities
			h.List(stopped, ambiguous)
			effects := noAGYEffects(t, h)
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("binding-pending controlled relink status = %d: %s", code, body)
			}
			newAt, active := h.LinkState(pane)
			original := h.Receipt()
			if !active || newAt.IsZero() || newAt.Truncate(time.Microsecond).Equal(oldAt.Truncate(time.Microsecond)) {
				t.Fatalf("binding-pending controlled relink rolled back new generation: old=%v new=%v active=%v", oldAt, newAt, active)
			}
			if original == nil || !original.BindingPending || !original.Resume.Required ||
				original.ProbeSession != pane || string(original.Resume.Entity) != entityA ||
				!original.ProbeLinkedAt.Equal(newAt.Truncate(time.Microsecond)) ||
				!original.TemporaryLinkedAt.Equal(newAt.Truncate(time.Microsecond)) || effects.Load() != 0 {
				t.Fatalf("binding-pending controlled relink receipt = %+v, effects=%d", original, effects.Load())
			}
			h.Restart()
			if afterAt, stillActive := h.LinkState(pane); !stillActive || !afterAt.Truncate(time.Microsecond).Equal(newAt.Truncate(time.Microsecond)) {
				t.Fatalf("committed relink generation did not survive restart: active=%v at=%v want=%v", stillActive, afterAt, newAt)
			}
			if outcome == "wake-after-restart" {
				live := row(pane, entityA)
				live.Status, live.State = proto.StatusWorking, proto.StateWorking
				onlyOrig := row(entityA, pane)
				onlyOrig.Status, onlyOrig.State, onlyOrig.Capabilities = stopped.Status, stopped.State, stopped.Capabilities
				h.List(onlyOrig)
				wire := InstallWakeNode(t, machine, live, false, "wake", nil, h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
				wire.Seen.Store(true)
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
				got := h.Receipt()
				if got == nil || got.Delivery != "sent" || got.BindingPending || got.ProbeID != original.ProbeID ||
					!got.ProbeLinkedAt.Equal(original.ProbeLinkedAt) || wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 {
					t.Fatalf("wake after restart did not settle once: receipt=%+v calls=%d wakes=%d sends=%d", got, wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
				}
				return
			}
			refused := row(entityA, pane)
			refused.Status, refused.State = proto.StatusOffline, ""
			refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
			h.List(refused)
			for range 2 {
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
			}
			got := h.Receipt()
			if got == nil || got.Delivery != "none" || got.BindingPending || got.ProbeID != original.ProbeID ||
				!got.ProbeLinkedAt.Equal(original.ProbeLinkedAt) || !got.TemporaryLinkedAt.IsZero() || effects.Load() != 0 {
				t.Fatalf("refusal handback after restart failed: %+v effects=%d", got, effects.Load())
			}
			// P1-3: Refusal handback after restart must release the temporary relinked seat in memory and Postgres.
			if _, stillActive := h.LinkState(pane); stillActive {
				t.Fatal("temporary relinked seat remained active after refusal handback")
			}
			h.Restart()
			if _, stillActive := h.LinkState(pane); stillActive {
				t.Fatal("temporary relinked seat remained active in Postgres after second restart")
			}
			for range 2 {
				if msgs := h.SupervisorMessages(); len(msgs) != 1 || !strings.Contains(msgs[0], got.Answer) {
					t.Fatalf("supervisor didn't receive handback once: %v", msgs)
				}
			}
		})
	}
	// P1-3: Controlled relink verifies full generation credentials under the write lock (zero writes/wakes on stale races).
	for _, race := range []string{"dismissed-after-read", "same-task-relinked-and-released", "other-task-relinked-and-released"} {
		t.Run("released-agy-controlled-relink/stale-race-"+race, func(t *testing.T) {
			h := setup(t, pane)
			h.SetLink(t, pane, false)
			stopped := row(entityA, pane)
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			h.List(stopped)
			effects := noAGYEffects(t, h)
			var expectedAt time.Time
			err := h.StaleRelinkAttempt(t, pane, stopped, func() {
				switch race {
				case "dismissed-after-read":
					w := httptest.NewRecorder()
					h.ServeHTTP(w, httptest.NewRequest(http.MethodDelete, "/api/v1/todos/"+h.TodoID+"/agents/box/"+pane, nil))
					if w.Code != http.StatusOK {
						t.Fatalf("dismiss %s: HTTP %d %s", pane, w.Code, w.Body)
					}
				case "same-task-relinked-and-released":
					h.SetLink(t, pane, true)
					expectedAt, _ = h.LinkState(pane)
					h.SetLink(t, pane, false)
				case "other-task-relinked-and-released":
					other := h.OtherTask(t)
					h.SetTaskLink(t, other, pane, true)
					h.SetTaskLink(t, other, pane, false)
				}
			})
			if !errors.Is(err, agentdelivery.ErrDecisionResumePending) {
				t.Fatalf("stale relink (%s) = %v, want ErrDecisionResumePending", race, err)
			}
			if effects.Load() != 0 {
				t.Fatalf("stale relink (%s) contacted node %d times, want 0", race, effects.Load())
			}
			afterAt, active := h.LinkState(pane)
			if active {
				t.Fatalf("stale relink (%s) wrote an active link at %v", race, afterAt)
			}
			if race == "same-task-relinked-and-released" && !afterAt.Truncate(time.Microsecond).Equal(expectedAt.Truncate(time.Microsecond)) {
				t.Fatalf("stale relink overwrote newer released generation: got=%v want=%v", afterAt, expectedAt)
			}
			if race == "dismissed-after-read" && !afterAt.IsZero() {
				t.Fatalf("dismissed link should remain absent from ownerAnswerLink, got %v", afterAt)
			}
		})
	}
	// P1-4: Same AGY entity claimed on another task by its native ID (active or released) blocks old pane relink and RPCs.
	for _, release := range []bool{false, true} {
		mode := "active"
		if release {
			mode = "released"
		}
		t.Run("released-agy-controlled-relink/native-id-claimed-other-task-"+mode, func(t *testing.T) {
			h := setup(t, pane)
			h.SetLink(t, pane, false)
			stopped := row(entityA, pane)
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			h.List(stopped)
			effects := noAGYEffects(t, h)
			err := h.StaleRelinkAttempt(t, pane, stopped, func() {
				time.Sleep(2 * time.Millisecond)
				other := h.OtherTask(t)
				h.SetTaskLink(t, other, entityA, true)
				if release {
					h.SetTaskLink(t, other, entityA, false)
				}
			})
			if !errors.Is(err, agentdelivery.ErrDecisionResumePending) {
				t.Fatalf("native-id cross-task claim (%s) = %v, want ErrDecisionResumePending", mode, err)
			}
			if effects.Load() != 0 {
				t.Fatalf("native-id cross-task claim (%s) contacted node %d times, want 0", mode, effects.Load())
			}
			if _, active := h.LinkState(pane); active {
				t.Fatalf("native-id cross-task claim (%s) wrote an active pane link", mode)
			}
			// End-to-end answer also writes no link, sends no wake/RPC, and does not hand back to supervisor.
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("answer after native-id cross-task claim (%s) = HTTP %d: %s", mode, code, body)
			}
			if _, active := h.LinkState(pane); active {
				t.Fatalf("answer wrote an active pane link after native-id cross-task claim (%s)", mode)
			}
			if effects.Load() != 0 {
				t.Fatalf("answer contacted node %d times after native-id cross-task claim (%s)", effects.Load(), mode)
			}
			if msgs := h.SupervisorMessages(); len(msgs) != 0 {
				t.Fatalf("native-id cross-task claim (%s) handed back to supervisor: %v", mode, msgs)
			}
		})
		t.Run("active-pane-blocked-before-rpc/native-id-claimed-other-task-"+mode, func(t *testing.T) {
			h := setup(t, pane)
			effects := noAGYEffects(t, h)
			time.Sleep(2 * time.Millisecond)
			other := h.OtherTask(t)
			h.SetTaskLink(t, other, entityA, true)
			if release {
				h.SetTaskLink(t, other, entityA, false)
			}
			live := row(entityA, pane)
			live.Status, live.State = proto.StatusWorking, proto.StateWorking
			h.List(live)
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("live send after native-id cross-task claim (%s) = HTTP %d: %s", mode, code, body)
			}
			if effects.Load() != 0 {
				t.Fatalf("active pane sent %d RPCs after native-id cross-task claim (%s)", effects.Load(), mode)
			}
			if msgs := h.SupervisorMessages(); len(msgs) != 0 {
				t.Fatalf("active pane handed back to supervisor after native-id cross-task claim (%s): %v", mode, msgs)
			}
		})
	}
	// P1-4: Native AGY refusal hands back once even when a released historical same-machine peer is still running.
	t.Run("unlisted-native-agy-refusal-ignores-released-same-machine-peer", func(t *testing.T) {
		h := setup(t, entityA)
		h.SetLink(t, entityB, true)
		h.SetLink(t, entityB, false) // released historical peer on the same machine
		effects := noAGYEffects(t, h)
		h.List()
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("unlisted native answer status = %d: %s", code, body)
		}
		original := h.Receipt()
		if original == nil || !original.BindingPending || original.ProbeSession != entityA || effects.Load() != 0 {
			t.Fatalf("unexpected initial receipt: %+v", original)
		}
		h.Restart()
		refused := row(entityA, "")
		refused.Status, refused.State = proto.StatusOffline, ""
		refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
		peerB := row(entityB, "")
		peerB.Status, peerB.State = proto.StatusWorking, proto.StateWorking
		h.List(refused, peerB)
		for range 2 {
			if err := h.Retry(); err != nil {
				t.Fatal(err)
			}
		}
		r := h.Receipt()
		if r == nil || r.Delivery != "none" || r.ProbeID != original.ProbeID || r.ProbeSession != entityA ||
			string(r.Resume.Entity) != entityA || !r.ProbeLinkedAt.Equal(original.ProbeLinkedAt) || r.BindingPending || effects.Load() != 0 {
			t.Fatalf("released same-machine peer blocked refusal handback: %+v effects=%d", r, effects.Load())
		}
		for range 2 {
			if msgs := h.SupervisorMessages(); len(msgs) != 1 || !strings.Contains(msgs[0], r.Answer) {
				t.Fatalf("supervisor didn't receive original handback once: %v", msgs)
			}
		}
	})
	// Round-14 P1-2: Crash window after relink DB commit and before post-relink probe/refusal receipt commit
	// must still clean up the temporary seat on restart refusal handback.
	t.Run("released-agy-controlled-relink/crash-after-relink-before-probe-receipt", func(t *testing.T) {
		h := setup(t, pane)
		oldAt, _ := h.LinkState(pane)
		h.SetLink(t, pane, false)
		stopped := row(entityA, pane)
		stopped.Status, stopped.State = proto.StatusOffline, ""
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
		h.List(stopped)
		effects := noAGYEffects(t, h)
		h.Fault.FailAfterRelink.Store(true)
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("crash-window controlled relink status = %d: %s", code, body)
		}
		if !h.Fault.Cut.Load() {
			t.Fatal("expected simulated crash after relink before post-relink probe receipt")
		}
		h.Fault.FailAfterRelink.Store(false)
		h.Restart()
		relinkedAt, active := h.LinkState(pane)
		r := h.Receipt()
		if !active || relinkedAt.IsZero() || relinkedAt.Truncate(time.Microsecond).Equal(oldAt.Truncate(time.Microsecond)) {
			t.Fatalf("relinked seat must be active across simulated crash: active=%v at=%v old=%v", active, relinkedAt, oldAt)
		}
		if r == nil || !r.BindingPending || !r.ProbeLinkedAt.Equal(oldAt.Truncate(time.Microsecond)) ||
			!r.TemporaryLinkedAt.Equal(relinkedAt.Truncate(time.Microsecond)) || effects.Load() != 0 {
			t.Fatalf("pre-relink durable intent missing across crash: receipt=%+v effects=%d", r, effects.Load())
		}
		refused := row(entityA, pane)
		refused.Status, refused.State = proto.StatusOffline, ""
		refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
		h.List(refused)
		for range 2 {
			if err := h.Retry(); err != nil {
				t.Fatal(err)
			}
		}
		got := h.Receipt()
		if got == nil || got.Delivery != "none" || !got.TemporaryLinkedAt.IsZero() || effects.Load() != 0 {
			t.Fatalf("post-crash refusal handback failed: %+v effects=%d", got, effects.Load())
		}
		if _, stillActive := h.LinkState(pane); stillActive {
			t.Fatal("temporary relinked seat stayed active after post-crash refusal handback")
		}
		h.Restart()
		if _, stillActive := h.LinkState(pane); stillActive {
			t.Fatal("temporary relinked seat stayed active in Postgres after second restart")
		}
		if msgs := h.SupervisorMessages(); len(msgs) != 1 || !strings.Contains(msgs[0], got.Answer) {
			t.Fatalf("supervisor didn't receive post-crash handback once: %v", msgs)
		}
	})
	// Round-14 P1-3 & P1-4: Reverse claim (original task native UUID -> other task claims pane) and pane switch
	// block all writes/wakes/sends, persist original target + OwnershipBlocked on first conflict, and never re-route
	// or hand back to supervisor across two real restarts.
	const pane2 = "agy-w2-p2"
	for _, tc := range []struct {
		name     string
		origAddr string
		otherKey string
		released bool
		live     bool
		rowFn    func() proto.Session
	}{
		{
			name: "reverse-claim-native-uuid-to-pane-relink", origAddr: entityA, otherKey: pane2, released: true,
			rowFn: func() proto.Session {
				s := row(pane2, entityA)
				s.Status, s.State = proto.StatusOffline, ""
				s.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
				return s
			},
		},
		{
			name: "reverse-claim-native-uuid-to-pane-live", origAddr: entityA, otherKey: pane2, live: true,
			rowFn: func() proto.Session {
				s := row(pane2, entityA)
				s.Status, s.State = proto.StatusWorking, proto.StateWorking
				return s
			},
		},
		{
			name: "pane-switch-other-claims-new-pane-relink", origAddr: pane, otherKey: pane2, released: true,
			rowFn: func() proto.Session {
				s := row(pane2, entityA)
				s.SetAliases([]string{entityA, pane})
				s.Status, s.State = proto.StatusOffline, ""
				s.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
				return s
			},
		},
		{
			name: "pane-switch-other-claims-new-pane-live", origAddr: pane, otherKey: pane2, live: true,
			rowFn: func() proto.Session {
				s := row(pane2, entityA)
				s.SetAliases([]string{entityA, pane})
				s.Status, s.State = proto.StatusWorking, proto.StateWorking
				return s
			},
		},
	} {
		t.Run("bidirectional-alias-and-restart-block/"+tc.name, func(t *testing.T) {
			h := setup(t, tc.origAddr)
			origAt, _ := h.LinkState(tc.origAddr)
			if tc.released {
				h.SetLink(t, tc.origAddr, false)
			}
			time.Sleep(2 * time.Millisecond)
			other := h.OtherTask(t)
			h.SetTaskLink(t, other, tc.otherKey, true)
			h.List(tc.rowFn())
			effects := noAGYEffects(t, h)
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("first answer on cross-task alias conflict = HTTP %d: %s", code, body)
			}
			first := h.Receipt()
			if first == nil || first.ProbeID == "" || !first.OwnershipBlocked || first.ProbeSession != tc.origAddr ||
				!first.ProbeLinkedAt.Equal(origAt.Truncate(time.Microsecond)) || !first.NeedsReconcile {
				t.Fatalf("first conflict must durably pin original target and OwnershipBlocked: %+v", first)
			}
			if tc.released {
				if _, active := h.LinkState(tc.origAddr); active {
					t.Fatal("cross-task alias conflict must not relink original task")
				}
			}
			if effects.Load() != 0 || len(h.SupervisorMessages()) != 0 {
				t.Fatalf("first conflict contacted node (%d) or supervisor (%v)", effects.Load(), h.SupervisorMessages())
			}
			// Two real restarts (even if other task releases and a new unrelated worker appears on original task):
			// blocked receipt must never fall back to generic first-time routing, send, wake, or hand back.
			h.SetTaskLink(t, other, tc.otherKey, false)
			for restart := 1; restart <= 2; restart++ {
				h.Restart()
				if restart == 2 {
					h.SetLink(t, entityB, true)
					peerB := row(entityB, "")
					peerB.Status, peerB.State = proto.StatusWorking, proto.StateWorking
					h.List(peerB)
				}
				if err := h.Retry(); err != nil {
					t.Fatalf("restart %d retry: %v", restart, err)
				}
				got := h.Receipt()
				if got == nil || !got.OwnershipBlocked || got.ProbeID != first.ProbeID || got.Delivery != "pending" {
					t.Fatalf("restart %d mutated blocked receipt: %+v (want %+v)", restart, got, first)
				}
				if effects.Load() != 0 || len(h.SupervisorMessages()) != 0 {
					t.Fatalf("restart %d sent RPC (%d) or handed back to supervisor (%v)", restart, effects.Load(), h.SupervisorMessages())
				}
			}
		})
	}
	// Round-15 P1-2: Ordinary storage error (NOT ErrDecisionResumePending) in PrepareDecisionResume after
	// controlled relink must retain the committed relink generation across real Postgres restart so both
	// wake-after-restart and refusal-handback-after-restart recover cleanly instead of wedging.
	for _, outcome := range []string{"wake-after-restart", "refusal-handback-after-restart"} {
		t.Run("released-agy-controlled-relink/ordinary-store-error-after-relink-"+outcome, func(t *testing.T) {
			h := setup(t, pane)
			oldAt, _ := h.LinkState(pane)
			h.SetLink(t, pane, false)
			stopped := row(entityA, pane)
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			h.List(stopped)
			effects := noAGYEffects(t, h)
			h.Fault.FailAfterRelinkOrdinary.Store(true)
			code, body := h.Answer()
			if !h.Fault.Cut.Load() {
				t.Fatalf("expected ordinary storage error after relink (HTTP %d: %s)", code, body)
			}
			h.Fault.FailAfterRelinkOrdinary.Store(false)
			relinkedAt, active := h.LinkState(pane)
			if !active || relinkedAt.IsZero() || relinkedAt.Truncate(time.Microsecond).Equal(oldAt.Truncate(time.Microsecond)) {
				t.Fatalf("ordinary storage error rolled back committed relink generation: active=%v at=%v old=%v", active, relinkedAt, oldAt)
			}
			h.Restart()
			afterAt, stillActive := h.LinkState(pane)
			r := h.Receipt()
			if !stillActive || !afterAt.Truncate(time.Microsecond).Equal(relinkedAt.Truncate(time.Microsecond)) {
				t.Fatalf("committed relink generation lost across restart after ordinary store error: active=%v at=%v want=%v", stillActive, afterAt, relinkedAt)
			}
			if r == nil || !r.BindingPending || !r.ProbeLinkedAt.Equal(oldAt.Truncate(time.Microsecond)) ||
				!r.TemporaryLinkedAt.Equal(relinkedAt.Truncate(time.Microsecond)) || effects.Load() != 0 {
				t.Fatalf("pre-relink durable intent missing across restart: receipt=%+v effects=%d", r, effects.Load())
			}
			if outcome == "wake-after-restart" {
				live := row(pane, entityA)
				live.Status, live.State = proto.StatusWorking, proto.StateWorking
				h.List(stopped)
				wire := InstallWakeNode(t, machine, live, false, "wake", nil, h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
				wire.Seen.Store(true)
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
				got := h.Receipt()
				if got == nil || got.Delivery != "sent" || got.BindingPending || got.ProbeID != r.ProbeID ||
					wire.Calls.Load() != 1 || wire.Wakes.Load() != 1 || wire.Sends.Load() != 1 {
					t.Fatalf("wake recovery after ordinary store error failed: receipt=%+v calls=%d wakes=%d sends=%d",
						got, wire.Calls.Load(), wire.Wakes.Load(), wire.Sends.Load())
				}
				return
			}
			refused := row(entityA, pane)
			refused.Status, refused.State = proto.StatusOffline, ""
			refused.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
			h.List(refused)
			for range 2 {
				if err := h.Retry(); err != nil {
					t.Fatal(err)
				}
			}
			got := h.Receipt()
			if got == nil || got.Delivery != "none" || !got.TemporaryLinkedAt.IsZero() || effects.Load() != 0 {
				t.Fatalf("refusal handback after ordinary store error failed: %+v effects=%d", got, effects.Load())
			}
			if _, activeNow := h.LinkState(pane); activeNow {
				t.Fatal("temporary relinked seat stayed active after refusal handback")
			}
			h.Restart()
			if _, activeNow := h.LinkState(pane); activeNow {
				t.Fatal("temporary relinked seat stayed active in Postgres after second restart")
			}
			if msgs := h.SupervisorMessages(); len(msgs) != 1 || !strings.Contains(msgs[0], got.Answer) {
				t.Fatalf("supervisor did not receive handback once: %v", msgs)
			}
		})
	}
	// Round-15 P1-4: Pending-binding receipt that first observes a cross-task conflict on retry must
	// distinguish unreadable/empty inventory from a definitive conflict, atomically CAS-persist OwnershipBlocked=true
	// with its original ProbeID on conflict, and stay blocked with 0 sends / 0 supervisor handbacks even after
	// simulated node restart drops in-memory aliases across two real Postgres restarts.
	for _, tc := range []struct {
		name      string
		origAddr  string
		otherAddr string
	}{
		{name: "pane-to-new-pane-alias-lost", origAddr: pane, otherAddr: pane2},
		{name: "native-uuid-to-pane-alias-lost", origAddr: entityA, otherAddr: pane2},
	} {
		t.Run("pending-binding-retry-conflict-persists-across-node-alias-loss/"+tc.name, func(t *testing.T) {
			h := setup(t, tc.origAddr)
			origAt, _ := h.LinkState(tc.origAddr)
			effects := noAGYEffects(t, h)
			// Attempt 1 with empty inventory persists BindingPending=true (OwnershipBlocked=false).
			h.List()
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("initial unlisted answer = HTTP %d: %s", code, body)
			}
			initial := h.Receipt()
			if initial == nil || initial.ProbeID == "" || !initial.BindingPending || initial.OwnershipBlocked ||
				!initial.ProbeLinkedAt.Equal(origAt.Truncate(time.Microsecond)) || effects.Load() != 0 {
				t.Fatalf("unexpected initial pending-binding receipt: %+v effects=%d", initial, effects.Load())
			}
			// Transient unreadable/empty inventory retry must NOT mark OwnershipBlocked.
			if err := h.Retry(); err != nil {
				t.Fatalf("empty inventory retry: %v", err)
			}
			if afterEmpty := h.Receipt(); afterEmpty == nil || afterEmpty.OwnershipBlocked || afterEmpty.ProbeID != initial.ProbeID {
				t.Fatalf("empty inventory falsely marked OwnershipBlocked: %+v", afterEmpty)
			}
			// Another task claims the same entity via another alias while node still remembers the alias.
			other := h.OtherTask(t)
			h.SetTaskLink(t, other, tc.otherAddr, true)
			aliased := row(tc.otherAddr, entityA)
			aliased.SetAliases([]string{entityA, pane})
			aliased.Status, aliased.State = proto.StatusWorking, proto.StateWorking
			h.List(aliased)
			if err := h.Retry(); err != nil {
				t.Fatalf("retry seeing cross-task conflict: %v", err)
			}
			blocked := h.Receipt()
			if blocked == nil || !blocked.OwnershipBlocked || blocked.ProbeID != initial.ProbeID ||
				blocked.Delivery != "pending" || effects.Load() != 0 || len(h.SupervisorMessages()) != 0 {
				t.Fatalf("retry cross-task conflict did not persist OwnershipBlocked cleanly: %+v effects=%d sup=%v",
					blocked, effects.Load(), h.SupervisorMessages())
			}
			// Simulate node restart dropping in-memory agyShown aliases (origAddr listed standalone, other task released),
			// followed by two real manager restarts: must stay blocked with 0 sends/wakes and 0 supervisor handbacks.
			h.SetTaskLink(t, other, tc.otherAddr, false)
			for restart := 1; restart <= 2; restart++ {
				h.Restart()
				standalone := row(tc.origAddr, "")
				if restart == 1 {
					// Standalone stopped-refused row without aliases would hand back if OwnershipBlocked were not persisted.
					standalone.Status, standalone.State = proto.StatusOffline, ""
					standalone.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopUser}
				} else {
					// Standalone live row without aliases would deliver if OwnershipBlocked were not persisted.
					standalone.Status, standalone.State = proto.StatusWorking, proto.StateWorking
				}
				h.List(standalone)
				if err := h.Retry(); err != nil {
					t.Fatalf("post-alias-loss restart %d retry: %v", restart, err)
				}
				got := h.Receipt()
				if got == nil || !got.OwnershipBlocked || got.ProbeID != initial.ProbeID || got.Delivery != "pending" {
					t.Fatalf("post-alias-loss restart %d mutated blocked receipt: %+v", restart, got)
				}
				if effects.Load() != 0 || len(h.SupervisorMessages()) != 0 {
					t.Fatalf("post-alias-loss restart %d sent RPC (%d) or handed back (%v)", restart, effects.Load(), h.SupervisorMessages())
				}
			}
		})
	}
	// Round-16 P1-A (1): Wake already submitted or ready while answer is still unsubmitted ->
	// first cross-task conflict must persist OwnershipBlocked while preserving wake credentials,
	// so node restart losing aliases delivers 0 times.
	for _, stage := range []string{"wake-submitted", "wake-ready"} {
		t.Run("wake-submitted-or-ready-unsubmitted-answer-conflict-persists/"+stage, func(t *testing.T) {
			h := setup(t, pane)
			stopped := row(entityA, pane)
			stopped.Status, stopped.State = proto.StatusOffline, ""
			stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
			live := row(pane, entityA)
			live.Status, live.State = proto.StatusWorking, proto.StateWorking
			h.List(stopped)
			var wire *WakeCounts
			if stage == "wake-submitted" {
				h.Fault.Mode = "before-rpc"
				wire = InstallWakeNode(t, machine, live, false, "before-rpc", func() string { return string(h.Fault.Key) },
					h.OnWake, h.OnNode, func(s proto.Session) { h.List(s) })
			} else {
				// Wake succeeds and commits Resume.Ready=true, then transient empty inventory stops before DeviceSessionSend.
				h.Fault.Mode = "none"
				wire = InstallWakeNode(t, machine, live, false, "none", nil, h.OnWake, h.OnNode, func(proto.Session) { h.List() })
			}
			if code, body := h.Answer(); code != http.StatusAccepted {
				t.Fatalf("%s initial answer = HTTP %d: %s", stage, code, body)
			}
			h.Fault.Mode = "none"
			// Restart from real Postgres so both memory and DB hold the persisted wake state,
			// then another task claims the same entity via another pane alias.
			h.Restart()
			initial := h.Receipt()
			if initial == nil || initial.ProbeID == "" || !initial.Resume.Submitted || initial.Resume.Key == "" ||
				initial.ProbePhase != proto.SessionDeliveryPrepared || wire.Sends.Load() != 0 ||
				(stage == "wake-ready") != initial.Resume.Ready {
				t.Fatalf("%s did not stop with unsubmitted answer: %+v sends=%d", stage, initial, wire.Sends.Load())
			}
			origWakeKey, origProbeID := initial.Resume.Key, initial.ProbeID
			other := h.OtherTask(t)
			h.SetTaskLink(t, other, pane2, true)
			aliased := row(pane2, entityA)
			aliased.SetAliases([]string{entityA, pane})
			aliased.Status, aliased.State = proto.StatusWorking, proto.StateWorking
			h.List(aliased)
			effects := noAGYEffects(t, h)
			if err := h.Retry(); err != nil {
				t.Fatalf("%s retry on conflict: %v", stage, err)
			}
			blocked := h.Receipt()
			if blocked == nil || !blocked.OwnershipBlocked || blocked.ProbeID != origProbeID ||
				blocked.ProbePhase != proto.SessionDeliveryPrepared ||
				!blocked.Resume.Submitted || blocked.Resume.Key != origWakeKey ||
				(stage == "wake-ready") != blocked.Resume.Ready || effects.Load() != 0 || len(h.SupervisorMessages()) != 0 {
				t.Fatalf("%s did not persist OwnershipBlocked preserving wake credentials: %+v effects=%d sup=%v",
					stage, blocked, effects.Load(), h.SupervisorMessages())
			}
			// Simulate node restart dropping aliases and other task releasing: 0 sends / 0 wakes / 0 handbacks.
			h.SetTaskLink(t, other, pane2, false)
			h.Restart()
			standalone := row(pane, entityA)
			standalone.Status, standalone.State = proto.StatusWorking, proto.StateWorking
			h.List(standalone)
			if err := h.Retry(); err != nil {
				t.Fatalf("%s post-alias-loss retry: %v", stage, err)
			}
			got := h.Receipt()
			if got == nil || !got.OwnershipBlocked || got.Delivery != "pending" || got.Resume.Key != origWakeKey ||
				effects.Load() != 0 || wire.Sends.Load() != 0 || len(h.SupervisorMessages()) != 0 {
				t.Fatalf("%s delivered after alias loss: %+v effects=%d sends=%d sup=%v",
					stage, got, effects.Load(), wire.Sends.Load(), h.SupervisorMessages())
			}
		})
	}
	// Round-16 P1-A (2): Cross-task conflict discovered only at the final send gate (dispatchStillCurrent)
	// persists OwnershipBlocked (0 deliveries after alias loss) and preserves unknown-send credentials for reconciliation.
	for _, mode := range []string{"first-send-gate", "guarded-unknown-send-gate"} {
		t.Run("final-send-gate-conflict-persists/"+mode, func(t *testing.T) {
			h := setup(t, pane)
			live := row(pane, entityA)
			live.Status, live.State = proto.StatusWorking, proto.StateWorking
			h.List(live)
			var sends, guardedSends, echoes atomic.Int32
			var echoState atomic.Int32 // 0=unknown, 1=known_unseen, 2=seen
			var other string
			h.OnNode(assistantwire.DeviceSessionSend, func(string, json.RawMessage) (any, error) {
				sends.Add(1)
				if mode == "guarded-unknown-send-gate" {
					return nil, context.DeadlineExceeded
				}
				return proto.SessionSendReceipt{OK: true}, nil
			})
			h.OnNode(proto.MethodSessionSendUnseen, func(string, json.RawMessage) (any, error) {
				guardedSends.Add(1)
				return proto.SessionSendReceipt{OK: true}, nil
			})
			h.OnNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
				echoes.Add(1)
				switch echoState.Load() {
				case 1:
					return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
				case 2:
					return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
				default:
					return proto.SessionEchoStatus{State: proto.EchoUnknown}, nil
				}
			})
			installFinalGateConflict := func() {
				other = h.OtherTask(t)
				h.Fault.Cut.Store(false)
				h.Fault.OnSubmitted = func(*agentdelivery.DecisionAnswerReceipt) {
					h.ClaimTaskLink(t, other, pane2)
					aliased := row(pane2, entityA)
					aliased.SetAliases([]string{entityA, pane})
					aliased.Status, aliased.State = proto.StatusWorking, proto.StateWorking
					h.List(aliased)
				}
			}
			var origProbeID string
			if mode == "first-send-gate" {
				installFinalGateConflict()
				if code, body := h.Answer(); code != http.StatusAccepted {
					t.Fatalf("first-send-gate answer = HTTP %d: %s", code, body)
				}
				h.Fault.OnSubmitted = nil
				r := h.Receipt()
				if r == nil || !r.OwnershipBlocked || r.ProbePhase != proto.SessionDeliveryPrepared ||
					sends.Load() != 0 || guardedSends.Load() != 0 || !h.Fault.Cut.Load() {
					t.Fatalf("first-send-gate did not block cleanly: receipt=%+v sends=%d guarded=%d cut=%v",
						r, sends.Load(), guardedSends.Load(), h.Fault.Cut.Load())
				}
				origProbeID = r.ProbeID
			} else {
				// First attempt sends and returns unknown (DeadlineExceeded), leaving ProbePhase=Unknown.
				if code, body := h.Answer(); code != http.StatusAccepted {
					t.Fatalf("unknown send initial answer = HTTP %d: %s", code, body)
				}
				first := h.Receipt()
				if first == nil || first.ProbeID == "" || first.ProbePhase != proto.SessionDeliveryUnknown || sends.Load() != 1 {
					t.Fatalf("expected unknown send receipt: %+v sends=%d", first, sends.Load())
				}
				origProbeID = first.ProbeID
				// Next retry observes EchoKnownUnseen and reaches final send_unseen gate where conflict fires.
				echoState.Store(1)
				installFinalGateConflict()
				if err := h.Retry(); err != nil {
					t.Fatalf("guarded retry hitting final send gate: %v", err)
				}
				h.Fault.OnSubmitted = nil
				r := h.Receipt()
				if r == nil || !r.OwnershipBlocked || r.ProbeID != origProbeID ||
					r.ProbePhase != proto.SessionDeliveryUnknown || sends.Load() != 1 || guardedSends.Load() != 0 || !h.Fault.Cut.Load() {
					t.Fatalf("guarded final-send-gate did not preserve unknown credential with OwnershipBlocked: %+v sends=%d guarded=%d cut=%v",
						r, sends.Load(), guardedSends.Load(), h.Fault.Cut.Load())
				}
			}
			// Simulate node restart losing aliases and other task releasing.
			h.SetTaskLink(t, other, pane2, false)
			h.Restart()
			standalone := row(pane, entityA)
			standalone.Status, standalone.State = proto.StatusWorking, proto.StateWorking
			h.List(standalone)
			echoState.Store(1) // EchoKnownUnseen must still NEVER re-deliver
			if err := h.Retry(); err != nil {
				t.Fatalf("%s post-alias-loss unseen retry: %v", mode, err)
			}
			got := h.Receipt()
			if mode == "first-send-gate" {
				if got == nil || !got.OwnershipBlocked || got.Delivery != "pending" || got.ProbeID != origProbeID ||
					sends.Load() != 0 || guardedSends.Load() != 0 || echoes.Load() != 0 {
					t.Fatalf("first-send-gate contacted node after alias loss: %+v sends=%d guarded=%d echoes=%d",
						got, sends.Load(), guardedSends.Load(), echoes.Load())
				}
				return
			}
			if got == nil || !got.OwnershipBlocked || got.Delivery != "pending" || got.ProbeID != origProbeID ||
				sends.Load() != 1 || guardedSends.Load() != 0 {
				t.Fatalf("guarded-unknown-send-gate re-delivered on EchoKnownUnseen after alias loss: %+v sends=%d guarded=%d",
					got, sends.Load(), guardedSends.Load())
			}
			// Positive echo reconciliation under original credential confirms delivery with 0 resends
			// and MUST NOT auto-resume the blocked pipeline while OwnershipBlocked holds.
			echoState.Store(2)
			if err := h.Retry(); err != nil {
				t.Fatalf("guarded-unknown-send-gate echo reconciliation: %v", err)
			}
			settled := h.Receipt()
			if settled == nil || settled.Delivery != "sent" || settled.ProbeID != origProbeID ||
				!settled.OwnershipBlocked || settled.PipelineResumePending || !h.Blocked() ||
				sends.Load() != 1 || guardedSends.Load() != 0 {
				t.Fatalf("guarded-unknown-send-gate failed to reconcile without resuming pipeline: %+v blocked=%v sends=%d guarded=%d",
					settled, h.Blocked(), sends.Load(), guardedSends.Load())
			}
		})
	}
	// Round-17 P1-A2: While another task STILL actively holds the original entity via another alias,
	// an OwnershipBlocked unknown send receiving EchoSeen must reconcile Delivery="sent" ONLY and
	// never unblock, resume, or redispatch the pipeline.
	t.Run("ownership-blocked-unknown-send-echo-seen-reconciles-without-resuming-pipeline", func(t *testing.T) {
		h := setup(t, pane)
		live := row(pane, entityA)
		live.Status, live.State = proto.StatusWorking, proto.StateWorking
		h.List(live)
		var sends, guardedSends, echoes atomic.Int32
		var echoState atomic.Int32 // 1=known_unseen, 2=seen
		h.OnNode(assistantwire.DeviceSessionSend, func(string, json.RawMessage) (any, error) {
			sends.Add(1)
			return nil, context.DeadlineExceeded
		})
		h.OnNode(proto.MethodSessionSendUnseen, func(string, json.RawMessage) (any, error) {
			guardedSends.Add(1)
			return proto.SessionSendReceipt{OK: true}, nil
		})
		h.OnNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			echoes.Add(1)
			if echoState.Load() == 2 {
				return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
			}
			return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
		})
		// Initial send returns unknown (DeadlineExceeded).
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("initial unknown send = HTTP %d: %s", code, body)
		}
		first := h.Receipt()
		if first == nil || first.ProbeID == "" || first.ProbePhase != proto.SessionDeliveryUnknown || sends.Load() != 1 {
			t.Fatalf("expected unknown receipt: %+v sends=%d", first, sends.Load())
		}
		origProbeID := first.ProbeID
		// Another task claims the same entity via pane2 and KEEPS holding it (never released).
		other := h.OtherTask(t)
		h.SetTaskLink(t, other, pane2, true)
		aliased := row(pane2, entityA)
		aliased.SetAliases([]string{entityA, pane})
		aliased.Status, aliased.State = proto.StatusWorking, proto.StateWorking
		h.List(aliased)
		if err := h.Retry(); err != nil {
			t.Fatalf("retry observing cross-task ownership: %v", err)
		}
		blocked := h.Receipt()
		if blocked == nil || !blocked.OwnershipBlocked || blocked.ProbeID != origProbeID ||
			blocked.ProbePhase != proto.SessionDeliveryUnknown || !h.Blocked() || sends.Load() != 1 || guardedSends.Load() != 0 {
			t.Fatalf("did not persist OwnershipBlocked on unknown send: %+v blocked=%v sends=%d guarded=%d",
				blocked, h.Blocked(), sends.Load(), guardedSends.Load())
		}
		// Restart while other task STILL holds pane2, then positive EchoSeen arrives.
		h.Restart()
		echoState.Store(2)
		if err := h.Retry(); err != nil {
			t.Fatalf("echo-seen retry while other task holds entity: %v", err)
		}
		h.Sweep()
		settled := h.Receipt()
		if settled == nil || settled.Delivery != "sent" || settled.ProbeID != origProbeID ||
			!settled.OwnershipBlocked || settled.PipelineResumePending || !h.Blocked() ||
			sends.Load() != 1 || guardedSends.Load() != 0 || echoes.Load() < 1 {
			t.Fatalf("EchoSeen on OwnershipBlocked resumed pipeline or redispatched while other task held entity: %+v blocked=%v sends=%d guarded=%d echoes=%d",
				settled, h.Blocked(), sends.Load(), guardedSends.Load(), echoes.Load())
		}
		// Second restart + sweep must still leave pipeline blocked with zero redispatches.
		h.Restart()
		h.Sweep()
		if !h.Blocked() || sends.Load() != 1 || guardedSends.Load() != 0 {
			t.Fatalf("pipeline resumed after restart sweep while other task still holds entity: blocked=%v sends=%d guarded=%d",
				h.Blocked(), sends.Load(), guardedSends.Load())
		}
	})
	// Round-17 P1-A1 (real PG): Final send gate persists OwnershipBlocked on the first observed
	// cross-task conflict and remains blocked with 0 sends across empty/aliasless lists and real PG restarts.
	t.Run("final-send-gate-conflict-persists/first-conflict-survives-empty-and-aliasless-restart", func(t *testing.T) {
		h := setup(t, pane)
		live := row(pane, entityA)
		live.Status, live.State = proto.StatusWorking, proto.StateWorking
		h.List(live)
		effects := noAGYEffects(t, h)
		other := h.OtherTask(t)
		h.Fault.Cut.Store(false)
		h.Fault.OnSubmitted = func(*agentdelivery.DecisionAnswerReceipt) {
			h.ClaimTaskLink(t, other, pane2)
			aliased := row(pane2, entityA)
			aliased.SetAliases([]string{entityA, pane})
			aliased.Status, aliased.State = proto.StatusWorking, proto.StateWorking
			h.List(aliased)
		}
		if code, body := h.Answer(); code != http.StatusAccepted {
			t.Fatalf("final send gate answer = HTTP %d: %s", code, body)
		}
		h.Fault.OnSubmitted = nil
		blocked := h.Receipt()
		if blocked == nil || !blocked.OwnershipBlocked || blocked.ProbePhase != proto.SessionDeliveryPrepared ||
			blocked.ProbeID == "" || !h.Fault.Cut.Load() || effects.Load() != 0 {
			t.Fatalf("final send gate did not atomically persist OwnershipBlocked: %+v cut=%v effects=%d",
				blocked, h.Fault.Cut.Load(), effects.Load())
		}
		origProbeID := blocked.ProbeID
		// Drop aliases / empty inventory and release other task across real Postgres restarts: 0 sends.
		h.SetTaskLink(t, other, pane2, false)
		for _, rows := range [][]proto.Session{nil, {live}} {
			h.Restart()
			h.List(rows...)
			if err := h.Retry(); err != nil {
				t.Fatalf("post-conflict restart retry: %v", err)
			}
			got := h.Receipt()
			if got == nil || !got.OwnershipBlocked || got.ProbeID != origProbeID || got.Delivery != "pending" ||
				effects.Load() != 0 || len(h.SupervisorMessages()) != 0 {
				t.Fatalf("restarted receipt lost OwnershipBlocked or sent RPC: %+v effects=%d sup=%v",
					got, effects.Load(), h.SupervisorMessages())
			}
		}
	})
	// Round-16 P1-B: Ordinary store error retains temporary relink -> another task claims entity via alias ->
	// retry persists OwnershipBlocked and releases the exact TemporaryLinkedAt generation (retriable on release
	// failure via sweep, and never releasing a newer replacement generation).
	t.Run("released-agy-controlled-relink/ordinary-store-error-then-other-task-claim-cleans-temp-link", func(t *testing.T) {
		h := setup(t, pane)
		oldAt, _ := h.LinkState(pane)
		h.SetLink(t, pane, false)
		stopped := row(entityA, pane)
		stopped.Status, stopped.State = proto.StatusOffline, ""
		stopped.Capabilities = &proto.SessionCapabilities{Read: true, Terminal: true, StopCause: proto.StopIdle}
		h.List(stopped)
		effects := noAGYEffects(t, h)
		h.Fault.FailAfterRelinkOrdinary.Store(true)
		_, _ = h.Answer()
		if !h.Fault.Cut.Load() {
			t.Fatal("expected ordinary store failure after relink")
		}
		h.Fault.FailAfterRelinkOrdinary.Store(false)
		h.Restart()
		relinkedAt, active := h.LinkState(pane)
		if !active || relinkedAt.IsZero() || relinkedAt.Truncate(time.Microsecond).Equal(oldAt.Truncate(time.Microsecond)) {
			t.Fatalf("temporary relink generation did not survive restart: active=%v at=%v old=%v", active, relinkedAt, oldAt)
		}
		// Another task claims the same AGY entity via a different pane alias; inject first release failure.
		other := h.OtherTask(t)
		h.SetTaskLink(t, other, pane2, true)
		aliased := row(pane2, entityA)
		aliased.SetAliases([]string{entityA, pane})
		aliased.Status, aliased.State = proto.StatusWorking, proto.StateWorking
		h.List(aliased)
		h.Fault.FailRelease.Store(true)
		if err := h.Retry(); err != nil {
			t.Fatalf("retry seeing cross-task claim: %v", err)
		}
		blocked := h.Receipt()
		if blocked == nil || !blocked.OwnershipBlocked || blocked.Delivery != "pending" ||
			!blocked.TemporaryLinkedAt.Equal(relinkedAt.Truncate(time.Microsecond)) || effects.Load() != 0 {
			t.Fatalf("OwnershipBlocked must keep TemporaryLinkedAt for retry after release failure: %+v effects=%d", blocked, effects.Load())
		}
		if _, stillActive := h.LinkState(pane); !stillActive {
			t.Fatal("expected temporary link to remain active while release fault is injected")
		}
		// Clear release failure and run sweep -> exact temporary generation is released and marker cleared.
		h.Fault.FailRelease.Store(false)
		h.Sweep()
		if _, stillActive := h.LinkState(pane); stillActive {
			t.Fatal("sweep did not release temporary relink after OwnershipBlocked")
		}
		afterSweep := h.Receipt()
		if afterSweep == nil || !afterSweep.OwnershipBlocked || !afterSweep.TemporaryLinkedAt.IsZero() || effects.Load() != 0 {
			t.Fatalf("sweep did not clear TemporaryLinkedAt cleanly: %+v effects=%d", afterSweep, effects.Load())
		}
		h.Restart()
		if _, stillActive := h.LinkState(pane); stillActive {
			t.Fatal("temporary relink remained active in Postgres after restart")
		}
		// Subsequent newer generation on pane must never be released by the old TemporaryLinkedAt.
		h.SetLink(t, pane, true)
		genNew, newActive := h.LinkState(pane)
		if !newActive || genNew.Truncate(time.Microsecond).Equal(relinkedAt.Truncate(time.Microsecond)) {
			t.Fatalf("expected newer generation on pane: active=%v new=%v old=%v", newActive, genNew, relinkedAt)
		}
		h.RollbackLink(pane, relinkedAt)
		h.Sweep()
		if curAt, stillActive := h.LinkState(pane); !stillActive || !curAt.Truncate(time.Microsecond).Equal(genNew.Truncate(time.Microsecond)) {
			t.Fatalf("stale cleanup clobbered newer generation: active=%v cur=%v want=%v", stillActive, curAt, genNew)
		}
		if len(h.SupervisorMessages()) != 0 || effects.Load() != 0 {
			t.Fatalf("unexpected supervisor handback (%v) or node effects (%d)", h.SupervisorMessages(), effects.Load())
		}
	})

}

func noAGYEffects(t *testing.T, h AGYDecisionFixture) *atomic.Int32 {
	t.Helper()
	effects := new(atomic.Int32)
	unexpected := func(string, json.RawMessage) (any, error) {
		effects.Add(1)
		return nil, errors.New("unproven decision recipient was contacted")
	}
	h.OnWake(unexpected)
	for _, method := range []string{mockSessionStart,
		assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen, proto.MethodSessionEchoStatus} {
		h.OnNode(method, unexpected)
	}
	return effects
}
