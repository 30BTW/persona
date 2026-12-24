package devices

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The 1Password CLI guard (#17679, #25340; docs/extensions/secret-providers.md "The CLI in the sessions Persona
// starts"): the Agent and Assistant sessions Persona starts on a machine get an environment and a PATH shim that keep
// `op` from opening a desktop approval, and Claude Code's PreToolUse gate refuses `op` in Bash. On an unattended Mac
// that keeps a session from waiting on a dialog nobody answers; at a desk where the owner wants to approve `op`
// themselves, it leaves no way to. So each machine has a switch: on unless the owner turned it off. A node of an older
// hub, which never says, keeps the guard on.

// opGuardKey is where a machine's choice is kept (the hub's settings table).
func opGuardKey(machine string) string { return "op_guard/" + machine }

// opGuard is whether the sessions Persona starts on the machine get the 1Password CLI guard: what the user chose,
// else on.
func (m *Machine) opGuard(ctx context.Context) bool {
	if m.d.opts.Store != nil {
		var on bool
		if ok, err := m.d.opts.Store.Setting(ctx, opGuardKey(m.cfg.ID), &on); ok && err == nil {
			return on
		}
	}
	return true
}

// setOpGuard stores the machine's choice and hands it to the node, as configureNode does when it connects. It reaches
// the sessions started from then on, the gate at once, and the shim of a running session at its next `op`.
func (m *Machine) setOpGuard(ctx context.Context, on bool) error {
	if m.d.opts.Store == nil {
		return i18n.Err("devices-api.no_store")
	}
	if err := m.d.opts.Store.PutSetting(ctx, opGuardKey(m.cfg.ID), on); err != nil {
		return err
	}
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	// What is stored when this goes out, not on: of two flips at once, the node ends on the one kept. m.call adds the
	// directories (withClaudeDirs), so the node keeps the ones it was given.
	if err := m.call(call, "node.configure", map[string]any{"op_guard": m.opGuard(call)}, nil); err != nil {
		m.d.logf("[%s] configure op guard: %v", m.cfg.ID, err)
	}
	return nil
}

// opGuardState is what GET / PUT /api/v1/machines/{mid}/op-guard answer: the setting in force.
type opGuardState struct {
	On bool `json:"on"`
}

// getOpGuard: GET /api/v1/machines/{mid}/op-guard.
func (d *Devices) getOpGuard(w http.ResponseWriter, r *http.Request, m *Machine) {
	writeJSON(w, opGuardState{On: m.opGuard(r.Context())})
}

// putOpGuard: PUT /api/v1/machines/{mid}/op-guard {"on": bool}. Stored while the machine is offline too (sent when it
// connects).
func (d *Devices) putOpGuard(w http.ResponseWriter, r *http.Request, m *Machine) {
	var in struct {
		On *bool `json:"on"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.On == nil {
		writeErr(w, http.StatusBadRequest, i18n.Err("devices-api.need_on"))
		return
	}
	if err := m.setOpGuard(r.Context(), *in.On); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, opGuardState{On: m.opGuard(r.Context())})
}
