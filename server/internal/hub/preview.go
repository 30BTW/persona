package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/previeworigin"
)

// previewDeps adapts the machine-bound dev-server preview routes to the root's machine registry, relay accounting
// and stream ids. Registration, request validation, the WebSocket pump and error mapping live in previeworigin.
func (h *Hub) previewDeps() previeworigin.Deps {
	return previeworigin.Deps{
		WithMachine: func(next func(http.ResponseWriter, *http.Request, previeworigin.Machine)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				next(w, r, previewMachine(h, m))
			})
		},
		Grant:        h.withMachine(h.previewGrant),
		Full:         func(r *http.Request) bool { return principalOf(r.Context()).Role == roleFull },
		TrackRelayed: h.trackRelayed,
		CallErr:      callErr,
		StreamID:     func() string { return hubStreamIDs.next("v") },
		MaxStreams:   maxPortStreams,
	}
}

// previewMachine boxes one machine for the component's route handlers. Info reads the handshake under the same lock
// the root used; the function values keep the call, port and stream state on the root machine.
func previewMachine(h *Hub, m *Machine) previeworigin.Machine {
	return previeworigin.Machine{
		ConfigName: m.cfg.Name,
		Name:       m.name,
		Info: func() previeworigin.NodeInfo {
			m.mu.Lock()
			defer m.mu.Unlock()
			return previeworigin.NodeInfo{Protocol: m.info.Protocol, Version: m.info.Version, Capabilities: append([]string(nil), m.info.Capabilities...)}
		},
		PortAllowed: func(port int) bool { return h.portAllowed(m, port) },
		PortStreams: m.portStreams,
		Call:        m.call,
	}
}
