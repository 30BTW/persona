package agentswitch

import (
	"context"
	"sync"
	"testing"
)

// Initial queue loading can overlap an inventory event. Both paths must read the
// loaded flag under the queue mutex, including the no-store early return.
func TestAgentsSwitchConcurrentLoadAndList(t *testing.T) {
	for range 256 {
		h := newHost(t)
		h.SetStore(nil)
		q := &Queue{}
		start := make(chan struct{})
		var done sync.WaitGroup
		done.Add(2)
		go func() {
			defer done.Done()
			<-start
			New(h, q).LoadQueueForTest(context.Background())
		}()
		go func() {
			defer done.Done()
			<-start
			for range 8 {
				New(h, q).Listed("sample-machine")
			}
		}()
		close(start)
		done.Wait()
		loaded, items, running, retry := q.QueueStateForTest()
		ready := loaded && items != nil && running != nil && retry != nil
		if !ready {
			t.Fatal("concurrent listing lost the initialized queue")
		}
	}
}

// The queue's loaded flag is read under its lock when a session list arrives while the queue is being loaded (#7303);
// the reader and the loader run together, so only a -race run tells it from a read outside the lock.
func TestSwitchQueueListedReadsLoadedUnderItsLock(t *testing.T) {
	for range 500 {
		h := newHost(t)
		h.SetStore(nil)
		q := &Queue{}
		loaded := make(chan struct{})
		go func() {
			New(h, q).LoadQueueForTest(context.Background())
			close(loaded)
		}()
		New(h, q).Listed("mac")
		<-loaded
	}
}
