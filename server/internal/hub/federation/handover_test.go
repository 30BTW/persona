package federation

import (
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// TestHandoverRetryScheduledAndStoppedOnPeerLinks is the migrated handover half
// of the root TestMeshWorkersStopWithTheirGeneration case: a failed credential
// handover schedules exactly one retry, and shutting the peer links stops it.
func TestHandoverRetryScheduledAndStoppedOnPeerLinks(t *testing.T) {
	old := CredsHandoverRetryEvery
	CredsHandoverRetryEvery = 200 * time.Millisecond
	defer func() { CredsHandoverRetryEvery = old }()

	synctest.Test(t, func(t *testing.T) {
		store := newRecordingElectionStore()
		store.appTokensErr = errors.New("offline")
		host := &stateOwnerHost{
			electionWriteHost: electionWriteHost{id: "a", store: store},
			recStore:          newStateOwnerRecordStore(),
		}
		host.view.Store(NewTopologyView("a", map[string]*ViewHub{"other": {Reachable: true, Next: "other"}}))
		p := NewPeer(host, &TunnelState{}, nil, nil)
		p.SetContext(t.Context())
		p.SetRunning(true)
		p.SetGroupState(Group{Center: "other"})

		p.HandOverCredentials()
		synctest.Wait()
		if store.appTokensCalls != 1 {
			t.Fatalf("attempts = %d, want 1", store.appTokensCalls)
		}
		p.handoverMu.Lock()
		scheduled := p.handoverRetry != nil
		p.handoverMu.Unlock()
		if !scheduled {
			t.Fatal("failed handover did not schedule one retry")
		}

		p.StopPeerLinks()
		synctest.Sleep(2 * CredsHandoverRetryEvery)
		if store.appTokensCalls != 1 {
			t.Fatalf("handover retried after shutdown: attempts = %d", store.appTokensCalls)
		}
		p.handoverMu.Lock()
		cleared := p.handoverRetry == nil
		p.handoverMu.Unlock()
		if !cleared {
			t.Fatal("handover retry handle not cleared after StopPeerLinks")
		}
	})
}
