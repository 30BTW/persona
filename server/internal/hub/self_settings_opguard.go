package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// persona_settings agents.op_guard: whether the sessions Persona starts on a machine get the 1Password CLI guard
// (the manager's devices/op_guard.go, #25340). Same as PUT /api/v1/machines/{mid}/op-guard; a change is a phone card.

const opGuardSettingKey = "agents.op_guard"

func (h *Hub) opGuardSetting() selfSetting {
	return selfSetting{key: opGuardSettingKey, title: i18n.T(h.userLang(), "hub-self_settings_opguard.title"),
		about: "per machine, whether the Agent and Assistant sessions Persona starts there are kept from calling the " +
			"1Password CLI (op) themselves: on (the default) keeps an unattended computer from waiting on a desktop " +
			"approval nobody answers; off lets an Agent run op and the owner approve it at the computer. get lists each " +
			"machine's state",
		value: `{"machine": machine id, "on": true or false}`,
		get:   h.getOpGuard, set: h.setOpGuard}
}

// opGuardState is what GET /api/v1/machines/{mid}/op-guard answers (the manager's devices/op_guard.go).
type opGuardState struct {
	On bool `json:"on"`
}

// lacksOpGuard: the node there reported Windows, where no layer of the guard exists (node/op_guard.go).
func (m *Machine) lacksOpGuard() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.info.OS == "windows"
}

func (m *Machine) readOpGuard(ctx context.Context) (bool, error) {
	var st opGuardState
	if err := m.hub.managerHTTP(ctx, m.hub.machineOwner(m.cfg.ID), http.MethodGet, "/api/v1/machines/"+m.cfg.ID+"/op-guard", nil, &st); err != nil {
		return false, fmt.Errorf("read the 1Password CLI guard: %w", err)
	}
	return st.On, nil
}

func (m *Machine) writeOpGuard(ctx context.Context, on bool) error {
	return m.hub.managerHTTP(ctx, m.hub.machineOwner(m.cfg.ID), http.MethodPut, "/api/v1/machines/"+m.cfg.ID+"/op-guard",
		map[string]any{"on": on}, nil)
}

func (h *Hub) getOpGuard(ctx context.Context) (string, error) {
	var b strings.Builder
	for _, m := range h.machinesNow() {
		if m.lacksOpGuard() {
			fmt.Fprintf(&b, "%s (%s): not available on Windows (nothing keeps Agents from running op there)\n", m.cfg.ID, m.name())
			continue
		}
		state := "unknown (its manager did not answer)"
		if on, err := m.readOpGuard(ctx); err == nil {
			state = "on (op is refused in the sessions Persona starts)"
			if !on {
				state = "off (Agents may run op; 1Password asks for approval on that computer)"
			}
		} else {
			h.logf("[%s] op guard: %v", m.cfg.ID, err)
		}
		fmt.Fprintf(&b, "%s (%s): %s\n", m.cfg.ID, m.name(), state)
	}
	if b.Len() == 0 {
		return "No machines.", nil
	}
	return b.String(), nil
}

func (h *Hub) setOpGuard(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var a struct {
		Machine string `json:"machine"`
		On      *bool  `json:"on"`
	}
	if err := json.Unmarshal(v, &a); err != nil || a.On == nil {
		return nil, errors.New(`value must be {"machine", "on"}`)
	}
	m := h.localMachine(strings.TrimSpace(a.Machine))
	if m == nil {
		return nil, fmt.Errorf("no machine %q", a.Machine)
	}
	if m.lacksOpGuard() {
		return nil, fmt.Errorf("%s runs Windows, where Persona has no 1Password CLI guard to turn on or off", m.cfg.ID)
	}
	now, err := m.readOpGuard(ctx)
	if err != nil {
		return nil, err
	}
	on := *a.On
	if now == on {
		return &selfChange{summary: fmt.Sprintf("The 1Password CLI guard is already %s on %s.", onOff(on), m.cfg.ID)}, nil
	}
	key := "hub-self_settings_opguard.turn_off"
	if on {
		key = "hub-self_settings_opguard.turn_on"
	}
	return &selfChange{summary: i18n.T(h.userLang(), key, i18n.Args{"machine": m.name()}),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if err := m.writeOpGuard(ctx, on); err != nil {
				return "", err
			}
			return fmt.Sprintf("Turned the 1Password CLI guard %s on %s. New sessions follow it; a running "+
				"session's op shim and Claude Code's check follow it at once.", onOff(on), m.cfg.ID), nil
		}}, nil
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}
