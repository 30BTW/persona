package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/imessagewire"
)

// Owner routes are available only for the active connector's selected Mac.
// Both installation sources use this same host-owned view.
func (h *Manager) imessageSurface() *providerReader {
	_ = h.imessageSettingsMu.lock(context.Background())
	defer h.imessageSettingsMu.unlock()
	return h.imessageSurfaceLocked()
}

func (h *Manager) imessageSurfaceLocked() *providerReader {
	if h.connectors == nil {
		return nil
	}
	_, reader := h.imessageRegimeOf(h.connectors.Get(imessagewire.ID))
	return reader
}
