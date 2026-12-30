package assistant

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// seated is one connection of a resident node with its own tables and policy.
type seated struct {
	Seat
	*testConnection
}

// testConnection is a connection to tell from another.
type testConnection struct{ name string }

func (*testConnection) AssistantLog(string, ...any) {}

func seatAt(r *Resident, name string) seated {
	c := &testConnection{name}
	return seated{NewSeat(r, c, &Owner{}, &execpolicy.PolicyStore{}), c}
}

func newTestResident() *Resident { return NewResident(NewRecoveries(), NewWarmPool()) }

func appServer(id, key string) *Process {
	p := NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "codex"}, agentexec.ProcessRun{Busy: true}, modelswitch.Execution{}, nil)
	p.WatchedOn(nil, nil, false)
	NewCodexConn(p, agentexec.CodexLink{Key: key}, nil)
	return p
}

// A process restored on a connection is on that one already: taking over moves nothing. The next connection binds the
// router once, for all of them.
func TestTakingOverBindsTheConnectionOnce(t *testing.T) {
	r := newTestResident()
	first, second := seatAt(r, "first"), seatAt(r, "second")
	p, q := appServer("p", "p-key"), appServer("q", "q-key")
	if !first.Publish(p) || !first.Publish(q) {
		t.Fatal("a running process was not published")
	}
	at := r.router.Snapshot().Generation()
	for i, s := range []seated{first, second} {
		if i > 0 {
			first.HandOver()
		}
		if taken, _ := s.TakeOver(); len(taken) != 2 || p.Connection() != Connection(s.testConnection) || r.router.Snapshot().Generation() != at+uint64(i) {
			t.Fatalf("%s took %d over, on %v, generation %d after %d", s.name, len(taken), p.Connection(), r.router.Snapshot().Generation(), at)
		}
		if s.owner.Session("p") != p || s.owner.Provisional("q-key") != q {
			t.Fatalf("%s does not find the processes", s.name)
		}
	}
	if first.owner.Count() != 0 || first.owner.Provisional("p-key") != nil {
		t.Fatal("the ended connection still has a process")
	}
}

// Hand-overs, take-overs, replacements, failures and exits of one conversation come in any order, exits at the same time as
// the step after them. A process that exited is in no table, its chain goes with it and a successor's stays, and the
// process that runs is found by the connection there is and by the next. Run with -race.
func TestAConversationIsFoundOnEveryConnection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		r := newTestResident()
		var node sync.Mutex // the Node's: a change of the tables holds it
		seats := []seated{seatAt(r, "0")}
		over := false // the last one handed its conversations over
		var p *Process
		var exits sync.WaitGroup
		exit := func(q *Process, s seated) { // as the node does the moment Wait returns
			q.WaitedFor()
			s.Forget(q, false)
			node.Lock()
			defer node.Unlock()
			for _, at := range seats {
				if q.Connection() == Connection(at.testConnection) {
					at.owner.ForgetProc("conv", q)
				}
			}
		}
		for _, step := range rapid.SliceOfN(rapid.SampledFrom([]string{"start", "exit", "fail", "leave", "take over"}), 1, 30).Draw(t, "steps") {
			now := seats[len(seats)-1]
			switch step {
			case "start":
				if over || p != nil {
					continue
				}
				p = appServer("conv", "key")
				node.Lock()
				if old := now.owner.Session("conv"); old != nil { // it exited, and its exit did not come this far yet
					now.owner.ForgetProc("conv", old)
					now.Forget(old, false)
				}
				ok := now.Publish(p)
				node.Unlock()
				if !ok {
					t.Fatal("a running process was not published")
				}
			case "exit":
				if p == nil {
					continue
				}
				q := p
				p = nil
				exits.Go(func() { exit(q, now) })
				if rapid.Bool().Draw(t, "exit is over first") {
					exits.Wait()
				}
			case "fail":
				if p == nil {
					continue
				}
				node.Lock()
				if over {
					if parked, here := now.Park(p, nil, NewFailure(failedWords, nil), r.recoveries); !parked || !here {
						t.Fatalf("a failure between two connections was not kept: %v, %v", parked, here)
					}
				} else if a, _ := r.recoveries.Next(now.owner, p, nil, NewFailure(failedWords, nil), failedVerdict()); a != nil {
					a.Sent()
					a.Ended()
				}
				node.Unlock()
			case "leave":
				if over {
					continue
				}
				node.Lock()
				now.HandOver()
				node.Unlock()
				over = true
			case "take over":
				if !over {
					continue
				}
				next := seatAt(r, "next")
				node.Lock()
				seats = append(seats, next)
				taken, _ := next.TakeOver()
				node.Unlock()
				if over = false; p != nil && (len(taken) != 1 || taken[0] != p) {
					t.Fatalf("the running process was not taken over: %v", taken)
				}
			}
		}
		exits.Wait()
		for i, s := range seats {
			want := p
			if i < len(seats)-1 || over {
				want = nil
			}
			if s.owner.Session("conv") != want || (s.owner.Provisional("key") != nil) != (want != nil) {
				t.Fatalf("connection %d of %d has %p, want %p", i, len(seats), s.owner.Session("conv"), want)
			}
		}
		if got := seats[len(seats)-1].Holder("conv"); got != p {
			t.Fatalf("the next connection finds %p, want %p", got, p)
		}
		if chain := r.recoveries.Of("conv"); chain != nil && chain.proc != p {
			t.Fatalf("a chain is left of a process that exited")
		}
	})
}

// A process that was let go is not the conversation's any more: its late end takes neither its successor nor the
// successor's chain away, and one that cannot go on is stopped at the hand-over with its own chain alone.
func TestALateEndLeavesTheSuccessor(t *testing.T) {
	r := newTestResident()
	s := seatAt(r, "only")
	old, next := appServer("conv", "old"), appServer("conv", "next")
	s.Publish(old)
	s.Forget(old, true)
	s.owner.ForgetProc("conv", old)
	s.Publish(next)
	a, _ := r.recoveries.Next(s.owner, next, nil, NewFailure(failedWords, nil), failedVerdict())
	a.Sent()
	a.Ended()
	s.Forget(old, false)
	if s.Holder("conv") != next || r.recoveries.Of("conv") != a.Recovery() {
		t.Fatal("the late end of the old process took its successor's place or chain away")
	}
	next.Stop() // asked to end; its Wait has not returned
	if stop := s.HandOver(); len(stop) != 1 || stop[0] != next || s.Holder("conv") != nil || r.recoveries.Of("conv") != nil {
		t.Fatalf("a stopped process went on: %v", stop)
	}
	for name, end := range map[string]func(*Process){"asked to end": (*Process).Stop, "waited for": (*Process).WaitedFor} {
		last := appServer("conv", "last")
		s := seatAt(r, "before")
		s.TakeOver()
		s.Publish(last)
		s.HandOver()
		if parked, here := s.Park(last, nil, NewFailure(failedWords, nil), r.recoveries); !parked || !here {
			t.Fatalf("a failure between two connections was not kept: %v, %v", parked, here)
		}
		end(last)
		after := seatAt(r, "after")
		if taken, failed := after.TakeOver(); len(taken)+len(failed) != 0 || after.Holder("conv") != nil || after.owner.Provisional("last") != nil {
			t.Fatalf("a process %s between two connections was taken over: %v", name, taken)
		}
		if r.recoveries.Of("conv") != nil {
			t.Fatalf("%s: the chain of a process that was not taken over is left", name)
		}
	}
}

// A process restored on this connection may exit before the connection takes over, and its exit be read later still: taking
// over leaves none of its names.
func TestTakingOverForgetsARestoredProcessThatExited(t *testing.T) {
	s, p := seatAt(newTestResident(), "only"), appServer("conv", "key")
	if !s.Publish(p) {
		t.Fatal("a running process was not published")
	}
	p.WaitedFor()
	if taken, _ := s.TakeOver(); len(taken) != 0 || s.owner.Session("conv") != nil || s.owner.Provisional("key") != nil || s.Holder("conv") != nil {
		t.Fatalf("took over %v; by the conversation %p, by the key %p, for the next connection %p", taken, s.owner.Session("conv"), s.owner.Provisional("key"), s.Holder("conv"))
	}
}

// A replacement goes on with the chain before the process it replaces has left the tables. Whichever way that one leaves
// then, the chain stays, and ends with the replacement.
func TestAReplacementKeepsTheChain(t *testing.T) {
	for name, leaves := range map[string]func(s seated, old *Process){
		"its end is read late":             func(s seated, old *Process) { s.Forget(old, false) },
		"its connection hands over late":   func(s seated, _ *Process) { s.HandOver() },
		"the next connection looks for it": func(s seated, _ *Process) { seatAt(s.at, "next").TakeOver() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestResident()
			s, old, next := seatAt(r, "first"), appServer("conv", "old"), appServer("conv", "next")
			s.Publish(old)
			a, _ := r.recoveries.Next(s.owner, old, nil, NewFailure(failedWords, nil), failedVerdict())
			a.Sent()
			a.Ended()
			r.recoveries.Follows(a.Recovery(), next)
			old.Stop()
			leaves(s, old)
			if r.recoveries.Of("conv") != a.Recovery() {
				t.Fatal("the old process took its replacement's chain away")
			}
			after := seatAt(r, "after")
			after.Publish(next)
			after.Forget(next, false)
			if r.recoveries.Of("conv") != nil {
				t.Fatal("the chain is left of a replacement that ended")
			}
		})
	}
}

// A process whose Wait returns while it is put in the tables is never left in them: its pid, given to another process,
// would name the conversation there for as long as the node runs. It is on the connection all the same, where its exit
// looks for it.
func TestAdoptLeavesOutAProcessThatExitedAsItWasInstalled(t *testing.T) {
	for _, c := range []struct {
		name      string
		end       func(*Process)
		installed bool
	}{
		{"running", func(*Process) {}, true},
		{"waited for, group still being swept", (*Process).WaitedFor, false},
		{"exited", func(p *Process) { p.WaitedFor(); p.Ended() }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, p := seatAt(newTestResident(), "only"), appServer("conv-1", "codex-key")
			c.end(p)
			if got := s.Publish(p); got != c.installed {
				t.Fatalf("installed %v, want %v", got, c.installed)
			}
			if p.Connection() != Connection(s.testConnection) {
				t.Fatal("it is not on the connection: an exit after this would look in the old one's tables")
			}
			if inTables := s.Holder("conv-1") == p || s.owner.Provisional("codex-key") == p; inTables != c.installed {
				t.Fatalf("in the connection's tables: %v, want %v", inTables, c.installed)
			}
		})
	}
}

// A failure read on the connection that ended, once the next one took the process over, is that one's to look at.
func TestAFailureGoesWhereItsProcessIs(t *testing.T) {
	r := newTestResident()
	first, next := seatAt(r, "first"), seatAt(r, "next")
	p := appServer("conv", "key")
	first.Publish(p)
	first.HandOver()
	next.TakeOver()
	if parked, here := first.Park(p, nil, NewFailure(failedWords, nil), r.recoveries); parked || here || r.recoveries.Of("conv") != nil {
		t.Fatalf("the ended connection kept a failure nobody looks for: parked %v, here %v", parked, here)
	}
}

// What a conversation's last process was allowed to write is kept for its replacement. The end of an earlier one, read
// late, does not put its own in that place.
func TestALateEndKeepsTheLaterWritePolicy(t *testing.T) {
	started := func(sandbox bool) *Process {
		p := newProcess(agentexec.ProcessStart{ID: "conv", Agent: "claude", WritePolicy: proto.AssistantWriteBoundary{Mode: proto.AssistantWriteEnforce, OSSandbox: sandbox}})
		p.WatchedOn(nil, nil, false)
		return p
	}
	r := newTestResident()
	s := seatAt(r, "only")
	old, later := started(false), started(true)
	for _, p := range []*Process{old, later} {
		s.Publish(p)
		s.Forget(p, false)
		s.owner.ForgetProc("conv", p)
	}
	s.Forget(old, false)
	s.HandOver()
	policy := &execpolicy.PolicyStore{}
	NewSeat(r, &testConnection{"next"}, &Owner{}, policy).TakeOver()
	if got := policy.Launch("conv"); !got.OSSandbox {
		t.Fatalf("the replacement starts with %+v, the earlier process's", got)
	}
}
