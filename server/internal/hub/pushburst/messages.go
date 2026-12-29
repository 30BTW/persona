package pushburst

import (
	"encoding/json"
	"maps"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Messages shares one build per language and one encoding per quiet variant
// across the socket, offline replay and browser paths of a single dispatch.
func Messages(kind string, build func(i18n.Lang) map[string]any) (func(i18n.Lang) map[string]any, func(i18n.Lang, bool) []byte) {
	msgs := map[i18n.Lang]map[string]any{}
	msgIn := func(l i18n.Lang) map[string]any {
		if m, ok := msgs[l]; ok {
			return m
		}
		m := NotifyMessage(kind, build(l))
		msgs[l] = m
		return m
	}
	type form struct {
		lang  i18n.Lang
		quiet bool
	}
	encoded := map[form][]byte{}
	msgFor := func(l i18n.Lang, quiet bool) []byte {
		key := form{l, quiet}
		if b, ok := encoded[key]; ok {
			return b
		}
		msg := msgIn(l)
		if quiet {
			msg = maps.Clone(msg)
			msg["quiet"] = true
		}
		b, _ := json.Marshal(msg)
		encoded[key] = b
		return b
	}
	return msgIn, msgFor
}
