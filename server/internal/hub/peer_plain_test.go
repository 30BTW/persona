package hub

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/federation"
)

// Two hubs without TLS pair and link over plain HTTP when each lists the other's address (#4514), and what apps
// are shown of the group never carries a plaintext address.
func TestMeshPlaintextLink(t *testing.T) {
	allow := []string{"127.0.0.1"}
	a := startTestHubOpts(t, hubA, "家里", newMeshStore(), "", nil, nil, testHubOpts{plain: true, plainAllow: allow})
	b := startTestHubOpts(t, hubB, "Office", newMeshStore(), "", nil, nil, testHubOpts{plain: true, plainAllow: allow})
	pairHubs(t, a, b)
	l := a.h.peerComponent().PeerLinkTo(hubB)
	if l == nil {
		t.Fatal("no link")
	}
	row, _ := a.h.peerComponent().PairedWith(hubB)
	if row.FP != "" || len(row.Endpoints) == 0 || !federation.IsPlainEndpoint(row.Endpoints[0]) {
		t.Fatalf("pairing kept %+v", row)
	}
	for _, mh := range a.h.meshHubs() {
		if mh.Self { // a hub without TLS shows apps its own plaintext addresses, as before
			continue
		}
		for _, e := range mh.Endpoints {
			if !strings.HasPrefix(e, "https://") {
				t.Fatalf("apps are shown %q for %s", e, mh.Name)
			}
		}
	}
}

// Without the other hub's address in mesh.plaintext.allow, or with plaintext off, a hub that has no TLS cannot be
// paired with: the code is refused before anything is sent.
func TestMeshPlaintextNotAllowed(t *testing.T) {
	b := startTestHubOpts(t, hubB, "Office", newMeshStore(), "", nil, nil, testHubOpts{plain: true, plainAllow: []string{"127.0.0.1"}})
	elsewhere := startTestHubOpts(t, hubA, "家里", newMeshStore(), "", nil, nil, testHubOpts{plainAllow: []string{"192.0.2.0/24"}})
	off := startTestHub(t, hubC, "Lab", nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	code, err := b.h.peerComponent().NewPeerCode(ctx)
	meshNoError(t, err)
	for _, mh := range []*testHub{elsewhere, off} {
		if _, err := mh.h.peerComponent().JoinPeer(ctx, code.Code); !errors.Is(err, federation.ErrPlainNotAllowed) {
			t.Fatalf("%s joined a plaintext hub: %v", mh.h.cfg.Name, err)
		}
	}
	// The code still works for a hub that may use it.
	ok := startTestHubOpts(t, hubC[:len(hubC)-1]+"4", "Allowed", newMeshStore(), "", nil, nil, testHubOpts{plainAllow: []string{"127.0.0.0/8"}})
	if _, err := ok.h.peerComponent().JoinPeer(ctx, code.Code); err != nil {
		t.Fatalf("an allowed hub with TLS could not join over plaintext: %v", err)
	}
}

// A hub with neither TLS nor plaintext links cannot make a code.
func TestMeshPlaintextOffNeedsTLS(t *testing.T) {
	h := startTestHubOpts(t, hubA, "家里", newMeshStore(), "", nil, nil, testHubOpts{plain: true})
	if _, err := h.h.peerComponent().NewPeerCode(context.Background()); !errors.Is(err, federation.ErrNoTLS) {
		t.Fatalf("code without TLS: %v", err)
	}
}

// The gate and the two mesh handlers let plaintext through only for the mesh paths, from an allowed address that is
// not a container's gateway.
func TestPlainPeerRequest(t *testing.T) {
	h := newTestHub(t)
	h.cfg.Mesh.Plaintext.Allow = []string{"198.51.100.0/24", "192.0.2.9"}
	gw := netip.MustParseAddr("192.0.2.9")
	h.admin.gateways = func() []netip.Addr { return []netip.Addr{gw} }
	for _, tc := range []networkAccessCase{
		{"allowed link", "GET", federation.PeerPath, "198.51.100.7:1", false, 401, ""}, // past the gate: the credential is wrong
		{"allowed pairing", "POST", federation.PeerPairPath, "198.51.100.7:1", false, 401, ""},
		{"other path", "GET", "/api/v1/machines", "198.51.100.7:1", false, 403, "tls_required"},
		{"not listed", "GET", federation.PeerPath, "203.0.113.5:1", false, 403, "tls_required"},
		{"gateway", "POST", federation.PeerPairPath, "192.0.2.9:1", false, 403, "tls_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := securityRequest(h.routes(), tc.method, tc.path, "invalid", "{}", tc.remote, tc.tls)
			requireCode(t, w, tc.status, tc.code)
			if tc.code == "" && strings.Contains(w.Body.String(), "tls_required") {
				t.Fatalf("refused for TLS: %s", w.Body.String())
			}
		})
	}
	// A bad entry turns plaintext off altogether rather than opening part of it.
	h.cfg.Mesh.Plaintext.Allow = []string{"198.51.100.0/24", "198.51.*.1"}
	if h.peerComponent().PlainPeersOn() || h.peerComponent().PlainPeerAllowed(netip.MustParseAddr("198.51.100.7")) {
		t.Fatal("a list with a typo allowed plaintext")
	}
}
