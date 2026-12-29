package directionwake

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says when an idle direction is pointed out: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	// DirectionIdleHours: a direction lead whose round left nothing that will wake it is named to the main conversation
	// after this many hours; 0 never.
	DirectionIdleHours *int `json:"direction_idle_hours,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// IdleHours is the threshold in effect, 0 when the notice is off.
func (s Settings) IdleHours() int { return IdleHoursOf(s.v.DirectionIdleHours) }

// Check refuses a patch whose threshold may not be saved.
func (s Settings) Check() error {
	if h := s.v.DirectionIdleHours; h != nil && (*h < 0 || *h > IdleHoursMax) {
		return errors.New("direction_idle_hours must be 0–8760")
	}
	return nil
}

// Apply takes the threshold if patch sets it.
func (s *Settings) Apply(patch Settings) {
	if patch.v.DirectionIdleHours != nil {
		s.v.DirectionIdleHours = patch.v.DirectionIdleHours
	}
}
