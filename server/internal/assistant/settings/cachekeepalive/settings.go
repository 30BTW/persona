// Package cachekeepalive keeps the settings for refreshing an idle conversation's prompt cache.
//
//persona:layer library
package cachekeepalive

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings is a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out, except the cloud one, which always was written.
// It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	CacheKeepalive          *bool                            `json:"cache_keepalive,omitempty"`
	CacheKeepaliveMinutes   *int                             `json:"cache_keepalive_minutes,omitempty"`
	CacheKeepaliveMax       *int                             `json:"cache_keepalive_max,omitempty"`
	CacheKeepaliveCloudCode assistantwire.CloudCodeKeepalive `json:"cache_keepalive_cloud_code,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Policy is the refresh in effect.
func (s Settings) Policy() assistantwire.CacheKeepalive {
	return assistantwire.NewCacheKeepalive(s.v.CacheKeepalive, s.v.CacheKeepaliveMinutes, s.v.CacheKeepaliveMax, s.v.CacheKeepaliveCloudCode)
}

// Turn saves the switch.
func (s *Settings) Turn(on bool) { s.v.CacheKeepalive = &on }

// Patch is a requested edit. It differs from Settings in the cloud part, where absent means unchanged.
type Patch struct{ v patch }

type patch = struct {
	CacheKeepalive          *bool                             `json:"cache_keepalive"`
	CacheKeepaliveMinutes   *int                              `json:"cache_keepalive_minutes"`
	CacheKeepaliveMax       *int                              `json:"cache_keepalive_max"`
	CacheKeepaliveCloudCode *assistantwire.CloudCodeKeepalive `json:"cache_keepalive_cloud_code"`
}

func (p *Patch) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &p.v) }

// Empty reports whether p changes nothing.
func (p Patch) Empty() bool { return p.v == patch{} }

// Valid reports whether every value p holds may be saved.
func (p Patch) Valid() bool {
	in := func(n *int, most int) bool { return n == nil || *n >= 1 && *n <= most }
	return (p.v.CacheKeepaliveCloudCode == nil || p.v.CacheKeepaliveCloudCode.Valid()) && in(p.v.CacheKeepaliveMinutes, 55) && in(p.v.CacheKeepaliveMax, 144)
}

// Apply takes every member p sets.
func (s *Settings) Apply(p Patch) {
	settingshape.Take(&s.v.CacheKeepalive, p.v.CacheKeepalive)
	settingshape.Take(&s.v.CacheKeepaliveMinutes, p.v.CacheKeepaliveMinutes)
	settingshape.Take(&s.v.CacheKeepaliveMax, p.v.CacheKeepaliveMax)
	if p.v.CacheKeepaliveCloudCode != nil {
		s.v.CacheKeepaliveCloudCode = *p.v.CacheKeepaliveCloudCode
	}
}
