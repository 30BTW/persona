// Package savedtest builds stored settings values the assistant's tests start from.
//
//persona:layer testkit
package savedtest

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/settings/modulevalues"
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
