package models

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/i18n"
)

// terminalCooldownSetting is the stored shape of ModelTerminalCooldownKey.
type terminalCooldownSetting struct {
	// Cooldown is a Go duration string ("15m", "90s"); empty keeps the default.
	Cooldown string `json:"cooldown,omitempty"`
}

// terminalCooldownDuration resolves the active terminal-failure cooldown term: the operator env override wins,
// then the stored hub setting (cached briefly), then the built-in default. A read/decode failure keeps the last
// good resolved value or the default, so a database blip never disables protection.
func (c *Component) terminalCooldownDuration(ctx context.Context) time.Duration {
	if d := terminalCooldownFromEnv(); d > 0 {
		c.terminalCooldown.SetCooldown(d)
		return d
	}
	now := time.Now()
	c.terminalCfgMu.Lock()
	if !c.terminalCfgAt.IsZero() && now.Sub(c.terminalCfgAt) < modelTerminalConfigTTL {
		d := c.terminalCfgDur
		c.terminalCfgMu.Unlock()
		return d
	}
	c.terminalCfgMu.Unlock()

	d := ModelTerminalCooldownDefault
	if st := c.host.Store(); st != nil {
		var saved terminalCooldownSetting
		if found, err := MemoSetting(ctx, st, ModelTerminalCooldownKey, &saved); err == nil && found {
			d = parseTerminalCooldown(saved.Cooldown)
		}
	}
	c.terminalCfgMu.Lock()
	c.terminalCfgAt = now
	c.terminalCfgDur = d
	c.terminalCfgMu.Unlock()
	c.terminalCooldown.SetCooldown(d)
	return d
}

// registerTerminalCooldownRoutes exposes the configurable terminal model-unavailable cooldown term alongside the
// other /api/v1/model-config routes. The term is also set through the hub setting key directly and the
// PERSONA_MODEL_TERMINAL_COOLDOWN operator override.
func (c *Component) registerTerminalCooldownRoutes() {
	c.host.Handle("GET /api/v1/model-config/terminal-cooldown", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		d := c.terminalCooldownDuration(r.Context())
		apierr.WriteJSON(w, map[string]any{"cooldown": d.String(), "cooldown_seconds": int64(d / time.Second)})
	})
	c.host.Handle("PUT /api/v1/model-config/terminal-cooldown", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		var req terminalCooldownSetting
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		d, err := time.ParseDuration(req.Cooldown)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if d < modelTerminalCooldownMin || d > modelTerminalCooldownMax {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-models.err_invalid_terminal_cooldown"))
			return
		}
		st := c.host.Store()
		if st == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-models.err_no_database"))
			return
		}
		if err := st.PutSetting(r.Context(), ModelTerminalCooldownKey, req); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		c.terminalCfgMu.Lock()
		c.terminalCfgAt = time.Time{}
		c.terminalCfgDur = 0
		c.terminalCfgMu.Unlock()
		c.terminalCooldown.SetCooldown(d)
		apierr.WriteJSON(w, map[string]any{"cooldown": d.String(), "cooldown_seconds": int64(d / time.Second)})
	})
}
