package federation

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Lowercase Host-method forwards keep the moved cluster's original call sites
// verbatim after the *Hub -> *Peer receiver rename.
func (h *peer) hubID() string                             { return h.Host.HubID() }
func (h *peer) hubName() string                           { return h.Host.HubName() }
func (h *peer) hubNameOf(id string) string                { return h.Host.HubNameOf(id) }
func (h *peer) logf(format string, args ...any)           { h.Host.Logf(format, args...) }
func (h *peer) userLang() i18n.Lang                       { return h.Host.UserLang() }
func (h *peer) contextLang(ctx context.Context) i18n.Lang { return h.Host.ContextLang(ctx) }
func (h *peer) tlsPin() (int, string)                     { return h.Host.TLSPin() }
func (h *peer) tlsPins() (int, string, string)            { return h.Host.TLSPins() }
func (h *peer) sealKey(p string) (string, error)          { return h.Host.SealKey(p) }
func (h *peer) openKey(s string) (string, error)          { return h.Host.OpenKey(s) }
func (h *peer) isDeviceRevoked(id string) bool            { return h.Host.IsDeviceRevoked(id) }
func (h *peer) securityError(w http.ResponseWriter, r *http.Request, st int, code string, f int) {
	h.Host.SecurityError(w, r, st, code, f)
}
func (h *peer) sourceOf(r *http.Request) bool { return h.Host.SourceIsPublic(r) }
func (h *peer) publicCert() *tls.Certificate  { return h.Host.PublicCertificate() }

func (h *peer) newPairCode(ctx context.Context, machine string) (any, error) {
	return h.Host.NewPairCode(ctx, machine)
}
func (h *peer) centerStore() CenterStore        { return h.Host.CenterStore() }
func (h *peer) peerStore() PeerStore            { return h.Host.PeerStore() }
func (h *peer) store() TokenStore               { return h.Host.Store() }
func (h *peer) forgetUnknownTokens(hs []string) { h.Host.ForgetUnknownTokens(hs) }
func (h *peer) revoked(id string)               { h.Host.Revoked(id) }
func (h *peer) forgetToken(id string)           { h.Host.ForgetToken(id) }
func (h *peer) meshRebuild()                    { h.Host.MeshRebuild() }
func (h *peer) fleetRegroup()                   { h.Host.FleetRegroup() }
func (h *peer) enterWS() bool                   { return h.Host.EnterWS() }
func (h *peer) wSDone()                         { h.Host.WSDone() }

// role constants stay in federation; root aliases them.
const (
	roleFull   = "full"
	roleAnswer = "answer"
)

func (h *peer) hubLabel(id string) string { return h.Host.HubLabel(id) }

func (h *peer) peerDialable(eps []string) []string { return h.Host.PeerDialable(eps) }
func (h *peer) plainPeerDial(ctx context.Context, d *net.Dialer, network, addr string) (net.Conn, error) {
	return h.Host.PlainPeerDial(ctx, d, network, addr)
}
func (h *peer) plainPeerRequest(r *http.Request) bool { return h.Host.PlainPeerRequest(r) }
func (h *peer) plainPeersOn() bool                    { return h.Host.PlainPeersOn() }
func (h *peer) plainEndpoints() []string              { return h.Host.PlainEndpoints() }

func (h *peer) endpointList() []EndpointInfo { return h.Host.EndpointList() }
func (h *peer) version() string              { return h.Host.Version() }

func (h *peer) setupPeerHTTP(l *peerLink)                     { h.Host.SetupPeerHTTP(l) }
func (h *peer) acceptPeerStream(l *peerLink, id string) error { return h.Host.AcceptPeerStream(l, id) }

func (h *peer) authSourceKey(r *http.Request) string { return h.Host.AuthSourceKey(r) }
