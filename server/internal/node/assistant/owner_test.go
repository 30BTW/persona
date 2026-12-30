package assistant

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"pgregory.net/rapid"
)

func TestReapedProcessCannotUnregisterReplacement(t *testing.T) {
	var o Owner
	first, second, third := newProcess(agentexec.ProcessStart{}), newProcess(agentexec.ProcessStart{}), newProcess(agentexec.ProcessStart{})
	o.Register("id", "first", first)
	o.Register("id", "second", second)
	if o.Forget("id", "first", first) || o.Provisional("first") != nil || o.Session("id") != second {
		t.Fatal("late process exit lost the new session")
	}
	held := o.Drain()
	o.Register("id", "third", third)
	if held["id"] != second || len(held) != 1 || o.Session("id") != third || len(o.Keys()) != 1 {
		t.Fatal("directory ownership leaked across adoption")
	}
}

// A process is removed from the session index and every provisional key bound to it, while a same-id replacement and
// another process's key survive.
func TestForgetProcGoesByIdentity(t *testing.T) {
	var o Owner
	p, next, other := newProcess(agentexec.ProcessStart{}), newProcess(agentexec.ProcessStart{}), newProcess(agentexec.ProcessStart{})
	o.Register("s", "key", p)
	if !o.ForgetProc("s", p) || o.Has("s") || o.Provisional("key") != nil || o.ForgetProc("s", p) {
		t.Fatal("the session and its provisional key must both be gone, once")
	}
	o.Register("s", "key", p)
	if active, keys := o.Active(), o.Keys(); !o.ForgetProc("s", p) || active["s"] != p || keys["key"] != p {
		t.Fatal("what a caller looks at changed under it")
	}
	o.Register("s", "key-old", p)
	o.Register("s", "key-next", next)
	o.Register("other", "key-other", other)
	if o.ForgetProc("s", p) || o.Session("s") != next || o.Provisional("key-old") != nil {
		t.Fatal("the replacement lost its session, or the old key stayed")
	}
	if o.Provisional("key-next") != next || o.Provisional("key-other") != other {
		t.Fatal("replacement and unrelated keys must survive")
	}
}

// A spare that becomes a conversation's is known as an assistant's at every moment. Run with -race.
func TestAdoptedSpareIsKnownAtEveryMoment(t *testing.T) {
	var o Owner
	start := agentexec.ProcessStart{ID: "spare", Agent: "dsh", Launcher: "dsh", Cmd: &exec.Cmd{Process: &os.Process{Pid: 7100}}}
	o.KeepSpare(newProcess(start))
	done := make(chan struct{})
	var readers sync.WaitGroup
	var lost atomic.Int64
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				if _, known := o.Local("spare"); !known || len(o.PIDRoots()) == 0 {
					lost.Add(1)
				}
			}
		})
	}
	for range 500 {
		o.AdoptSpare()
		if o.Session("spare") == nil {
			t.Fatal("the spare was not adopted")
		}
		o.KeepSpare(newProcess(start)) // the next one, before the last leaves
		o.Forget("spare", "", o.Session("spare"))
	}
	close(done)
	readers.Wait()
	if lost.Load() > 0 {
		t.Fatalf("nobody knew the process %d times", lost.Load())
	}
}

// A process that lost its key before its conversation was named is not found under both: a sweep would take the
// conversation for one that runs. Run with -race.
func TestAKeyNeverStandsBesideALaterName(t *testing.T) {
	var o Owner
	for i := range 64 { // others the answer lists too
		o.Register("", fmt.Sprint("other", i), newProcess(agentexec.ProcessStart{ID: "other"}))
	}
	var p atomic.Pointer[Process]
	done := make(chan struct{})
	var readers sync.WaitGroup
	var mixed atomic.Int64
	look := func(idn agentexec.ProcessIdentity, ok bool) {
		if ok && idn.Key == "key" && idn.ID == "named" {
			mixed.Add(1)
		}
	}
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				for _, idn := range o.ProvisionalIdentities() {
					look(idn.Identity(), true)
				}
				look(o.Local("key"))
				look(o.Read(RefTo(p.Load())))
			}
		})
	}
	for range 3000 {
		q := newProcess(agentexec.ProcessStart{})
		p.Store(q)
		o.Register("", "key", q)
		o.Forget("", "key", q) // it exited
		q.Named("named")       // and its start goes on
	}
	close(done)
	readers.Wait()
	if mixed.Load() > 0 {
		t.Fatalf("%d answers put the name beside the key", mixed.Load())
	}
}

// A warm process that exited before it was kept has looked for itself here already: kept now, it would stay for good.
func TestAnExitedProcessIsNotKeptWarm(t *testing.T) {
	var o Owner
	p, next := newProcess(agentexec.ProcessStart{}), newProcess(agentexec.ProcessStart{})
	p.WaitedFor()
	if o.KeepSpare(p) || o.Spare() != nil {
		t.Fatal("an exited process is kept warm")
	}
	if !o.KeepSpare(next) || o.KeepSpare(newProcess(agentexec.ProcessStart{})) || o.Spare() != next {
		t.Fatal("the first of two warm processes is the one kept")
	}
}

// Writers hold the Node's mutex, here outer; readers hold nothing. Whatever they read while a conversation is named,
// replaced or drained is one state of the tables, and what is left is what the writers did in turn. Run with -race.
func TestOwnerAnswersWhileItsTablesChange(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		type step struct{ op, id, proc int }
		steps := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) step {
			return step{rapid.IntRange(0, 6).Draw(rt, "op"), rapid.IntRange(0, 2).Draw(rt, "id"), rapid.IntRange(0, 4).Draw(rt, "proc")}
		}), 1, 40).Draw(rt, "steps")
		var outer sync.Mutex
		var o Owner
		procs := make([]*Process, 5)
		for i := range procs {
			procs[i] = newProcess(agentexec.ProcessStart{Agent: "codex", Cmd: &exec.Cmd{Process: &os.Process{Pid: 7000 + i}}}) // a pid, so that PIDRoots names it
		}
		sessions, keys, spare := map[string]*Process{}, map[string]*Process{}, (*Process)(nil)
		apply := func(s step) {
			outer.Lock()
			defer outer.Unlock()
			id, key, p := fmt.Sprint("s", s.id), fmt.Sprint("k", s.id), procs[s.proc]
			switch s.op {
			case 0:
				o.Register("", key, p)
				keys[key] = p
			case 1: // the thread got its name
				p.Named(id)
				o.Register(id, "", p)
				sessions[id] = p
			case 2:
				if o.Forget(id, key, p) != (sessions[id] == p) {
					panic("Forget told another process's conversation")
				}
				maps.DeleteFunc(sessions, func(k string, v *Process) bool { return k == id && v == p })
				maps.DeleteFunc(keys, func(k string, v *Process) bool { return k == key && v == p })
			case 3:
				o.ForgetProc(id, p)
				maps.DeleteFunc(sessions, func(k string, v *Process) bool { return k == id && v == p })
				maps.DeleteFunc(keys, func(_ string, v *Process) bool { return v == p })
			case 4:
				o.Drain()
				clear(sessions)
				clear(keys)
			case 5:
				if kept := o.KeepSpare(p); kept != (spare == nil) {
					panic("a warm process took another's place")
				} else if kept {
					spare = p
				}
			case 6:
				if o.TakeSpare() != spare {
					panic("took another spare")
				}
				spare = nil
			}
			// With outer held the tables stand still, whoever reads.
			if o.Session(id) != sessions[id] || o.Provisional(key) != keys[key] || o.Spare() != spare || o.Count() != len(sessions) {
				panic("the tables moved under the Node's mutex")
			}
		}
		done := make(chan struct{})
		var readers sync.WaitGroup
		for range 2 {
			readers.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
					}
					o.Local("s0")
					o.Status("s1")
					o.ProvisionalIdentities()
					o.PIDRoots()
					o.UpdateSet()
					for range o.Active() {
						o.Has("s2") // a caller may ask again while it looks
					}
				}
			})
		}
		for _, s := range steps {
			apply(s)
		}
		close(done)
		readers.Wait()
		if !maps.Equal(o.Active(), sessions) || !maps.Equal(o.Keys(), keys) || o.Spare() != spare {
			rt.Fatalf("the tables are not what was done to them: %d sessions, %d keys", o.Count(), len(o.Keys()))
		}
	})
}

// A rewind that waited in vain for a process to end puts it back. Its exit may have come just then: it looked for the
// process here already, so nothing would ever take it out again.
func TestARewindPutsBackOnlyAProcessThatRuns(t *testing.T) {
	var o Owner
	exited, runs, other := newProcess(agentexec.ProcessStart{ID: "conv"}), newProcess(agentexec.ProcessStart{ID: "conv"}), newProcess(agentexec.ProcessStart{ID: "conv"})
	exited.WaitedFor() // its group is still being swept: Exited is open
	if o.StaysAfterRewind("conv", exited); o.Has("conv") {
		t.Fatal("a rewind restored an exited process")
	}
	if o.StaysAfterRewind("conv", runs); o.Session("conv") != runs {
		t.Fatal("the process that did not end lost its conversation")
	}
	o.Register("conv", "", other)
	if o.StaysAfterRewind("conv", runs); o.Session("conv") != other {
		t.Fatal("a rewind took the conversation from the process that has it")
	}
}
