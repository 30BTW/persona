package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/visualanswers"
)

// ErrLabsConflict wraps an optimistic-lock mismatch on a Labs or visual-answers setting.
var ErrLabsConflict = errors.New("configuration conflict")

// BoolOn reports whether an optional boolean setting pointer is explicitly true.
func BoolOn(v *bool) bool {
	return v != nil && *v
}

// DefaultOn reports whether an optional default-on boolean setting pointer is enabled (nil means true).
func DefaultOn(v *bool) bool {
	return v == nil || *v
}

// BoolPtrPair binds an optional boolean destination pointer to a parsed patch pointer; CopyBool makes one.
type BoolPtrPair struct {
	dst **bool
	src *bool
}

// CopyBool is the pair that ApplyOptionalBools copies src onto dst through.
func CopyBool(dst **bool, src *bool) BoolPtrPair {
	return BoolPtrPair{dst: dst, src: src}
}

// ApplyOptionalBools copies each non-nil source boolean onto its destination pointer as a fresh heap copy.
func ApplyOptionalBools(pairs ...BoolPtrPair) {
	for _, p := range pairs {
		if p.src != nil {
			b := *p.src
			*p.dst = &b
		}
	}
}

// boolLock is one optional boolean setting's write/expected/current values for optimistic-lock checking (BoolLock).
type boolLock struct {
	name              string
	written, expected *bool
	current           bool
}

// BoolLock is one optional boolean setting for CheckLabsConflicts: its name, the written and expected values (nil:
// not sent) and the value now in force.
func BoolLock(name string, written, expected *bool, current bool) boolLock {
	return boolLock{name: name, written: written, expected: expected, current: current}
}

// CheckLabsConflicts checks optimistic-lock expectations across boolean Labs settings and visual_answers_density, whose
// currentDensity is the one in effect.
func CheckLabsConflicts(densityRaw json.RawMessage, expectedDensity *string, currentDensity string, bools ...boolLock) error {
	for _, b := range bools {
		if b.written != nil && b.expected != nil && *b.expected != b.current {
			return fmt.Errorf("%w: %s setting changed", ErrLabsConflict, b.name)
		}
	}
	if densityRaw != nil && expectedDensity != nil {
		if visualanswers.DensityMode(*expectedDensity) != currentDensity {
			return fmt.Errorf("%w: visual_answers_density setting changed", ErrLabsConflict)
		}
	}
	return nil
}

// optionCheck is one allowlist validation rule's verdict and the message it fails with (StringOption, OptionalString,
// IntOption).
type optionCheck struct {
	ok      bool
	message string
}

// StringOption allows value when it is empty or one of allowed.
func StringOption(value string, allowed []string, message string) optionCheck {
	return optionCheck{ok: value == "" || slices.Contains(allowed, value), message: message}
}

// OptionalString allows a value not sent (nil) or one of allowed; a sent empty string must be in allowed too.
func OptionalString(value *string, allowed []string, message string) optionCheck {
	return optionCheck{ok: value == nil || slices.Contains(allowed, *value), message: message}
}

// IntOption allows a value not sent (nil) or one of allowed.
func IntOption(value *int, allowed []int, message string) optionCheck {
	return optionCheck{ok: value == nil || slices.Contains(allowed, *value), message: message}
}

// ValidateOptions runs the allowlist checks in order and returns the first one's error.
func ValidateOptions(checks ...optionCheck) error {
	for _, c := range checks {
		if !c.ok {
			return errors.New(c.message)
		}
	}
	return nil
}
