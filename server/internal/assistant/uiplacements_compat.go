package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
	"github.com/nwverse/persona/server/internal/assistant/navprefs/navprefshttp"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/uiplacements/uiplacementshttp"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
)

const navigationKey = navprefshttp.Key

type navigationChangedEvent struct {
	Type string `json:"type"`
	navprefs.Record
}

func (s *Service) navigationRoutes() {
	navprefshttp.Routes(s.handle, func() navprefshttp.Store { return s.store() }, &s.navMu, func(ctx context.Context, changed navprefs.Record) {
		s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: changed})
	}, func(ctx context.Context) bool {
		return s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule)
	})
}

// Older clients automatically add unrecognized cards and sidebar pages. A declaration marked default-hidden belongs
// only to the placement contract, regardless of which client reads these original feeds.
func legacyUIPlacementFeed(places []extmgr.UIPlace) []extmgr.UIPlace {
	return slices.DeleteFunc(places, func(place extmgr.UIPlace) bool {
		return place.DefaultHidden && (place.Placement == "overview_card" || place.Placement == "nav_page")
	})
}

// showInSidebar puts keys in the navigation record's shown (and takes them out of hidden), and tells the apps
// (views/pages_events.go's showPagesInSidebar). Keys there already change nothing; the owner's later arrangement is
// theirs.
func (s *Service) showInSidebar(ctx context.Context, keys []string) error {
	st := s.store()
	if st == nil {
		return errors.New("the sidebar's arrangement needs a database")
	}
	s.navMu.Lock()
	defer s.navMu.Unlock()
	var n navprefs.Record
	if _, err := st.Setting(ctx, navigationKey, &n); err != nil {
		return err
	}
	updated, err := n.ShowPages(keys)
	if err != nil || !updated {
		return err
	}
	if err := st.PutSetting(ctx, navigationKey, n); err != nil {
		return err
	}
	changed := navprefs.Record{Pages: n.Pages}
	if s.moduleKernel(ctx).Loaded(modapi.PersonalTodosModule) {
		changed = changed.SplitView()
	}
	s.broadcastEvent(ctx, navigationChangedEvent{Type: "navigation", Record: changed})
	return nil
}

func (s *Service) resolvedMainBackgroundFolded(ctx context.Context, profileFold bool) bool {
	return uiplacementshttp.ResolveLegacyFoldFor(ctx, s.hello(ctx), s.managerIdentity(), s.uiPlacementsStore(), profileFold)
}

func (s *Service) applyLegacyBackgroundFold(ctx context.Context, v *Settings, write settings.ProfileEdit, target *bool) (func(context.Context), error) {
	return uiplacementshttp.ApplyProfileLegacyFold(ctx, s.hello(ctx), s.managerIdentity(), settings.GuardedReader(write), write.Stage, s.publishPlacements, &v.MainBackgroundFolded, target)
}

func (s *Service) setMainBackgroundFolded(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	saved, autoSwitch := s.settings(ctx), s.reversibleSettingsEnabled(ctx)
	auto := autoSwitch || s.hello(ctx).Assistant.InternalFleetAutonomy
	prep, batchEdit, err := settings.PrepareBackgroundFoldSetting[Settings, storedSettings](ctx, raw, auto, autoSwitch, s.mainBackgroundFolded, reversibleSettingJSON(saved.MainBackgroundFolded), func(v Settings) json.RawMessage { return reversibleSettingJSON(v.MainBackgroundFolded) }, func(v *Settings, on bool) { v.MainBackgroundFolded = &on }, s.autoApproveReversibleSettings, func() bool { return s.store() != nil }, uiplacementshttp.BackgroundFoldLoader(s.hello(ctx), s.managerIdentity(), s.uiPlacementsStore(), s.publishPlacements, quietOn(saved.MainBackgroundFolded), raw, auto, settings.NewAdoptedFoldInput), func(ctx context.Context, fn func(*Settings, settings.ProfileEdit) error, check func(Settings) error) error {
		_, err := s.updateProfile(ctx, fn, profileEditOptions{check: check})
		return err
	}, func(ctx context.Context, v *Settings, write settings.ProfileEdit, target *bool, expectedRaw json.RawMessage, fixedRev string, staleErr error) (func(context.Context), error) {
		return uiplacementshttp.ApplyProfileLegacyFoldWithRevision(ctx, s.hello(ctx), s.managerIdentity(), settings.GuardedReader(write), write.Stage, s.publishPlacements, &v.MainBackgroundFolded, target, expectedRaw, fixedRev, staleErr)
	}, s.settingsChanged)
	if err != nil {
		return nil, err
	}
	ch := s.preparedOwnChange(ctx, prep)
	ch.batchEdit = batchEdit
	return ch, nil
}
