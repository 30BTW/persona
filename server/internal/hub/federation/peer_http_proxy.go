package federation

import (
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"time"
)

// SetupPeerHTTP builds the HTTP reverse proxy carried over the link's
// multiplexed stream. The hub core supplies the response hooks for peer-only
// auth verdict and route-specific error pages; federation owns the transport,
// headers, hop budget and buffering.
func (h *peer) SetupPeerHTTP(l *Link) {
	l.Transport = &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return l.DialStream(ctx)
		},
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
	}
	l.Proxy = &httputil.ReverseProxy{
		BufferPool: &peerCopyBuffers,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", "peer", "peer"
			pr.Out.Header.Set(hdrPeerTTL, strconv.Itoa(TTL(pr.In.Context())-1))
			pr.Out.Header.Del("X-Forwarded-For")
		},
		Transport:      l.Transport,
		FlushInterval:  -1,
		ModifyResponse: h.Host.PeerProxyModifyResponse,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			h.Host.PeerProxyError(w, r, err)
		},
	}
}
