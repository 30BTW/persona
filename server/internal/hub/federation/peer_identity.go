package federation

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Who the primary says a caller is. A member passes its clients' requests on, and the primary answers each with its
// auth layer's verdict over the authenticated link. The member remembers the devices verified this way, in memory, so
// that it can serve them itself while the primary is away.

const (
	// hdrPeerAuth carries the primary hub's auth verdict back to the forwarding member over the authenticated mesh
	// link, so the member can serve primary-issued device tokens itself without writing them to its own store.
	// Stripped unconditionally before any response reaches a client.
	hdrPeerAuth = "X-Persona-Peer-Auth"
	// peerAuthRefused is hdrPeerAuth's other verdict: the primary's auth layer checked the credential the request
	// presented and refused it. It is the only center 401 a member counts against the source: a center that did not
	// see a credential (one sent in a form it cannot read, a version older than the member) or a 401 from further on
	// says nothing. Older members strip it as they strip every verdict, and it never decodes as an identity.
	peerAuthRefused = "refused"

	// PeerAuthHeader and PeerAuthRefused are the same for the root's forwarding.
	PeerAuthHeader  = hdrPeerAuth
	PeerAuthRefused = peerAuthRefused

	knownIdentityLimit = 256
)

// signedClient is what a signed URL said of its client, as the root's signedClient (url_sign.go): the same fields in
// the same order, so the root converts the whole value, and the same wire names.
type signedClient struct {
	Exp            int64  `json:"e"`
	Platform       string `json:"platform,omitempty"`
	Channel        string `json:"channel,omitempty"`
	ClientProtocol int    `json:"client_protocol,omitempty"`
	MinHubProtocol int    `json:"min_hub_protocol,omitempty"`
	Build          int64  `json:"app_build,omitempty"`
	Web            bool   `json:"web,omitempty"`
}

// SignedClient is the exported alias of the unexported record.
type SignedClient = signedClient

// peerIdentity is a caller as the primary's auth layer verified it. Pair: with a pairing code, not a device's own
// credential. RegisteredDevice: with a persisted device credential.
type peerIdentity struct {
	Signed           *SignedClient
	Role             string
	ID               string
	Name             string
	RegisteredDevice bool
	ExpiresAt        time.Time
	Pair             bool
}

// PeerIdentity is the exported alias of the unexported record.
type PeerIdentity = peerIdentity

type wirePeerAuth struct {
	Signed *signedClient `json:"signed,omitempty"`
	Role   string        `json:"r"`
	ID     string        `json:"id,omitempty"`
	Name   string        `json:"n,omitempty"`
	Reg    bool          `json:"reg,omitempty"`
	Exp    int64         `json:"exp,omitempty"`
	Pair   bool          `json:"p,omitempty"`
}

// EncodePeerAuth is id as hdrPeerAuth carries it.
func EncodePeerAuth(id PeerIdentity) string {
	w := wirePeerAuth{Signed: id.Signed, Role: id.Role, ID: id.ID, Name: id.Name, Reg: id.RegisteredDevice, Pair: id.Pair}
	if !id.ExpiresAt.IsZero() {
		w.Exp = id.ExpiresAt.UnixNano()
	}
	b, err := json.Marshal(w)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// DecodePeerAuth reads hdrPeerAuth; false for a refusal, no verdict or anything else that names no role.
func DecodePeerAuth(raw string) (PeerIdentity, bool) {
	if raw == "" {
		return PeerIdentity{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return PeerIdentity{}, false
	}
	var w wirePeerAuth
	if json.Unmarshal(b, &w) != nil || w.Role == "" {
		return PeerIdentity{}, false
	}
	id := PeerIdentity{Signed: w.Signed, Role: w.Role, ID: w.ID, Name: w.Name, RegisteredDevice: w.Reg, Pair: w.Pair}
	if w.Exp > 0 {
		id.ExpiresAt = time.Unix(0, w.Exp)
	}
	return id, true
}

// peerVerdict records the identity the primary's auth middleware verified on a peer-forwarded request, or that it
// refused the credential the request presented.
type peerVerdict struct {
	mu      sync.Mutex
	set     bool
	id      PeerIdentity
	refused bool
}

type peerVerdictKey struct{}

// NotePeerAuth records the identity the auth layer verified; it does nothing on a request no member passed on.
func NotePeerAuth(ctx context.Context, id PeerIdentity) {
	if v, _ := ctx.Value(peerVerdictKey{}).(*peerVerdict); v != nil {
		v.mu.Lock()
		v.set, v.id = true, id
		v.mu.Unlock()
	}
}

// NotePeerAuthRefused records that the auth layer refused the credential a peer-forwarded request presented.
func NotePeerAuthRefused(ctx context.Context) {
	if v, _ := ctx.Value(peerVerdictKey{}).(*peerVerdict); v != nil {
		v.mu.Lock()
		v.refused = true
		v.mu.Unlock()
	}
}

// WithPeerVerdict makes a member's request carry a verdict and its answer say it: hdrPeerAuth is sent if and only if
// this hub's own auth layer noted one, whatever a handler or an extension further down wrote there.
func WithPeerVerdict(w http.ResponseWriter, r *http.Request) (http.ResponseWriter, *http.Request) {
	v := &peerVerdict{}
	return &peerVerdictWriter{ResponseWriter: w, verdict: v}, r.WithContext(context.WithValue(r.Context(), peerVerdictKey{}, v))
}

type peerVerdictWriter struct {
	http.ResponseWriter
	verdict *peerVerdict
	sent    bool
}

func (w *peerVerdictWriter) stamp(final bool) {
	if w.sent {
		return
	}
	w.ResponseWriter.Header().Del(hdrPeerAuth)
	w.verdict.mu.Lock()
	set, id, refused := w.verdict.set, w.verdict.id, w.verdict.refused
	w.verdict.mu.Unlock()
	if refused { // even after the auth layer took it: a pairing code traded already is refused by its handler
		w.ResponseWriter.Header().Set(hdrPeerAuth, peerAuthRefused)
	} else if set {
		if enc := EncodePeerAuth(id); enc != "" {
			w.ResponseWriter.Header().Set(hdrPeerAuth, enc)
		}
	}
	w.sent = final
}

func (w *peerVerdictWriter) WriteHeader(code int) {
	w.stamp(code >= 200 || code == http.StatusSwitchingProtocols)
	w.ResponseWriter.WriteHeader(code)
}

func (w *peerVerdictWriter) Write(b []byte) (int, error) {
	w.stamp(true)
	return w.ResponseWriter.Write(b)
}

func (w *peerVerdictWriter) Flush() {
	w.stamp(true)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *peerVerdictWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	wasSent := w.sent
	w.stamp(true)
	conn, brw, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		w.sent = wasSent
	}
	return conn, brw, err
}

func (w *peerVerdictWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// identityMemory holds the devices the primary verified, by the hash of their credential, and which devices and
// credentials were revoked since this hub started. Nothing of it is stored. Its lock is taken last: neither the host
// nor the group is asked under it.
type identityMemory struct {
	mu      sync.Mutex
	known   map[string]knownIdentity
	revoked map[string]struct{}
}

// knownIdentity counts for the center and term it was verified in.
type knownIdentity struct {
	center string
	term   int64
	id     PeerIdentity
	at     time.Time
}

// RememberIdentity remembers a full device credential the primary verified, for the current center and term, so that
// this member can still serve the device when the primary becomes unreachable. Any other identity is not kept.
func (h *peer) RememberIdentity(token string, id PeerIdentity) {
	if token == "" || id.Signed != nil || !id.RegisteredDevice || id.Role != roleFull || id.ID == "" || !id.ExpiresAt.IsZero() {
		return
	}
	if h.isDeviceRevoked(id.ID) {
		return
	}
	hash := hashToken(token)
	g := h.groupState()
	if g.Center == "" || g.Center == h.hubID() {
		return
	}
	m := &h.identities
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.isRevoked(id.ID) || m.isRevoked(hash) {
		return
	}
	if _, exists := m.known[hash]; !exists && len(m.known) >= knownIdentityLimit {
		evictKey := ""
		var evictStale bool
		var evictAt time.Time
		for k, v := range m.known {
			stale := v.center != g.Center || v.term != g.Term
			if evictKey == "" || (stale && !evictStale) || (stale == evictStale && v.at.Before(evictAt)) {
				evictKey, evictStale, evictAt = k, stale, v.at
			}
		}
		delete(m.known, evictKey)
	}
	meshPut(&m.known, hash, knownIdentity{center: g.Center, term: g.Term, id: id, at: time.Now()})
}

// KnownIdentity is the device the primary verified for this credential in the current center and term.
func (h *peer) KnownIdentity(token string) (PeerIdentity, bool) {
	if token == "" {
		return PeerIdentity{}, false
	}
	hash := hashToken(token)
	g := h.groupState()
	m := &h.identities
	m.mu.Lock()
	entry, ok := m.known[hash]
	ok = ok && !m.isRevoked(hash) && !m.isRevoked(entry.id.ID)
	m.mu.Unlock()
	if !ok || entry.center != g.Center || entry.term != g.Term || h.isDeviceRevoked(entry.id.ID) {
		return PeerIdentity{}, false
	}
	return entry.id, true
}

// RevokeIdentity forgets a revoked device and never remembers it again.
func (h *peer) RevokeIdentity(deviceID string) {
	h.revokeIdentities([]db.ExportedToken{{ID: deviceID}})
}

// revokeIdentities does the same for the credentials another hub says are revoked, by device and by hash.
func (h *peer) revokeIdentities(list []db.ExportedToken) {
	m := &h.identities
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range list {
		if t.ID != "" {
			meshPut(&m.revoked, t.ID, struct{}{})
		}
		if t.Hash != "" {
			meshPut(&m.revoked, t.Hash, struct{}{})
			delete(m.known, t.Hash)
		}
	}
	for k, v := range m.known {
		if m.isRevoked(v.id.ID) {
			delete(m.known, k)
		}
	}
}

// ForgetIdentities drops what an earlier center verified; what was revoked stays revoked.
func (h *peer) ForgetIdentities() {
	h.identities.mu.Lock()
	h.identities.known = nil
	h.identities.mu.Unlock()
}

// isRevoked is asked under m.mu.
func (m *identityMemory) isRevoked(key string) bool {
	_, gone := m.revoked[key]
	return gone
}
