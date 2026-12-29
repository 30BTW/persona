package maincompact

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says when the main conversation compacts by itself: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode error
// names only the member.
type stored = struct {
	// MainAutoCompactTokens is an optional token threshold after a turn; nil or 0 uses 75% of the effective window.
	MainAutoCompactTokens *int `json:"main_auto_compact_tokens,omitempty"`
	// MainAutoCompactTurnEnd is opt-in: alongside idle_auto_compact, an over-threshold main conversation compacts shortly
	// after its turn ends and ahead of preemptible unattended supervision wakes.
	MainAutoCompactTurnEnd *bool `json:"main_auto_compact_turn_end,omitempty"`
	// MainCompactWindow is the window, in tokens, the main and leader conversations are held to when their launcher
	// declares a larger one (#7314, #15318); nil is DefaultWindow, 0 follows the launcher.
	MainCompactWindow *int `json:"main_compact_window,omitempty"`
}

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Tokens is the threshold in effect, 0 for the default share of the window.
func (s Settings) Tokens() int { return tokensOf(s.v.MainAutoCompactTokens) }

// TurnEnd reports whether the main conversation compacts at its turn's end.
func (s Settings) TurnEnd() bool {
	return s.v.MainAutoCompactTurnEnd != nil && *s.v.MainAutoCompactTurnEnd
}

// TokensInvalid reports whether this patch holds a threshold that may not be saved.
func (s Settings) TokensInvalid() bool {
	return s.v.MainAutoCompactTokens != nil && !ValidTokens(*s.v.MainAutoCompactTokens)
}

// SetTokens saves a threshold; 0 goes back to never set.
func (s *Settings) SetTokens(n int) {
	s.v.MainAutoCompactTokens = nil
	if n != 0 {
		s.v.MainAutoCompactTokens = &n
	}
}

// CompactAtTurnEnd saves the turn-end switch.
func (s *Settings) CompactAtTurnEnd(on bool) { s.v.MainAutoCompactTurnEnd = &on }

// Window is the window in effect, 0 for the launcher's own.
func (s Settings) Window() int { return GlobalWindow(s.v.MainCompactWindow) }

// WindowInvalid reports whether this patch holds a window that may not be saved.
func (s Settings) WindowInvalid() bool {
	return s.v.MainCompactWindow != nil && !ValidWindow(*s.v.MainCompactWindow)
}

// SetWindow saves a window ValidWindow accepts.
func (s *Settings) SetWindow(tokens int) { s.v.MainCompactWindow = &tokens }

// Apply takes every member patch sets.
func (s *Settings) Apply(patch Settings) {
	if n := patch.v.MainAutoCompactTokens; n != nil {
		s.SetTokens(*n)
	}
	if on := patch.v.MainAutoCompactTurnEnd; on != nil {
		s.v.MainAutoCompactTurnEnd = on
	}
	settingshape.Take(&s.v.MainCompactWindow, patch.v.MainCompactWindow)
}

// TokensImage, TurnEndImage and WindowImage are the saved values as an undo compares them: null tells "never set" from a default.
func (s Settings) TokensImage() json.RawMessage { return settingshape.Image(s.v.MainAutoCompactTokens) }
func (s Settings) TurnEndImage() json.RawMessage {
	return settingshape.Image(s.v.MainAutoCompactTurnEnd)
}
func (s Settings) WindowImage() json.RawMessage { return settingshape.Image(s.v.MainCompactWindow) }
