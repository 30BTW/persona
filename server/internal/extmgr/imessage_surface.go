package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
)

// imessageSurface is what the /api/v1/imessage routes use for one Messages provider (#16271, slice T16271-6): the
// status the app shows, the app's own conversation and message pages, the localized words for a failure and the
// "Hand to Persona" switch. The same JSON fields, states and HTTP codes come from either implementation, so every
// client keeps working with no client change when the official package supplies iMessage.
//
//   - moduleIMessageSurface wraps the compiled-in module's imessagewire.Remote (the built-in row); its explanations
//     are the module's existing Chinese byte-parity text and ignore the request language.
//   - *providerReader is the host bridge for the approved official package row: it asks the picked Mac directly with
//     the scoped reader reads (connector.list, connector.chats, connector.older, never keep) and renders the new
//     hub-imessage.* catalog keys in the request language.
type imessageSurface interface {
	Machine() string
	Check(ctx context.Context)
	Detail(ctx context.Context, lang i18n.Lang) imessagewire.Detail
	ChatsPage(ctx context.Context, limit int, before string) (any, error)
	MessagesPage(ctx context.Context, chat string, limit int, before string) (any, error)
	Explain(err error, lang i18n.Lang) string
	SetAI(on bool)
	AI() bool
}

type moduleIMessageSurface struct {
	imessagewire.Remote
}

func (s moduleIMessageSurface) Detail(ctx context.Context, _ i18n.Lang) imessagewire.Detail {
	return s.Remote.Detail(ctx)
}

func (s moduleIMessageSurface) Explain(err error, _ i18n.Lang) string {
	return s.Remote.Explain(err)
}

func (h *Manager) imessageSurface() imessageSurface {
	_ = h.imessageSettingsMu.lock(context.Background())
	defer h.imessageSettingsMu.unlock()
	return h.imessageSurfaceLocked()
}

func (h *Manager) imessageSurfaceLocked() imessageSurface {
	if h.connectors == nil {
		return nil
	}
	_, reader := h.imessageRegimeOf(h.connectors.Get(imessagewire.ID))
	return reader
}
