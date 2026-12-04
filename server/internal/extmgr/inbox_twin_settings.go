package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const inboxTwinKey = "inbox.agent.enabled"

var (
	errInboxTwinReadOnly = i18n.Err("hub-self_settings.inbox_twin_read_only")
	errInboxTwinValue    = i18n.Err("hub-self_settings.inbox_twin_value")
)

type inboxTwinSetting struct {
	Enabled         bool   `json:"enabled"`
	Source          string `json:"source"`
	Writable        bool   `json:"writable"`
	RestartRequired bool   `json:"restart_required"`
}

func (h *Manager) inboxTwin(ctx context.Context) (inboxTwinSetting, error) {
	out := inboxTwinSetting{Source: "config", Writable: h.store != nil}
	if h.cfg != nil {
		out.Enabled = h.cfg.Inbox.Agent.Enabled
	}
	if h.store != nil {
		var override *bool
		found, err := h.store.Setting(ctx, inboxTwinKey, &override)
		if err != nil {
			return inboxTwinSetting{}, err
		}
		if found && override != nil {
			out.Enabled, out.Source = *override, "database"
		}
	}
	return out, nil
}

// Keep writes and notifications in order, so a quick off/on still returns unfinished work before handling resumes.
func (h *Manager) setInboxTwin(ctx context.Context, enabled bool) (inboxTwinSetting, error) {
	if h.store == nil {
		return inboxTwinSetting{}, errInboxTwinReadOnly
	}
	h.inbox.twinMu.Lock()
	defer h.inbox.twinMu.Unlock()
	if err := h.store.PutSetting(ctx, inboxTwinKey, enabled); err != nil {
		return inboxTwinSetting{}, err
	}
	// A client that disconnects after the commit must still wake the assistant.
	notifyCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := buswire.Call(notifyCtx, assistantCaller(h.callAssistant), assistantwire.InboxTwinChangedMethod,
		assistantwire.InboxTwinChanged{Enabled: enabled}); err != nil {
		h.logf("inbox: notifying the assistant of the AI twin setting: %v", err)
		h.kickInbox()
	}
	return inboxTwinSetting{Enabled: enabled, Source: "database", Writable: true}, nil
}

func (h *Manager) inboxTwinSettingsRoutes(api *http.ServeMux) {
	api.HandleFunc("GET /api/v1/settings/inbox-twin", h.inboxTwinSettingsHTTP)
	api.HandleFunc("PUT /api/v1/settings/inbox-twin", h.inboxTwinSettingsHTTP)
}

func (h *Manager) inboxTwinSettingsHTTP(w http.ResponseWriter, r *http.Request) {
	p := principalOf(r.Context())
	if p.Role != roleFull || p.Paired || p.Extension != "" {
		writeErr(w, http.StatusForbidden, i18n.Err("hub-self_settings.inbox_twin_full_access"))
		return
	}
	ctx := r.Context()
	var state inboxTwinSetting
	var err error
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		state, err = h.inboxTwin(ctx)
	} else {
		var in struct {
			Enabled *bool `json:"enabled"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			writeBodyErr(w, err, errInboxTwinValue)
			return
		}
		var extra json.RawMessage
		if err := dec.Decode(&extra); err != io.EOF || in.Enabled == nil {
			writeBodyErr(w, err, errInboxTwinValue)
			return
		}
		state, err = h.setInboxTwin(ctx, *in.Enabled)
	}
	if errors.Is(err, errInboxTwinReadOnly) {
		writeErrCode(w, http.StatusServiceUnavailable, "inbox_twin_read_only", errInboxTwinReadOnly)
		return
	}
	if err != nil {
		h.logf("inbox: AI twin setting: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "inbox_twin_unavailable", i18n.Err("hub-self_settings.inbox_twin_unavailable"))
		return
	}
	writeJSON(w, state)
}

func (h *Manager) setInboxTwinSetting(ctx context.Context, v json.RawMessage) (*selfChange, error) {
	var enabled *bool
	if err := json.Unmarshal(v, &enabled); err != nil || enabled == nil {
		return nil, errInboxTwinValue
	}
	l := h.userLang()
	title := ss(l, "title_inbox_twin")
	current, err := h.inboxTwin(ctx)
	if err != nil {
		return nil, err
	}
	if current.Enabled == *enabled {
		return &selfChange{summary: ss(l, "no_change", i18n.Args{"title": title})}, nil
	}
	if !current.Writable {
		return nil, errInboxTwinReadOnly
	}
	before, after := strconv.FormatBool(current.Enabled), strconv.FormatBool(*enabled)
	return &selfChange{
		summary:        changeSummary(l, title, before, after),
		preview:        &settingPreview{before: before, after: after},
		proposalDigest: settingProposalDigest(inboxTwinKey, "set", before, after),
		apply: func(ctx context.Context, _ map[string]string) (string, error) {
			if _, err := h.setInboxTwin(ctx, *enabled); err != nil {
				return "", err
			}
			return ss(l, "inbox_twin_saved"), nil
		},
	}, nil
}
