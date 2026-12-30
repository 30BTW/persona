//go:build !assistant_shard || assistant_channels_ext

package assistant

import (
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/channel"
)

// sinkState records what the channels ask of a sink's own state of a run.
type sinkState struct {
	mu              sync.Mutex
	aborts, nextTur int
}

func (st *sinkState) Abort()    { st.mu.Lock(); st.aborts++; st.mu.Unlock() }
func (st *sinkState) NextTurn() { st.mu.Lock(); st.nextTur++; st.mu.Unlock() }

func (st *sinkState) counts() (int, int) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.aborts, st.nextTur
}

// The channels tell the sink's own state of a run (chanLive.sink, the lark module's) when a held run's turn ends
// (NextTurn: its agent message goes with the turn) and when the watcher finds the run dropped (Abort, outside the
// channels' lock). With or without the lark module.
func TestChannelsTellTheSinkStateOfARun(t *testing.T) {
	s, _, _ := cotHub(t, false)
	r := cotRun(s)
	st := &sinkState{}
	s.channels().SinkState(r.ID, false, func() any { return st })
	finishRun(s, r, &channel.Result{Answer: "first part", Held: true})
	if aborts, next := st.counts(); aborts != 0 || next != 1 {
		t.Fatalf("held: aborts %d, next turns %d", aborts, next)
	}

	// The watcher looks at its run every second: it runs on a synctest bubble's clock, on the same Feishu fake without
	// the fake model's server (a real listener would hold the bubble's clock; the watcher asks no model).
	synctest.Test(t, func(t *testing.T) {
		f, _ := feishuHub("ou_a", time.Unix(100, 0))
		f.ownModels = true
		s := newTestService(t, f)
		r2 := bareCotRun(s) // the same run on a manager of its own, followed by a watcher this time
		waitFor(t, "watcher registration", func() bool { _, ok := s.channels().Turn(r2.ID); return ok })
		st2 := &sinkState{}
		s.channels().SinkState(r2.ID, false, func() any { return st2 })
		if err := s.channels().StopRuns(channelpace.NewBinding(r2.Channel, "", 0, 0, 0), r2.SessionID); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the watcher of a dropped run stopped", func() bool { aborts, _ := st2.counts(); return aborts != 0 })
		if aborts, next := st2.counts(); aborts != 1 || next != 0 {
			t.Fatalf("dropped: aborts %d, next turns %d", aborts, next)
		}
	})
}
