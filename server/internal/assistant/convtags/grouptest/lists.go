package grouptest

import (
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Grouped are the saved groups and filter entries; nil is never set.
func Grouped(groups []w.ConversationGroup, filters []string) (s convtags.Settings) {
	s.Set(groups, filters)
	return s
}
