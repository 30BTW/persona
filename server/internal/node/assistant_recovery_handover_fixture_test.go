//go:build !node_shard || node_assistant

package node

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// recoveryAttempts joins the attempts sent on n's recovery chains. Each is joined by the channel it has as a hook sees it:
// its chain leaves the table before the attempt has said that the turn is over.
type recoveryAttempts struct {
	n     *Node
	mu    sync.Mutex
	ended []<-chan struct{}
}

func (r *recoveryAttempts) look() {
	r.n.mu.Lock()
	recoveries := r.n.recoveries()
	r.n.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	for id := range recoveries.Standing() {
		if ended, _ := recoveries.Sending(id); ended != nil && !slices.Contains(r.ended, ended) {
			r.ended = append(r.ended, ended)
		}
	}
}

// wait returns once no attempt is left. One that follows another has begun before that one ended.
func (r *recoveryAttempts) wait(t *testing.T) {
	t.Helper()
	late := time.After(2 * time.Second)
	for i := 0; ; i++ {
		r.look()
		r.mu.Lock()
		left := r.ended[i:]
		r.mu.Unlock()
		if len(left) == 0 {
			return
		}
		select {
		case <-left[0]:
		case <-late:
			t.Fatal("handover recovery worker did not finish before fixture teardown")
		}
	}
}

// Handover tests exercise ownership and retry budgets, not the installed shell or Agent CLI.
// Join each recovery before restoring its hooks: receiving a send is not the worker's completion.
func stubHandoverRecovery(t *testing.T, n *Node, send func(*Node, *nodeassistant.Process, modelExecution) error) *recoveryAttempts {
	t.Helper()
	attempts, models, was := &recoveryAttempts{n: n}, assistantRecoveryModels, assistantRecoverySend
	assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
		attempts.look()
		return proto.LauncherModels{Models: []proto.AgentModel{{ID: "primary-model"}, {ID: "fallback-model"}}}, nil
	}
	assistantRecoverySend = func(_ context.Context, n *Node, p *nodeassistant.Process, _, _ string, execution modelExecution) error {
		attempts.look()
		return send(n, p, execution)
	}
	t.Cleanup(func() {
		attempts.wait(t)
		assistantRecoveryModels, assistantRecoverySend = models, was
	})
	return attempts
}

// A Stop ends the chain of a recovery that is being sent, and waits for its turn at the conversation. A hand-over that
// comes then waits too: the process is gone before the next connection looks for it.
func TestAHandoverWaitsForAStopBehindARecoverySend(t *testing.T) {
	const id = "11111111-2222-3333-4444-555555555555"
	a, b := assistantNode(t), assistantNode(t)
	residentOf(a, b)
	p := keptProc(t, a, id, "claude", func(v *procNow) {
		v.Launcher, v.Model, v.Busy = "claude", modelExecution{Model: "primary-model"}, true
	})
	sending, sent, stopped, handed := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	stubHandoverRecovery(t, a, func(n *Node, p *nodeassistant.Process, _ modelExecution) error {
		defer n.execution().Writes().Take(p.ID())()
		close(sending)
		<-sent
		return nil
	})
	if !a.recoverAssistantResult(p, true, recoveryChoiceFailure(p)) {
		t.Fatal("the failed turn did not enter recovery")
	}
	<-sending
	assistantRecoveryGapGate = func() {
		a.cancelAssistantRecovery(id)
		go func() {
			defer close(stopped)
			defer a.execution().Writes().Take(id)()
			a.stopAssistantProcess(id)
		}()
		waitForTaskGoroutine(t, "select", "node.TestAHandoverWaitsForAStopBehindARecoverySend.func")
	}
	t.Cleanup(func() { assistantRecoveryGapGate = nil })
	go func() { defer close(handed); a.handOverAssistants() }()
	waitFor(t, "the hand-over to wait, or to be over", func() bool {
		select {
		case <-handed:
			return true
		default:
			return goroutineAt("select", "keyqueue.(*Queue).Take(") && goroutineAt("select", "node.(*Node).handOverAssistants(")
		}
	})
	close(sent)
	<-stopped
	<-handed
	if taken := b.takeOverAssistants(); len(taken) != 0 || !p.Stopped() {
		t.Fatalf("the next connection goes on with a stopped conversation: %d taken over, stopped %v", len(taken), p.Stopped())
	}
}

func TestAssistantCarriedFailureWithoutFallbackEndsTurn(t *testing.T) {
	for _, name := range []string{"catalog unavailable", "catalog empty"} {
		t.Run(name, func(t *testing.T) {
			a, b := assistantNode(t), assistantNode(t)
			residentOf(a, b)
			const id = "11111111-2222-3333-4444-555555555555"
			p := keptProc(t, a, id, "claude", func(s *procNow) { s.Launcher = "claude" }, func(v *procNow) {
				v.Model, v.Busy, v.ReplyModel = modelExecution{Model: "primary-model"}, true, "primary-model"
			})
			attempts := stubHandoverRecovery(t, a, func(*Node, *nodeassistant.Process, modelExecution) error {
				t.Error("a carried failure without a fallback attempted a recovery send")
				return nil
			})
			p.MessageStarted(0, "primary-model", true)
			a.retried(p)
			assistantRecoveryModels = func(context.Context, *Node, string) (proto.LauncherModels, error) {
				attempts.look()
				if name == "catalog unavailable" {
					return proto.LauncherModels{}, errors.New("synthetic catalog unavailable")
				}
				return proto.LauncherModels{}, nil
			}
			a.handOverAssistants()
			if !a.recoverAssistantResult(p, true, "There is an issue with the selected model (primary-model). It may not exist or you may not have access to it.") {
				t.Fatal("the first failure in the handover gap was not carried")
			}
			if adopted := b.takeOverAssistants(); len(adopted) != 1 || adopted[0] != p {
				t.Fatalf("the live conversation was not adopted: %+v", adopted)
			}
			b.resumeAdoptedFailures(true)
			attempts.wait(t)
			b.mu.Lock()
			recovery, current := b.recoveries().Of(id), b.processes.Session(id)
			b.mu.Unlock()
			busy := nowOf(p).Busy
			if recovery != nil || busy {
				t.Fatal("an undeliverable carried failure left the conversation recovering")
			}
			if current != p || !p.Alive() {
				t.Fatal("fallback discovery failure replaced or stopped the handed-over process")
			}
		})
	}
}

// TestAssistantRecoveryCrossGenerationRace verifies the shared registry's n->k->reg lock order through a real gap handover (#33387).
func TestAssistantRecoveryCrossGenerationRace(t *testing.T) {
	a, b := assistantNode(t), assistantNode(t)
	residentOf(a, b)
	id := "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude", func(v *procNow) {
		v.Launcher = "claude"
		v.Model, v.Busy = modelExecution{Model: "primary-model"}, true
	})
	failure := recoveryChoiceFailure(p)
	release := make(chan struct{})
	attempts := stubHandoverRecovery(t, a, func(*Node, *nodeassistant.Process, modelExecution) error { <-release; return nil })
	a.handOverAssistants()
	var wg sync.WaitGroup
	burst := func(n int, fn func()) {
		for range n {
			wg.Add(1)
			go func() { defer wg.Done(); fn() }()
		}
	}
	burst(12, func() { _ = a.recoverAssistantResult(p, true, failure) })
	burst(1, func() { _ = b.takeOverAssistants() })
	burst(8, func() {
		for range 200 {
			_ = b.recoveries().Of(id)
		}
	})
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("concurrent gap claim/adopt/readopt deadlocked on the recovery locks")
	}
	if b.recoveries().Of(id) == nil {
		t.Fatal("the cross-generation recovery chain was lost during the concurrent handover")
	}
	close(release)
	attempts.wait(t)
}

// P1 (#33387 W5-5b): adopt binds the new owner in the owner-read/adoption-lock gap; the locked recheck forwards the gap
// failure to that owner instead of parking one adopt's snapshot passed.
func TestAssistantRecoveryForwardsGapFailureAfterAdoptionOwnerChange(t *testing.T) {
	a, b := assistantNode(t), assistantNode(t)
	residentOf(a, b)
	const id = "11111111-2222-3333-4444-555555555555"
	p := keptProc(t, a, id, "claude", func(v *procNow) {
		v.Launcher = "claude"
		v.Model, v.Busy = modelExecution{Model: "primary-model"}, true
	})
	owner := make(chan *Node, 1)
	stubHandoverRecovery(t, a, func(n *Node, _ *nodeassistant.Process, _ modelExecution) error {
		owner <- n
		return errors.New("synthetic") // exhausts the chain: finish clears busy and the row
	})
	a.handOverAssistants()
	assistantRecoveryGapGate = func() { _ = b.takeOverAssistants() }
	t.Cleanup(func() { assistantRecoveryGapGate = nil })
	_ = a.recoverAssistantResult(p, true, recoveryChoiceFailure(p))
	select {
	case got := <-owner:
		if got != b {
			t.Fatalf("gap failure ran on %p, want new owner %p", got, b)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the gap failure was not forwarded to the new owner")
	}
	waitFor(t, "recovery clears its row and busy", func() bool {
		b.mu.Lock()
		gone := b.recoveries().Of(id) == nil
		b.mu.Unlock()
		return gone && !p.Turning()
	})
}

// P2 (#33387 W5-5b): the exit of a process between two connections takes its recovery row too, else the next generation
// falsely reports the session recovering and rejects restore/rewind.
func TestAssistantKeepDiscardsRecoveryWithTheProcess(t *testing.T) {
	a, b := assistantNode(t), assistantNode(t)
	k := residentOf(a, b)
	p := fakeAssistantProc("conv", 5101, "", false, false)
	p.HoldTurn()
	a.processes.Register("conv", "", p)
	a.retried(p)
	a.handOverAssistants()
	p.WaitedFor() // the exit the moment Wait returns
	a.detachReaped(p)
	if b.recoveries().Of("conv") != nil || k.holder("conv") != nil {
		t.Fatal("the exit left the dead process or its recovery row for the next generation")
	}
}
