package assistant

import (
	"context"
	"iter"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// *Service is every component's platform.Base: each method forwards to the Service method of the same name, so a
// component reaches the store, the hub and the log without *Service. A component's Host adapter embeds *Service and
// adds only what the component takes from elsewhere. Nothing here holds logic: a change of behaviour goes in the
// method it forwards to.
var _ platform.Base = (*Service)(nil)

func (s *Service) Store() Store                                  { return s.store() }
func (s *Service) Lang(ctx context.Context) i18n.Lang            { return s.lang(ctx) }
func (s *Service) Location(ctx context.Context) *time.Location   { return s.location(ctx) }
func (s *Service) Hello(ctx context.Context) assistantwire.Hello { return s.hello(ctx) }
func (s *Service) Call(ctx context.Context, device, method string, params, out any) error {
	return s.call(ctx, device, method, params, out)
}
func (s *Service) AppCall(ctx context.Context, app, method string, params, out any) error {
	return s.appCall(ctx, app, method, params, out)
}
func (s *Service) Session(ctx context.Context, machine, id string) (proto.Session, bool) {
	return s.session(ctx, machine, id)
}
func (s *Service) Sessions(ctx context.Context, machine string) ([]proto.Session, error) {
	return s.sessions(ctx, machine)
}
func (s *Service) Device(ctx context.Context, id string) (assistantwire.Device, bool) {
	return s.device(ctx, id)
}
func (s *Service) Devices(ctx context.Context) []assistantwire.Device     { return s.devices(ctx) }
func (s *Service) Publish(ctx context.Context)                            { s.publish(ctx) }
func (s *Service) Event(ctx context.Context, ev map[string]any)           { s.event(ctx, ev) }
func (s *Service) Push(ctx context.Context, n assistantwire.Notification) { s.push(ctx, n) }
func (s *Service) RunCtx() context.Context                                { return s.runCtx() }
func (s *Service) Logf(format string, args ...any)                        { s.logf(format, args...) }
func (s *Service) WebBase(ctx context.Context) string                     { return s.webBase(ctx) }

// settingsHost connects settings operations to their existing profile and model owners.
type settingsHost struct{ *Service }

var _ settings.Host = settingsHost{}

func (h settingsHost) CopyManager() assistantwire.ManagerID {
	return assistantwire.ManagerID(h.managerIdentity())
}
func (v *Settings) copyPreferences() settings.CopyPreferences {
	return settings.CopyPreferences{
		assistantwire.CopyMainTasksQuiet:             settings.BindCopyPreference(&v.MainTasksQuiet, quietOn(v.MainTasksQuiet)),
		assistantwire.CopySupervisedTasksQuietUnread: settings.BindCopyPreference(&v.SupervisedTasksQuietUnread, v.supervisedTasksQuietUnreadOn()),
		assistantwire.CopyMainBackgroundFolded:       settings.BindCopyPreference(&v.MainBackgroundFolded, quietOn(v.MainBackgroundFolded)),
		assistantwire.CopyRecentTaskChats:            settings.BindCopyPreference(&v.RecentTaskChats, v.RecentTaskChats != nil && *v.RecentTaskChats),
		assistantwire.CopyIdleAutoCompact:            settings.BindCopyPreference(&v.IdleAutoCompact, idleAutoCompactOf(*v)),
	}
}
func (h settingsHost) ReadCopyPreferences(ctx context.Context) (settings.CopyPreferences, bool, error) {
	v, ok := h.savedSettings(ctx)
	if !ok {
		return nil, false, errAssistantSettingsUnread
	}
	return v.copyPreferences(), v.SettingsV2.enabled(), nil
}
func (h settingsHost) UpdateCopyPreferences(ctx context.Context, fn func(settings.CopyPreferences, bool) error) error {
	_, err := h.updateSettings(ctx, func(v *Settings) error { return fn(v.copyPreferences(), v.SettingsV2.enabled()) })
	return err
}
func (h settingsHost) CopySettingsChanged(ctx context.Context) {
	h.broadcastEvent(context.WithoutCancel(ctx), assistantwire.SettingsChangedEvent{Type: assistantwire.SettingsChangedEventType, Manager: h.CopyManager()})
	h.settingsChanged(ctx)
}
func (h settingsHost) RelayCopyTarget(ctx context.Context, req assistantwire.SettingsCopyRelay) (assistantwire.SettingsCopyOutcome, error) {
	var out assistantwire.SettingsCopyOutcome
	err := h.appCall(ctx, assistantwire.AppSettings, assistantwire.AppSettingsCopyTarget, req, &out)
	return out, err
}

func (h settingsHost) ManagerSettings(ctx context.Context) iter.Seq[assistantwire.Setting] {
	return func(yield func(assistantwire.Setting) bool) {
		for _, s := range h.managedOwnSettings(ctx) {
			if !yield(s.Setting) {
				return
			}
		}
	}
}

func (h settingsHost) ListExtensionSettings(ctx context.Context, filter assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error) {
	if ext, ok := h.ext.(interface {
		ListExtensionSettings(context.Context, assistantwire.SettingsFilter) (assistantwire.SettingsCatalog, error)
	}); ok {
		return ext.ListExtensionSettings(ctx, filter)
	}
	return assistantwire.SettingsCatalog{}, nil
}

func (h settingsHost) SkipLegacySetting(key string) bool { return moduleSettingKeys[key] }

func (h settingsHost) RunHubSetting(ctx context.Context, call assistantwire.ToolCall) proto.ToolResult {
	return h.appTool(ctx, AppSettings, call, call.Arguments)
}

func (h settingsHost) AskSetting(ctx context.Context, card proto.Interaction) (proto.Resolution, error) {
	return h.ask(ctx, card)
}

func (h settingsHost) WaitSetting(ctx context.Context, card proto.Interaction, op approvalops.Operation) (approvalops.Outcome, error) {
	return h.waitPreparedCard(ctx, card, op)
}

func (h settingsHost) EnsureSettingsReadable(ctx context.Context) error {
	return h.ensureSettingsReadable(ctx)
}

func (h settingsHost) UpdateLabsSeen(ctx context.Context, update func([]string) ([]string, error)) ([]string, error) {
	saved, err := h.updateSettings(ctx, func(v *Settings) error {
		var err error
		v.LabsSeen, err = update(v.LabsSeen)
		return err
	})
	return saved.LabsSeen, err
}

func (h settingsHost) BroadcastLabsSeen(ctx context.Context, event assistantwire.LabsSeenEvent) {
	h.broadcastEvent(ctx, event)
}

func (h settingsHost) ReadTierProfiles(ctx context.Context) (int64, []assistantwire.ModelProfile, error) {
	h.models().LockModels()
	defer h.models().UnlockModels()
	ps, err := h.models().ModelProfilesLocked(ctx)
	return ps.Revision, ps.Profiles, err
}

func (h settingsHost) ListTierProfiles(ctx context.Context) (string, []assistantwire.ModelProfile, error) {
	v, err := h.models().ModelProfilesView(ctx)
	if err != nil {
		return "", nil, err
	}
	profiles := make([]assistantwire.ModelProfile, 0, len(v.Profiles))
	for _, p := range v.Profiles {
		profiles = append(profiles, p.ModelProfile)
	}
	return v.Active, profiles, nil
}

func (h settingsHost) SaveTierProfiles(ctx context.Context, edit func(int64, []assistantwire.ModelProfile, time.Time) ([]string, error)) (string, error) {
	return h.models().SaveTierProfiles(ctx, edit)
}

func (h settingsHost) CheckEditedTiers(tiers map[string]assistantwire.ModelTier, edited string, before *assistantwire.ModelTier) error {
	if err := models.CheckModelTiers(tiers); err != nil {
		return err
	}
	if tier, ok := tiers[edited]; ok {
		return models.CheckTierModel(edited, tier, before)
	}
	return nil
}

func (h settingsHost) ManagedTierLaunchers(ctx context.Context) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		for _, l := range h.models().StoredLaunchers(ctx) {
			if !yield(l.Name, l.Kind != "api" || models.MessagesAPI(l.API)) {
				return
			}
		}
	}
}

func (h settingsHost) ComputerTierLaunchers(ctx context.Context, refresh bool) []string {
	var names []string
	for _, m := range h.models().ZshrcLaunchers(ctx, refresh) {
		for _, l := range m.Launchers {
			names = append(names, l.Name)
		}
	}
	return names
}

func (h settingsHost) TierPermissionModes(ctx context.Context, launcher string) []string {
	return h.models().PermissionModesForLauncher(ctx, "", launcher, nil)
}
