package visualanswers

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/settingshape"
)

// Settings says how much of an answer is shown visually: a segment of the flat assistant profile.
type Settings struct{ v stored }

// stored is the persisted shape. It stays unnamed (an alias), so a decode error names only the member.
type stored = struct {
	VisualAnswersDensity string `json:"visual_answers_density,omitempty"`
}

const (
	DensityAuto     = "auto"
	DensityCompact  = "compact"
	DensityTextOnly = "text_only"
)

var _ settingshape.Segment = (*Settings)(nil)

func (s Settings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *Settings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*Settings) SegmentKeys() []string             { return settingshape.Keys[stored]() }

// Density is the density in effect: auto unless another is saved.
func (s Settings) Density() string { return DensityMode(s.v.VisualAnswersDensity) }

// SetDensity saves a density ValidDensity accepts; "" is never set.
func (s *Settings) SetDensity(density string) { s.v.VisualAnswersDensity = density }

// Image is the saved value as an undo compares it: "" when it was never set.
func (s Settings) Image() json.RawMessage {
	raw, _ := json.Marshal(s.v.VisualAnswersDensity)
	return raw
}

// ValidDensity reports whether density is empty (auto) or one of the three.
func ValidDensity(density string) bool {
	switch density {
	case "", DensityAuto, DensityCompact, DensityTextOnly:
		return true
	}
	return false
}

// DensityMode is the density a saved or expected value means.
func DensityMode(density string) string {
	switch density {
	case DensityCompact, DensityTextOnly:
		return density
	}
	return DensityAuto
}

// RequestDensity is the density a settings request asks for, "" when it does not. expected is the one the request
// thinks is in effect.
func RequestDensity(raw json.RawMessage, expected *string) (string, error) {
	var density string
	if raw != nil {
		if err := json.Unmarshal(raw, &density); err != nil || !ValidDensity(density) {
			return "", errors.New("visual_answers_density must be auto, compact or text_only")
		}
		if density == "" {
			density = DensityAuto
		}
	}
	if expected != nil && !ValidDensity(*expected) {
		return "", errors.New("expected_visual_answers_density must be auto, compact or text_only")
	}
	return density, nil
}
