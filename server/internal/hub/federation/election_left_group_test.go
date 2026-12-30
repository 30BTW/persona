package federation

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// leftGroupHarness holds a hub whose committed center is the remote peer
// hub-b (term 2), paired with hub-b and hub-c. The store can be forced into
// an election-write outage to leave a failed remote proposal queued.
type leftGroupHarness struct {
	t       *testing.T
	p       *peer
	st      *recordingElectionStore
	linkB   *Link
	linkC   *Link
	bCancel context.CancelCauseFunc
	cCancel context.CancelCauseFunc
}

func newLeftGroupHarness(t *testing.T) *leftGroupHarness {
	t.Helper()
	st := newRecordingElectionStore()
	st.group = Group{Center: "hub-b", Term: 2}
	host := newBoundaryDRHost("hub-a", "inst-a", st, newStateOwnerRecordStore())
	p := NewPeer(host, &TunnelState{}, nil, nil)
	p.StartState(t.Context())
	p.SetRunningGroup(true, Group{Center: "hub-b", Term: 2})

	bCtx, bCancel := context.WithCancelCause(t.Context())
	cCtx, cCancel := context.WithCancelCause(t.Context())
	linkB := &Link{H: p, HubID: "hub-b", Credential: "cred-b", Ctx: bCtx, Cancel: bCancel, Out: make(chan peerOut, 16)}
	linkC := &Link{H: p, HubID: "hub-c", Credential: "cred-c", Ctx: cCtx, Cancel: cCancel, Out: make(chan peerOut, 16)}
	p.SetPeerAndLink(db.Peer{HubID: "hub-b", Name: "B", CredentialID: "cred-b", Token: "tok-b"}, linkB)
	p.SetPeerAndLink(db.Peer{HubID: "hub-c", Name: "C", CredentialID: "cred-c", Token: "tok-c"}, linkC)
	p.SetCommittedPeers(map[string]string{"hub-b": "cred-b", "hub-c": "cred-c"})

	t.Cleanup(func() {
		bCancel(nil)
		cCancel(nil)
	})
	return &leftGroupHarness{t: t, p: p, st: st, linkB: linkB, linkC: linkC, bCancel: bCancel, cCancel: cCancel}
}

// queuePendingFromB forces an election-write failure while hub-b is active,
// leaving its proposal tagged to hub-b in pendingGroup.
func (h *leftGroupHarness) queuePendingFromB(term int64) {
	h.t.Helper()
	h.st.mu.Lock()
	h.st.saveGroupErr = errors.New("injected election write outage")
	h.st.mu.Unlock()
	if h.p.AdoptPeerGroup(h.linkB, Group{Center: "hub-x", Term: term}, "b gossip") {
		h.t.Fatal("failed adoption unexpectedly installed the remote group during outage")
	}
	if h.p.pendingPeer != "hub-b" || h.p.pendingCredential != "cred-b" {
		h.t.Fatalf("pending election not bound to hub-b/cred-b: peer=%q cred=%q", h.p.pendingPeer, h.p.pendingCredential)
	}
	if h.p.pendingGroup.Term != term {
		h.t.Fatalf("pending term = %d, want %d", h.p.pendingGroup.Term, term)
	}
}

func (h *leftGroupHarness) recoverStore() {
	h.t.Helper()
	h.st.mu.Lock()
	h.st.saveGroupErr = nil
	h.st.mu.Unlock()
}

func (h *leftGroupHarness) unpair(hubID string) {
	h.t.Helper()
	removed, err := h.p.UnpairPeer(h.t.Context(), hubID, false)
	if err != nil || !removed {
		h.t.Fatalf("UnpairPeer(%s) = (%t, %v), want (true, nil)", hubID, removed, err)
	}
}

func (h *leftGroupHarness) rotateBCredential(newCred string) {
	h.t.Helper()
	h.p.SetPeer(db.Peer{HubID: "hub-b", Name: "B", CredentialID: newCred, Token: "tok-" + newCred})
	h.p.mu.Lock()
	h.p.committedPeers["hub-b"] = newCred
	h.p.mu.Unlock()
}

// TestLeftGroupPrunesUnpairedSenderTermBeforeLastPeerPromotion reproduces the
// stale pending term that an unpaired sender leaves behind while another peer
// remains, then surfaces when the last peer is removed.
func TestLeftGroupPrunesUnpairedSenderTermBeforeLastPeerPromotion(t *testing.T) {
	h := newLeftGroupHarness(t)
	h.queuePendingFromB(100)

	// Remove hub-b while hub-c is still paired: leftGroup returns early and the
	// stale pending election survives until the final peer is gone.
	h.unpair("hub-b")
	if got := h.p.Group(); got != (Group{Center: "hub-b", Term: 2}) {
		t.Fatalf("group changed while another peer remains: %+v, want {hub-b 2}", got)
	}
	if h.p.pendingPeer != "hub-b" {
		t.Fatalf("precondition: stale pending should survive the early return, peer=%q", h.p.pendingPeer)
	}

	// Removing the last peer must self-promote from the committed term, not
	// adopt hub-b's stale term 100.
	h.unpair("hub-c")
	if got := h.p.Group(); got != (Group{Center: "hub-a", Term: 3}) {
		t.Fatalf("group after last peer removal = %+v, want {hub-a 3} (stale term must be discarded)", got)
	}
	if h.p.pendingGroup.Center != "" {
		t.Fatalf("stale pending election was copied into the promotion: %+v", h.p.pendingGroup)
	}

	// The durable store was still down during promotion; recovery must persist
	// the same local promotion without replaying the stale term.
	h.recoverStore()
	h.p.RetryGroup()
	if got := h.st.group; got != (Group{Center: "hub-a", Term: 3}) {
		t.Fatalf("durable group after retry = %+v, want {hub-a 3}", got)
	}
}

// TestLeftGroupSelfPromotesWhenStalePendingTermIsExhausted covers the overflow
// corner: a stale MaxInt64 sender term must not make promote validation fail
// with "group term exhausted" and leave the hub on a remote center.
func TestLeftGroupSelfPromotesWhenStalePendingTermIsExhausted(t *testing.T) {
	h := newLeftGroupHarness(t)
	h.queuePendingFromB(math.MaxInt64)

	h.unpair("hub-b")
	if got := h.p.Group(); got.Center != "hub-b" {
		t.Fatalf("group unexpectedly changed before last peer removal: %+v", got)
	}
	h.unpair("hub-c")

	got := h.p.Group()
	if got.Center != "hub-a" {
		t.Fatalf("hub stayed remote after last peer removal: %+v, want self center hub-a", got)
	}
	if got.Term != 3 {
		t.Fatalf("self-promotion term = %d, want 3 (MaxInt64 pending term must be pruned)", got.Term)
	}
}

// TestLeftGroupDiscardsPendingAfterSenderRepairedCredential covers credential
// rotation: a re-paired sender with a new credential keeps its old pending
// term, which must not survive into the no-peer self-promotion after the
// remaining peers are removed.
func TestLeftGroupDiscardsPendingAfterSenderRepairedCredential(t *testing.T) {
	h := newLeftGroupHarness(t)
	h.queuePendingFromB(math.MaxInt64)

	// hub-b completes a re-pair with a rotated credential while hub-c remains.
	h.rotateBCredential("cred-b2")
	if got := h.p.pendingCredential; got != "cred-b" {
		t.Fatalf("precondition: pending still bound to old credential, got %q", got)
	}

	// Remove hub-c first; hub-b (now under cred-b2) still counts as a peer, so
	// leftGroup returns early and the stale proposal survives.
	h.unpair("hub-c")
	if got := h.p.Group(); got.Center != "hub-b" {
		t.Fatalf("group changed while hub-b remains paired: %+v", got)
	}

	// Removing the re-paired sender last must prune its stale-credential pending
	// term instead of exhausting promotion with MaxInt64.
	h.unpair("hub-b")
	if got := h.p.Group(); got != (Group{Center: "hub-a", Term: 3}) {
		t.Fatalf("group after last peer removal = %+v, want {hub-a 3}", got)
	}
}
