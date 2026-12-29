package integration_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ids are those of the notices the owner got that say what of an approval result.
func (r *rig) ids(what string) (ids []string) {
	r.node.set(func() {
		for _, p := range r.node.pushes {
			if strings.HasPrefix(p.Notification.ID, "approval_"+what+"_") {
				ids = append(ids, p.Notification.ID)
			}
		}
	})
	return ids
}
func (r *rig) noticed(what string) int { return len(r.ids(what)) }

// lostResult sends an approval result whose answer is lost to a conversation that cannot be read from then on.
func (r *rig) lostResult() {
	r.t.Helper()
	r.approval(mark)
	r.sendsLost()
}

func (r *rig) sendsLost() {
	r.t.Helper()
	r.node.status("side", "working")
	r.node.set(func() {
		r.node.unread = true
		r.node.onTaken = func(string, string) error { return rpc.ErrClosed }
	})
	r.start().run()
	r.waitFor("the result to be queued", func() bool { return len(r.queued("side")) == 1 })
	r.node.status("side", "idle")
	r.pass(0)
}

func (r *rig) minutes(n int) {
	for range n {
		r.pass(time.Minute)
	}
}

// keptWaiting wants the result sent once and still queued, and the owner told times times, always with the same id.
func (r *rig) keptWaiting(when string, times int) {
	r.t.Helper()
	ids := r.ids("unreadable")
	if n, left, over := r.node.arrived("side", mark), len(r.queued("side")), r.noticed("unconfirmed"); n != 1 || left != 1 || over != 0 || len(ids) != times || len(slices.Compact(ids)) > 1 {
		r.t.Fatalf("%s: arrived %d, queued %d, told that it is over %d time(s), that it is looked for %v; want 1, 1, 0 and %d", when, n, left, over, ids, times)
	}
}

// readable has everything work again, and wants the result settled with nobody told anything more.
func (r *rig) readable(told int) {
	r.t.Helper()
	r.node.set(func() { r.node.unread, r.node.away = false, false })
	r.node.status("side", "idle")
	r.minutes(5)
	if n, left, now, over := r.node.arrived("side", mark), len(r.queued("side")), r.noticed("unreadable"), r.noticed("unconfirmed"); n != 1 || left != 0 || now != told || over != 0 {
		r.t.Fatalf("readable again: arrived %d, queued %d, told %d and %d time(s); want 1, 0, %d and 0", n, left, now, over, told)
	}
}

// Nobody can say whether the one send of an approval result arrived. It waits, and the owner hears of that once.
func TestApprovalResultUnreadable(t *testing.T) {
	needsRunner(t)
	for name, test := range map[string]func(*rig){
		"for hours": func(r *rig) {
			r.minutes(9)
			r.keptWaiting("before the limit", 0)
			r.minutes(6)
			r.keptWaiting("after the limit", 1)
			r.minutes(120)
			r.keptWaiting("two hours later", 1)
			r.readable(1)
		},
		"restarts before and after it is told": func(r *rig) {
			r.minutes(6)
			r.p.kill()
			r.start().run()
			r.minutes(9)
			r.keptWaiting("after the limit", 1)
			r.p.kill()
			r.start().run()
			r.minutes(30)
			r.keptWaiting("after a restart", 1)
			r.readable(1)
		},
		"the save that notes it is refused": func(r *rig) {
			r.p.onSave(r.failSave(kind{to: "side"}, saveRefused, r.failsOnce(notesTold)))
			r.minutes(30)
			r.keptWaiting("the save was tried again", 1)
			r.p.kill()
			r.start().run()
			r.minutes(30)
			r.keptWaiting("after a restart", 1)
			r.readable(1)
		},
		"readable again before the limit": func(r *rig) {
			r.minutes(8)
			r.readable(0)
		},
	} {
		t.Run(name, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.lostResult()
				test(r)
			})
		})
	}
	// Stopped before that save, the next manager does not know that it was told. It may tell it again, as the same notice.
	t.Run("stopped before the save that notes it", func(t *testing.T) {
		layouts(t, func(t *testing.T) {
			r := newRig(t)
			r.lostResult()
			r.p.onSave(r.failSave(kind{to: "side"}, saveCut, notesTold))
			for range 30 {
				if r.pass(time.Minute); r.p.dead.Load() {
					break
				}
			}
			before := r.noticed("unreadable")
			r.start().run()
			r.minutes(30)
			r.keptWaiting("after a restart", before+1)
			r.readable(before + 1)
		})
	})
}

// notesTold: a save of the queue that says that the owner was told.
func notesTold(value any) bool {
	raw, _ := json.Marshal(value)
	return queues(value) && strings.Contains(string(raw), "unreadable_told")
}

// The result did arrive: its Agent runs the approved call while the transcript is asked for that would have the owner told.
// That takes the result out of the queue, so nobody looks for it any more, and the owner is not told so.
func TestApprovalResultUsedWhileRead(t *testing.T) {
	needsRunner(t)
	layouts(t, func(t *testing.T) {
		r := newRig(t)
		r.fleet = true
		call := proto.Interaction{ID: "ix_1", MachineID: "server", SessionID: "side", Kind: proto.IxPermission, ToolName: "Bash", Summary: "Terminal",
			ToolInput: json.RawMessage(`{"command":"make"}`), Cwd: "/home/drill/.persona/assistant", ExecutionCwd: "/home/drill/.persona/assistant", Detachable: true}
		print, err := commandgate.Fingerprint(call)
		if err != nil {
			t.Fatal(err)
		}
		digest, ok := commandgate.StoredFingerprintDigest(print)
		if !ok {
			t.Fatal("no digest of the call")
		}
		at := time.Now().UTC().Add(-time.Minute)
		r.seed("assistant.detached_approval_grants", map[string]any{"ix_1": map[string]any{"fingerprint": print, "created_at": at, "expires_at": at.Add(time.Hour)}})
		r.approvalOf(mark, map[string]any{"continuation": true, "fingerprint": digest})
		r.sendsLost()
		var once sync.Once
		var used proto.Resolution
		sent := r.clock.Now()
		r.node.set(func() {
			r.node.onRead = func() {
				if r.clock.Now().Sub(sent) < 10*time.Minute {
					return
				}
				once.Do(func() {
					again := call
					again.ID, again.ContinueApprovalID = "ix_2", "ix_1"
					reply, err := r.p.nodeRequest(t.Context(), "interaction.create", map[string]any{"interaction": again})
					if used, _ = reply.(proto.Resolution); err != nil {
						t.Errorf("the approved call: %v", err)
					}
				})
			}
		})
		r.minutes(9)
		r.keptWaiting("before the limit", 0)
		r.minutes(21)
		if used.Allow == nil || !*used.Allow || len(r.queued("side")) != 0 {
			t.Fatalf("the approved call was answered %+v, still queued %d; want it allowed and nothing queued", used, len(r.queued("side")))
		}
		if now, over := r.noticed("unreadable"), r.noticed("unconfirmed"); now != 0 || over != 0 {
			t.Fatalf("the owner was told %d and %d time(s) of a result that was used; want 0 and 0", now, over)
		}
	})
}

// The time a computer was offline does not make one failed read the last one.
func TestApprovalResultOffline(t *testing.T) {
	needsRunner(t)
	for _, status := range []string{"offline", "idle"} { // idle: the list does not know yet
		t.Run("listed "+status, func(t *testing.T) {
			layouts(t, func(t *testing.T) {
				r := newRig(t)
				r.lostResult()
				r.node.set(func() { r.node.away = true })
				r.node.status("side", status)
				r.minutes(40)
				r.keptWaiting("offline", 0)
				r.node.set(func() { r.node.away = false }) // there again, and its transcript is not loaded yet
				r.node.status("side", "idle")
				reads := func() (n int) { r.node.set(func() { n = r.node.reads }); return n }
				before := reads()
				for i := 0; i < 100 && reads() == before; i++ {
					r.pass(5 * time.Second)
				}
				if reads() == before {
					t.Fatal("the transcript was not looked at again")
				}
				r.keptWaiting("after one failed read", 0)
				r.readable(0)
			})
		})
	}
}
