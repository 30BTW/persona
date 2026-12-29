// Package featurechoice keeps the owner's feature channel and every stored feature choice: the shared UI Labs and the
// trials with a setting of their own. featurechanneladapt decides from them what each feature is.
//
//persona:layer application
package featurechoice

import (
	"encoding/json"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/featurechannel"
	"github.com/nwverse/persona/server/internal/assistant/featurechannel/featurechanneladapt"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is a segment of the flat assistant profile. The zero Settings follows the stable channel and holds no choice.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	assistantwire.UILabs
	featurechanneladapt.Record
	// LabsSeen is the set of experiment ids acknowledged on any client of this assistant.
	LabsSeen []string `json:"labs_seen,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On reports whether f is on for the owner's channel, for a manager that runs the Health module.
func (s Settings) On(f featurechannel.Feature) bool {
	return featurechanneladapt.FromSettings(s.v.Channel(), s.v.UILabs, s.v.Record, featurechannel.ModuleHealth()).On(f)
}

// Channels is what GET /api/v1/assistant says about the channel, health saying whether the Health module runs.
func (s Settings) Channels(health bool) assistantwire.FeatureChannels {
	return featurechanneladapt.Channels(s.v.UILabs, s.v.Record, health)
}

// Labs are the shared UI choices.
func (s Settings) Labs() assistantwire.UILabs { return s.v.UILabs }

// EditLabs changes them; an error from edit changes nothing.
func (s *Settings) EditLabs(edit func(*assistantwire.UILabs) error) error {
	labs := s.v.UILabs
	if err := edit(&labs); err != nil {
		return err
	}
	s.v.UILabs = labs
	return nil
}

// Channel is the stored channel name, "" while the owner chose none.
func (s Settings) Channel() string { return s.v.FeatureChannel }

// SaveChannel replaces it.
func (s *Settings) SaveChannel(channel string) { s.v.FeatureChannel = channel }

// trial is the stored choice of a feature with a setting of its own.
func (s *Settings) trial(name string) **bool {
	switch name {
	case "covered_by_task":
		return &s.v.CoveredByTask
	case "agents_highlights":
		return &s.v.AgentsHighlights
	case "timeline_highlights":
		return &s.v.TimelineHighlights
	case "readable_work_rows":
		return &s.v.ReadableWorkRows
	case "collaboration_roles":
		return &s.v.CollaborationRoles
	case "workspace_checkpoint_rewind":
		return &s.v.WorkspaceCheckpointRewind
	case "intelligent_ui_v1":
		return &s.v.IntelligentUIV1
	case "visual_answers_lane2b":
		return &s.v.VisualAnswersLane2B
	case "worktree_build_cache":
		return &s.v.WorktreeBuildCache
	case "health_strength_atlas":
		return &s.v.HealthStrengthAtlas
	case "sidebar_derived_nav":
		return &s.v.SidebarDerivedNav
	}
	panic("featurechoice: no trial " + name)
}

// Trials are the features with a setting of their own, by its name.
func Trials() []string {
	return []string{"covered_by_task", "agents_highlights", "timeline_highlights", "readable_work_rows", "collaboration_roles", "workspace_checkpoint_rewind",
		"intelligent_ui_v1", "visual_answers_lane2b", "worktree_build_cache", "health_strength_atlas", "sidebar_derived_nav"}
}

// Trial is a copy of the saved choice for a trial, or of what a request carries; nil when there is none.
func (s Settings) Trial(name string) *bool {
	if on := *s.trial(name); on != nil {
		return new(*on)
	}
	return nil
}

// Try saves the choice for a trial; nil returns it to following the channel.
func (s *Settings) Try(name string, on *bool) { *s.trial(name) = on }

// Tries reports whether a request makes a choice for any trial.
func (s Settings) Tries() bool {
	return slices.ContainsFunc(Trials(), func(name string) bool { return *s.trial(name) != nil })
}

// Apply saves the trials a request makes a choice for. The channel and the shared UI choices have writes of their own.
func (s *Settings) Apply(request Settings) {
	for _, name := range Trials() {
		settingshape.Take(s.trial(name), *request.trial(name))
	}
}

// Edit applies a channel and per-feature edit, or fails and changes nothing (featurechanneladapt.Edit).
func (s *Settings) Edit(e assistantwire.FeatureEdit) error {
	labs, record, err := featurechanneladapt.Edit(s.v.UILabs, s.v.Record, e)
	if err == nil {
		s.v.UILabs, s.v.Record = labs, record
	}
	return err
}

// stages is what the manager records about the features when it starts (featurechanneladapt.SeeStages), by member name;
// nil when the stored settings already say so.
func (s Settings) stages() map[string]any {
	next := featurechanneladapt.SeeStages(s.v.UILabs, s.v.Record)
	if maps.Equal(next.FeatureSeenStage, s.v.FeatureSeenStage) && slices.Equal(next.FeatureKeptPrevious, s.v.FeatureKeptPrevious) {
		return nil
	}
	return map[string]any{"feature_seen_stage": next.FeatureSeenStage, "feature_kept_previous": next.FeatureKeptPrevious}
}
