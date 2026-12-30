package assistant

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

type stopTestEffects struct {
	stopAsked    int
	recovery     int
	inputsClosed int
	stopping     int
	letGo        int
	turnStopped  int
	forgotten    int
	lastP        *Process
}

func (e *stopTestEffects) StopAsked(string, time.Time) error { e.stopAsked++; return nil }
func (e *stopTestEffects) RecoveryCancelled(string)          { e.recovery++ }
func (e *stopTestEffects) InputsClosed(string) error         { e.inputsClosed++; return nil }
func (e *stopTestEffects) Stopping(string) *Process          { e.stopping++; return nil }
func (e *stopTestEffects) LetGo(string) *Process {
	e.letGo++
	return e.lastP
}
func (e *stopTestEffects) TurnStopped(p *Process, _ bool) { e.turnStopped++; e.lastP = p }
func (e *stopTestEffects) TasksForgotten(string)          { e.forgotten++ }

type stopTestDriver struct{}

func (stopTestDriver) Carries(string) bool { return false }
func (stopTestDriver) Interrupt(context.Context, agentexec.Binding, agentexec.InterruptRequest) (agentexec.InterruptOutcome, error) {
	return agentexec.InterruptRequested, nil
}
func (stopTestDriver) Close(context.Context, agentexec.Binding, agentexec.CloseRequest) (agentexec.CloseAnswer, error) {
	return agentexec.CloseAnswer{}, nil
}

func pinnedTarget(t *testing.T, o *Owner, id string, ef *stopTestEffects, dir *sessionexec.Directory) Target {
	t.Helper()
	target, err := o.Bind(id, NewInput(time.Time{}, stopTestDriver{}, ef, dir))
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// A recovering process found under its provisional key is published while the interrupt waits for the write lock. Once
// the lock is held it is the conversation's process and the stop goes through.
func TestPinnedInterruptStopsRecoveringProcessAfterLock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "11111111-2222-3333-4444-555555555555"
		var o Owner
		p := newProcess(agentexec.ProcessStart{ID: id, Agent: "codex"})
		o.Register("", "proc-1", p)
		snap := o.ProvisionalIdentities()
		if len(snap) != 1 || snap[0].Ref().Process() != p {
			t.Fatalf("snapshot did not carry the process ref: %+v", snap)
		}
		ref := snap[0].Ref()

		ef := &stopTestEffects{lastP: p}
		dir := sessionexec.NewDirectory()
		release := dir.Writes().Take(id)
		target := pinnedTarget(t, &o, id, ef, dir)
		done := make(chan error, 1)
		go func() {
			_, err := target.InterruptPinned(context.Background(), target.Binding(), agentexec.InterruptRequest{}, ref)
			done <- err
		}()
		synctest.Wait() // the interrupt is blocked taking the write lock
		// Publishing the session index is what the write-lock holder does before releasing.
		o.Register(id, "", p)
		release()
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("pinned interrupt: %v", err)
			}
		default:
			t.Fatal("pinned interrupt did not finish after the write lock was released")
		}
		if ef.stopAsked != 1 || ef.recovery != 1 || ef.letGo != 1 || ef.forgotten != 1 {
			t.Fatalf("effects = %+v, want one each", ef)
		}
		if !p.Stopped() {
			t.Fatal("the recovering process was not stopped")
		}
	})
}

// If the generation is replaced while the interrupt waits for the lock, it refuses after taking the lock without writing
// the stop clock, closing inputs or cancelling the new generation's recovery.
func TestPinnedInterruptRejectsReplacementWithoutSideEffects(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const id = "11111111-2222-3333-4444-555555555555"
		var o Owner
		old := newProcess(agentexec.ProcessStart{ID: id, Agent: "codex"})
		// The generation is published when the sweep runs, so a check before the lock passes and the old code writes its
		// stop side effects before waiting on the lock.
		o.Register(id, "proc-1", old)
		ref := o.ProvisionalIdentities()[0].Ref()

		ef := &stopTestEffects{}
		dir := sessionexec.NewDirectory()
		release := dir.Writes().Take(id)
		target := pinnedTarget(t, &o, id, ef, dir)
		done := make(chan error, 1)
		go func() {
			_, err := target.InterruptPinned(context.Background(), target.Binding(), agentexec.InterruptRequest{}, ref)
			done <- err
		}()
		synctest.Wait() // the interrupt is blocked taking the write lock
		next := newProcess(agentexec.ProcessStart{ID: id, Agent: "codex"})
		o.Register(id, "", next)
		release()
		synctest.Wait()
		select {
		case err := <-done:
			if !errors.Is(err, ErrStaleGeneration) {
				t.Fatalf("err = %v, want ErrStaleGeneration", err)
			}
		default:
			t.Fatal("pinned interrupt did not finish after the write lock was released")
		}
		if ef.stopAsked != 0 || ef.recovery != 0 || ef.inputsClosed != 0 || ef.letGo != 0 || ef.forgotten != 0 {
			t.Fatalf("a rejected generation changed state: %+v", ef)
		}
		if next.Stopped() {
			t.Fatal("the replacement process was stopped")
		}
	})
}

// The sweep's reference comes from the same-lock snapshot, never from a caller-built Ref.
func TestProvisionalIdentitiesCarrySnapshotRef(t *testing.T) {
	var o Owner
	p := newProcess(agentexec.ProcessStart{ID: "11111111-2222-3333-4444-555555555555"})
	o.Register("", "proc-1", p)
	got := o.ProvisionalIdentities()
	if len(got) != 1 || got[0].Ref().Process() != p || got[0].Identity().Key != "proc-1" {
		t.Fatalf("snapshot = %+v", got)
	}
}
