// Package savedtest builds stored settings values the assistant's tests start from.
//
//persona:layer testkit
package savedtest

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/settings/modulevalues"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/promptprofile"
	"github.com/nwverse/persona/server/internal/assistant/settings/retired"
)

// From builds a stored value the way storage does.
func From[T any](raw string) (v T) {
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		panic(err)
	}
	return v
}

// Retired are the retired switches with only this one saved.
func Retired(name string, on bool) retired.Settings {
	return From[retired.Settings](fmt.Sprintf(`{%q:%t}`, name, on))
}

// BriefingWaits are the module values with only the briefing's wait rules saved.
func BriefingWaits(raw string) (s modulevalues.Settings) {
	s.Save(modulevalues.BriefingWaitsKey, json.RawMessage(raw))
	return s
}

// Window is the compaction settings with this window saved; nil leaves it unset.
func Window(tokens *int) (s maincompact.Settings) {
	if tokens != nil {
		s.SetWindow(*tokens)
	}
	return s
}

// Prompt is the prompt switches with exactly these values saved; nil leaves one unset.
func Prompt(values map[string]*bool) (s promptprofile.Settings) {
	for key, on := range values {
		if on != nil {
			s.Turn(key, *on)
		}
	}
	return s
}

// With is s with these stored members, given as name and value in turn, whatever the owner's own writes would allow or
// change with them.
func With[T any](s T, members ...any) T {
	stored := map[string]any{}
	for i := 0; i < len(members); i += 2 {
		stored[members[i].(string)] = members[i+1]
	}
	raw, err := json.Marshal(stored)
	if err == nil {
		err = json.Unmarshal(raw, &s)
	}
	if err != nil {
		panic(err)
	}
	return s
}

// Autonomous is s with the autonomous policy saved, as if the owner had confirmed it.
func Autonomous(s permissions.Settings) permissions.Settings {
	return With(s, "orchestration_policy", permissions.OrchestrationAutonomous)
}

// Guided is s with the guided policy saved.
func Guided(s permissions.Settings) permissions.Settings {
	return With(s, "orchestration_policy", permissions.OrchestrationGuided)
}

// Mode is s with this default permission mode saved, whether or not the owner's own write would allow it.
func Mode(s permissions.Settings, mode string) permissions.Settings {
	return With(s, "default_permission_mode", mode)
}
