package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The hub's plain capabilities the assistant asks for its directory and its settings (app.call, assistantwire): the
// where the knowledge base keeps its files and the hub's own settings for persona_settings (the connectors' and the
// extensions' parts are the manager's own: internal/extmgr). Nothing here knows what the
// assistant does with them.

// assistantAppCall answers the app.call methods of this file; false for the others.
func (h *Hub) assistantAppCall(ctx context.Context, from string, p assistantwire.AppCall) (json.RawMessage, bool, error) {
	var out any
	var err error
	switch p.AppID + " " + p.Method {
	case assistantwire.AppSettings + " " + assistantwire.AppSettingsCopyTarget:
		var req assistantwire.SettingsCopyRelay
		if err := json.Unmarshal(p.Params, &req); err != nil {
			return nil, true, err
		}
		out = h.forwardSettingsCopyTarget(ctx, from, req)
	case assistantwire.AppSettings + " " + assistantwire.SettingsListFiltered:
		// The hub's own settings as they are, whatever the filter: the manager matches and trims them with its own
		// (settingscatalog). That is the manager's logic; the hub links none of it (#23437).
		out = assistantwire.SettingsCatalog{Settings: h.selfCatalog()}
	case assistantwire.AppSettings + " " + assistantwire.SettingsList:
		list := h.selfCatalog()
		for _, s := range h.managerSettings(ctx, from) { // the mail accounts, the sources' own rules (the caller's)
			list = append(list, assistantwire.Setting{Key: s.Key, Title: s.Title, About: s.About, Value: s.Value, Actions: s.Actions})
		}
		out = assistantwire.SettingsCatalog{Settings: list}
	case assistantwire.AppNotify + " " + assistantwire.NotifyQuietGet:
		out = map[string]bool{"quiet": h.push.quietNow()}
	case assistantwire.AppDevices + " " + assistantwire.DevicesDescribeMethod:
		var req assistantwire.DevicesDescribe
		if err := json.Unmarshal(p.Params, &req); err != nil || len(req.Ids) > devicesDescribeMost {
			return nil, true, fmt.Errorf("devices.describe takes at most %d ids", devicesDescribeMost)
		}
		out, err = h.describeDevices(ctx, req.Ids, time.Now())
	case assistantwire.AppSettings + " " + assistantwire.AgentsDisplayGet:
		owner := h.defaultOwner(ctx)
		if from == owner {
			return json.RawMessage(`{}`), true, nil // the caller owns the settings
		}
		req := assistantwire.HTTPRequest{Method: http.MethodGet, Path: "/api/v1/agents/display-settings"}
		res, err := buswire.Call(ctx, h.managerCaller(owner), assistantwire.HTTPMethod, req)
		if err != nil {
			return nil, true, err
		}
		if res.Status != http.StatusOK {
			return nil, true, fmt.Errorf("Agents display settings returned HTTP %d", res.Status)
		}
		return res.Body, true, nil
	case assistantwire.AppSettings + " " + assistantwire.SettingsDevicePrefTargets:
		out = h.devicePrefTargets()
	case assistantwire.AppSettings + " " + assistantwire.SettingsDevicePref:
		out, err = h.relayDevicePref(ctx, p.Params)
	default:
		return nil, false, nil
	}
	if err != nil {
		return nil, true, busCodedError(err)
	}
	raw, err := json.Marshal(out)
	return raw, true, err
}

// devicesDescribeMost is how many devices one devices.describe names.
const devicesDescribeMost = 16

// describeDevices names those of ids that are the owner's signed-in devices at now (#21320): a full or read-only
// credential that is neither revoked nor expired, and not a computer's Persona Link. What it was made for is its
// kind, "other" for any kind this hub does not name.
func (h *Hub) describeDevices(ctx context.Context, ids []wireids.DeviceID, now time.Time) (assistantwire.DevicesDescribed, error) {
	out := assistantwire.DevicesDescribed{Devices: []assistantwire.OwnerDevice{}}
	if h.store == nil || len(ids) == 0 {
		return out, nil
	}
	list, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return out, err
	}
	for _, t := range list {
		if !slices.Contains(ids, wireids.DeviceID(t.ID)) || t.RevokedAt != nil || (t.ExpiresAt != nil && !t.ExpiresAt.After(now)) ||
			(t.Role != roleFull && t.Role != roleAnswer) {
			continue
		}
		kind := assistantwire.OwnerDeviceKind(t.Kind)
		if !kind.Valid() {
			kind = assistantwire.OwnerDeviceKindOther
		}
		out.Devices = append(out.Devices, assistantwire.OwnerDevice{ID: wireids.DeviceID(t.ID), Name: t.Name, Kind: kind})
	}
	return out, nil
}

// noDevice is device.call's and app.call's error for a machine the hub does not have.
func noDevice(id string) error { return fmt.Errorf("%w %q", assistantwire.ErrNoDevice, id) }
