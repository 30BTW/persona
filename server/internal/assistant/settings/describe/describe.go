// Package describe is where a feature's package registers what persona_settings says about its settings.
//
//persona:layer library
package describe

import (
	"slices"

	"github.com/nwverse/persona/server/internal/modapi"
)

type entry struct {
	setting   modapi.Setting
	cardTitle string
}

var entries = map[string]entry{}

// Setting registers the catalog text, default and metadata of one setting, and cardTitle, the i18n key of its approval
// card's title, if it has one. The feature's package calls it from init.
func Setting(cardTitle string, s modapi.Setting) {
	if _, twice := entries[s.Key]; twice {
		panic("setting described twice: " + s.Key)
	}
	entries[s.Key] = entry{setting: s, cardTitle: cardTitle}
}

// Lookup returns what was registered for key.
func Lookup(key string) (s modapi.Setting, cardTitle string, ok bool) {
	e, ok := entries[key]
	return e.setting, e.cardTitle, ok
}

// Keys lists the registered settings, sorted.
func Keys() []string {
	keys := make([]string, 0, len(entries))
	for key := range entries {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
