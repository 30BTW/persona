package hub

import (
	"path"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (a hubActivity) OnlineNodes() []string {
	var out []string
	for _, m := range a.h.machinesNow() {
		m.mu.Lock()
		if m.online {
			out = append(out, m.cfg.ID)
		}
		m.mu.Unlock()
	}
	return out
}

// updateBusy is what a restart would interrupt: any conversation working or waiting for the user (the assistant's
// and every agent's), and a machine being redeployed. A conversation whose only cards are the assistant's ask_user
// asked without waiting or persistent exact owner-action proposals is not (#7392, #30725): no turn waits on them,
// and they outlive a restart (the manager claims them back from its record, docs/assistant/assistant.md "Asking
// without holding the turn"), so such a card does not hold the update back.
func (h *Hub) updateBusy() []busyItem {
	var out []busyItem
	pendingCards, _ := h.reported.cards.Snapshot()
	unwaited := updateprogram.UnwaitedCards(pendingCards)
	for _, m := range h.machinesNow() {
		if m.snapshot().Deploying {
			out = append(out, busyItem{MachineID: m.cfg.ID, Machine: m.name(), Title: su(h.userLang(), "busy_redeploying"), Code: busyMachineRedeploying})
		}
		m.mu.Lock()
		info := m.info
		m.mu.Unlock()
		list, archived := m.keptWhole()
		out = updateprogram.AppendBlockers(out, m.cfg.ID, m.name(), info, m.cfg.Kind == "local", h.slot != nil,
			h.slot != nil && !h.upd.nodesEnabled(), list, archived, unwaited, agentTitle)
	}
	return out
}

// idleRefusalBusy adapts the refusing machine's sessions to the pure refusal
// projection in updateprogram.
func (h *Hub) idleRefusalBusy(err error, shown []busyItem) []busyItem {
	device, reason, ok := updateprogram.IdleRefusalParts(err)
	if !ok {
		return nil
	}
	lang := h.userLang()
	var m *Machine
	if device != "" {
		m = h.machineByID(device)
	}
	name := device
	var sessions []busyItem
	if m != nil {
		name = m.name()
		if reason == "session_busy_or_unknown" {
			pendingCards, _ := h.reported.cards.Snapshot()
			cards := updateprogram.UnwaitedCards(pendingCards)
			m.mu.Lock()
			sessions = updateprogram.AppendSwitchBlockers(nil, device, name, m.sessions, cards, func(s proto.Session) string {
				if title := agentTitle(s); title != "" {
					return title
				}
				return su(lang, "broadcast_busy")
			})
			m.mu.Unlock()
		}
	}
	return updateprogram.ProjectIdleRefusal(err, shown, sessions, name, lang)
}

// agentTitle is an agent's title for the update's busy list.
func agentTitle(s proto.Session) string {
	t := transcript.Title(s.Title)
	if t == "" || t == "Claude Code" {
		t = path.Base(s.Cwd)
	}
	return clip(oneLine(t), 24)
}

// verifyIdleRoster checks the live fleet. Only the final check reserves admission. The computers of a built-in
// assistant that this update stopped have answered before (AssistantGate.Asked) and are left out.
func (h *Hub) verifyIdleRoster(reserve bool) error {
	return h.verifyIdleOf(reserve, func(owner string) bool { return owner != busAssistant || !h.assistantProc.Asked() })
}

// verifyIdleOf checks the computers whose manager is asked.
func (h *Hub) verifyIdleOf(reserve bool, asked func(owner string) bool) error {
	roster := func() ([]*Machine, error) {
		ms := h.machinesNow()
		for _, entry := range h.knownEntries() {
			if h.machineByID(entry.ID) == nil {
				return nil, updateprogram.IdleRefusal(entry.ID, "missing_from_device_roster")
			}
		}
		if len(ms) == 0 && asked(h.devicesOwner()) && !h.devicesUp() {
			return nil, updateprogram.IdleRefusal("", "device_roster_unavailable")
		}
		return slices.DeleteFunc(ms, func(m *Machine) bool { return !asked(m.ownerOrCarrier()) }), nil
	}
	return updateprogram.CheckIdleRoster(roster, func(m *Machine) updateprogram.IdleSource {
		pendingCards, _ := h.reported.cards.Snapshot()
		cards := updateprogram.UnwaitedCards(pendingCards)
		m.mu.Lock()
		defer m.mu.Unlock()
		return updateprogram.NewIdleSource(m.peer, m.connectedAt, m.info, m.owner, m.cfg.ID, m.sessions, cards,
			m.online, m.listedOnce && !time.Now().Before(m.warmUntil))
	}, func() error { return updateprogram.BusyRefusal(h.updateBusy()) }, reserve)
}
