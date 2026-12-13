package reviews

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/settingcard"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	WeeklySetting      = "assistant.weekly_review"
	weeklySettingsPath = "/api/v1/weekly-review/settings"
)

type WeeklyCompat struct{ host *extmgr.Manager }

func NewWeeklyCompat(host *extmgr.Manager) WeeklyCompat { return WeeklyCompat{host: host} }

func (bridge WeeklyCompat) Bind(register func(string, func(http.ResponseWriter, *http.Request))) {
	for _, route := range []string{assistantwire.WeeklyReviewsRoute, assistantwire.WeeklyReviewRoute,
		assistantwire.WeeklyReviewStartRoute, assistantwire.WeeklyReviewMeetingRoute,
		assistantwire.WeeklyReviewSettingsRoute, assistantwire.WeeklyReviewSettingsPutRoute} {
		register(route, func(out http.ResponseWriter, req *http.Request) {
			if err := bridge.forward(out, req, route); err != nil {
				apierr.Write(out, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			}
		})
	}
}

func (bridge WeeklyCompat) forward(out http.ResponseWriter, req *http.Request, route string) error {
	slot, err := bridge.host.BuiltinInstallation(req.Context(), WeeklyID)
	if err != nil {
		return err
	}
	if !slot.Enabled() {
		switch route {
		case assistantwire.WeeklyReviewsRoute, assistantwire.WeeklyReviewRoute:
			return archive(out, req, slot)
		case assistantwire.WeeklyReviewStartRoute:
			out.Header().Set("Allow", "GET, HEAD")
			out.WriteHeader(http.StatusMethodNotAllowed)
		default:
			http.NotFound(out, req)
		}
		return nil
	}
	if req.Method == http.MethodPost || req.Method == http.MethodPut {
		roles := req.Header.Values(assistantwire.RoleHeader)
		if req.Header.Get(assistantwire.ExtensionHeader) != "" || len(roles) > 0 && (len(roles) != 1 || strings.TrimSpace(roles[0]) != "full") {
			apierr.Write(out, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return nil
		}
	}
	_, path, _ := strings.Cut(route, " ")
	if strings.Contains(path, "{id}") {
		id := req.PathValue("id")
		if !extwire.ValidReviewWeek(id) {
			apierr.Write(out, http.StatusNotFound, i18n.Err("http-status.not_found"))
			return nil
		}
		path = strings.Replace(path, "{id}", id, 1)
	}
	var limit int64
	switch route {
	case assistantwire.WeeklyReviewMeetingRoute:
		limit = 1 << 10
	case assistantwire.WeeklyReviewSettingsPutRoute:
		limit = 8 << 10
	}
	var data []byte
	if limit > 0 {
		data, err = io.ReadAll(http.MaxBytesReader(out, req.Body, limit))
		if err != nil {
			if errors.As(err, new(*http.MaxBytesError)) {
				apierr.Write(out, http.StatusRequestEntityTooLarge, i18n.Err("http-status.too_large"))
			} else {
				apierr.Write(out, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
			}
			return nil
		}
	}
	forward := req.Clone(req.Context())
	forward.Header.Del("If-Match")
	forward.Body, forward.ContentLength, forward.TransferEncoding = io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
	return slot.Dispatch(out, forward, path)
}

func readBlobReference(data []byte) (string, int, error) {
	var ref reviewBlob
	err := json.Unmarshal(data, &ref)
	return ref.Handle, ref.Bytes, err
}

func archive(out http.ResponseWriter, req *http.Request, slot extmgr.Installation) error {
	load := func(ctx context.Context, key string) (json.RawMessage, error) {
		if key == modapi.WeeklyReviewIndexKey {
			return slot.Archive(ctx, key, nil)
		}
		return slot.Archive(ctx, key, readBlobReference)
	}
	id := assistantwire.WeeklyReviewID(req.PathValue("id"))
	if id == "" {
		list, err := modapi.ReadWeeklyReviewList(req.Context(), load)
		if err == nil {
			apierr.WriteJSON(out, list)
		}
		return err
	}
	if extwire.ValidReviewWeek(id.String()) {
		review, found, err := modapi.ReadWeeklyReview(req.Context(), load, id)
		if err != nil {
			return err
		}
		if found && review.ID == id {
			review.Meeting = nil
			apierr.WriteJSON(out, review)
			return nil
		}
	}
	apierr.Write(out, http.StatusNotFound, i18n.Err("http-status.not_found"))
	return nil
}

func (bridge WeeklyCompat) Setting(ctx context.Context) (assistantwire.WeeklyReviewSettings, error) {
	var effective assistantwire.WeeklyReviewSettings
	slot, err := bridge.host.BuiltinInstallation(ctx, WeeklyID)
	if err == nil {
		_, err = slot.CallJSON(ctx, http.MethodGet, weeklySettingsPath, nil, "", &effective)
	}
	return effective, err
}

type weeklyPreview struct {
	Before assistantwire.WeeklyReviewSettings `json:"before"`
	After  assistantwire.WeeklyReviewSettings `json:"after"`
}

func describeSetting(lang i18n.Lang, value assistantwire.WeeklyReviewSettings) string {
	say := func(key string) string { return i18n.T(lang, "assistant-settings_tool.weekly_review_"+key) }
	state := say("off")
	if value.Enabled {
		state = say("on")
	}
	var sources []string
	for _, source := range []struct {
		key string
		on  bool
	}{
		{"todos", value.Sources.Todos}, {"assistant", value.Sources.Assistant}, {"conversations", value.Sources.Conversations},
		{"agents", value.Sources.Agents}, {"chats", value.Sources.Chats}, {"knowledge", value.Sources.Knowledge},
	} {
		if source.on {
			sources = append(sources, say("source_"+source.key))
		}
	}
	if len(sources) == 0 {
		sources = append(sources, say("source_none"))
	}
	return i18n.T(lang, "assistant-settings_tool.weekly_review_line", i18n.Args{
		"state": state, "weekday": say("weekday_" + strconv.Itoa(value.Weekday%7)), "time": value.Time,
		"sources": strings.Join(sources, "+"), "call": say("call_" + string(value.Call)),
	})
}

type settingApprover interface {
	AskSetting(context.Context, proto.Interaction) (proto.Resolution, error)
	WaitSetting(context.Context, proto.Interaction, approval.Operation) (approval.Outcome, error)
}

func (bridge WeeklyCompat) ChangeSetting(ctx context.Context, raw json.RawMessage, call assistantwire.ToolCall, approver settingApprover) (string, error) {
	slot, err := bridge.host.BuiltinInstallation(ctx, WeeklyID)
	if err != nil {
		return "", err
	}
	var proposal weeklyPreview
	revision, err := slot.CallJSON(ctx, http.MethodPost, weeklySettingsPath+"/preview", raw, "", &proposal)
	if err != nil {
		return "", err
	}
	if revision == "" {
		return "", approval.ErrNotApplied
	}
	before, _ := json.Marshal(proposal.Before)
	after, _ := json.Marshal(proposal.After)
	if proposal.Before == proposal.After {
		return string(before), nil
	}
	lang := i18n.From(ctx)
	title := settings.ManagerEntry(WeeklySetting, []string{"get", "set"}).Title
	preview := settings.NewPreview(settings.RedactJSONForPreview(before), settings.RedactJSONForPreview(after), "")
	now := time.Now().UTC()
	card := proto.Interaction{
		ID: "ix_" + rand.Text(), MachineID: call.MachineID, SessionID: call.SessionID, SessionTitle: "Persona",
		Kind: proto.IxPermission, ToolName: settings.ToolName, DecisionClass: proto.SettingDecisionClass(WeeklySetting, "set", false),
		ToolInput: settings.CardToolInput(settings.ToolName, WeeklySetting, title, "set", raw, preview, false),
		CreatedAt: now, ExpiresAt: now.Add(15 * time.Minute),
	}
	card.Summary = i18n.T(lang, "assistant-settings_tool.change_weekly_review", i18n.Args{"before": describeSetting(lang, proposal.Before), "after": describeSetting(lang, proposal.After)}) +
		settingcard.Text(ctx, lang, title, WeeklySetting, card.DecisionClass, false)
	return settings.Confirm(ctx, approver, card, approval.Operation{
		Replacement: card.MachineID + "\x00" + card.SessionID + "\x00setting\x00" + WeeklySetting,
		Denied:      string(before), Unanswered: approval.WaitingText,
		Apply: func(apply context.Context, _ proto.Resolution) (string, error) {
			var saved assistantwire.WeeklyReviewSettings
			_, err := slot.CallJSON(apply, http.MethodPut, weeklySettingsPath, after, revision, &saved)
			if errors.Is(err, extension.ErrSettingsMoved) || errors.Is(err, storage.ErrStale) {
				return "", approval.ErrStale
			}
			if err != nil {
				return "", err
			}
			result, _ := json.Marshal(saved)
			return string(result), nil
		},
	})
}

func (bridge WeeklyCompat) Switch(ctx context.Context, change assistantwire.ModuleSwitchUpdate, actor string) error {
	if change.Module != WeeklyID || !change.State.Valid() {
		return extension.ErrIdentity
	}
	slot, err := bridge.host.BuiltinInstallation(ctx, WeeklyID)
	if err != nil {
		return err
	}
	return slot.SetEnabled(ctx, change.State == assistantwire.ModuleSwitchStateEnabled, actor)
}

func (bridge WeeklyCompat) Project(ctx context.Context, view *assistantwire.ModuleSwitchView, features []string) ([]string, error) {
	rows, err := bridge.host.CapabilityExtensions(ctx)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.ID != WeeklyID || row.Provider.Module != WeeklyID || !row.Provider.HotAlias {
			continue
		}
		loaded := row.Provider.Loaded
		view.Loaded = withAlias(view.Loaded, WeeklyID, loaded)
		view.HotReload = withAlias(view.HotReload, WeeklyID, true)
		view.Disabled = withAlias(view.Disabled, WeeklyID, !loaded)
		view.Enabled = withAlias(view.Enabled, WeeklyID, false)
		return withAlias(features, "module."+WeeklyID, loaded), nil
	}
	return nil, extension.ErrIdentity
}

func withAlias(values []string, id string, present bool) []string {
	result := slices.DeleteFunc(slices.Clone(values), func(value string) bool { return value == id })
	if present {
		result = append(result, id)
		slices.Sort(result)
	}
	return result
}
