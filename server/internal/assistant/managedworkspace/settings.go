package managedworkspace

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
	"github.com/nwverse/persona/server/internal/workspacenaming"
)

// Settings are the owner's naming rules for prepared workspaces: a segment of the flat assistant profile. They are used
// only by explicit backend preparation.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	WorkspaceRules workspacenaming.Rules `json:"workspace_rules,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Rules are the saved rules; an empty member is the system default.
func (s Settings) Rules() workspacenaming.Rules { return s.v.WorkspaceRules }

// SetRules saves rules workspacenaming.Patch returned.
func (s *Settings) SetRules(rules workspacenaming.Rules) { s.v.WorkspaceRules = rules }

// Patch changes the members raw sets.
func (s *Settings) Patch(raw json.RawMessage) error {
	rules, err := workspacenaming.Patch(s.v.WorkspaceRules, raw)
	if err == nil {
		s.v.WorkspaceRules = rules
	}
	return err
}
