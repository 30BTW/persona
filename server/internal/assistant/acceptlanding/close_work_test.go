package acceptlanding

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSessionActiveWork(t *testing.T) {
	now := time.Now().UTC()
	sess := proto.Session{
		Loop: &proto.LoopInfo{Kind: "cron", NextAt: now.Add(time.Minute)},
		Subagents: []proto.Subagent{
			{Running: true},
		},
	}
	items, kinds, wakeAt := SessionActiveWork(sess, time.Time{}, false, false, now)
	if len(items) != 2 || len(kinds) != 2 || !wakeAt.IsZero() {
		t.Fatalf("got items=%v kinds=%v wakeAt=%v", items, kinds, wakeAt)
	}
	if kinds[0] != assistantwire.TodoStillRunningKindLoop || kinds[1] != assistantwire.TodoStillRunningKindBackground {
		t.Fatalf("unexpected kinds: %v", kinds)
	}

	future := now.Add(5 * time.Minute)
	t.Run("system CI watch excluded from scheduled wake", func(t *testing.T) {
		ciSess := proto.Session{
			Work: &proto.WorkState{
				Phase:  proto.WorkBlocked,
				On:     proto.WaitExternal,
				WakeAt: future,
				CI:     &proto.WorkCI{Repo: "owner/repo", Number: 42},
			},
		}
		if gotItems, gotKinds, gotWake := SessionActiveWork(ciSess, future, true, false, now); len(gotItems) != 0 || len(gotKinds) != 0 || !gotWake.IsZero() {
			t.Fatalf("inline Work.CI blocked closure: items=%v kinds=%v wake=%v", gotItems, gotKinds, gotWake)
		}
		strippedSess := proto.Session{
			Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, WakeAt: future},
		}
		if gotItems, gotKinds, gotWake := SessionActiveWork(strippedSess, future, true, true, now); len(gotItems) != 0 || len(gotKinds) != 0 || !gotWake.IsZero() {
			t.Fatalf("systemCIWatch blocked closure: items=%v kinds=%v wake=%v", gotItems, gotKinds, gotWake)
		}
	})

	t.Run("user loop and background stay protected alongside system CI watch", func(t *testing.T) {
		both := proto.Session{
			Loop: &proto.LoopInfo{Kind: "cron", NextAt: future},
			Background: []proto.BackgroundTask{
				{Kind: "shell"},
				{Kind: "monitor", ExpiresAt: &future},
			},
			Work: &proto.WorkState{
				Phase:  proto.WorkBlocked,
				On:     proto.WaitExternal,
				WakeAt: future,
				CI:     &proto.WorkCI{Repo: "owner/repo", Number: 42},
			},
		}
		gotItems, gotKinds, gotWake := SessionActiveWork(both, future, true, true, now)
		if len(gotItems) != 3 || !gotWake.IsZero() {
			t.Fatalf("got items=%v kinds=%v wake=%v", gotItems, gotKinds, gotWake)
		}
		if gotKinds[0] != assistantwire.TodoStillRunningKindLoop ||
			gotKinds[1] != assistantwire.TodoStillRunningKindBackground ||
			gotKinds[2] != assistantwire.TodoStillRunningKindMonitor {
			t.Fatalf("unexpected kinds: %v", gotKinds)
		}
	})

	t.Run("non-CI scheduled wake stays protected", func(t *testing.T) {
		manualWake := proto.Session{
			Work: &proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, Wait: "deployment", WakeAt: future},
		}
		gotItems, gotKinds, gotWake := SessionActiveWork(manualWake, future, true, false, now)
		if len(gotItems) != 1 || gotItems[0] != "scheduled wake" || len(gotKinds) != 1 || gotKinds[0] != assistantwire.TodoStillRunningKindWake || !gotWake.Equal(future) {
			t.Fatalf("non-CI wake was not protected: items=%v kinds=%v wake=%v", gotItems, gotKinds, gotWake)
		}
	})
}

func TestShouldConfirmOwnerPass(t *testing.T) {
	askedAt := time.Date(2026, 12, 20, 11, 20, 0, 0, time.UTC)
	askedKey := askedAt.Format(time.RFC3339Nano)

	cases := []struct {
		name      string
		done      bool
		userCheck bool
		accepted0 bool
		stale     bool
		card      string
		askedAt   string
		want      bool
	}{
		{name: "matching card", userCheck: true, accepted0: true, card: "msg_1", want: true},
		{name: "matching briefing asked_at", userCheck: true, accepted0: true, askedAt: askedKey, want: true},
		{name: "matching thread message", userCheck: true, accepted0: true, card: "msg_2", want: true},
		{name: "empty card and asked_at", userCheck: true, accepted0: true, want: true},
		{name: "wrong card", userCheck: true, accepted0: true, card: "msg_other", want: false},
		{name: "wrong asked_at", userCheck: true, accepted0: true, askedAt: "2026-12-20T11:21:00Z", want: false},
		{name: "done task", done: true, userCheck: true, accepted0: true, card: "msg_1", want: false},
		{name: "not user_check", userCheck: false, accepted0: true, card: "msg_1", want: false},
		{name: "already accepted", userCheck: true, accepted0: false, card: "msg_1", want: false},
		{name: "stale ask", userCheck: true, accepted0: true, stale: true, card: "msg_1", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ShouldConfirmOwnerPass(
				tc.done, tc.userCheck, tc.accepted0, tc.stale,
				askedAt, "msg_1", []string{"msg_1", "msg_2"},
				tc.card, tc.askedAt, time.RFC3339Nano,
			)
			if got != tc.want {
				t.Fatalf("ShouldConfirmOwnerPass = %v, want %v", got, tc.want)
			}
		})
	}
}
