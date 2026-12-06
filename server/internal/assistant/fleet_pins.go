package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ---- pins ----

// setPins stores the hub's pinned spaces and sessions (from Hello.Pins or fleet.pins, #18806).
func (s *Service) setPins(p assistantwire.Pins) {
	cp := assistantwire.Pins{Spaces: models.NonNil(p.Spaces), Sessions: models.NonNil(p.Sessions)}
	s.fleet.pinsMu.Lock()
	s.fleet.pins = &cp
	s.fleet.pinsMu.Unlock()
}

// pinsNow is the last pins snapshot received from the hub as it is, not copied: setPins replaces it whole and nothing
// writes it in place, so a reader on every list (toldList) copies nothing. Empty before the first sync.
func (s *Service) pinsNow() assistantwire.Pins {
	s.fleet.pinsMu.Lock()
	defer s.fleet.pinsMu.Unlock()
	if s.fleet.pins == nil {
		return assistantwire.Pins{}
	}
	return *s.fleet.pins
}

// loadPins returns the last pins snapshot received from the hub (empty before the first sync).
func (s *Service) loadPins() assistantwire.Pins {
	s.fleet.pinsMu.Lock()
	defer s.fleet.pinsMu.Unlock()
	if s.fleet.pins == nil {
		return assistantwire.Pins{Spaces: []string{}, Sessions: []string{}}
	}
	return assistantwire.Pins{
		Spaces:   slices.Clone(s.fleet.pins.Spaces),
		Sessions: slices.Clone(s.fleet.pins.Sessions),
	}
}
