package reviews

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	WeeklySetting      = "assistant.weekly_review"
	weeklySettingsPath = "/api/v1/weekly-review/settings"
)

type WeeklyCompat struct{ host *extmgr.Manager }

func NewWeeklyCompat(host *extmgr.Manager) WeeklyCompat { return WeeklyCompat{host: host} }

func (bridge WeeklyCompat) Enabled(ctx context.Context) bool {
	if bridge.host == nil || !bridge.host.Available() {
		return false
	}
	slot, err := bridge.host.BuiltinInstallation(ctx, WeeklyID)
	return err == nil && slot.Enabled()
}

func BindWeekly(resolve func() WeeklyCompat, register func(string, http.HandlerFunc), store func() platform.Store) {
	if _, compiled := builtinext.LookupProgram(WeeklyID); !compiled {
		bindArchive(register, store)
		return
	}
	for _, route := range []string{assistantwire.WeeklyReviewsRoute, assistantwire.WeeklyReviewRoute,
		assistantwire.WeeklyReviewStartRoute, assistantwire.WeeklyReviewMeetingRoute,
		assistantwire.WeeklyReviewSettingsRoute, assistantwire.WeeklyReviewSettingsPutRoute} {
		register(route, func(out http.ResponseWriter, req *http.Request) {
			if err := resolve().forward(out, req, route); err != nil {
				apierr.Write(out, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			}
		})
	}
}

func (bridge WeeklyCompat) forward(out http.ResponseWriter, req *http.Request, route string) error {
	if bridge.host == nil {
		return storage.ErrUnavailable
	}
	slot, err := bridge.host.BuiltinInstallation(req.Context(), WeeklyID)
	if err != nil {
		return err
	}
	if !slot.Enabled() {
		switch route {
		case assistantwire.WeeklyReviewsRoute, assistantwire.WeeklyReviewRoute:
			return archive(out, req, slot.Archive)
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

type archiveRead func(context.Context, string, func([]byte) (string, int, error)) ([]byte, error)

func archive(out http.ResponseWriter, req *http.Request, load archiveRead) error {
	id := assistantwire.WeeklyReviewID(req.PathValue("id"))
	if id == "" {
		list := assistantwire.WeeklyReviewList{Reviews: []assistantwire.WeeklyReviewSummary{}}
		data, err := load(req.Context(), "index", nil)
		if err == nil && len(data) != 0 {
			err = json.Unmarshal(data, &list)
		}
		if err == nil {
			apierr.WriteJSON(out, list)
		}
		return err
	}
	if extwire.ValidReviewWeek(id.String()) {
		var review assistantwire.WeeklyReview
		data, err := load(req.Context(), "review."+id.String(), readBlobReference)
		if err == nil && len(data) != 0 {
			err = json.Unmarshal(data, &review)
		}
		if err != nil {
			return err
		}
		if review.ID == id {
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

type weeklyChange struct {
	weeklyPreview
	slot     extmgr.Installation
	revision string
}

func (bridge WeeklyCompat) PrepareSetting(ctx context.Context, raw json.RawMessage) (weeklyChange, error) {
	slot, err := bridge.host.BuiltinInstallation(ctx, WeeklyID)
	if err != nil {
		return weeklyChange{}, err
	}
	var proposal weeklyPreview
	revision, err := slot.CallJSON(ctx, http.MethodPost, weeklySettingsPath+"/preview", raw, "", &proposal)
	if err != nil {
		return weeklyChange{}, err
	}
	if revision == "" {
		return weeklyChange{}, approval.ErrNotApplied
	}
	return weeklyChange{proposal, slot, revision}, nil
}

func (change weeklyChange) CardText(lang i18n.Lang) string {
	return i18n.T(lang, "assistant-settings_tool.change_weekly_review", i18n.Args{"before": describeSetting(lang, change.Before), "after": describeSetting(lang, change.After)})
}

func (change weeklyChange) Apply(ctx context.Context) (string, error) {
	after, _ := json.Marshal(change.After)
	var saved assistantwire.WeeklyReviewSettings
	_, err := change.slot.CallJSON(ctx, http.MethodPut, weeklySettingsPath, after, change.revision, &saved)
	if errors.Is(err, extension.ErrSettingsMoved) || errors.Is(err, storage.ErrStale) {
		return "", approval.ErrStale
	}
	if err != nil {
		return "", err
	}
	result, _ := json.Marshal(saved)
	return string(result), nil
}

func (bridge WeeklyCompat) Switch(ctx context.Context, change assistantwire.ModuleSwitchUpdate, actor string) error {
	if bridge.host == nil || change.Module != WeeklyID || !change.State.Valid() {
		return extension.ErrIdentity
	}
	slot, err := bridge.host.BuiltinInstallation(ctx, WeeklyID)
	if err != nil {
		return err
	}
	return slot.SetEnabled(ctx, change.State == assistantwire.ModuleSwitchStateEnabled, actor)
}

func (bridge WeeklyCompat) Project(ctx context.Context, view *assistantwire.ModuleSwitchView, features []string) ([]string, error) {
	if bridge.host == nil {
		return nil, extension.ErrIdentity
	}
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
