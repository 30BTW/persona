package federation

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// A member's one request to its primary, with a bound on how long the primary may stay silent, and what the member
// answers when the primary is away or its answer was kept for a fallback that did not happen.

// How long a member waits for its primary before it answers itself (variables so tests can shorten them). The dial
// timeout bounds stream open on dead/black-holed links; the header timeouts bound waiting for HTTP response headers
// and never interrupt an established WebSocket or a streaming body after 200/101 headers arrive.
var (
	PrimaryDialTimeout   = 5 * time.Second
	PrimaryHeaderTimeout = 8 * time.Second
)

// newPrimaryTransport creates a one-shot peer stream transport bounded by dial and response-header timeouts.
func newPrimaryTransport(l *Link, headerTimeout time.Duration) *http.Transport {
	dialTimeout := PrimaryDialTimeout
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return l.DialStream(dctx)
		},
		DisableKeepAlives:     true,
		DisableCompression:    true,
		ResponseHeaderTimeout: headerTimeout,
	}
}

func (h *peer) requestLang(r *http.Request) i18n.Lang {
	if l := i18n.From(r.Context()); l != "" {
		return l
	}
	return i18n.FromRequest(r).Or(h.userLang())
}

// WriteCenterUnreachable answers 503 center_unreachable and names the center.
func (h *peer) WriteCenterUnreachable(w http.ResponseWriter, r *http.Request) {
	c := h.centerID()
	name := cmp.Or(h.hubNameOf(c), shortID(c))
	apierr.WriteBody(w, http.StatusServiceUnavailable, map[string]any{
		"code": "center_unreachable", "error": i18n.T(h.requestLang(r), "hub-peer_http.center_unreachable", i18n.Args{"name": name}),
		"center": map[string]any{"hub_id": c, "name": name}})
}

func (h *peer) writeMeshLoop(w http.ResponseWriter, r *http.Request) {
	apierr.WriteBody(w, http.StatusLoopDetected, map[string]any{"code": "mesh_loop", "error": i18n.T(h.requestLang(r), "hub-peer_http.loop", nil)})
}

func (h *peer) writeForwardFailed(w http.ResponseWriter, r *http.Request, err error) {
	apierr.WriteBody(w, http.StatusBadGateway, map[string]any{"code": "hub_unreachable",
		"error": i18n.T(h.requestLang(r), "hub-peer_http.forward_failed", i18n.Args{"err": err.Error()})})
}

// takeIdentity takes the primary's verified verdict off its answer and remembers it for an outage; nil without one.
// A refusal stays: it is memberForward's.
func (h *peer) takeIdentity(res *http.Response, token string) *PeerIdentity {
	raw := res.Header.Get(hdrPeerAuth)
	if raw == "" || raw == peerAuthRefused {
		return nil
	}
	res.Header.Del(hdrPeerAuth)
	id, ok := DecodePeerAuth(raw)
	if !ok {
		return nil
	}
	h.RememberIdentity(token, id)
	return &id
}

// WriteReplay writes a center's answer kept for a fallback that did not happen. A principal verdict was taken
// already; a refusal stays for memberForward's codeWriter, which strips it. Every other peer-auth value is stripped
// unconditionally.
func WriteReplay(w http.ResponseWriter, status int, header http.Header, body []byte) {
	for k, v := range header {
		if strings.EqualFold(k, hdrPeerAuth) && !slices.Equal(v, []string{peerAuthRefused}) {
			continue
		}
		w.Header()[k] = slices.Clone(v)
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
