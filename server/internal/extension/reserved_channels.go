package extension

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/channel"
)

// checkReservedChannels holds an installed package to the rule its install was held to (hostClaims): a channel id the hub
// reserved is its own only while the composition admits it from this source. A stored row (fromRow) passes the
// provenance it proves, and Attach passes official false, since nobody signed the program it reaches.
func (r *Registry) checkReservedChannels(m *Manifest, source Source, official bool) error {
	for _, c := range m.Channels() {
		if r.refusesChannel(m, source, official, c.ID) {
			return fmt.Errorf("channel %q is reserved for %s", c.ID, r.reserved["channel"][c.ID])
		}
	}
	return nil
}

func (r *Registry) refusesChannel(m *Manifest, source Source, official bool, id string) bool {
	return r.reserved["channel"][id] != "" && !r.hostClaims(m, source, official, "channel", id)
}

// dropReservedChannels takes the refused channels out of a loosely loaded manifest, so that they are listed nowhere.
func (r *Registry) dropReservedChannels(m *Manifest, source Source, official bool) {
	if r.checkReservedChannels(m, source, official) == nil {
		return
	}
	kept := slices.DeleteFunc(m.Channels(), func(c channel.Item) bool {
		return r.refusesChannel(m, source, official, c.ID)
	})
	m.Contributes["channel"], _ = json.Marshal(kept)
}
