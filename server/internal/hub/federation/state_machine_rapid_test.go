package federation

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
)

// rapidChecksMu serializes writes to rapid's process-wide -rapid.checks flag;
// pgregory.net/rapid v1.3.0 has no per-call checks option, so tests calling
// runRapidCheck must not call t.Parallel().
var rapidChecksMu sync.Mutex

// rapidChecks is the fixed bounded number of property rounds. Under -short
// rapid divides it by five, which still leaves enough rounds for every action
// and branch to be covered deterministically without skipping.
const rapidChecks = 500

// runRapidCheck runs prop with a fixed round count, preserving the coverage
// assertions below under both normal and -short test runs.
func runRapidCheck(t *testing.T, prop func(*rapid.T)) {
	t.Helper()
	rapidChecksMu.Lock()
	defer rapidChecksMu.Unlock()
	previous := flag.Lookup("rapid.checks").Value.String()
	if err := flag.Set("rapid.checks", strconv.Itoa(rapidChecks)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := flag.Set("rapid.checks", previous); err != nil {
			t.Errorf("restore rapid.checks: %v", err)
		}
	}()
	rapid.Check(t, prop)
}

type electionMachineCoverage struct {
	savePeerOK           int
	savePeerRollback     int
	unpairDone           int
	adoptActiveOK        int
	adoptActiveQueued    int
	adoptInactiveBlocked int
	setGroupPromoted     int
	retryCleared         int
	staleRecordIgnored   int
}

type electionStateMachine struct {
	rootCtx     context.Context
	p           *peer
	host        *boundaryDRHost
	st          *recordingElectionStore
	peerIDs     []string
	credSeq     int
	epochSeq    map[string]int64
	lastTerm    int64
	lastCenter  string
	inactive    map[string]*Link
	activeLinks map[string]*Link
	cov         *electionMachineCoverage
}

func (m *electionStateMachine) nextCred(hubID string) string {
	m.credSeq++
	return fmt.Sprintf("cred-%s-%d", hubID, m.credSeq)
}

func (m *electionStateMachine) installActiveLink(hubID, cred string) *Link {
	if old := m.activeLinks[hubID]; old != nil {
		old.Cancel(errors.New("replaced"))
		m.inactive[hubID] = old
	}
	ctx, cancel := context.WithCancelCause(m.rootCtx)
	l := &Link{
		H:          m.p,
		HubID:      hubID,
		Credential: cred,
		Ctx:        ctx,
		Cancel:     cancel,
		Out:        make(chan peerOut, 32),
	}
	m.p.SetLink(hubID, l)
	m.activeLinks[hubID] = l
	return l
}

func (m *electionStateMachine) SavePeer(t *rapid.T) {
	hubID := rapid.SampledFrom(m.peerIDs).Draw(t, "peer")
	center := rapid.SampledFrom(append([]string{"hub-a"}, m.peerIDs...)).Draw(t, "center")
	term := rapid.Int64Range(0, m.lastTerm+5).Draw(t, "term")
	failPeer := rapid.Bool().Draw(t, "fail_peer")
	failGroup := rapid.Bool().Draw(t, "fail_group")

	m.st.mu.Lock()
	prevGroupErr, prevPeerErr := m.st.saveGroupErr, m.st.savePeerErr
	if failGroup {
		m.st.saveGroupErr = errors.New("injected group outage")
	} else {
		m.st.saveGroupErr = nil
	}
	if failPeer {
		m.st.savePeerErr = errors.New("injected peer outage")
	} else {
		m.st.savePeerErr = nil
	}
	m.st.mu.Unlock()

	cred := m.nextCred(hubID)
	prevGroup := m.p.Group()
	err := m.p.SavePeer(m.rootCtx, db.Peer{
		HubID:        hubID,
		Name:         "Peer " + hubID,
		CredentialID: cred,
		Token:        "tok-" + cred,
	}, Group{Center: center, Term: term})

	m.st.mu.Lock()
	m.st.saveGroupErr, m.st.savePeerErr = prevGroupErr, prevPeerErr
	m.st.mu.Unlock()

	if err != nil {
		if m.p.Group() != prevGroup {
			t.Fatalf("failed SavePeer mutated group from %+v to %+v", prevGroup, m.p.Group())
		}
		if failPeer && !failGroup {
			m.cov.savePeerRollback++
		}
		return
	}
	m.p.mu.Lock()
	meshPut(&m.p.committedPeers, hubID, cred)
	m.p.mu.Unlock()
	m.installActiveLink(hubID, cred)
	m.cov.savePeerOK++
}

func (m *electionStateMachine) activePeerIDs() []string {
	ids := make([]string, 0, len(m.activeLinks))
	for id, l := range m.activeLinks {
		if l != nil && m.p.ActivePeer(l) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func (m *electionStateMachine) UnpairPeer(t *rapid.T) {
	paired := make([]string, 0, len(m.peerIDs))
	for _, id := range m.peerIDs {
		if _, ok := m.p.PairedWith(id); ok {
			paired = append(paired, id)
		}
	}
	if len(paired) == 0 {
		t.Skip("no paired peers")
	}
	hubID := rapid.SampledFrom(paired).Draw(t, "peer")
	if old := m.activeLinks[hubID]; old != nil {
		m.inactive[hubID] = old
		delete(m.activeLinks, hubID)
	}
	removed, err := m.p.UnpairPeer(m.rootCtx, hubID, false)
	if err != nil || !removed {
		t.Fatalf("UnpairPeer(%s) = (%t, %v), want (true, nil)", hubID, removed, err)
	}
	m.cov.unpairDone++
}

func (m *electionStateMachine) AdoptFromActivePeer(t *rapid.T) {
	active := m.activePeerIDs()
	if len(active) == 0 {
		t.Skip("no active peers")
	}
	hubID := rapid.SampledFrom(active).Draw(t, "peer")
	l := m.activeLinks[hubID]
	center := rapid.SampledFrom(m.peerIDs).Draw(t, "center")
	term := rapid.Int64Range(m.lastTerm+1, m.lastTerm+6).Draw(t, "term")
	outage := rapid.Bool().Draw(t, "outage")
	m.st.mu.Lock()
	if outage {
		m.st.saveGroupErr = errors.New("temporary db outage")
	} else {
		m.st.saveGroupErr = nil
	}
	m.st.mu.Unlock()

	changed := m.p.AdoptPeerGroupInstance(l, Group{Center: center, Term: term}, "inst-"+center, "rapid gossip")
	if outage {
		if changed {
			t.Fatal("AdoptPeerGroupInstance installed remote group during DB outage")
		}
		m.cov.adoptActiveQueued++
	} else if changed {
		m.cov.adoptActiveOK++
	}
}

func (m *electionStateMachine) AdoptFromInactivePeer(t *rapid.T) {
	hubID := rapid.SampledFrom(m.peerIDs).Draw(t, "peer")
	stale := m.inactive[hubID]
	if stale == nil {
		ctx, cancel := context.WithCancelCause(m.rootCtx)
		defer cancel(nil)
		stale = &Link{H: m.p, HubID: hubID, Credential: "cred-revoked", Ctx: ctx, Cancel: cancel}
	}
	if m.p.ActivePeer(stale) {
		return
	}
	// Attempt both STONITH-like conflicting self-instance claim and high-term adoption from an inactive peer.
	if adopted := m.p.AdoptPeerGroupInstance(stale, Group{Center: "hub-a", Term: m.lastTerm + 200}, "inst-forged", "stale"); adopted {
		t.Fatal("inactive peer adopted group")
	}
	m.p.MeshRecord(stale, &Record{
		HubID:          "hub-a",
		Center:         "hub-a",
		Term:           m.lastTerm + 200,
		Instance:       "inst-forged",
		CenterInstance: "inst-forged",
		Epoch:          1,
		Rev:            1,
	})
	m.cov.adoptInactiveBlocked++
}

func (m *electionStateMachine) SetGroup(t *rapid.T) {
	center := rapid.SampledFrom(append([]string{"hub-a"}, m.peerIDs...)).Draw(t, "center")
	m.st.mu.Lock()
	m.st.saveGroupErr = nil
	m.st.mu.Unlock()
	prev := m.p.Group()
	next, err := m.p.SetGroup(center, prev.Term, "rapid admin")
	if err != nil {
		t.Fatalf("SetGroup failed with healthy store: %v", err)
	}
	if next.Term <= prev.Term {
		t.Fatalf("SetGroup did not advance term: prev=%+v next=%+v", prev, next)
	}
	m.cov.setGroupPromoted++
}

func (m *electionStateMachine) RetryGroup(t *rapid.T) {
	m.st.mu.Lock()
	m.st.saveGroupErr = nil
	m.st.mu.Unlock()
	hadPending := m.p.pendingGroup.Center != "" || m.p.pendingLocal.Center != ""
	m.p.RetryGroup()
	if hadPending && m.p.pendingGroup.Center == "" && m.p.pendingLocal.Center == "" {
		m.cov.retryCleared++
	}
}

func (m *electionStateMachine) DeliverMeshRecord(t *rapid.T) {
	active := m.activePeerIDs()
	if len(active) == 0 {
		t.Skip("no active peers")
	}
	hubID := rapid.SampledFrom(active).Draw(t, "hub")
	l := m.activeLinks[hubID]
	stale := rapid.Bool().Draw(t, "stale")
	rev := m.epochSeq[hubID]
	epoch := int64(1)
	if stale && rev >= 1 {
		epoch = 0 // older epoch guarantees !rec.Newer(cur)
		m.cov.staleRecordIgnored++
	} else {
		rev++
		m.epochSeq[hubID] = rev
	}
	m.p.MeshRecord(l, &Record{
		HubID:          hubID,
		Name:           "Hub " + hubID,
		Center:         "hub-a",
		Term:           m.p.Group().Term,
		Instance:       fmt.Sprintf("inst-%s-%d-%d", hubID, epoch, rev),
		CenterInstance: "inst-a",
		Epoch:          epoch,
		Rev:            rev,
	})
}

func (m *electionStateMachine) Check(t *rapid.T) {
	// 1. Inactive peers must never trigger STONITH self-fencing.
	if m.host.fenced.Load() || m.host.fenceCalls.Load() != 0 {
		t.Fatalf("unexpected STONITH self-fence triggered (calls=%d)", m.host.fenceCalls.Load())
	}

	// 2. Election term is monotonically non-decreasing; at equal term, center ID can only decrease.
	cur := m.p.Group()
	if cur.Term < m.lastTerm {
		t.Fatalf("election term regressed: got %+v, prev term=%d center=%q", cur, m.lastTerm, m.lastCenter)
	}
	if cur.Term == m.lastTerm && m.lastCenter != "" && cur.Center != m.lastCenter && cur.Center > m.lastCenter {
		t.Fatalf("election center tie-break regressed at term %d: %q -> %q", cur.Term, m.lastCenter, cur.Center)
	}
	m.lastTerm, m.lastCenter = cur.Term, cur.Center

	// 3. No unpaired peer leaks in committedPeers, dialErr, seenPending, or peerReadRetry.
	m.p.mu.Lock()
	for id := range m.p.committedPeers {
		if _, ok := m.p.peers[id]; !ok {
			m.p.mu.Unlock()
			t.Fatalf("committedPeers leaked unpaired hub %q", id)
		}
	}
	for id := range m.p.seenPending {
		if _, ok := m.p.peers[id]; !ok {
			m.p.mu.Unlock()
			t.Fatalf("seenPending leaked unpaired hub %q", id)
		}
	}
	for id := range m.p.peerReadRetry {
		if _, ok := m.p.peers[id]; !ok {
			m.p.mu.Unlock()
			t.Fatalf("peerReadRetry leaked unpaired hub %q", id)
		}
	}
	if len(m.p.records) > maxMeshRecords {
		n := len(m.p.records)
		m.p.mu.Unlock()
		t.Fatalf("records exceeded bound: %d > %d", n, maxMeshRecords)
	}
	m.p.mu.Unlock()

	// 4. Projections remain deterministically sorted.
	recs := m.p.RecordsForCenter("hub-a")
	for i := 1; i < len(recs); i++ {
		if recs[i-1].HubID >= recs[i].HubID {
			t.Fatalf("RecordsForCenter not strictly sorted: %q >= %q", recs[i-1].HubID, recs[i].HubID)
		}
	}
	ids := m.p.MemberAndPeerHubIDs("hub-a")
	if !slices.IsSorted(ids) {
		t.Fatalf("MemberAndPeerHubIDs not sorted: %v", ids)
	}
}

func TestRapidElectionAndPairingStateMachine(t *testing.T) {
	cov := &electionMachineCoverage{}
	runRapidCheck(t, func(rt *rapid.T) {
		st := newRecordingElectionStore()
		st.group = Group{Center: "hub-a", Term: 1}
		host := newBoundaryDRHost("hub-a", "inst-a", st, newStateOwnerRecordStore())
		host.view.Store(NewTopologyView("hub-a", map[string]*ViewHub{"hub-a": {Reachable: true}}))
		p := NewPeer(host, &TunnelState{}, nil, nil)
		dialCtx, dialCancel := context.WithCancel(t.Context())
		dialCancel() // prevent background network dial loops during synchronous state-machine steps
		p.StartState(dialCtx)
		p.SetGroupState(Group{Center: "hub-a", Term: 1})
		p.seenWake = nil // keep startDialer synchronous and deterministic without background workers

		sm := &electionStateMachine{
			rootCtx:     t.Context(),
			p:           p,
			host:        host,
			st:          st,
			peerIDs:     []string{"hub-b", "hub-c", "hub-d"},
			epochSeq:    map[string]int64{},
			lastTerm:    1,
			lastCenter:  "hub-a",
			inactive:    map[string]*Link{},
			activeLinks: map[string]*Link{},
			cov:         cov,
		}
		rt.Repeat(rapid.StateMachineActions(sm))
	})

	if cov.savePeerOK == 0 || cov.savePeerRollback == 0 || cov.unpairDone == 0 ||
		cov.adoptActiveOK == 0 || cov.adoptActiveQueued == 0 || cov.adoptInactiveBlocked == 0 ||
		cov.setGroupPromoted == 0 || cov.retryCleared == 0 || cov.staleRecordIgnored == 0 {
		t.Fatalf("state machine coverage incomplete: %+v", *cov)
	}
}

func TestRapidDRFenceNoOverflowAndDecisionInvariants(t *testing.T) {
	var hitIgnore, hitAdopt, hitDemote, hitSelfFence, hitNearMax int
	runRapidCheck(t, func(rt *rapid.T) {
		const self = "hub-m"
		const selfInst = "inst-self"
		curCenter := rapid.SampledFrom([]string{"hub-a", self, "hub-z"}).Draw(rt, "cur_center")
		curTerm := rapid.OneOf(
			rapid.Int64Range(0, 500),
			rapid.Int64Range(math.MaxInt64-250, math.MaxInt64),
		).Draw(rt, "cur_term")
		if curTerm >= math.MaxInt64-250 {
			hitNearMax++
		}
		selfFenced := rapid.Bool().Draw(rt, "self_fenced")
		propCenter := rapid.SampledFrom([]string{"", "hub-a", self, "hub-z"}).Draw(rt, "prop_center")
		propTerm := rapid.OneOf(
			rapid.Int64Range(0, 500),
			rapid.Int64Range(math.MaxInt64-250, math.MaxInt64),
		).Draw(rt, "prop_term")
		propInst := rapid.SampledFrom([]string{"", selfInst, "inst-other"}).Draw(rt, "prop_inst")

		res := EvaluateDRFence(self, selfInst, Group{Center: curCenter, Term: curTerm}, selfFenced, "hub-peer", propCenter, propTerm, propInst)
		switch res.Action() {
		case DRFenceIgnore:
			hitIgnore++
		case DRFenceAdopt:
			hitAdopt++
		case DRFenceDemote:
			hitDemote++
		case DRFenceSelfFence:
			hitSelfFence++
		default:
			rt.Fatalf("unexpected DRFenceAction %q", res.Action())
		}

		if selfFenced && res.Action() != DRFenceIgnore {
			rt.Fatalf("already selfFenced must ignore, got %s", res.Action())
		}
		if propCenter == "" && res.Action() != DRFenceIgnore {
			rt.Fatalf("empty proposalCenter must ignore, got %s", res.Action())
		}
		if !selfFenced && propCenter == self && propInst == "" && propTerm <= curTerm && res.Action() == DRFenceSelfFence {
			rt.Fatalf("N-1 peer with non-higher term (%d <= %d) falsely triggered self_fence", propTerm, curTerm)
		}
		if !selfFenced && propCenter == self && propInst == "inst-other" && propTerm >= curTerm && res.Action() != DRFenceSelfFence {
			rt.Fatalf("conflicting instance at term %d >= %d returned %s, want self_fence", propTerm, curTerm, res.Action())
		}
		if !selfFenced && propCenter != "" && propCenter != self {
			wantDemote := propTerm > curTerm || (propTerm == curTerm && propCenter < curCenter)
			if wantDemote && res.Action() != DRFenceDemote {
				rt.Fatalf("newer other center (%s,%d) vs (%s,%d) returned %s, want demote",
					propCenter, propTerm, curCenter, curTerm, res.Action())
			}
			if !wantDemote && res.Action() != DRFenceIgnore {
				rt.Fatalf("older other center (%s,%d) vs (%s,%d) returned %s, want ignore",
					propCenter, propTerm, curCenter, curTerm, res.Action())
			}
		}
	})

	if hitIgnore == 0 || hitAdopt == 0 || hitDemote == 0 || hitSelfFence == 0 || hitNearMax == 0 {
		t.Fatalf("DR fence property coverage incomplete: ignore=%d adopt=%d demote=%d fence=%d nearMax=%d",
			hitIgnore, hitAdopt, hitDemote, hitSelfFence, hitNearMax)
	}
}

func TestRapidMeshRecordCapacityAndClockClamping(t *testing.T) {
	var hitCapDrop, hitPairedAdmit, hitExpiredEvict, hitFutureClamp int
	runRapidCheck(t, func(rt *rapid.T) {
		st := newRecordingElectionStore()
		rs := newStateOwnerRecordStore()
		host := newBoundaryDRHost("hub-self", "inst-self", st, rs)
		p := NewPeer(host, &TunnelState{}, nil, nil)
		p.StartState(t.Context())
		p.SetGroupState(Group{Center: "hub-self", Term: 1})

		// Seed a mix of expired and fresh records up to capacity.
		now := time.Now()
		nExpired := rapid.IntRange(0, 8).Draw(rt, "n_expired")
		nFresh := maxMeshRecords - nExpired
		for i := range nExpired {
			id := fmt.Sprintf("hub-exp-%03d", i)
			p.SetRecord(id, &Record{HubID: id, Epoch: 1, Rev: 1}, now.Add(-meshRecordKeep-time.Minute))
		}
		for i := range nFresh {
			id := fmt.Sprintf("hub-fresh-%03d", i)
			p.SetRecord(id, &Record{HubID: id, Epoch: 1, Rev: 1}, now.Add(-time.Duration(i+1)*time.Second))
		}

		// Unknown hub arrives: succeeds only if expired entries freed room, else dropped without growing past bound.
		extraUnknown := rapid.IntRange(1, 10).Draw(rt, "extra_unknown")
		for i := range extraUnknown {
			id := fmt.Sprintf("hub-unknown-%03d", i)
			p.MeshRecord(nil, &Record{HubID: id, Name: id, Epoch: 1, Rev: 1})
			if p.RecordOf(id) != nil {
				if nExpired > 0 {
					hitExpiredEvict++
				}
			} else {
				hitCapDrop++
			}
		}

		// Directly paired peer must always be admitted even at full capacity.
		p.SetPeer(db.Peer{HubID: "hub-paired-vip", Name: "VIP", CredentialID: "cred-vip"})
		p.MeshRecord(nil, &Record{HubID: "hub-paired-vip", Name: "VIP", Epoch: 1, Rev: 1})
		if p.RecordOf("hub-paired-vip") == nil {
			rt.Fatal("directly paired peer was not admitted at full capacity")
		}
		hitPairedAdmit++

		p.mu.Lock()
		nRecs := len(p.records)
		p.mu.Unlock()
		if nRecs > maxMeshRecords {
			rt.Fatalf("records count %d exceeded maxMeshRecords %d", nRecs, maxMeshRecords)
		}

		// Bootstrap with a future timestamp must always clamp seenAt to <= now.
		skewHours := rapid.IntRange(1, 500).Draw(rt, "skew_hours")
		if err := rs.PutSetting(t.Context(), "mesh.records", map[string]KeptRecord{
			"hub-skew": {
				Record: &Record{HubID: "hub-skew", Name: "Skew", Epoch: 1, Rev: 1},
				Seen:   time.Now().Add(time.Duration(skewHours) * time.Hour).UTC(),
			},
		}); err != nil {
			rt.Fatal(err)
		}
		pBoot := NewPeer(host, &TunnelState{}, nil, nil)
		pBoot.StartState(t.Context())
		pBoot.Bootstrap(t.Context())
		if s := pBoot.SeenAt("hub-skew"); s.IsZero() || s.After(time.Now().Add(5*time.Second)) {
			rt.Fatalf("Bootstrap failed to clamp future timestamp: %v", s)
		}
		hitFutureClamp++
	})

	if hitCapDrop == 0 || hitPairedAdmit == 0 || hitExpiredEvict == 0 || hitFutureClamp == 0 {
		t.Fatalf("record capacity property coverage incomplete: capDrop=%d pairedAdmit=%d expEvict=%d futureClamp=%d",
			hitCapDrop, hitPairedAdmit, hitExpiredEvict, hitFutureClamp)
	}
}

// TestRapidLeftGroupPrunesStalePendingBeforeSelfPromotion interleaves a failed
// remote election with sender unpair/credential rotation and the removal of the
// last peer, asserting the self-promotion term stays bounded by the committed
// term instead of a stale (possibly MaxInt64) sender proposal.
func TestRapidLeftGroupPrunesStalePendingBeforeSelfPromotion(t *testing.T) {
	var queued, unpairSenderFirst, rotateSender, nearMax, selfPromoted int
	runRapidCheck(t, func(rt *rapid.T) {
		const self = "hub-a"
		st := newRecordingElectionStore()
		baseTerm := int64(rapid.IntRange(1, 200).Draw(rt, "base_term"))
		st.group = Group{Center: "hub-b", Term: baseTerm}
		host := newBoundaryDRHost(self, "inst-a", st, newStateOwnerRecordStore())
		p := NewPeer(host, &TunnelState{}, nil, nil)
		p.StartState(t.Context())
		p.SetRunningGroup(true, Group{Center: "hub-b", Term: baseTerm})

		linkFor := func(id, cred string) (*Link, context.CancelCauseFunc) {
			ctx, cancel := context.WithCancelCause(t.Context())
			l := &Link{
				H:          p,
				HubID:      id,
				Credential: cred,
				Ctx:        ctx,
				Cancel:     cancel,
				Out:        make(chan peerOut, 16),
			}
			p.SetPeerAndLink(db.Peer{HubID: id, Name: id, CredentialID: cred, Token: "tok-" + cred}, l)
			return l, cancel
		}
		linkB, cancelB := linkFor("hub-b", "cred-b")
		_, cancelC := linkFor("hub-c", "cred-c")
		defer cancelB(nil)
		defer cancelC(nil)
		p.SetCommittedPeers(map[string]string{"hub-b": "cred-b", "hub-c": "cred-c"})

		pendingTerm := rapid.OneOf(
			rapid.Int64Range(baseTerm+1, baseTerm+500),
			rapid.Int64Range(math.MaxInt64-64, math.MaxInt64),
		).Draw(rt, "pending_term")
		if pendingTerm >= math.MaxInt64-64 {
			nearMax++
		}

		st.mu.Lock()
		st.saveGroupErr = errors.New("temporary group outage")
		st.mu.Unlock()
		if changed := p.AdoptPeerGroup(linkB, Group{Center: "hub-x", Term: pendingTerm}, "b gossip"); changed {
			rt.Fatal("queued remote proposal must not install during outage")
		}
		if p.pendingPeer != "hub-b" || p.pendingGroup.Term != pendingTerm {
			rt.Fatalf("pending proposal not bound to hub-b: %+v peer=%q", p.pendingGroup, p.pendingPeer)
		}
		queued++

		rotate := rapid.Bool().Draw(rt, "rotate_credential")
		if rotate {
			rotateSender++
			p.SetPeer(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b2", Token: "tok-b2"})
			p.mu.Lock()
			p.committedPeers["hub-b"] = "cred-b2"
			p.mu.Unlock()
			removed, err := p.UnpairPeer(t.Context(), "hub-c", false)
			if err != nil || !removed {
				rt.Fatalf("UnpairPeer(hub-c) = (%t, %v), want (true, nil)", removed, err)
			}
		} else {
			unpairSenderFirst++
			removed, err := p.UnpairPeer(t.Context(), "hub-b", false)
			if err != nil || !removed {
				rt.Fatalf("UnpairPeer(hub-b) = (%t, %v), want (true, nil)", removed, err)
			}
		}

		// Another peer remains, so the hub stays remote and no promotion runs yet.
		if got := p.Group(); got != (Group{Center: "hub-b", Term: baseTerm}) {
			rt.Fatalf("group changed before last peer removal: %+v, want {hub-b %d}", got, baseTerm)
		}

		lastPeer := "hub-c"
		if rotate {
			lastPeer = "hub-b"
		}
		removed, err := p.UnpairPeer(t.Context(), lastPeer, false)
		if err != nil || !removed {
			rt.Fatalf("UnpairPeer(%s) = (%t, %v), want (true, nil)", lastPeer, removed, err)
		}

		got := p.Group()
		if got.Center != self {
			rt.Fatalf("self promotion failed after last peer removal: %+v", got)
		}
		if want := baseTerm + 1; got.Term != want {
			rt.Fatalf("self-promotion term = %d, want %d (stale pending term %d must be pruned)",
				got.Term, want, pendingTerm)
		}
		if p.pendingGroup.Center != "" {
			rt.Fatalf("stale pending copied into promotion: %+v", p.pendingGroup)
		}
		selfPromoted++

		// Recover persistence and flush the local promotion without replaying the stale term.
		st.mu.Lock()
		st.saveGroupErr = nil
		st.mu.Unlock()
		p.RetryGroup()
		if durable := st.group; durable != (Group{Center: self, Term: baseTerm + 1}) {
			rt.Fatalf("durable group = %+v, want {hub-a %d}", durable, baseTerm+1)
		}
	})

	if queued == 0 || unpairSenderFirst == 0 || rotateSender == 0 || nearMax == 0 || selfPromoted == 0 {
		t.Fatalf("left-group stale pending coverage incomplete: queued=%d unpairFirst=%d rotated=%d nearMax=%d promoted=%d",
			queued, unpairSenderFirst, rotateSender, nearMax, selfPromoted)
	}
}

func TestRapidVoiceMergeAndStatusBoundaries(t *testing.T) {
	var hitReplaced, hitAppended, hitMismatch, hitDupSkipped, hitAuthBlocked, hit503Blocked, hit503Fallback int
	runRapidCheck(t, func(rt *rapid.T) {
		nPrimary := rapid.IntRange(0, 6).Draw(rt, "n_primary")
		primary := make([]json.RawMessage, 0, nPrimary)
		nonVoiceCount := 0
		for i := range nPrimary {
			kind := rapid.SampledFrom([]string{"voice", "tool", "chat"}).Draw(rt, fmt.Sprintf("pkind_%d", i))
			id := rapid.SampledFrom([]string{"v1", "v2", "v3", "t1"}).Draw(rt, fmt.Sprintf("pid_%d", i))
			if kind != "voice" {
				nonVoiceCount++
			}
			primary = append(primary, json.RawMessage(fmt.Sprintf(`{"id":%q,"kind":%q,"status":"stopped"}`, id, kind)))
		}

		nVoice := rapid.IntRange(0, 5).Draw(rt, "n_voice")
		nIDs := rapid.IntRange(0, 6).Draw(rt, "n_ids")
		if nVoice != nIDs {
			hitMismatch++
		}
		localVoice := make([]json.RawMessage, nVoice)
		localIDs := make([]string, nIDs)
		seenLocal := map[string]bool{}
		for i := range nIDs {
			id := rapid.SampledFrom([]string{"", "v1", "v2", "v3", "v4"}).Draw(rt, fmt.Sprintf("lid_%d", i))
			localIDs[i] = id
			if i < nVoice && id != "" && seenLocal[id] {
				hitDupSkipped++
			}
			if i < nVoice && id != "" {
				seenLocal[id] = true
			}
		}
		for i := range nVoice {
			id := "v1"
			if i < len(localIDs) && localIDs[i] != "" {
				id = localIDs[i]
			}
			localVoice[i] = json.RawMessage(fmt.Sprintf(`{"id":%q,"kind":"voice","status":"running"}`, id))
		}

		merged := MergeLocalVoiceExtensions(primary, localVoice, localIDs)

		// Verify all non-voice entries survive, no duplicate running local voice IDs appear.
		gotNonVoice := 0
		runningIDs := map[string]int{}
		for _, raw := range merged {
			var m struct {
				ID     string `json:"id"`
				Kind   string `json:"kind"`
				Status string `json:"status"`
			}
			if err := json.Unmarshal(raw, &m); err != nil {
				rt.Fatalf("invalid merged JSON %q: %v", string(raw), err)
			}
			if m.Kind != "voice" {
				gotNonVoice++
			} else if m.Status == "running" {
				runningIDs[m.ID]++
				if runningIDs[m.ID] > 1 {
					rt.Fatalf("duplicate running local voice ID %q in merged output", m.ID)
				}
			}
		}
		if gotNonVoice != nonVoiceCount {
			rt.Fatalf("non-voice entries changed: got %d, want %d", gotNonVoice, nonVoiceCount)
		}
		if len(merged) > len(primary) {
			hitAppended++
		}
		if len(runningIDs) > 0 && len(merged) == len(primary) {
			hitReplaced++
		}

		// Status classification invariants (both general status space and explicit 503 auth/code matrix).
		checkStatus := func(status int, peerAuthed bool, code string) {
			body := []byte(fmt.Sprintf(`{"code":%q}`, code))
			got := ShouldFallbackVoiceStatus(status, peerAuthed, body)
			switch status {
			case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests:
				if got {
					rt.Fatalf("status %d must never trigger voice fallback", status)
				}
				hitAuthBlocked++
			case http.StatusServiceUnavailable:
				blockedCode := code == codeTokenStoreUnavailable || code == codeManagerOffline || code == codeAuthorizeUnsure
				if !peerAuthed && blockedCode {
					if got {
						rt.Fatalf("unauthenticated 503 with code %q must not fallback", code)
					}
					hit503Blocked++
				} else {
					if !got {
						rt.Fatalf("503 (peerAuthed=%t, code=%q) should trigger fallback", peerAuthed, code)
					}
					hit503Fallback++
				}
			}
		}
		status := rapid.SampledFrom([]int{
			http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusNotFound, http.StatusTooManyRequests,
			http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout,
		}).Draw(rt, "status")
		peerAuthed := rapid.Bool().Draw(rt, "peer_authed")
		code := rapid.SampledFrom([]string{"", codeTokenStoreUnavailable, codeManagerOffline, codeAuthorizeUnsure, "no_upstream"}).Draw(rt, "code")
		checkStatus(status, peerAuthed, code)
		checkStatus(http.StatusServiceUnavailable, rapid.Bool().Draw(rt, "peer_authed_503"),
			rapid.SampledFrom([]string{"", codeTokenStoreUnavailable, codeManagerOffline, codeAuthorizeUnsure, "no_upstream"}).Draw(rt, "code_503"))
	})

	if hitReplaced == 0 || hitAppended == 0 || hitMismatch == 0 || hitDupSkipped == 0 ||
		hitAuthBlocked == 0 || hit503Blocked == 0 || hit503Fallback == 0 {
		t.Fatalf("voice property coverage incomplete: replaced=%d appended=%d mismatch=%d dup=%d authBlk=%d 503Blk=%d 503Fb=%d",
			hitReplaced, hitAppended, hitMismatch, hitDupSkipped, hitAuthBlocked, hit503Blocked, hit503Fallback)
	}
}
