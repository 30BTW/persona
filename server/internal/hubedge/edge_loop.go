//go:build unix

package hubedge

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

var errUpdateRecovery = errors.New("update recovery failed")

// startAgain has the loop start binary as the serving slot, after the backoff the failures so far earn.
func (e *edge) startAgain(binary string) {
	e.retryBinary = binary
	e.retry = time.After(backoff(e.failures))
}

func (e *edge) supervise() error {
	defer e.stop()
	for {
		if e.ctx.Err() != nil {
			return nil
		}
		p := e.current()
		var msgs <-chan Msg
		var exited <-chan struct{}
		if p != nil {
			msgs, exited = p.msgs, p.exited
		}
		var confirm <-chan time.Time
		if e.confirmBy != nil {
			confirm = e.confirmBy.C
		}
		select {
		case <-e.ctx.Done():
			return nil
		case m, ok := <-msgs:
			if !ok {
				if e.ctx.Err() != nil {
					return nil
				}
				<-p.exited
				continue // exited, next round
			}
			if e.ctx.Err() != nil {
				return nil
			}
			if err := e.fromActive(p, m); err != nil {
				return err
			}
		case <-exited:
			e.setActive(nil)
			e.hold()
			if p.external || e.o.ExternalSlots {
				e.clearConfirm()
				if e.ctx.Err() != nil {
					return nil
				}
				e.logf("hub edge: external slot %s disconnected; holding connections until next slot activates", p.name)
				continue
			}
			if p.exitCode == RespawnCode {
				e.clearConfirm()
			}
			if e.ctx.Err() != nil {
				return nil
			}
			if p.exitCode == RespawnCode {
				e.logf("hub edge: slot %s asked to be started again", p.name)
				e.failures = 0
			} else {
				e.logf("hub edge: slot %s exited (code %d); starting it again", p.name, p.exitCode)
				if time.Since(p.started) > time.Minute {
					e.failures = 0
				}
				e.failures++
			}
			if e.failures >= maxFailedStarts {
				if e.confirmBy != nil && e.o.RestoreUpdate != nil {
					if err := e.unconfirmed(); err != nil {
						return err
					}
					if e.current() != nil || e.retry != nil {
						continue
					}
				}
				return fmt.Errorf("hub edge: the hub exited %d times in a row", e.failures)
			}
			e.startAgain(p.binary)
		case <-e.retry:
			binary := e.retryBinary
			e.retry = nil
			e.retryBinary = ""
			if e.ctx.Err() != nil {
				return nil
			}
			np, err := e.startActive(binary)
			if err != nil {
				if errors.Is(err, errUpdateRecovery) {
					return err
				}
				if e.ctx.Err() != nil {
					return nil
				}
				e.failures++
				e.logf("hub edge: the hub did not start: %v", err)
				if e.failures >= maxFailedStarts {
					if e.confirmBy != nil && e.o.RestoreUpdate != nil {
						if uerr := e.unconfirmed(); uerr != nil {
							return uerr
						}
						if e.current() != nil || e.retry != nil {
							continue
						}
					}
					return fmt.Errorf("hub edge: the hub did not start %d times in a row: %w", e.failures, err)
				}
				e.startAgain(binary)
				continue
			}
			e.setActive(np)
		case reg := <-e.regs:
			if e.ctx.Err() != nil {
				reg.done <- e.ctx.Err()
				return nil
			}
			reg.done <- e.handleRegister(reg)
		case h := <-e.holds:
			if e.ctx.Err() != nil {
				h.done <- e.ctx.Err()
				return nil
			}
			h.done <- e.handleHold(h)
		case ev := <-e.extEvents:
			if e.ctx.Err() != nil {
				return nil
			}
			e.handleExtEvent(ev)
		case r := <-e.reqs:
			if e.ctx.Err() != nil {
				r.done <- e.ctx.Err()
				return nil
			}
			if r.m.TargetSlot != "" || e.o.ExternalSlots {
				err := e.switchExternal(r)
				r.done <- err
				if errors.Is(err, errUpdateRecovery) {
					return err
				}
				continue
			}
			if p == nil {
				r.done <- errors.New("no hub is serving right now (it is being started again)")
				continue
			}
			err := e.switchTo(r)
			r.done <- err
			if errors.Is(err, errUpdateRecovery) {
				return err
			}
		case <-confirm:
			if err := e.unconfirmed(); err != nil {
				return err
			}
		}
	}
}

func backoff(failures int) time.Duration {
	d := time.Second
	for i := 1; i < failures && d < 30*time.Second; i++ {
		d *= 2
	}
	return d
}

// fromActive handles what the serving slot says on its own.
func (e *edge) fromActive(p *proc, m Msg) error {
	switch m.T {
	case MsgSwitch:
		err := validBinary(m.Binary)
		if err == nil && m.Prev != "" {
			err = validBinary(m.Prev)
		}
		if err != nil {
			p.send(Msg{T: MsgSwitchFailed, Reason: err.Error()})
			return nil
		}
		if err := e.switchTo(switchReq{m: m, from: p, progress: func(string) {}}); err != nil {
			if errors.Is(err, errUpdateRecovery) {
				return err
			}
			if e.ctx.Err() == nil && p.alive() && e.current() == p {
				p.send(Msg{T: MsgSwitchFailed, Reason: err.Error()})
			}
		}
	case MsgConfirmed:
		if e.confirmBy != nil {
			e.logf("hub edge: the update to build %d is confirmed", e.confirmBuild)
		}
		e.clearConfirm()
	}
	return nil
}

func (e *edge) clearConfirm() {
	if e.confirmBy != nil {
		e.confirmBy.Stop()
		e.confirmBy = nil
	}
}

// switchTo replaces the active slot by r's binary: the new one starts as a standby and checks itself while the old
// one serves; only then are connections held back, the old one released, the new one activated, and the route moved.
// A new binary that does not start leaves the old one serving; one that fails while taking over is replaced by the
// binary that ran before (r's Prev, else the old slot's).
func (e *edge) switchTo(r switchReq) error {
	m, old := r.m, e.current()
	if e.o.AdmitSwitch != nil {
		if err := e.o.AdmitSwitch(m); err != nil {
			return err
		}
	}
	progress := r.progress
	if progress == nil {
		progress = func(string) {}
	}
	e.logf("hub edge: switching to %s (%s)", m.Binary, m.Kind)
	progress("starting")
	green, err := e.spawn(m.Binary, true)
	if err != nil {
		return fmt.Errorf("start %s: %w", m.Binary, err)
	}
	err = e.await(green, MsgHello, e.o.StandbyWait)
	if err == nil {
		h := green.helloMsg()
		if h.Proto < 1 {
			err = errors.New("it does not speak the edge's protocol")
		} else if m.Expect != 0 && h.Build != m.Expect {
			err = fmt.Errorf("it is build %d, not %d", h.Build, m.Expect)
		}
	}
	if err == nil {
		err = e.await(green, MsgStandby, e.o.StandbyWait)
	}
	if err != nil {
		e.kill(green)
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		e.logf("hub edge: %s did not start: %v; slot %s goes on", m.Binary, err, nameOf(old))
		return fmt.Errorf("the new hub did not start: %w", err)
	}
	if e.ctx.Err() != nil {
		e.kill(green)
		return e.ctx.Err()
	}
	progress("handing over")
	e.hold()
	e.clearConfirm()
	e.release(old)
	e.setActive(nil)
	if e.ctx.Err() != nil {
		e.kill(green)
		return e.ctx.Err()
	}
	green.send(Msg{T: MsgActivate})
	if err := e.awaitActivation(green, m.Controlled); err != nil {
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		if errors.Is(err, errUpdateRecovery) {
			return err
		}
		back := m.Prev
		if m.Kind == KindUpdate && e.o.RestoreUpdate != nil {
			b, ok, restoreErr := e.o.RestoreUpdate(m.Expect, err)
			if restoreErr != nil {
				e.logf("hub edge: restoration failed; recovery retained: %v", restoreErr)
				return fmt.Errorf("%w: %w", errUpdateRecovery, restoreErr)
			}
			if ok {
				back = b // the update's files are back as they were: the binary at its path is the old one again
			}
		}
		if e.ctx.Err() != nil {
			return e.ctx.Err()
		}
		if back == "" && old != nil {
			back = old.binary
		}
		e.logf("hub edge: %s did not take over: %v; going back to %s", m.Binary, err, back)
		progress("going back")
		np, berr := e.startActive(back)
		if berr != nil {
			if errors.Is(berr, errUpdateRecovery) {
				return berr
			}
			if e.ctx.Err() != nil {
				return e.ctx.Err()
			}
			// Nothing serves: the edge's loop starts it again, as after a crash (hold stays on meanwhile).
			e.logf("hub edge: %s did not start either: %v", back, berr)
			e.failures++
			e.startAgain(back)
			return fmt.Errorf("the new hub did not take over (%v), and %s did not start again (%v)", err, back, berr)
		}
		e.setActive(np)
		return fmt.Errorf("the new hub did not take over: %w; back on the one before", err)
	}
	e.setActive(green)
	h := green.helloMsg()
	e.logf("hub edge: slot %s serving (%s, build %d)", green.name, h.Version, h.Build)
	if m.Kind == KindUpdate {
		e.confirmBuild = m.Expect
		e.confirmBy = time.NewTimer(e.o.ConfirmWait)
	}
	progress("serving")
	return nil
}

func nameOf(p *proc) string {
	if p == nil {
		return "-"
	}
	return p.name
}

// unconfirmed: the slot an update started did not confirm it in time (it hangs, or cannot tell): what ran before is
// put back and runs again, the way the old watchdog did it (update-watch).
func (e *edge) unconfirmed() error {
	build := e.confirmBuild
	e.clearConfirm()
	if e.ctx.Err() != nil || e.o.RestoreUpdate == nil {
		return nil
	}
	binary, ok, err := e.o.RestoreUpdate(build, nil)
	if err != nil {
		if p := e.current(); errors.Is(err, ErrUpdateCommitted) && build != 0 && p != nil && p.helloMsg().Build == build && p.alive() {
			e.logf("hub edge: build %d committed; keeping slot %s serving while it confirms", build, p.name)
			return nil
		}
		e.logf("hub edge: restoration failed; recovery retained: %v", err)
		return fmt.Errorf("%w: %w", errUpdateRecovery, err)
	}
	if !ok || e.ctx.Err() != nil {
		return nil // confirmed, rolled back, or shutting down meanwhile
	}
	e.logf("hub edge: the update to build %d was not confirmed within %s: going back", build, e.o.ConfirmWait)
	e.retry = nil
	e.retryBinary = ""
	e.failures = 0
	if e.current() == nil {
		np, berr := e.startActive(binary)
		if berr != nil {
			if errors.Is(berr, errUpdateRecovery) {
				return berr
			}
			if e.ctx.Err() != nil {
				return nil
			}
			e.logf("hub edge: going back: %v", berr)
			e.failures++
			e.startAgain(binary)
			return nil
		}
		e.setActive(np)
		return nil
	}
	if err := e.switchTo(switchReq{m: Msg{T: MsgSwitch, Binary: binary, Kind: KindRollback}}); err != nil {
		if errors.Is(err, errUpdateRecovery) {
			return err
		}
		e.logf("hub edge: going back: %v", err)
	}
	return nil
}

// stop ends the edge: the listeners first (with socket activation, new connections wait in the socket for the next
// edge), then the serving slot and any registered external standbys.
func (e *edge) stop() {
	e.clearConfirm()
	for _, ln := range e.o.Listeners {
		_ = ln.Close()
	}
	e.mu.Lock()
	p := e.active
	starting := e.startingActive
	e.startingActive = nil
	var standbys []*proc
	for k, sp := range e.standbys {
		standbys = append(standbys, sp)
		delete(e.standbys, k)
	}
	e.holdLocked()
	e.mu.Unlock()
	if p != nil {
		e.logf("hub edge: stopping slot %s", p.name)
		e.release(p)
	}
	if starting != nil {
		e.release(starting)
	}
	for _, sp := range standbys {
		e.release(sp)
	}
}

func (e *edge) handleRegister(req regReq) error {
	name := req.m.Slot
	e.mu.Lock()
	for k, sp := range e.standbys {
		if !sp.alive() {
			delete(e.standbys, k)
		}
	}
	if e.startingActive != nil && !e.startingActive.alive() {
		e.startingActive = nil
	}
	if (e.active != nil && e.active.name == name && e.active.alive()) ||
		(e.startingActive != nil && e.startingActive.name == name) ||
		e.standbys[name] != nil {
		e.mu.Unlock()
		return fmt.Errorf("slot %s is already registered", name)
	}
	standby := req.m.Standby || e.active != nil || e.startingActive != nil
	p := e.newExternalProc(name, req.m, req.conn, req.br)
	if err := p.Send(Msg{T: MsgRegistered, Proto: Proto, Slot: name, Standby: standby, Sockets: p.sockets, OK: true}); err != nil {
		e.mu.Unlock()
		e.kill(p)
		return fmt.Errorf("write registered reply: %w", err)
	}
	if !standby {
		e.startingActive = p
		e.mu.Unlock()
		e.logf("hub edge: external slot %s registered as active (pid %d)", name, p.PID())
		go e.watchExternalStarting(p)
		return nil
	}
	if e.standbys == nil {
		e.standbys = map[string]*proc{}
	}
	e.standbys[name] = p
	e.mu.Unlock()
	e.logf("hub edge: external slot %s registered as standby (pid %d)", name, p.PID())
	go e.watchExternalStandby(p)
	return nil
}

func (e *edge) watchExternalStarting(p *proc) {
	send := func(ev extEvent) {
		select {
		case e.extEvents <- ev:
		case <-e.ctx.Done():
		}
	}
	for {
		select {
		case m, ok := <-p.msgs:
			if !ok {
				<-p.exited
				send(extEvent{slot: p, err: errors.New("disconnected before ready")})
				return
			}
			switch m.T {
			case MsgHello:
				p.setHello(m)
			case MsgFailed:
				send(extEvent{slot: p, err: errors.New(m.Reason)})
				return
			case MsgReady:
				send(extEvent{slot: p, ready: true})
				return
			}
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *edge) watchExternalStandby(p *proc) {
	defer close(p.standbyCh)
	for {
		select {
		case m, ok := <-p.msgs:
			if !ok {
				<-p.exited
				e.removeStandby(p.name, p)
				return
			}
			switch m.T {
			case MsgHello:
				p.setHello(m)
			case MsgStandby:
				p.standbyReady.Store(true)
				h := p.helloMsg()
				e.logf("hub edge: external slot %s standby ready (%s, build %d)", p.name, h.Version, h.Build)
				return
			case MsgFailed:
				e.mu.Lock()
				p.failReason = m.Reason
				e.mu.Unlock()
				e.logf("hub edge: external slot %s self-check failed: %s", p.name, m.Reason)
				return
			}
		case <-e.ctx.Done():
			return
		}
	}
}

func (e *edge) handleExtEvent(ev extEvent) {
	e.mu.Lock()
	if e.startingActive == ev.slot {
		e.startingActive = nil
	}
	e.mu.Unlock()
	if ev.ready {
		if e.current() == nil && ev.slot.alive() {
			e.setActive(ev.slot)
			h := ev.slot.helloMsg()
			e.logf("hub edge: external slot %s serving (%s, build %d)", ev.slot.name, h.Version, h.Build)
		} else {
			e.kill(ev.slot)
		}
		return
	}
	e.logf("hub edge: external slot %s failed to start: %v", ev.slot.name, ev.err)
	e.kill(ev.slot)
}

func (e *edge) handleHold(h holdReq) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if h.hold {
		e.holdLocked()
		if e.active != nil {
			e.active.MarkReleased()
		}
		return nil
	}
	if e.active == nil {
		return errors.New("cannot unhold: no active slot is serving")
	}
	e.active.released.Store(false)
	e.unholdLocked()
	return nil
}

func (e *edge) removeStandby(name string, target *proc) {
	e.mu.Lock()
	if e.standbys[name] == target {
		delete(e.standbys, name)
	}
	e.mu.Unlock()
}

func (e *edge) switchExternal(r switchReq) error {
	target := r.m.TargetSlot
	if target == "" {
		return errors.New("target slot name is required in external-slots mode")
	}
	progress := r.progress
	if progress == nil {
		progress = func(string) {}
	}
	e.mu.Lock()
	green := e.standbys[target]
	if green != nil && !green.alive() {
		delete(e.standbys, target)
		green = nil
	}
	e.mu.Unlock()
	if green == nil {
		return fmt.Errorf("standby slot %q is not registered", target)
	}
	progress("waiting standby")
	waitTimer := time.NewTimer(e.o.StandbyWait)
	select {
	case <-green.standbyCh:
		waitTimer.Stop()
	case <-waitTimer.C:
		e.removeStandby(target, green)
		e.kill(green)
		return fmt.Errorf("standby slot %s did not complete self-check within %s", target, e.o.StandbyWait)
	case <-e.ctx.Done():
		waitTimer.Stop()
		return e.ctx.Err()
	}
	if !green.standbyReady.Load() || !green.alive() {
		e.mu.Lock()
		reason := green.failReason
		if e.standbys[target] == green {
			delete(e.standbys, target)
		}
		e.mu.Unlock()
		e.kill(green)
		if reason == "" {
			reason = "slot exited before becoming ready"
		}
		return fmt.Errorf("standby slot %s failed self-check: %s", target, reason)
	}
	e.removeStandby(target, green)
	progress("handing over")
	e.hold()
	e.clearConfirm()
	if old := e.current(); old != nil {
		e.release(old)
		e.setActive(nil)
	}
	if e.ctx.Err() != nil {
		e.kill(green)
		return e.ctx.Err()
	}
	if err := green.Send(Msg{T: MsgActivate}); err != nil {
		e.kill(green)
		return fmt.Errorf("send activate to slot %s: %w", green.name, err)
	}
	if err := e.awaitActivation(green, r.m.Controlled); err != nil {
		if !errors.Is(err, errUpdateRecovery) {
			e.kill(green)
		}
		return fmt.Errorf("slot %s did not take over: %w", green.name, err)
	}
	e.setActive(green)
	h := green.helloMsg()
	e.logf("hub edge: external slot %s serving (%s, build %d)", green.name, h.Version, h.Build)
	progress("serving")
	return nil
}

func validBinary(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("%q is not an absolute path", path)
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not an executable file", path)
	}
	return nil
}
