package hub

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/changelogwire"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/update"
)

const changelogAutoPopupKey = "hub.changelog_auto_popup"

type hubChangelog struct {
	history   update.DeploymentFiles
	summaries update.ChangelogSummaryCache
}

// changelogRoutes is the white-box registration seam; route registration, decoding, response assembly and error
// mapping live in hub/updateprogram behind ChangelogDeps.
func (h *Hub) changelogRoutes(api *http.ServeMux) {
	updateprogram.RegisterChangelogRoutes(api, h.changelogDeps())
}

func (h *Hub) changelogDeps() updateprogram.ChangelogDeps {
	return updateprogram.ChangelogDeps{
		FullOwner: func(r *http.Request) bool {
			p := principalOf(r.Context())
			return p.Role == roleFull && p.Extension == ""
		},
		RequestLang: h.requestLang,
		AutoPopup:   h.changelogAutoPopup,
		Head:        func() string { return update.DeployedHead(h.version, h.build.Commit) },
		DataDir:     func() string { return h.cfg.dir },
		History:     func() *update.DeploymentFiles { return &h.changelog.history },
		Summary: func(path string, count int, start bool, generate func(context.Context) (assistantwire.ChangelogSummaryDraft, error)) (assistantwire.ChangelogSummaryDraft, bool) {
			return h.changelog.summaries.Lookup(path, count, start, h.deployCtx, generate, h.logf)
		},
		Summarize: func(ctx context.Context, input assistantwire.ChangelogSummaryInput) (assistantwire.ChangelogSummaryDraft, error) {
			return buswire.Call(ctx, h.managerCaller(h.defaultOwner(ctx)), assistantwire.ChangelogSummaryMethod, input)
		},
		Settings: changelogSettingsCatalog,
		ReadToggle: func(ctx context.Context, key string) (bool, bool) {
			if h.store == nil {
				return false, false
			}
			switch key {
			case readSettingsKey:
				enabled, err := h.manualRead(ctx)
				return enabled, err == nil
			case changelogAutoPopupKey:
				enabled, err := h.changelogAutoPopup(ctx)
				return enabled, err == nil
			default:
				return false, false
			}
		},
		SaveAutoPopup: func(ctx context.Context, enabled bool) error {
			if h.store == nil {
				return errors.New("hub settings unavailable")
			}
			return h.store.PutSetting(ctx, changelogAutoPopupKey, enabled)
		},
	}
}

func (h *Hub) changelogAutoPopup(ctx context.Context) (bool, error) {
	if h.store == nil {
		return false, errors.New("hub settings unavailable")
	}
	var enabled bool
	found, err := h.store.Setting(ctx, changelogAutoPopupKey, &enabled)
	return err == nil && (!found || enabled), err
}

// Every entry pairs an existing Settings v2 location with a server-owned key. Only reviewed Hub boolean
// preferences with no external side effects have a direct toggle. Keep new entries on the Settings page by default.
var changelogSettingsCatalog = []updateprogram.ChangelogSetting{
	{Key: readSettingsKey, Description: "Leave conversations unread until you mark them as read", SettingsPath: "/settings/hub#read-group", Action: changelogwire.Toggle, LocalToggle: true},
	{Key: changelogAutoPopupKey, Description: "Automatically show what's new after a Hub upgrade", SettingsPath: "/settings/hub#hub-version", Action: changelogwire.Toggle, LocalToggle: true, Popup: true},
	{Key: assistantwire.OrchestrationPolicySettingKey, Description: "Choose how independently the assistant can orchestrate work", SettingsPath: "/settings/automation#orchestration-policy", Action: changelogwire.OpenSettings},
	{Key: assistantwire.AgentCommunicationSettingKey, Description: "Allow owner-confirmed grants for agents to communicate", SettingsPath: "/settings/safety#outbound-messages", Action: changelogwire.OpenSettings},
	{Key: assistantwire.StandingAuthSettingKey, Description: "Review grants for computers, directories and outward messages", SettingsPath: "/settings/safety#standing-authorizations", Action: changelogwire.OpenSettings},
}
