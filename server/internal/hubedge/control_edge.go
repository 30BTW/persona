//go:build unix

package hubedge

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/acceptloop"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/osproc"
)

var slotNameRe = lazyre.New(`^[a-z0-9][a-z0-9_-]{0,31}$`)

func validSlotName(name string) error {
	if !slotNameRe.MatchString(name) {
		return errors.New("slot name must match [a-z0-9][a-z0-9_-]{0,31}")
	}
	return nil
}

// listenControl serves `personad hub switch` on the control socket: owner only (0600 in a 0700 directory), the same
// trust as the hub's own files. A socket file nobody answers on is a dead edge's and is replaced.
func (e *edge) listenControl() (net.Listener, error) {
	if c, err := net.DialTimeout("unix", e.o.Control, time.Second); err == nil {
		_ = c.Close()
		return nil, errors.New("another edge answers on " + e.o.Control)
	}
	_ = os.Remove(e.o.Control)
	ln, err := osproc.Listen("unix", e.o.Control)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(e.o.Control, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	go acceptloop.Run(e.ctx, ln, e.acceptLogf, func(c net.Conn) { go e.serveControl(c) })
	return ln, nil
}

func (e *edge) serveControl(c net.Conn) {
	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = c.Close()
		}
	}()
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var m Msg
	br := bufio.NewReader(c)
	line, err := br.ReadBytes('\n')
	if err != nil || json.Unmarshal(line, &m) != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	w := &lineWriter{w: c}
	switch m.T {
	case MsgStatus:
		gate := e.o.AdmitStart != nil && e.o.AdmitSwitch != nil
		st := Msg{
			T:             MsgStatus,
			Proto:         Proto,
			Edge:          e.o.Version,
			RecoveryGate:  gate,
			Controlled:    gate,
			ExternalSlots: e.o.ExternalSlots,
			Held:          e.isHeld(),
		}
		if gate && e.o.ClaimActivationRollback != nil && e.o.RestoreUpdate != nil {
			st.CutoverProto = CutoverProto
		}
		if e.o.ExternalSlots {
			st.StandbySlots = e.standbySnapshot()
		}
		if p := e.current(); p != nil {
			h := p.helloMsg()
			st.Version, st.Build, st.PID, st.Slot, st.Binary = h.Version, h.Build, p.PID(), p.name, p.binary
		}
		_ = w.send(st)
	case MsgRegister:
		if !e.o.ExternalSlots {
			_ = w.send(Msg{T: MsgRegistered, OK: false, Reason: "edge is not running in external-slots mode"})
			return
		}
		if err := validSlotName(m.Slot); err != nil {
			_ = w.send(Msg{T: MsgRegistered, OK: false, Reason: err.Error()})
			return
		}
		req := regReq{m: m, conn: c, br: br, done: make(chan error, 1)}
		select {
		case e.regs <- req:
			err = <-req.done
		case <-e.ctx.Done():
			err = errors.New("the edge is stopping")
		}
		if err != nil {
			_ = w.send(Msg{T: MsgRegistered, OK: false, Reason: err.Error()})
			return
		}
		keepOpen = true
	case MsgHold, MsgUnhold:
		req := holdReq{hold: m.T == MsgHold, done: make(chan error, 1)}
		select {
		case e.holds <- req:
			err = <-req.done
		case <-e.ctx.Done():
			err = errors.New("the edge is stopping")
		}
		done := Msg{T: MsgDone, OK: err == nil}
		if err != nil {
			done.Reason = err.Error()
		}
		if p := e.current(); p != nil {
			h := p.helloMsg()
			done.Slot, done.Version, done.Build = p.name, h.Version, h.Build
		}
		_ = w.send(done)
	case MsgSwitch:
		if m.Kind == "" {
			m.Kind = KindDeploy
		}
		var err error
		if m.TargetSlot != "" {
			if !e.o.ExternalSlots {
				err = errors.New("target slot switching requires external-slots mode")
			} else {
				err = validSlotName(m.TargetSlot)
			}
		} else {
			err = validBinary(m.Binary)
			if err == nil && m.Prev != "" {
				err = validBinary(m.Prev)
			}
		}
		if err == nil {
			r := switchReq{m: m, done: make(chan error, 1), progress: func(phase string) { _ = w.send(Msg{T: MsgProgress, Phase: phase}) }}
			select {
			case e.reqs <- r:
				err = <-r.done
			case <-e.ctx.Done():
				err = errors.New("the edge is stopping")
			}
		}
		done := Msg{T: MsgDone, OK: err == nil}
		if err != nil {
			done.Reason = err.Error()
		}
		if p := e.current(); p != nil {
			h := p.helloMsg()
			done.Slot, done.Version, done.Build = p.name, h.Version, h.Build
		}
		_ = w.send(done)
	}
}
