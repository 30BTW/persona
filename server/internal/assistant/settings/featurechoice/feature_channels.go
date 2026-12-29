package featurechoice

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel/featurechanneladapt"
	"github.com/nwverse/persona/server/internal/assistant/settings/modulevalues"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// AcceptEdit checks a profile patch's feature channel and per-feature choices before anything is written, health
// saying whether the manager runs the Health module (featurechanneladapt.Check), and refuses a choice the same patch
// also sets through its own setting (feature_set_twice). It writes the refusal, 409 for a removed feature and 400
// otherwise, and says false.
func AcceptEdit(w http.ResponseWriter, sent func(name string) bool, e assistantwire.FeatureEdit, health bool) bool {
	rejection, refused := assistantwire.FeatureEditRejection{}, false
	var modules []featurechannel.Module
	if health {
		modules = append(modules, featurechannel.ModuleHealth())
	}
	featurechanneladapt.Check(e, modules...).Match(func(r assistantwire.FeatureEditRejection) { rejection, refused = r, true }, func() {})
	for _, id := range slices.Sorted(maps.Keys(e.FeatureOverrides)) {
		if !refused && sent(id) {
			rejection, refused = assistantwire.FeatureEditRejection{Code: "feature_set_twice", Feature: id}, true
		}
	}
	if !refused {
		return true
	}
	status, args := http.StatusBadRequest, i18n.Args{"id": rejection.Feature}
	if rejection.Removed {
		status = http.StatusConflict
	}
	var err error
	switch rejection.Code {
	case "unknown_feature_channel":
		err = i18n.Err("assistant-profile.unknown_feature_channel")
	case "unknown_feature":
		err = i18n.Err("assistant-profile.unknown_feature", args)
	case "feature_removed":
		err = i18n.Err("assistant-profile.feature_removed", args)
	case "feature_set_through_ui_labs":
		err = i18n.Err("assistant-profile.feature_set_through_ui_labs", args)
	case "feature_set_twice":
		err = i18n.Err("assistant-profile.feature_set_twice", args)
	case "feature_module_off":
		err = modulevalues.Unavailable(rejection.Feature)
	default:
		err = i18n.Err("assistant-profile.feature_not_per_manager", args)
	}
	apierr.WriteCode(w, status, rejection.Code, err)
	return false
}

type profileStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, v any) error
}

// SeeStages records, once on start, the stage this manager sees for each feature and the previous behaviors it
// keeps (featurechanneladapt.SeeStages), in the assistant settings stored under key. Only feature_seen_stage and
// feature_kept_previous change, and only when they differ; a store without settings is left alone. changed runs after
// a write, and a failure is logged and leaves the settings as they were.
func SeeStages(ctx context.Context, st profileStore, key string, changed func(), logf func(string, ...any)) {
	var stored map[string]json.RawMessage
	found, err := st.Setting(ctx, key, &stored)
	if err != nil || !found {
		if err != nil {
			logf("assistant: settings: recording feature stages: %v", err)
		}
		return
	}
	var typed Settings
	raw, err := json.Marshal(stored)
	if err == nil {
		err = json.Unmarshal(raw, &typed)
	}
	if err != nil {
		logf("assistant: settings: recording feature stages: %v", err)
		return
	}
	stages := typed.stages()
	if stages == nil {
		return
	}
	for name, value := range stages {
		if stored[name], err = json.Marshal(value); err != nil {
			logf("assistant: settings: recording feature stages: %v", err)
			return
		}
	}
	if err := st.PutSetting(ctx, key, stored); err != nil {
		logf("assistant: settings: recording feature stages: %v", err)
		return
	}
	changed()
}
