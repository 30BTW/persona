package integration_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

const keptKey = "assistant.undelivered"

// keptWords leaves a message the owner wrote to side as a manager keeps one that could not go in, due now.
func (r *rig) keptWords() {
	at := time.Now().UTC().Add(-time.Minute)
	r.seed(keptKey, map[string]any{"side": []map[string]any{{"id": "owner-1", "machine": "server", "session": "side", "human": true, "lang": "en",
		"params": map[string]any{"session_id": "side", "text": mark, "client_msg_id": "owner-1"}, "at": at, "state": "waiting", "next_at": at}}})
}

// kept is what the owner sees of that message on the conversation's row; state "" once it is off the list.
func (r *rig) kept() (state, why string, tried bool) {
	r.t.Helper()
	var doc map[string][]struct {
		State   string    `json:"state"`
		Error   string    `json:"error"`
		TriedAt time.Time `json:"tried_at"`
	}
	if _, err := r.pg.Setting(r.t.Context(), keptKey, &doc); err != nil {
		r.t.Fatal(err)
	}
	if len(doc["side"]) == 0 {
		return "", "", false
	}
	k := doc["side"][0]
	return k.State, k.Error, !k.TriedAt.IsZero()
}

// laterKept is the kept message's waits having run out, for a manager started after it.
func (r *rig) laterKept() {
	var doc map[string][]map[string]any
	if _, err := r.pg.Setting(r.t.Context(), keptKey, &doc); err != nil {
		r.t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Second)
	for _, k := range doc["side"] {
		k["next_at"], k["look_until"] = past, past
	}
	r.seed(keptKey, doc)
}

// The owner's own words, once a first send failed and the manager keeps them. Their book is one setting, whatever the
// layout of the relay queue.
func TestOwnerWords(t *testing.T) {
	needsRunner(t)
	for _, tc := range []struct {
		name   string
		cut    func(r *rig)
		reboot bool
		unread bool
		state  string // what the owner is shown in the end
	}{
		{name: "1 kept, not sent"},
		{name: "2a answer lost, node up", cut: (*rig).cutOnce},
		{name: "2b answer lost, node restarted", cut: (*rig).cutOnce, reboot: true},
		{name: "2c answer lost, node restarted, transcript never shows it", cut: (*rig).cutOnce, reboot: true, unread: true, state: "failed"},
		{name: "2d stopped before the node took it", state: "failed", cut: func(r *rig) {
			r.node.set(func() {
				r.node.onSend = func(string, string) bool { r.node.set(func() { r.node.onSend = nil }); r.p.kill(); return false }
			})
		}},
		{name: "3 delivered, removal not saved", cut: func(r *rig) {
			r.hook = func(key string, _ any) string {
				if key == keptKey && r.node.arrived("side", mark) > 0 {
					return saveCut
				}
				return ""
			}
		}},
		{name: "4 the try cannot be marked, manager stopped", cut: func(r *rig) {
			r.hook = func(key string, _ any) string {
				if key == keptKey {
					r.failed.Add(1)
					return saveRefused
				}
				return ""
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.keptWords()
			if tc.cut != nil {
				tc.cut(r)
				r.start().run()
				if r.failed.Load() > 0 || tc.name[0] == '4' {
					r.waitFor("the save to fail", func() bool { return r.failed.Load() > 0 })
					r.p.kill()
				}
				r.waitFor("the manager to stop", r.p.dead.Load)
			} else {
				r.start()
				r.p.kill()
			}
			if tc.reboot {
				r.node.restart()
			}
			r.node.set(func() { r.node.unread = tc.unread })
			if _, _, tried := r.kept(); tried && tc.state != "" {
				r.laterKept() // the three minutes it is looked for are over
			}
			r.start().run()
			r.waitFor("the message to be settled", func() bool { state, _, _ := r.kept(); return state == tc.state })
			_, why, _ := r.kept()
			want := once
			if tc.name[:2] == "2d" {
				want = onceOrShown
			}
			r.judge("the owner's own words/"+tc.name, want, r.node.arrived("side", mark), "the owner is shown: "+tc.state+" "+why)
		})
	}
}

// A card handed over is only ever answered "queued", each send takes over ten minutes and no line of it shows. It leaves
// the queue after the tries an unconfirmed message gets, and it is no approval result: the owner is not told of one.
func TestUnconfirmedCardIsNoApprovalResult(t *testing.T) {
	r := newRig(t)
	routedCard.prep(r)
	var sends atomic.Int64
	r.node.later = true
	r.node.onSend = func(to, _ string) bool {
		if to == "conv_main" {
			sends.Add(1)
			r.clock.Advance(11 * time.Minute)
		}
		return true
	}
	r.start()
	routedCard.send(r)
	r.recover("conv_main", 5*time.Minute)
	if left := len(r.queued("conv_main")); left != 0 || sends.Load() != 4 {
		t.Fatalf("sent %d time(s), still queued %d; want 4 and 0", sends.Load(), left)
	}
	r.node.set(func() {
		for _, p := range r.node.pushes {
			if strings.HasPrefix(p.Notification.ID, "approval_unconfirmed_") {
				t.Errorf("the owner was told of an approval result: %+v", p)
			}
		}
	})
}

// A failed read keeps an approval pending, and the owner is told once that nobody knows whether it arrived. Once reads
// recover, only complete misses can authorize the second send and eventually notify the owner that there is no other one.
func TestNeverConfirmed(t *testing.T) {
	needsRunner(t)
	for _, taken := range []bool{true, false} {
		name := "taken each time"
		if !taken {
			name = "never taken"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approval(mark)
			r.node.status("side", "working")
			var tries atomic.Int64
			r.node.unread = true
			r.node.onSend = func(string, string) bool { tries.Add(1); return taken }
			r.node.onTaken = func(string, string) error { return rpc.ErrClosed }
			r.start().run()
			r.waitFor("the result to be queued", func() bool { return len(r.queued("side")) == 1 })
			r.node.status("side", "idle")
			for range 3 * 60 {
				r.pass(time.Minute)
			}
			if left := len(r.queued("side")); left != 1 || tries.Load() != 1 {
				t.Fatalf("while unreadable, tried %d times and queued %d", tries.Load(), left)
			}
			if unread, over := r.noticed("unreadable"), r.noticed("unconfirmed"); unread != 1 || over != 0 {
				t.Fatalf("while unreadable, the owner was told %d time(s) that it is looked for and %d that it is over; want 1 and 0", unread, over)
			}
			r.node.set(func() { r.node.unread = false })
			r.recover("side", 10*time.Minute)
			var pushes int
			r.node.set(func() { pushes = len(r.node.pushes) })
			r.judge("approval result never confirmed/"+name, onceOrShown, r.node.arrived("side", mark), fmt.Sprintf("after recovery tried %d times, pushes %d", tries.Load(), pushes))
			wantTries, wantPushes := int64(2), 2
			if taken {
				wantTries, wantPushes = 1, 1
			}
			if left := len(r.queued("side")); left != 0 || tries.Load() != wantTries || pushes != wantPushes {
				t.Errorf("tried %d times, still queued %d, the owner was told %d time(s)", tries.Load(), left, pushes)
			}
			if over := r.noticed("unconfirmed"); over != wantPushes-1 {
				t.Errorf("the owner was told %d time(s) that it is not sent again, want %d", over, wantPushes-1)
			}
		})
	}
}
