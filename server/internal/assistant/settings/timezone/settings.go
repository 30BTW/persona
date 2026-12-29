// Package timezone keeps the user's time zone, which the phone reports and the user may pick by hand.
//
//persona:layer library
package timezone

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is the zone: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	Timezone string `json:"timezone,omitempty"` // an IANA name
	// TimezonePicked: the user picked the zone by hand (#1855), so a device's own sync leaves it alone. false: it follows
	// the devices again. nil: never said, and every write lands.
	TimezonePicked *bool `json:"timezone_picked,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Named is a zone as a device reports it.
func Named(name string) Settings { return Settings{v: stored{Timezone: name}} }

// Name is the saved zone, "" while it is not known.
func (s Settings) Name() string { return s.v.Timezone }

// Location is the zone times are read in.
func (s Settings) Location() *time.Location { return Location(s.v.Timezone) }

// Location is the zone named name, else this machine's own (name empty or not a zone this machine knows), as the hub
// reads times (its userLocation).
func Location(name string) *time.Location {
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.Local
}

// Check refuses a request for a zone this machine does not know.
func (s Settings) Check() error {
	if s.v.Timezone == "" {
		return nil
	}
	_, err := time.LoadLocation(s.v.Timezone)
	return err
}

// Apply takes what patch sets. A device's sync, which does not say whether the zone was picked, leaves a picked one.
func (s *Settings) Apply(patch Settings) {
	if patch.v.Timezone != "" && (patch.v.TimezonePicked != nil || !s.picked()) {
		s.v.Timezone = patch.v.Timezone
	}
	settingshape.Take(&s.v.TimezonePicked, patch.v.TimezonePicked)
}

// Pick saves the zone the user chose; "" goes back to following the devices.
func (s *Settings) Pick(name string) {
	s.v = stored{Timezone: name}
	if name != "" {
		s.v.TimezonePicked = new(true)
	}
}

func (s Settings) picked() bool { return s.v.TimezonePicked != nil && *s.v.TimezonePicked }

// Choice is the zone and whether it was picked, as an undo compares them.
func (s Settings) Choice() json.RawMessage {
	raw, _ := json.Marshal(struct {
		Timezone string `json:"timezone"`
		Picked   bool   `json:"picked"`
	}{strings.TrimSpace(s.v.Timezone), s.picked()})
	return raw
}
