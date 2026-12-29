package idleclose

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says when Persona closes an Agent and the terminal it leaves: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	// IdleCloseHours: an Agent Persona started that has been idle this long with nothing going on is closed; 0 never.
	IdleCloseHours *int `json:"idle_close_hours,omitempty"`
	// DoneCloseMinutes: an Agent with explicit completed-work evidence may close after this shorter time; 0 never.
	DoneCloseMinutes *int `json:"done_close_minutes,omitempty"`
	// CloseEndedTerminals is opt-in: the terminal Persona opened for an Agent closes once the Agent has ended.
	CloseEndedTerminals *bool `json:"close_ended_terminals,omitempty"`
	// HerdrTerminalReclaim is on unless set to false: the node may close a pane left without work.
	HerdrTerminalReclaim      *bool `json:"herdr_terminal_reclaim,omitempty"`
	HerdrTerminalGraceMinutes *int  `json:"herdr_terminal_grace_minutes,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// IdleAfter and DoneAfter are the quiet times in effect, 0 when that rule is off.
func (s Settings) IdleAfter() time.Duration { return idleAfter(s.v.IdleCloseHours) }
func (s Settings) DoneAfter() time.Duration { return doneAfter(s.v.DoneCloseMinutes) }

// ClosesEnded reports whether an ended Agent's terminal is closed.
func (s Settings) ClosesEnded() bool {
	return s.v.CloseEndedTerminals != nil && *s.v.CloseEndedTerminals
}

// Reclaims reports whether a pane left without work may be closed.
func (s Settings) Reclaims() bool {
	return s.v.HerdrTerminalReclaim == nil || *s.v.HerdrTerminalReclaim
}

// GraceMinutes is how long such a pane stays quiet first.
func (s Settings) GraceMinutes() int { return terminalGraceMinutes(s.v.HerdrTerminalGraceMinutes) }

// GraceSeconds is the saved quiet time, or asked, the node's own, when none was saved.
func (s Settings) GraceSeconds(asked int64) int64 {
	if s.v.HerdrTerminalGraceMinutes == nil {
		return asked
	}
	return int64(s.GraceMinutes()) * 60
}

// CheckClose refuses a patch whose close times may not be saved.
func (s Settings) CheckClose() error {
	if h := s.v.IdleCloseHours; h != nil && (*h < 0 || *h > MaxIdleCloseHours) {
		return errors.New("idle_close_hours must be 0–8760")
	}
	if m := s.v.DoneCloseMinutes; m != nil && !validDoneMinutes(*m) {
		return errors.New("done_close_minutes must be 0–525600")
	}
	return nil
}

// CheckGrace refuses a patch whose terminal grace may not be saved.
func (s Settings) CheckGrace() error {
	if m := s.v.HerdrTerminalGraceMinutes; m != nil && (*m < 1 || *m > 1440) {
		return errors.New("herdr_terminal_grace_minutes must be between 1 and 1440")
	}
	return nil
}

// SetIdleHours, SetDoneMinutes and CloseEnded save a value their check allowed.
func (s *Settings) SetIdleHours(n int)   { s.v.IdleCloseHours = &n }
func (s *Settings) SetDoneMinutes(n int) { s.v.DoneCloseMinutes = &n }
func (s *Settings) CloseEnded(on bool)   { s.v.CloseEndedTerminals = &on }

// The images are the saved values as an undo compares them: null tells "never set" from a saved default.
func (s Settings) IdleHoursImage() json.RawMessage   { return settingshape.Image(s.v.IdleCloseHours) }
func (s Settings) DoneMinutesImage() json.RawMessage { return settingshape.Image(s.v.DoneCloseMinutes) }
func (s Settings) CloseEndedImage() json.RawMessage {
	return settingshape.Image(s.v.CloseEndedTerminals)
}

// Apply takes every member patch sets.
func (s *Settings) Apply(patch Settings) {
	settingshape.Take(&s.v.IdleCloseHours, patch.v.IdleCloseHours)
	settingshape.Take(&s.v.DoneCloseMinutes, patch.v.DoneCloseMinutes)
	settingshape.Take(&s.v.CloseEndedTerminals, patch.v.CloseEndedTerminals)
	settingshape.Take(&s.v.HerdrTerminalReclaim, patch.v.HerdrTerminalReclaim)
	settingshape.Take(&s.v.HerdrTerminalGraceMinutes, patch.v.HerdrTerminalGraceMinutes)
}
