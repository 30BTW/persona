package federation

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Peer is the stateful peer subsystem component. It embeds the root Host
// (so every host collaboration method promotes unchanged) and directly owns
// the single authoritative federation runtime state (peers, links, records,
// dialers, election state, and snapshot persistence state). The tunnel island
// state lives here too. Root constructs one Peer per Hub via NewPeer and keeps
// thin delegating wrappers so the existing call sites compile unchanged.
type peer struct {
	Host

	// Tunnel is the live root tunnel state (Hub.tunnel), shared by pointer so
	// the root's public.go/http.go crossings and the moved tunnel core mutate
	// the same slot books/listener.
	Tunnel *TunnelState

	// dr is the disaster-recovery quarantine/self-fence state owned by federation.
	dr DRBook

	// meshHandlers are the method handlers registered by their feature owners.
	meshHandlers meshHandlerRegistry

	peerServerMu sync.Mutex
	peerServer   *peerHTTPServer

	handoverMu    sync.Mutex
	handedTo      Group
	handoverRetry *time.Timer
	handoverGen   uint64

	// decodeCfg normalizes a remote machine cfg through the root's concrete
	// MachineConfig type so it is never retained as map[string]any.
	decodeCfg MachineCfgDecoder

	// Election write coordinator: sole owner of groupMu and pending election
	// retries. Lock order is always groupMu -> mu.
	groupMu           sync.Mutex
	pendingGroup      Group
	pendingPeer       string
	pendingCredential string
	pendingLocal      Group
	groupUnread       bool // guarded by mu; failed startup read must not bootstrap a primary

	// Snapshot persistence serializer. Lock order is always snapshotMu -> mu.
	snapshotMu   sync.Mutex
	saveAt       time.Time
	saveDeferred bool

	// Runtime federation state: sole owner of mu and all peer/link/record/dialer state.
	mu             sync.Mutex
	running        bool
	ctx            context.Context
	started        time.Time
	epoch, rev     int64
	group          Group // written under groupMu -> mu, read under mu
	committedPeers map[string]string
	peerReadRetry  map[string]struct{}
	peersUnread    bool
	linkSerial     uint64
	links          map[string]*peerLink
	records        map[string]*Record
	seenAt         map[string]time.Time
	peers          map[string]db.Peer
	dialers        map[string]*peerDialer
	built          []byte
	publish        bool
	seenWake       chan struct{}
	seenPending    map[string]db.Peer
	dirty          bool
	dialErr        map[string]peerDialState
	ping           [2]time.Duration
	proxied        map[*context.CancelFunc]struct{}
	changed        chan struct{}

	identities identityMemory // has a lock of its own (peer_identity.go)
}

// NewPeer binds a Host, the root tunnel state and the root-owned machine cfg decoder.
func NewPeer(host Host, tunnel *TunnelState, decodeCfg MachineCfgDecoder, dr DRBook) *peer {
	return &peer{Host: host, Tunnel: tunnel, decodeCfg: decodeCfg, dr: dr}
}

// TunnelStateView returns the shared tunnel state for root field access.

// Link is the exported alias for the unexported link concrete type. The alias
// is skipped by app-exported-record; root keeps a lowercase alias.
type Link = peerLink

// Dialer is the exported alias for the dial loop handle.
type Dialer = peerDialer

// DialState is the per-hub dial result shown by the admin page.
type DialState = peerDialState

// TunnelState is the island lock guarding tunnel listener/slot state.
type TunnelState = linkTunnelState

// TunnelConn wraps a hijacked tunnel connection.
type TunnelConn = tunnelConn

// Hello is the first link call.
type Hello = peerHello

// StreamOpen asks the peer to open one multiplexed stream.
type StreamOpen = peerStreamOpen

// Info is the pairing advertisement.
type Info = peerInfo

// Code is the pairing code shown to the operator.
type Code = peerCode

// ParsedCode is the validated code grammar.
type ParsedCode = parsedPeerCode

// RelayReq is the hop-by-hop relay envelope.
type RelayReq = meshRelayReq

// HTTPError maps a peer HTTP status to a sentinel error.
type HTTPError = peerHTTPError

// Transport carries the pinned TLS dial transport.
type Transport = peerTransport

// Backoff is the exponential reconnect backoff.
type Backoff = peerBackoff

// OutRecord is the immutable record queued onto a link.
type OutRecord = *Record

// Ensure sync is referenced for future state additions without churn.
var _ = sync.Mutex{}

// meshGroup keeps the historical internal spelling.
type meshGroup = Group

// Peer is the exported alias for the unexported stateful component.
type Peer = peer
