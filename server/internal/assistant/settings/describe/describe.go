// Package describe is where a feature's package registers what persona_settings says about its settings.
//
//persona:layer library
package describe

import (
	"slices"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
)

type entry struct {
	setting   modapi.Setting
	cardTitle string
	texts     *texts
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

// texts are the i18n keys, without "assistant-settings_tool.", of a setting whose catalog text is shown in the reader's
// language.
type texts struct{ title, about, value string }

// Localized registers a setting like Setting, with the i18n keys of its text, which are given without
// "assistant-settings_tool.". The catalog itself reads it in English.
func Localized(title, about, value string, s modapi.Setting) {
	t := texts{title: title, about: about, value: value}
	s.Meta.Title, s.Meta.About, s.Meta.Value = t.in(i18n.En)
	Setting(title, s)
	entries[s.Key] = entry{setting: s, cardTitle: title, texts: &t}
}

func (t texts) in(lang i18n.Lang) (title, about, value string) {
	const prefix = "assistant-settings_tool."
	return i18n.T(lang, prefix+t.title), i18n.T(lang, prefix+t.about), i18n.T(lang, prefix+t.value)
}

// Text is the text of a setting registered with Localized.
func Text(key string, lang i18n.Lang) (title, about, value string, ok bool) {
	e := entries[key]
	if e.texts == nil {
		return "", "", "", false
	}
	title, about, value = e.texts.in(lang)
	return title, about, value, true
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
