package daemonalert

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings are the conversations personad's own alerts may wake: a segment of the flat assistant profile. None is the
// default and denies every alert.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	DaemonAlertTargets []string `json:"daemon_alert_targets,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Targets are the saved conversation ids, each with its source when it names one.
func (s Settings) Targets() []string { return s.v.DaemonAlertTargets }

// SetTargets saves ids CheckTargets returned.
func (s *Settings) SetTargets(ids []string) { s.v.DaemonAlertTargets = ids }
