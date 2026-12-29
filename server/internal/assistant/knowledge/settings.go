package knowledge

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// BackgroundSearchSettings says how Agents may search the knowledge base: a segment of the flat assistant profile.
type BackgroundSearchSettings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	AgentBackgroundSearch *bool `json:"agent_background_search,omitempty"`
}

var _ settingshape.Segment = (*BackgroundSearchSettings)(nil)

func (s BackgroundSearchSettings) MarshalJSON() ([]byte, error) { return json.Marshal(s.v) }
func (s *BackgroundSearchSettings) UnmarshalJSON(data []byte) error {
	return json.Unmarshal(data, &s.v)
}
func (*BackgroundSearchSettings) SegmentKeys() []string { return settingshape.Keys[stored]() }

// BackgroundSearch lets Agents search the background material. Off unless saved on.
func (s BackgroundSearchSettings) BackgroundSearch() bool {
	return s.v.AgentBackgroundSearch != nil && *s.v.AgentBackgroundSearch
}

// Turn saves the switch.
func (s *BackgroundSearchSettings) Turn(on bool) { s.v.AgentBackgroundSearch = &on }

// Apply takes the switch when patch sets it.
func (s *BackgroundSearchSettings) Apply(patch BackgroundSearchSettings) {
	settingshape.Take(&s.v.AgentBackgroundSearch, patch.v.AgentBackgroundSearch)
}

// Saved reports whether the switch was ever set, or sent when s is a request's.
func (s BackgroundSearchSettings) Saved() bool { return s.v.AgentBackgroundSearch != nil }

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s BackgroundSearchSettings) Image() json.RawMessage {
	return settingshape.Image(s.v.AgentBackgroundSearch)
}
