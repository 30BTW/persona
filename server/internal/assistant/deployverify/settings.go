package deployverify

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says whether external deployment verifiers are asked: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	ExternalDeployVerifiers *bool `json:"external_deploy_verifiers,omitempty"`
}

// Key is the setting as persona_settings names it.
const Key = "assistant.delivery.external_deploy_verifiers"

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// On asks them. Off unless saved on.
func (s Settings) On() bool {
	return s.v.ExternalDeployVerifiers != nil && *s.v.ExternalDeployVerifiers
}

// Turn saves the switch.
func (s *Settings) Turn(on bool) { s.v.ExternalDeployVerifiers = &on }

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image() json.RawMessage { return settingshape.Image(s.v.ExternalDeployVerifiers) }
