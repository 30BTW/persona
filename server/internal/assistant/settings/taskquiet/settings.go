// Package taskquiet keeps the switch that tells the user about the main conversation's tasks only there.
//
//persona:layer library
package taskquiet

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	MainTasksQuiet *bool `json:"main_tasks_quiet,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Main reports whether tasks the main conversation opens are told only there, not pushed, on the Live Activity or in task
// badges (#1731). On unless saved off.
func (s Settings) Main() bool { return s.v.MainTasksQuiet == nil || *s.v.MainTasksQuiet }

// Turn saves the switch.
func (s *Settings) Turn(on bool) { s.v.MainTasksQuiet = &on }

// Apply takes the switch when patch sets it.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.MainTasksQuiet, patch.v.MainTasksQuiet)
}

// Saved reports whether the switch was ever set, or sent when s is a request's.
func (s Settings) Saved() bool { return s.v.MainTasksQuiet != nil }

// Image is the saved value as an undo compares it: null tells "never set" from a saved default.
func (s Settings) Image() json.RawMessage { return settingshape.Image(s.v.MainTasksQuiet) }
