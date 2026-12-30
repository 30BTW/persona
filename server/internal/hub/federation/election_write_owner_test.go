package federation

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

type recordingElectionStore struct {
	mu sync.Mutex

	peers           map[string]db.Peer
	group           Group
	groupWrites     []Group
	groupWriteCtxOK []bool
	revoked         []string

	saveGroupErr   error
	savePeerErr    error
	appTokensErr   error
	appTokensCalls int
	onSavePeer     func(ctx context.Context, p db.Peer) error
	onPeers        func(ctx context.Context) ([]db.Peer, error)
	onEvent        func(event string)
}

func newRecordingElectionStore() *recordingElectionStore {
	return &recordingElectionStore{peers: map[string]db.Peer{}}
}

func (s *recordingElectionStore) record(event string) {
	if s.onEvent != nil {
		s.onEvent(event)
	}
}

func (s *recordingElectionStore) Peers(ctx context.Context) ([]db.Peer, error) {
	if s.onPeers != nil {
		return s.onPeers(ctx)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.Peer, 0, len(s.peers))
	for _, p := range s.peers {
		out = append(out, p)
	}
	return out, nil
}

func (s *recordingElectionStore) SavePeer(ctx context.Context, p db.Peer) error {
	s.record("save_peer")
	if s.onSavePeer != nil {
		return s.onSavePeer(ctx, p)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.savePeerErr != nil {
		return s.savePeerErr
	}
	s.peers[p.HubID] = p
	return nil
}

func (s *recordingElectionStore) UpdatePeerSeen(context.Context, string, string, []string) error {
	return nil
}

func (s *recordingElectionStore) DeletePeer(_ context.Context, hubID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.peers[hubID]
	delete(s.peers, hubID)
	return ok, nil
}

func (s *recordingElectionStore) CreatePeerCode(context.Context, string, any) error { return nil }

func (s *recordingElectionStore) PeerCodeValid(context.Context, string) (bool, error) {
	return false, nil
}

func (s *recordingElectionStore) RedeemPeerCode(context.Context, string, db.Peer, db.DeviceToken, string) (bool, error) {
	return false, nil
}

func (s *recordingElectionStore) CreateDeviceToken(context.Context, db.DeviceToken, string) error {
	return nil
}

func (s *recordingElectionStore) RevokeDeviceToken(_ context.Context, id string) (bool, error) {
	s.record("revoke:" + id)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revoked = append(s.revoked, id)
	return true, nil
}

func (s *recordingElectionStore) MeshGroup(_ context.Context, _ string) (string, int64, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.group.Center, s.group.Term, s.group.Center != "", nil
}

func (s *recordingElectionStore) SaveMeshGroup(ctx context.Context, _, center string, term int64) error {
	s.record("save_group")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.groupWriteCtxOK = append(s.groupWriteCtxOK, ctx.Err() == nil)
	if s.saveGroupErr != nil {
		return s.saveGroupErr
	}
	g := Group{Center: center, Term: term}
	s.group = g
	s.groupWrites = append(s.groupWrites, g)
	return nil
}

func (s *recordingElectionStore) AppTokens(context.Context) ([]db.ExportedToken, error) {
	s.appTokensCalls++
	if s.appTokensErr != nil {
		return nil, s.appTokensErr
	}
	return nil, nil
}
func (s *recordingElectionStore) ImportDeviceTokens(context.Context, []db.ExportedToken) (int, error) {
	return 0, nil
}
func (s *recordingElectionStore) RevokedAppTokens(context.Context) ([]db.ExportedToken, error) {
	return nil, nil
}
func (s *recordingElectionStore) ApplyRevokedTokens(context.Context, []db.ExportedToken) ([]string, error) {
	return nil, nil
}

// electionWriteHost is a minimal Host for testing Peer's election/pairing write boundary.
type electionWriteHost struct {
	Host
	id             string
	store          *recordingElectionStore
	peerStore      PeerStore
	onForgetToken  func(id string)
	onGroupChanged func(oldCenter, newCenter string)
}

func (h *electionWriteHost) HubID() string                                                  { return h.id }
func (h *electionWriteHost) HubName() string                                                { return h.id }
func (h *electionWriteHost) Version() string                                                { return "test" }
func (h *electionWriteHost) HubLabel(id string) string                                      { return id }
func (h *electionWriteHost) Logf(string, ...any)                                            {}
func (h *electionWriteHost) Store() TokenStore                                              { return h.store }
func (h *electionWriteHost) StoreDB() *db.DB                                                { return nil }
func (h *electionWriteHost) PeerStore() PeerStore                                           { return h.peerStore }
func (h *electionWriteHost) CenterStore() CenterStore                                       { return h.store }
func (h *electionWriteHost) RecordStore() RecordStore                                       { return nil }
func (h *electionWriteHost) TLSPin() (int, string)                                          { return 0, "" }
func (h *electionWriteHost) TLSPins() (int, string, string)                                 { return 0, "", "" }
func (h *electionWriteHost) PlaintextLinkConfig() PlaintextLinkConfig                       { return PlaintextLinkConfig{} }
func (h *electionWriteHost) IsContainerGateway(netip.Addr) bool                             { return false }
func (h *electionWriteHost) EndpointList() []EndpointInfo                                   { return nil }
func (h *electionWriteHost) DRSelfFenced() bool                                             { return false }
func (h *electionWriteHost) DRInstance() string                                             { return "" }
func (h *electionWriteHost) DRCenterInstance() string                                       { return "" }
func (h *electionWriteHost) EnterDRSelfFence(context.Context, int64, int64, string, string) {}
func (h *electionWriteHost) ForgetToken(id string) {
	if h.onForgetToken != nil {
		h.onForgetToken(id)
	}
}
func (h *electionWriteHost) CenterChangedEffects(oldCenter, newCenter string) {
	if h.onGroupChanged != nil {
		h.onGroupChanged(oldCenter, newCenter)
	}
}
func (h *electionWriteHost) SendLinkEndpoints() {}
func (h *electionWriteHost) AssistantUpdated()  {}
func (h *electionWriteHost) RecordFacts() RecordFacts {
	return RecordFacts{}
}
func (h *electionWriteHost) CenterRecordFacts(context.Context) CenterRecordFacts {
	return CenterRecordFacts{}
}
func (h *electionWriteHost) MeshRebuild() {}

type electionMemPeerStore struct {
	*testPeerMemStore
	rec *recordingElectionStore
}

func (s *electionMemPeerStore) Peers(ctx context.Context) ([]db.Peer, error) {
	return s.rec.Peers(ctx)
}

func (s *electionMemPeerStore) SavePeer(ctx context.Context, p db.Peer) error {
	return s.rec.SavePeer(ctx, p)
}

func TestSavePeerNonTxRollbackRestoresElectionWithCancelledContext(t *testing.T) {
	st := newRecordingElectionStore()
	st.group = Group{Center: "hub-a", Term: 2}
	existing := db.Peer{HubID: "hub-b", Name: "OldB", CredentialID: "cred-old", Token: "tok-old"}
	st.peers["hub-b"] = existing

	groupChangedCalls := 0
	host := &electionWriteHost{
		id:        "hub-a",
		store:     st,
		peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
		onGroupChanged: func(string, string) {
			groupChangedCalls++
		},
	}
	p := newTestPeer(host)
	p.SetRunningGroup(true, Group{Center: "hub-a", Term: 2})
	p.SetPeer(existing)
	p.pendingLocal = Group{Center: "hub-a", Term: 2}

	ctx, cancel := context.WithCancel(t.Context())
	saveErr := errors.New("save peer failed")
	st.onSavePeer = func(context.Context, db.Peer) error {
		cancel()
		return saveErr
	}

	next := db.Peer{HubID: "hub-b", Name: "NewB", CredentialID: "cred-new", Token: "tok-new"}
	err := p.SavePeer(ctx, next, Group{Center: "hub-b", Term: 5})
	if !errors.Is(err, saveErr) {
		t.Fatalf("SavePeer error = %v, want %v", err, saveErr)
	}

	// Verify SaveMeshGroup ran twice: first the promoted term (6), then the rollback to cur (hub-a, term 2)
	// with a live (context.WithoutCancel) context even though caller ctx was cancelled inside SavePeer.
	wantWrites := []Group{{Center: "hub-b", Term: 6}, {Center: "hub-a", Term: 2}}
	if !slices.Equal(st.groupWrites, wantWrites) {
		t.Fatalf("group writes = %+v, want %+v", st.groupWrites, wantWrites)
	}
	if len(st.groupWriteCtxOK) != 2 || !st.groupWriteCtxOK[0] || !st.groupWriteCtxOK[1] {
		t.Fatalf("SaveMeshGroup contexts active = %v, want [true true]", st.groupWriteCtxOK)
	}
	if got := p.Group(); got != (Group{Center: "hub-a", Term: 2}) {
		t.Fatalf("group after rollback = %+v, want {hub-a 2}", got)
	}
	if p.pendingLocal != (Group{Center: "hub-a", Term: 2}) {
		t.Fatalf("pendingLocal was modified on failed savePeer: %+v", p.pendingLocal)
	}
	if cur, ok := p.PairedWith("hub-b"); !ok || cur.CredentialID != "cred-old" {
		t.Fatalf("peer registry changed on failed savePeer: ok=%t peer=%+v", ok, cur)
	}
	if groupChangedCalls != 0 {
		t.Fatalf("GroupChanged called %d times on failed savePeer, want 0", groupChangedCalls)
	}
}

func TestSavePeerRotatesCredentialClearsPendingLocalAndUnlocksBeforeDialer(t *testing.T) {
	var mu sync.Mutex
	var events []string
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}

	st := newRecordingElectionStore()
	st.onEvent = record
	existing := db.Peer{HubID: "hub-b", Name: "OldB", CredentialID: "cred-old", Token: "tok-old"}
	st.peers["hub-b"] = existing

	dialCtx, dialCancel := context.WithCancel(t.Context())
	dialCancel() // avoid spinning background dial loops after confirmPeer verifies unlock order

	linkCtx, linkCancel := context.WithCancelCause(t.Context())
	oldLink := &Link{HubID: "hub-b", Credential: "cred-old", Ctx: linkCtx, Cancel: linkCancel}

	var p *peer
	var pendingLocalAtGroupChanged Group
	var groupUnlockedInDialer bool
	var publishScheduledBeforeDialer bool

	st.onPeers = func(context.Context) ([]db.Peer, error) {
		record("dialer_confirm")
		if p.groupMu.TryLock() {
			groupUnlockedInDialer = true
			p.groupMu.Unlock()
		}
		p.mu.Lock()
		publishScheduledBeforeDialer = p.publish
		p.mu.Unlock()
		st.mu.Lock()
		defer st.mu.Unlock()
		out := make([]db.Peer, 0, len(st.peers))
		for _, row := range st.peers {
			out = append(out, row)
		}
		return out, nil
	}

	host := &electionWriteHost{
		id:        "hub-a",
		store:     st,
		peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
		onForgetToken: func(id string) {
			record("forget:" + id)
		},
		onGroupChanged: func(oldCenter, newCenter string) {
			record("group_changed:" + oldCenter + "->" + newCenter)
			pendingLocalAtGroupChanged = p.pendingLocal
		},
	}
	p = newTestPeer(host)
	p.SetRunningGroup(true, Group{Center: "hub-a", Term: 1})
	p.SetContext(dialCtx)
	p.seenWake = nil // make startDialer invoke confirmPeer synchronously after groupMu unlock
	p.SetPeer(existing)
	p.dialErr["hub-b"] = DialState{Error: "previous failure"}
	p.SetLink("hub-b", oldLink)
	p.pendingLocal = Group{Center: "hub-a", Term: 1}

	next := db.Peer{HubID: "hub-b", Name: "NewB", CredentialID: "cred-new", Token: "tok-new"}
	if err := p.SavePeer(t.Context(), next, Group{Center: "hub-b", Term: 3}); err != nil {
		t.Fatalf("SavePeer failed: %v", err)
	}

	if !groupUnlockedInDialer {
		t.Fatal("groupMu was still held when startDialer ran")
	}
	if !publishScheduledBeforeDialer {
		t.Fatal("publishPeer did not schedule meshTouch before startDialer ran")
	}
	if pendingLocalAtGroupChanged != (Group{}) {
		t.Fatalf("pendingLocal was not cleared before installGroup: %+v", pendingLocalAtGroupChanged)
	}
	if oldLink.Ctx.Err() == nil {
		t.Fatal("old peer link with retired credential was not closed")
	}
	if got := p.Group(); got != (Group{Center: "hub-b", Term: 4}) {
		t.Fatalf("installed group = %+v, want {hub-b 4}", got)
	}
	if cur, ok := p.PairedWith("hub-b"); !ok || cur.CredentialID != "cred-new" {
		t.Fatalf("published peer = (%+v, %t), want cred-new", cur, ok)
	}
	if p.DialErrCount() != 0 {
		t.Fatal("stale DialErr was not cleared by publishPeer")
	}

	wantOrder := []string{
		"save_group",
		"save_peer",
		"revoke:cred-old",
		"forget:cred-old",
		"group_changed:hub-a->hub-b",
		"dialer_confirm",
	}
	if !slices.Equal(events, wantOrder) {
		t.Fatalf("event order = %v, want %v", events, wantOrder)
	}
}

func TestElectionWriteOwnerConcurrentTransitionsAndLastUnpairRecovery(t *testing.T) {
	st := newRecordingElectionStore()
	st.group = Group{Center: "hub-b", Term: 2}
	st.saveGroupErr = errors.New("db outage")

	host := &electionWriteHost{
		id:        "hub-a",
		store:     st,
		peerStore: &electionMemPeerStore{testPeerMemStore: newTestPeerMemStore(), rec: st},
	}
	p := newTestPeer(host)
	p.SetRunningGroup(true, Group{Center: "hub-b", Term: 2})

	// No peers remain while store is down: leftGroup promotes self locally and records pendingLocal.
	p.LeftGroup()
	if got := p.Group(); got != (Group{Center: "hub-a", Term: 3}) {
		t.Fatalf("group after last-unpair outage = %+v, want {hub-a 3}", got)
	}
	if p.pendingLocal != (Group{Center: "hub-a", Term: 3}) {
		t.Fatalf("pendingLocal after outage = %+v, want {hub-a 3}", p.pendingLocal)
	}

	// Store recovers: retryGroup persists the local promotion and clears pendingLocal.
	st.mu.Lock()
	st.saveGroupErr = nil
	st.mu.Unlock()
	p.RetryGroup()
	if p.pendingLocal != (Group{}) {
		t.Fatalf("pendingLocal after retry = %+v, want zero", p.pendingLocal)
	}
	if st.group != (Group{Center: "hub-a", Term: 3}) {
		t.Fatalf("durable group after retry = %+v, want {hub-a 3}", st.group)
	}

	// Concurrent election and pairing writes must remain race-free and keep terms monotonic.
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 25 {
			_ = p.SavePeer(t.Context(), db.Peer{
				HubID:        "hub-b",
				Name:         "PeerB",
				CredentialID: "cred-" + itoa(i),
				Token:        "tok-" + itoa(i),
			}, Group{Center: "hub-b", Term: int64(i)})
		}
	})
	wg.Go(func() {
		for i := range 25 {
			p.AdoptGroup("hub-c", int64(i+1), "gossip")
		}
	})
	wg.Go(func() {
		for i := range 25 {
			_, _ = p.SetGroup("hub-a", int64(i), "admin")
		}
	})
	wg.Go(func() {
		for range 25 {
			p.RetryGroup()
			_ = p.Group()
		}
	})
	wg.Wait()

	final := p.Group()
	if final.Term < 25 {
		t.Fatalf("final term = %d, expected monotonic advancement >= 25", final.Term)
	}
}
