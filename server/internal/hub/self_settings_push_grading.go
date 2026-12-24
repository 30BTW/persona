package hub

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
)

const pushGradingSelfSettingKey = httpauth.PushGradingKey

func (h *Hub) appendScalarSelfSettings(out []selfSetting, withStore, withPush bool) []selfSetting {
	var pushOn func() bool
	var setPush func(context.Context, bool) error
	if withPush {
		pushOn, setPush = h.push.pushGradingOn, h.setPushGrading
	}
	var rd func(context.Context) (i18n.Lang, bool, error)
	var wr func(context.Context, i18n.Lang) (bool, error)
	var rm func(context.Context) (bool, error)
	var sm func(context.Context, bool) error
	if withStore {
		rd = func(c context.Context) (i18n.Lang, bool, error) {
			st, err := h.accountLanguage(c)
			return st.Locale, st.Configured, err
		}
		wr = func(c context.Context, l i18n.Lang) (bool, error) {
			_, ch, err := h.setAccountLanguage(c, l)
			return ch, err
		}
		rm, sm = h.manualRead, h.saveManualRead
	}
	add := func(k, t, a, v string, g func(context.Context) (string, error), fn func(context.Context, json.RawMessage) (string, func(context.Context) (string, error), error)) {
		out = append(out, selfSetting{key: k, title: t, about: a, value: v, get: g, set: func(c context.Context, r json.RawMessage) (*selfChange, error) {
			s, ap, err := fn(c, r)
			if err != nil {
				return nil, err
			}
			sc := &selfChange{summary: s}
			if ap != nil {
				sc.apply = func(c context.Context, _ map[string]string) (string, error) { return ap(c) }
			}
			return sc, nil
		}})
	}
	httpauth.HubSelfSettingSpecs(h.userLang, pushOn, setPush, rd, wr, h.assistantUpdated, rm, sm, add)
	if withStore {
		httpauth.OpGuardSetting(h.userLang, h.machineList, func(id string) string {
			if m := h.localMachine(id); m != nil {
				return m.cfg.ID
			}
			return id
		}, func(c context.Context, mid, method, path string, body, out any) error {
			return h.managerHTTP(c, h.machineOwner(mid), method, path, body, out)
		}, add)
	}
	return out
}
