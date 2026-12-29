package segmentrotate

import (
	"cmp"
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings holds the owner's changes to manager.json's automatic chat sections: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	AutoFreshSegment *assistantwire.AutoFreshSegmentPatch `json:"auto_fresh_segment,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Policy is the rotation in effect over file, manager.json's own section.
func (s Settings) Policy(file Config) (Policy, error) {
	if s.v.AutoFreshSegment != nil {
		file = file.WithSettings(*s.v.AutoFreshSegment)
	}
	return file.Resolve(), file.Validate()
}

// Apply merges patch into the saved changes, unless the result over file is not a valid policy.
func (s *Settings) Apply(file Config, patch assistantwire.AutoFreshSegmentPatch) (Policy, error) {
	if saved := s.v.AutoFreshSegment; saved != nil {
		patch.Enabled = cmp.Or(patch.Enabled, saved.Enabled)
		patch.IdleMinutes = cmp.Or(patch.IdleMinutes, saved.IdleMinutes)
		patch.MinCompactions = cmp.Or(patch.MinCompactions, saved.MinCompactions)
		patch.MaxItems = cmp.Or(patch.MaxItems, saved.MaxItems)
		patch.MaxTokens = cmp.Or(patch.MaxTokens, saved.MaxTokens)
	}
	next := Settings{stored{AutoFreshSegment: &patch}}
	p, err := next.Policy(file)
	if err != nil {
		return p, fmt.Errorf("%w: %v", ErrAutoFreshSegmentPatch, err)
	}
	*s = next
	return p, nil
}
