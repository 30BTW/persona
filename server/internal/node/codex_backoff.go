package node

import "time"

// A Unix control endpoint whose app-server never came up is not dialled every 5 s for good (#2439): discovered
// endpoints are never forgotten (the manager keeps them in the inventory it gives back), and each failed attempt
// ended in a whole session list for the manager. While its socket looks the same it waits 5, 10, 20, 40 s, then
// 60 s between attempts; any change to the socket (it appears, is replaced, its directory or alias target changes)
// is tried at once, so a restarted app-server is joined as fast as before. WebSocket endpoints keep the 5 s retry.

// codexSlowRetry is the attempt stamp of one thread whose read was slow (codexRemote.slow).
type codexSlowRetry struct {
	at    time.Time // when the last read attempt ended
	fails int
}
