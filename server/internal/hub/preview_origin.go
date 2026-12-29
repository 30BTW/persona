package hub

import (
	"context"
	"crypto/subtle"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/previeworigin"
	"github.com/nwverse/persona/server/internal/streams"
)

// The isolated wildcard-subdomain preview-origin runtime (codes, sessions, device cache, Host/Origin
// checks and the HTTP/WebSocket tunnel) lives in internal/hub/previeworigin/runtime.go. This file keeps
// the wire constants, the Hub adapter ports and the thin root call-site handlers.

const (
	// featurePreviewOrigin is advertised in hello.features only when preview.domain is configured.
	featurePreviewOrigin = "preview_origin"
	// The wire path and cookie name are owned by the previeworigin package; aliases keep root handlers
	// and white-box tests on the single canonical value.
	previewAuthPath   = previeworigin.AuthPath
	previewCookieName = previeworigin.CookieName

	previewCodeTTL = 30 * time.Second
)

// previewOriginState holds the runtime and the white-box clock/dial seams; the runtime owns its maps,
// derived keys and lock.
type previewOriginState struct {
	rt          previeworigin.OriginRuntime
	now         func() time.Time
	dialTimeout time.Duration
}

func (h *Hub) previewNow() time.Time {
	if h.previewOrigin.now != nil {
		return h.previewOrigin.now()
	}
	return time.Now()
}

// previewOriginDeps binds the root adapters to the runtime's narrow ports. Closures are built per call;
// runtime state persists in h.previewOrigin.rt.
func (h *Hub) previewOriginDeps() previeworigin.OriginDeps {
	return previeworigin.OriginDeps{
		Config: func() previeworigin.OriginConfig {
			if h.cfg == nil {
				return previeworigin.OriginConfig{}
			}
			return previeworigin.OriginConfig{
				PreviewDomain: h.cfg.Preview.Domain, PreviewPort: h.cfg.Preview.Port,
				PreviewCertFile: h.cfg.Preview.CertFile, AllowedAncestors: h.cfg.Preview.AllowedAncestors,
				PublicURL: h.cfg.PublicURL, PublicAdvertise: h.cfg.Public.Advertise,
				PublicListen: h.cfg.Public.TLSListen, Listen: h.cfg.Listen,
				PrivateNetworkOnly:    h.cfg.Security.PrivateNetworkOnly,
				PlaintextLoopbackOnly: h.cfg.Security.PlaintextLoopbackOnly,
				AllowPublicPlaintext:  h.cfg.Security.AllowPublicPlaintext,
				CheckPreview:          h.cfg.checkPreview,
				TLSPin:                func() int { port, _ := h.tlsPin(); return port },
			}
		},
		DeriveBoxKey:      h.previewDeriveBoxKey,
		LegacySeed:        h.previewLegacySeed,
		Principal:         h.previewPrincipal,
		IsDeviceRevoked:   h.devtok.devices.Revoked,
		CheckDeviceActive: h.previewCheckDeviceActive,
		CheckMasterHash:   h.previewCheckMasterHash,
		SourceOf:          h.previewSource,
		MachineByID: func(id string) (previeworigin.OriginMachine, bool) {
			m := h.localMachine(id)
			if m == nil {
				return previeworigin.OriginMachine{}, false
			}
			return h.originMachine(m), true
		},
		TrackRelayed: func(r *http.Request) (*http.Request, func()) {
			if id := previeworigin.RelayDeviceID(r); id != "" {
				r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{ID: id, Role: roleFull}))
			}
			return h.trackRelayed(r)
		},
		StreamID: func() string { return hubStreamIDs.next("p") }, MaxStreams: maxPortStreams,
		Now:         h.previewNow,
		DialTimeout: func() time.Duration { return h.previewOrigin.dialTimeout },
		Recover:     func(next http.Handler) http.Handler { return recoverPanics(h, next) },
	}
}

func (h *Hub) previewPrincipal(r *http.Request) previeworigin.OriginPrincipal {
	p := principalOf(r.Context())
	out := previeworigin.OriginPrincipal{
		RoleFull: p.Role == roleFull && p.PairHash == "", DeviceID: p.ID,
	}
	if p.ID == "" {
		out.MasterHash = previeworigin.MasterHash(h.cfg.Token)
	}
	return out
}

func (h *Hub) previewSource(r *http.Request) string {
	switch h.sourceOf(r) {
	case sourceLoopback:
		return previeworigin.SourceLoopback
	case sourceLAN:
		return previeworigin.SourceLAN
	default:
		return previeworigin.SourcePublic
	}
}

// originMachine boxes one root machine for the runtime's port and stream operations.
func (h *Hub) originMachine(m *Machine) previeworigin.OriginMachine {
	return previeworigin.OriginMachine{
		ID:          m.cfg.ID,
		Name:        m.name,
		PortAllowed: func(port int) bool { return h.portAllowed(m, port) },
		PortStreams: m.portStreams,
		DialPortStream: func(ctx context.Context, mux *streams.Mux, streamID string, port int) error {
			_, err := m.dialPortStream(ctx, mux, devicewire.PortDial{ID: streamID, Port: port}, nil)
			return err
		},
	}
}

// previewDeriveBoxKey derives a purpose key from secret.key; ok=false falls back to the legacy seed.
func (h *Hub) previewDeriveBoxKey(info string, n int) ([]byte, bool, error) {
	if h.cfg == nil || h.cfg.dir == "" {
		return nil, false, nil
	}
	key, err := h.secretBox().Derive(info, n)
	return key, true, err
}

// previewLegacySeed returns the configured token, or an ephemeral random seed for tokenless test hubs.
func (h *Hub) previewLegacySeed() ([]byte, error) {
	if h.cfg != nil && h.cfg.Token != "" {
		return []byte(h.cfg.Token), nil
	}
	return previeworigin.EphemeralSeed()
}

// previewCheckDeviceActive reads the store with the root activity predicate; hasStore reports a nil
// store, which the runtime treats as inactive without caching.
func (h *Hub) previewCheckDeviceActive(ctx context.Context, deviceID string) (bool, bool, error) {
	if h.store == nil {
		return false, false, nil
	}
	tokens, err := h.store.DeviceTokens(ctx)
	if err != nil {
		return true, false, err
	}
	now := h.previewNow()
	for _, dt := range tokens {
		if dt.ID == deviceID {
			return true, dt.RevokedAt == nil && dt.Role == roleFull &&
				(dt.ExpiresAt == nil || now.Before(*dt.ExpiresAt)), nil
		}
	}
	return true, false, nil
}

// previewCheckMasterHash compares the presented hash to the token's hash in constant time; the token
// never leaves the root package.
func (h *Hub) previewCheckMasterHash(hash string) bool {
	if h.cfg == nil || h.cfg.Token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(hash), []byte(previeworigin.MasterHash(h.cfg.Token))) == 1
}

// previewOriginFeatures returns featurePreviewOrigin when preview.domain is validly configured.
// Read statically by scripts/test/test_doc_wire.py: returns must stay []string{…} or nil.
func (h *Hub) previewOriginFeatures() []string {
	if !h.previewOrigin.rt.Enabled(h.previewOriginDeps()) {
		return nil
	}
	return []string{featurePreviewOrigin}
}

func (h *Hub) previewSNIMatch(serverName string) bool {
	return h.previewOrigin.rt.SNIMatch(h.previewOriginDeps(), serverName)
}

func (h *Hub) previewLabel(machineID string, port int) (string, error) {
	return h.previewOrigin.rt.Label(h.previewOriginDeps(), machineID, port)
}

func (h *Hub) previewDeviceRevoked(id string) { h.previewOrigin.rt.RevokeDevice(id) }

func (h *Hub) previewGrant(w http.ResponseWriter, r *http.Request, m *Machine) {
	h.previewOrigin.rt.Grant(h.previewOriginDeps(), w, r, h.originMachine(m))
}

func (h *Hub) previewDispatcher(next http.Handler) http.Handler {
	return h.previewOrigin.rt.Dispatcher(h.previewOriginDeps(), next)
}
