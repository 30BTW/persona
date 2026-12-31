package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
)

// The rows of Agents → Bots (#41188). The manager keeps what each bot's row says as its computer's roster last had it,
// for the bots it found and those an endpoint in manager.json registers by hand, and their sources answer with that alone
// (agents.HeldBots). So a list asks no computer, and the apps hear of a row when it changes and only then. A computer is read
// every orcaBotsEvery, and at once when it connects or its node says its bots changed.

// orcaBotRef is one bot on one computer.
type orcaBotRef struct {
	machine string
	bot     proto.OrcaRef
}

// boundOrcaBots are the bots endpoints in manager.json register by hand, by their source's name.
func (h *Manager) boundOrcaBots() map[string]orcaBotRef {
	bound := map[string]orcaBotRef{}
	for _, e := range h.cfg.Bots.Endpoints {
		if e.BotID != "" {
			bound["bot_"+e.ID] = orcaBotRef{e.MachineID, proto.OrcaRef(e.BotID)}
		}
	}
	return bound
}

// readsOrcaBots: m's bots are read: it is there, its node can say them, and somebody wants them (with discovery off, only
// an endpoint registered by hand does).
func (h *Manager) readsOrcaBots(m *Machine) bool {
	if h.agents == nil || !m.isOnline() || !m.orcaBotsCapable() {
		return false
	}
	if h.orcaBotsOn() {
		return true
	}
	for _, ref := range h.boundOrcaBots() {
		if ref.machine == m.cfg.ID {
			return true
		}
	}
	return false
}

// orcaBotsChanged reads machine's bots now, off the caller's goroutine: its node said they changed, or it has just
// connected. What is kept of them goes by the title policy and the folder rules of now at once, also when the computer does
// not answer.
func (h *Manager) orcaBotsChanged(machine string) {
	h.agents.UpdatedBots(append(h.orcaBots.held.Retitle(machine), h.agents.RetoldBots(machine)...))
	m := h.machineByID(machine)
	if m == nil || !h.readsOrcaBots(m) {
		return
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background() // a manager that does not run (tests)
	}
	go func() {
		defer h.containPanic()
		h.readOrcaBots(ctx, m)
	}()
}

// readOrcaBots reads m's bots and brings their sources and rows in step; one that does not answer keeps its bots as they
// were. A computer is read once at a time: what is told of it meanwhile may be newer than that read, so it is read once
// more then.
func (h *Manager) readOrcaBots(ctx context.Context, m *Machine) {
	d, id := &h.orcaBots, m.cfg.ID
	for ok := d.beginRead(id); ok; ok = d.readAgain(id, ctx.Err() == nil) {
		if roster, err := h.orcaRoster(ctx, m); err == nil {
			h.keepOrcaBots(id, roster)
			h.agents.UpdatedBots(h.agents.AskBots(ctx, id))
		}
	}
}

// beginRead takes machine's read; false while one is under way, which then reads once more.
func (d *orcaBotDiscovery) beginRead(machine string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, busy := d.reading[machine]; busy {
		d.reading[machine] = true
		return false
	}
	if d.reading == nil {
		d.reading = map[string]bool{}
	}
	d.reading[machine] = false
	return true
}

// readAgain ends machine's read; true when another was asked for meanwhile (and the manager still runs): it goes on.
func (d *orcaBotDiscovery) readAgain(machine string, running bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reading[machine] && running {
		d.reading[machine] = false
		return true
	}
	delete(d.reading, machine)
	return false
}

// holdOrcaBots keeps roster as machine's last read and tells the apps of the bots whose rows changed (agents.HeldBots);
// complete: its bots are all that can be reached there now.
func (h *Manager) holdOrcaBots(machine string, roster proto.OrcaBotRoster, complete bool) {
	machineName := ""
	if m := h.localMachine(machine); m != nil {
		machineName = m.name()
	}
	d := &h.orcaBots
	d.mu.Lock()
	sources := map[proto.OrcaRef][]string{} // machine's bots that have one, by hand or found
	for name, ref := range h.boundOrcaBots() {
		if ref.machine == machine {
			sources[ref.bot] = append(sources[ref.bot], name)
		}
	}
	for name, reg := range d.found {
		if reg.MachineID == machine {
			sources[proto.OrcaRef(reg.BotID)] = append(sources[proto.OrcaRef(reg.BotID)], name)
		}
	}
	changed := d.held.Hold(machine, machineName, roster, complete, sources)
	d.mu.Unlock()
	h.agents.UpdatedBots(append(changed, h.agents.RetoldBots(machine)...))
}
