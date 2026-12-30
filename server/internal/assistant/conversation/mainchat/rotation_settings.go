package mainchat

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// RotationSettings says when an idle main conversation is replaced by a new one: a segment of the flat assistant profile.
type RotationSettings struct{ v storedRotation }

// storedRotation is the persisted shape; a member that was never set is left out. It stays unnamed (an alias), so a decode
// error names only the member.
type storedRotation = struct {
	IdleAutoRotate        *bool `json:"idle_auto_rotate,omitempty"`
	IdleAutoRotateMinutes *int  `json:"idle_auto_rotate_minutes,omitempty"`
	IdleAutoRotateTurns   *int  `json:"idle_auto_rotate_turns,omitempty"`
	IdleAutoRotateDays    *int  `json:"idle_auto_rotate_days,omitempty"`
}

// The settings by their member name, which persona_settings prefixes with "assistant.".
const (
	RotateKey        = "idle_auto_rotate"
	RotateMinutesKey = "idle_auto_rotate_minutes"
	RotateTurnsKey   = "idle_auto_rotate_turns"
	RotateDaysKey    = "idle_auto_rotate_days"
)

type rotationLimit struct {
	key, title, about string
	unset, max        int
}

var rotationLimits = [...]rotationLimit{
	{RotateMinutesKey, "Idle minutes before rotation", "How many minutes the main chat must be inactive before automatic rotation", 240, 10080},
	{RotateTurnsKey, "Turns before rotation", "How many of the user's indexed inputs make the main chat eligible for rotation once idle", 100, 10000},
	{RotateDaysKey, "Chat age before rotation", "How many days since the main chat started make it eligible for rotation once idle", 7, 365},
}

func limitOf(key string) rotationLimit {
	for _, limit := range rotationLimits {
		if limit.key == key {
			return limit
		}
	}
	panic("no rotation limit " + key)
}

// RotationLimitKeys lists the numbers in the order persona_settings shows them.
func RotationLimitKeys() []string {
	return []string{RotateMinutesKey, RotateTurnsKey, RotateDaysKey}
}

// DescribeRotation is what persona_settings says about key.
func DescribeRotation(key string, actions []string) assistantwire.Setting {
	entry := assistantwire.Setting{Key: "assistant." + key, Title: "Auto-rotate main chat", Actions: actions,
		About: "Main only: new session_id (vs auto_fresh_segment: main+leaders, same session_id). Off by default. When idle and past either the turn or age limit, archive the main chat and carry its summary and recent text to the next one; unlike auto_fresh_segment, which rotates main and direction leaders while keeping the same session_id. Turning it off stops future rotation and keeps existing archives.",
		Value: "true or false"}
	if key != RotateKey {
		limit := limitOf(key)
		entry.Title, entry.About = limit.title, limit.about
		entry.Value = fmt.Sprintf("integer 1–%d, default %d", limit.max, limit.unset)
	}
	return entry
}

// CheckRotationLimit refuses a number that may not be saved under key.
func CheckRotationLimit(key string, n int) error {
	if limit := limitOf(key); n < 1 || n > limit.max {
		return i18n.Err("assistant-profile.bad_idle_auto_rotate_limit", i18n.Args{"key": key, "max": limit.max})
	}
	return nil
}

var _ settingshape.Segment = (*RotationSettings)(nil)

func (s RotationSettings) MarshalJSON() ([]byte, error)     { return json.Marshal(s.v) }
func (s *RotationSettings) UnmarshalJSON(data []byte) error { return json.Unmarshal(data, &s.v) }
func (*RotationSettings) SegmentKeys() []string             { return settingshape.Keys[storedRotation]() }

// On reports whether the main conversation rotates by itself.
func (s RotationSettings) On() bool { return s.v.IdleAutoRotate != nil && *s.v.IdleAutoRotate }

// Int is the number in effect under key.
func (s RotationSettings) Int(key string) int {
	if n := *s.number(key); n != nil && CheckRotationLimit(key, *n) == nil {
		return *n
	}
	return limitOf(key).unset
}

// Policy is the rotation in effect.
func (s RotationSettings) Policy() RotationPolicy {
	return NewRotationPolicy(s.On(), s.Int(RotateMinutesKey), s.Int(RotateTurnsKey), s.Int(RotateDaysKey))
}

// Check refuses a patch with a number that may not be saved.
func (s RotationSettings) Check() error {
	for _, key := range RotationLimitKeys() {
		if n := *s.number(key); n != nil {
			if err := CheckRotationLimit(key, *n); err != nil {
				return err
			}
		}
	}
	return nil
}

// Turn saves the switch.
func (s *RotationSettings) Turn(on bool) { s.v.IdleAutoRotate = &on }

// SetInt saves n, a number CheckRotationLimit allowed, under key.
func (s *RotationSettings) SetInt(key string, n int) { *s.number(key) = &n }

// Apply takes every member patch sets.
func (s *RotationSettings) Apply(patch RotationSettings) {
	settingshape.Take(&s.v.IdleAutoRotate, patch.v.IdleAutoRotate)
	for _, key := range RotationLimitKeys() {
		settingshape.Take(s.number(key), *patch.number(key))
	}
}

// Image is the saved value of key as an undo compares it: null tells "never set" from a saved default.
func (s RotationSettings) Image(key string) json.RawMessage {
	if key == RotateKey {
		return settingshape.Image(s.v.IdleAutoRotate)
	}
	return settingshape.Image(*s.number(key))
}

func (s *RotationSettings) number(key string) **int {
	switch key {
	case RotateTurnsKey:
		return &s.v.IdleAutoRotateTurns
	case RotateDaysKey:
		return &s.v.IdleAutoRotateDays
	case RotateMinutesKey:
		return &s.v.IdleAutoRotateMinutes
	}
	panic("no rotation limit " + key)
}
