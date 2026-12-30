package assistant

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

const failedWords = "API Error: 503 no eligible upstream account is currently available"

func failedVerdict() assistantrecovery.Verdict {
	return assistantrecovery.ClassifyFailure(true, true, false, false, true, false, "claude", failedWords, "", time.Time{}, time.Now(), 0, nil)
}

func runningOn(o *Owner, id, model string) *Process {
	p := NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: "claude"}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{Model: model}, nil)
	p.WatchedOn(nil, nil, false)
	o.Register(id, "", p)
	return p
}

// A failed turn is tried once more on its model and then on each other one its launcher has, and on none twice.
func TestAChainTriesEachModelOnce(t *testing.T) {
	var o Owner
	rs := NewRecoveries()
	list := proto.LauncherModels{Models: []proto.AgentModel{{ID: "a"}, {ID: "b"}, {ID: "c"}}}
	p := runningOn(&o, "conv", "a")
	var ran []string
	for range 20 {
		a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		if a.Switches() {
			moved, ok := a.Switch(&o, list, assistantrecovery.Fit{})
			if !ok {
				break
			}
			p = runningOn(&o, "conv", moved.To())
			rs.Follows(a.Recovery(), p)
		}
		ran = append(ran, a.Execution().Model)
		a.Sent()
		a.Ended()
	}
	if got, want := len(ran), 5; got != want || ran[0] != "a" || ran[1] != "b" || ran[2] != "b" || ran[3] != "c" || ran[4] != "c" {
		t.Fatalf("after the first failure on a: %q", ran)
	}
	end, ok := rs.End("conv", rs.Of("conv"))
	if tried, _, exhausted := end.Exhausted(); !ok || !exhausted || end.Words() != failedWords || len(tried) == 0 || rs.Of("conv") != nil {
		t.Fatalf("the spent chain says %+v, %v", end, ok)
	}
}

// A compaction that began before the failure was looked at has the process: no chain begins or goes on, whatever connection it is on.
func TestACompactionHasNoChain(t *testing.T) {
	var o Owner
	rs := NewRecoveries()
	p := runningOn(&o, "conv", "a")
	refuses := func(when string, before *Recovery) {
		a, held := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
		if parked := rs.Park(&o, p, nil, NewFailure(failedWords, nil), true); a != nil || held || parked || rs.Of("conv") != before {
			t.Fatalf("%s: attempt %v, held %v, parked %v, chain %p, before %p", when, a, held, parked, rs.Of("conv"), before)
		}
	}
	p.compacting = true
	refuses("without a chain", nil)
	p.compacting = false
	a, _ := rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	a.Sent()
	a.Ended()
	p.manual = true
	refuses("with a chain", a.Recovery())
}

// Failures, results, new messages, exits and a change of the connection come in any order: a refused one changes no
// chain, one chain has at most one attempt being sent, and a failure taken in between is told to the next connection
// once. Run with -race.
func TestAConversationHasOneChain(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var first, second Owner
		rs := NewRecoveries()
		o, p := &first, runningOn(&first, "conv", "a")
		var sending *Attempt
		var parked bool
		done := make(chan struct{})
		var readers sync.WaitGroup
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					rs.Standing()
					rs.Sending("conv")
					rs.Switched("conv", nil)
					rs.AskedFor("conv")
				}
			}
		})
		defer readers.Wait()
		defer close(done)
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			before := rs.Of("conv")
			switch rapid.IntRange(0, 6).Draw(t, "step") {
			case 0: // p fails; the connection that ended does not get here, it keeps the failure
				if parked {
					continue
				}
				a, held := rs.Next(o, p, nil, NewFailure(failedWords, nil), failedVerdict())
				if _, on := rs.Sending("conv"); a != nil && before != nil && sending != nil || held && !on {
					t.Fatal("a second attempt is sent beside the first")
				}
				if a != nil {
					sending = a
				}
			case 1: // a process that is not the conversation's any more fails
				old := NewProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude"}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{Model: "a"}, nil)
				if a, held := rs.Next(o, old, nil, NewFailure("late", nil), failedVerdict()); a != nil || held || rs.Of("conv") != before {
					t.Fatal("a late failure went on, or changed the conversation's chain")
				}
				if before != nil && rs.Park(o, old, nil, NewFailure("late", nil), true) || rs.Of("conv") != before && before != nil {
					t.Fatal("a late failure was kept for the next connection")
				}
				if before == nil {
					rs.Drop("conv")
				}
			case 2: // the attempt went out
				if sending != nil {
					sending.Sent()
					sending.Ended()
					sending = nil
				}
			case 3: // a newer message
				if r, held := rs.Drop("conv"); r != before || rs.Of("conv") != nil || held && sending == nil && !parked {
					t.Fatal("the newer message left a chain, or let go of a turn nobody held")
				}
				parked = false
			case 4: // a result that needs no chain
				rs.Over("conv", "claude")
				parked = false
			case 5: // p fails between two connections
				if sending == nil && rs.Park(o, p, nil, NewFailure(failedWords, nil), true) {
					parked = true
				}
			case 6: // the next connection takes over, once nothing is being sent
				if sending != nil {
					continue
				}
				o = map[*Owner]*Owner{&first: &second, &second: &first}[o]
				o.Register("conv", "", p)
				r, f := rs.TakeOver("conv", p)
				if (f != nil) != parked || f != nil && r != before {
					t.Fatalf("taken over with a failure: %v, want %v", f != nil, parked)
				}
				if f != nil {
					rs.Resumes("conv", r)
				}
				parked = false
			}
			if sending != nil {
				if _, on := rs.Sending("conv"); rs.Of("conv") == sending.Recovery() && !on {
					t.Fatal("an attempt that is being sent is not known to be")
				}
			}
		}
		if sending != nil {
			sending.Ended()
		}
	})
}

// Many results at once: those of one conversation send one attempt and leave the rest to it, and conversations that begin
// and end their chains meanwhile keep each their own. Run with -race.
func TestResultsAtOnceSendOneAttemptPerConversation(t *testing.T) {
	const others, rounds = 8, 200
	var o Owner
	rs := NewRecoveries()
	shared := runningOn(&o, "shared", "a")
	var sent, kept atomic.Int32
	var left [others]*Recovery
	var all sync.WaitGroup
	fails := func(p *Process) (*Attempt, bool) {
		return rs.Next(&o, p, nil, NewFailure(failedWords, nil), failedVerdict())
	}
	for range 16 {
		all.Go(func() {
			if a, held := fails(shared); a != nil {
				sent.Add(1)
			} else if held {
				kept.Add(1)
			}
		})
	}
	for i := range others {
		p := runningOn(&o, fmt.Sprint("conv-", i), "a")
		all.Go(func() {
			for range rounds {
				a, _ := fails(p)
				if a == nil || rs.Of(p.ID()) != a.Recovery() {
					t.Errorf("%s: its failure began no chain of its own", p.ID())
					return
				}
				a.Sent()
				a.Ended()
				if r, _ := rs.Drop(p.ID()); r != a.Recovery() {
					t.Errorf("%s: another conversation's step took its chain", p.ID())
				}
			}
			a, _ := fails(p)
			left[i] = a.Recovery()
		})
	}
	all.Wait()
	if sent.Load() != 1 || kept.Load() != 15 {
		t.Fatalf("16 results of one turn sent %d attempts and left %d to it", sent.Load(), kept.Load())
	}
	for i, r := range left {
		if rs.Of(fmt.Sprint("conv-", i)) != r {
			t.Fatalf("conv-%d lost its chain", i)
		}
	}
}
