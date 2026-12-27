package taskapp

import (
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestDropCodexRouteNote(t *testing.T) {
	for _, lang := range i18n.Langs {
		note := "(" + i18n.T(lang, CodexRouteNoticeKey) + ")"
		for why, want := range map[string]string{
			"":                               "",
			note:                             "",
			"Least busy " + note:             "Least busy",
			"Least busy " + note + " (kept)": "Least busy (kept)",
			"Two  spaces\nand a line (kept)": "Two  spaces\nand a line (kept)",
		} {
			if got := DropCodexRouteNote(why); got != want {
				t.Errorf("%s: %q became %q, want %q", lang, why, got, want)
			}
		}
	}
}
