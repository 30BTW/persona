package hub

import (
	"context"

	"github.com/nwverse/persona/server/internal/hub/federation/ddns"
)

// startDDNS starts the configured publisher; the network watcher only asks it to re-check.
func (h *Hub) startDDNS(ctx context.Context) {
	if h.cfg.Public.DDNS == nil {
		return
	}
	h.public.ddns = ddns.New(*h.cfg.Public.DDNS, h.cfg.Public.Advertise, h.logf)
	go h.public.ddns.Run(ctx)
}

func (h *Hub) updateDDNS() {
	if d := h.public.ddns; d != nil {
		d.Wake()
	}
}
