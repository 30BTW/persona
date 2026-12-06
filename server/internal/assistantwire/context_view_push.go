package assistantwire

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// ForContextViewHub uses a conversation reply reminder on hubs that build input notifications from a pending card
// without understanding its visual evidence. The older hub cannot check whether the question behind a reply reminder
// still needs an answer, so check the manager's current occurrence before sending it.
func (n Notification) ForContextViewHub(hello Hello, now time.Time, pending func(string) (proto.Interaction, bool)) (Notification, bool) {
	if hello.ContextViewPush || n.Kind != NotifyInput || n.Interaction == nil || len(n.Interaction.ContextView) == 0 {
		return n, true
	}
	ix := n.Interaction
	current, ok := pending(ix.ID)
	if !ok || current.MachineID != ix.MachineID || current.SessionID != ix.SessionID ||
		!current.CreatedAt.Equal(ix.CreatedAt) || (!current.ExpiresAt.IsZero() && !now.Before(current.ExpiresAt)) {
		return Notification{}, false
	}
	n.Kind, n.Interaction, n.LinkCovered = NotifyReply, nil, false
	if strings.TrimSpace(n.RelatedKey) == "" {
		n.RelatedKey = "ix:" + ix.ID
	}
	lang := i18n.Lang(hello.Locale).Or(i18n.Default)
	n.Title, n.Body = i18n.T(lang, "push.assistant_asks"), i18n.T(lang, "push.private_card")
	return n, true
}
