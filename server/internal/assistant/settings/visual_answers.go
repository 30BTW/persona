package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const (
	VisualAnswersDensityAuto     = "auto"
	VisualAnswersDensityCompact  = "compact"
	VisualAnswersDensityTextOnly = "text_only"
)

// ErrLabsConflict wraps an optimistic-lock mismatch on a Labs or visual-answers setting.
var ErrLabsConflict = errors.New("configuration conflict")

// ValidVisualAnswersDensity reports whether mode is empty (default auto) or one of auto, compact, text_only.
func ValidVisualAnswersDensity(mode string) bool {
	switch mode {
	case "", VisualAnswersDensityAuto, VisualAnswersDensityCompact, VisualAnswersDensityTextOnly:
		return true
	default:
		return false
	}
}

// VisualAnswersDensityMode returns the normalized effective visual-answers density mode.
func VisualAnswersDensityMode(mode string) string {
	switch mode {
	case VisualAnswersDensityCompact, VisualAnswersDensityTextOnly:
		return mode
	default:
		return VisualAnswersDensityAuto
	}
}

// BoolOn reports whether an optional boolean setting pointer is explicitly true.
func BoolOn(v *bool) bool {
	return v != nil && *v
}

// VisualAnswersPatch carries the optimistic-lock fields for visual-answers and Labs settings.
type VisualAnswersPatch struct {
	ExpectedVisualAnswersDensity *string `json:"expected_visual_answers_density"`
	ExpectedIntelligentUIV1      *bool   `json:"expected_intelligent_ui_v1"`
	ExpectedVisualAnswersLane2B  *bool   `json:"expected_visual_answers_lane2b"`
}

// Touched reports whether a settings write modifies any visual-answers or intelligent-UI Labs field.
func (p VisualAnswersPatch) Touched(densityRaw json.RawMessage, intelligentUI, lane2B *bool) bool {
	return densityRaw != nil || intelligentUI != nil || lane2B != nil
}

// Validate parses visual_answers_density and checks expected_visual_answers_density.
func (p VisualAnswersPatch) Validate(densityRaw json.RawMessage, outDensity *string) error {
	if densityRaw != nil {
		var density string
		if err := json.Unmarshal(densityRaw, &density); err != nil || !ValidVisualAnswersDensity(density) {
			return errors.New("visual_answers_density must be auto, compact or text_only")
		}
		if density == "" {
			density = VisualAnswersDensityAuto
		}
		*outDensity = density
	}
	if p.ExpectedVisualAnswersDensity != nil && !ValidVisualAnswersDensity(*p.ExpectedVisualAnswersDensity) {
		return errors.New("expected_visual_answers_density must be auto, compact or text_only")
	}
	return nil
}

// BoolLockCheck holds one optional boolean setting's write/expected/current values for optimistic-lock checking.
type BoolLockCheck struct {
	Name     string
	Written  *bool
	Expected *bool
	Current  bool
}

// CheckLabsConflicts checks optimistic-lock expectations across boolean Labs settings and visual_answers_density.
func CheckLabsConflicts(bools []BoolLockCheck, densityRaw json.RawMessage, expectedDensity *string, currentDensity string) error {
	for _, b := range bools {
		if b.Written != nil && b.Expected != nil && *b.Expected != b.Current {
			return fmt.Errorf("%w: %s setting changed", ErrLabsConflict, b.Name)
		}
	}
	if densityRaw != nil && expectedDensity != nil {
		if VisualAnswersDensityMode(*expectedDensity) != VisualAnswersDensityMode(currentDensity) {
			return fmt.Errorf("%w: visual_answers_density setting changed", ErrLabsConflict)
		}
	}
	return nil
}

// ApplyVisualAnswers copies any written visual-answers fields onto the persisted settings values.
func ApplyVisualAnswers(density *string, intelligentUI, lane2B **bool, densityRaw json.RawMessage, newDensity string, newIntelligentUI, newLane2B *bool) {
	if densityRaw != nil {
		*density = newDensity
	}
	if newIntelligentUI != nil {
		*intelligentUI = newIntelligentUI
	}
	if newLane2B != nil {
		*lane2B = newLane2B
	}
}

// VisualAnswersChanged reports whether any effective visual-answers setting changed between before and after.
func VisualAnswersChanged(beforeDensity, afterDensity string, beforeUI, afterUI, beforeLane2B, afterLane2B *bool) bool {
	return VisualAnswersDensityMode(beforeDensity) != VisualAnswersDensityMode(afterDensity) ||
		BoolOn(beforeUI) != BoolOn(afterUI) ||
		BoolOn(beforeLane2B) != BoolOn(afterLane2B)
}

// StringOptionCheck describes one optional string allowlist validation rule.
type StringOptionCheck struct {
	Value   string
	Ptr     *string
	Allowed []string
	Message string
}

// IntOptionCheck describes one optional integer allowlist validation rule.
type IntOptionCheck struct {
	Value   *int
	Allowed []int
	Message string
}

// ValidateOptionChecks runs string and integer allowlist checks in order and returns the first error.
func ValidateOptionChecks(strs []StringOptionCheck, ints []IntOptionCheck) error {
	for _, s := range strs {
		if s.Ptr != nil {
			if !slices.Contains(s.Allowed, *s.Ptr) {
				return errors.New(s.Message)
			}
			continue
		}
		if s.Value != "" && !slices.Contains(s.Allowed, s.Value) {
			return errors.New(s.Message)
		}
	}
	for _, n := range ints {
		if n.Value != nil && !slices.Contains(n.Allowed, *n.Value) {
			return errors.New(n.Message)
		}
	}
	return nil
}
