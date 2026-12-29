// Package retired keeps the saved values of switches nothing reads any more, so an older build finds them after a
// downgrade and a settings document from one decodes and is written back whole.
//
//persona:layer library
package retired

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	TasksKernel    preference `json:"tasks_kernel,omitzero"`
	SettingsV2     preference `json:"settings_v2,omitzero"`
	IntegrationsV2 *bool      `json:"integrations_v2,omitempty"`
	// CollaborationRoleCatalog is the retired parallel role catalog (#32131). The live roles of /model-roles are the one
	// source now (docs/assistant/collaboration-roles.md).
	CollaborationRoleCatalog []assistantwire.CollaborationRoleConfig `json:"collaboration_role_catalog,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Hide leaves the Labs switches of two finished features out of a view.
func (s *Settings) Hide() { s.v.SettingsV2, s.v.IntegrationsV2 = preference{}, nil }

// preference distinguishes an omitted Labs preference from an explicit opt-out.
type preference struct{ saved, on bool }

func (p preference) MarshalJSON() ([]byte, error) {
	if !p.saved {
		return []byte("null"), nil
	}
	return json.Marshal(p.on)
}

func (p *preference) UnmarshalJSON(data []byte) error {
	var enabled *bool
	if err := json.Unmarshal(data, &enabled); err != nil {
		return err
	}
	*p = preference{saved: enabled != nil, on: enabled != nil && *enabled}
	return nil
}
