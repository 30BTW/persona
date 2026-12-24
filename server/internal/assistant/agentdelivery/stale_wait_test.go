package agentdelivery

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestIsRuntimeExternalWaitDistinguishesWaitSources(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name string
		w    proto.WorkState
		want bool
	}{
		{
			name: "task runtime external wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "PR checks pending", Line: "PR checks pending"},
			want: true,
		},
		{
			name: "background task rule",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Line: "1 background task running"},
			want: false,
		},
		{
			name: "loop rule",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Line: "Loop running"},
			want: false,
		},
		{
			name: "usage limit wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "limit", ResetsAt: now.Add(time.Hour)},
			want: false,
		},
		{
			name: "closeout wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "CI", Closeout: &proto.Closeout{Status: proto.CloseoutBlocked}},
			want: false,
		},
		{
			name: "model triage external wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "model", Wait: "CI"},
			want: false,
		},
		{
			name: "transient wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, By: "rule", Wait: "529 overloaded"},
			want: false,
		},
		{
			name: "agent wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitAgent, By: "rule", Wait: "other agent"},
			want: false,
		},
		{
			name: "user wait",
			w:    proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "rule", Wait: "confirm"},
			want: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsRuntimeExternalWait(tc.w); got != tc.want {
				t.Fatalf("IsRuntimeExternalWait = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCancelCIWatchAndClearWakeOrRuntimeWait(t *testing.T) {
	now := time.Now().UTC()
	wake := now.Add(time.Minute)

	t.Run("CI watch exits blocked external wait", func(t *testing.T) {
		e := db.SessionWork{
			MachineID: "box", SessionID: "s1", TurnAt: now, WakeAt: &wake,
			Work: proto.WorkState{
				Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule",
				Wait: "PR checks pending", Line: "PR checks pending", WakeAt: wake,
				CI: &proto.WorkCI{Repo: "owner/repo", Number: 12, FallbackAt: wake},
			},
		}
		CancelCIWatch(&e)
		if e.WakeAt != nil || !e.Work.WakeAt.IsZero() || e.Work.CI != nil || e.Work.Phase != "" || e.Work.On != "" || e.Work.Wait != "" || e.Work.Line != "" || e.Work.By != "rule" {
			t.Fatalf("stale CI wait not cleared cleanly: %+v", e)
		}
	})

	t.Run("background rule and usage limit preserved", func(t *testing.T) {
		bg := db.SessionWork{
			TurnAt: now,
			Work:   proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Line: "1 background task running"},
		}
		if ClearStaleExternalWait(&bg) || bg.Work.Phase != proto.WorkBlocked {
			t.Fatalf("background wait cleared: %+v", bg)
		}

		limit := db.SessionWork{
			TurnAt: now, WakeAt: &wake,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", ResetsAt: wake, WakeAt: wake, Line: "resets later"},
		}
		ClearWakeOrRuntimeWait(&limit)
		if limit.WakeAt != nil || limit.Work.Phase != proto.WorkBlocked || limit.Work.ResetsAt.IsZero() {
			t.Fatalf("usage limit lost classification: %+v", limit)
		}
	})

	t.Run("non-CI model external wait only clears wake", func(t *testing.T) {
		modelWait := db.SessionWork{
			TurnAt: now, WakeAt: &wake,
			Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "model", Wait: "manual deploy", Line: "Waiting for deploy", WakeAt: wake},
		}
		ClearWakeOrRuntimeWait(&modelWait)
		if modelWait.WakeAt != nil || modelWait.Work.Phase != proto.WorkBlocked || modelWait.Work.On != proto.WaitExternal {
			t.Fatalf("non-CI model wait unexpectedly altered: %+v", modelWait)
		}
	})
}

func TestRetireTodoWorkEntryAndSyncRuntimeExternalWait(t *testing.T) {
	now := time.Now().UTC()
	wake := now.Add(time.Minute)

	t.Run("retire clears runtime external wait and CI watch", func(t *testing.T) {
		e := db.SessionWork{
			TurnAt: now, WakeAt: &wake, InteractionID: "card1",
			Work: proto.WorkState{
				Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule",
				Wait: "PR checks pending", Line: "PR checks pending", WakeAt: wake,
				InteractionID: wireids.InteractionID("card1"),
				CI:            &proto.WorkCI{Repo: "owner/repo", Number: 12, FallbackAt: wake},
			},
		}
		RetireTodoWorkEntry(&e, true, now)
		if e.WakeAt != nil || e.Work.CI != nil || e.InteractionID != "" || e.Work.Phase != "" || e.Work.On != "" || e.Work.RetiredAt.IsZero() {
			t.Fatalf("retired entry kept stale wait: %+v", e)
		}
	})

	t.Run("retire preserves background rule wait", func(t *testing.T) {
		e := db.SessionWork{
			TurnAt: now,
			Work:   proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Line: "1 background task running"},
		}
		RetireTodoWorkEntry(&e, true, now)
		if e.Work.Phase != proto.WorkBlocked || e.Work.On != proto.WaitExternal || e.Work.RetiredAt.IsZero() {
			t.Fatalf("background wait altered on retire: %+v", e)
		}
	})

	t.Run("sync transitions to reviewing or done", func(t *testing.T) {
		reviewing := db.SessionWork{
			TurnAt: now,
			Work:   proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "PR checks pending", Line: "PR checks pending"},
		}
		if !SyncRuntimeExternalWait(&reviewing, "", now) || reviewing.Work.Phase != "" || reviewing.Work.On != "" || reviewing.Work.By != "rule" {
			t.Fatalf("reviewing sync failed: %+v", reviewing)
		}

		done := db.SessionWork{
			TurnAt: now, WakeAt: &wake,
			Work: proto.WorkState{
				Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule",
				Wait: "PR checks pending", Line: "PR checks pending", WakeAt: wake,
				CI: &proto.WorkCI{Repo: "owner/repo", Number: 12, FallbackAt: wake},
			},
		}
		if !SyncRuntimeExternalWait(&done, "Done", now) || done.Work.Phase != proto.WorkDone || done.Work.Line != "Done" || done.WakeAt != nil || done.Work.CI != nil {
			t.Fatalf("done sync failed: %+v", done)
		}
	})
}

func TestIsSystemCIWatchAndZombieDetection(t *testing.T) {
	now := time.Now().UTC()
	wake := now.Add(time.Minute)
	sess := proto.Session{UpdatedAt: now}

	ciEntry := db.SessionWork{
		TurnAt: now, WakeAt: &wake,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "model", Wait: "CI", WakeAt: wake, CI: &proto.WorkCI{Repo: "o/r", Number: 7}},
	}
	if !IsSystemCIWatch(sess, ciEntry, true) {
		t.Fatal("active CI watch entry was not recognized as system CI watch")
	}
	if IsSystemCIWatch(proto.Session{UpdatedAt: now.Add(time.Minute)}, ciEntry, true) {
		t.Fatal("older turn CI watch entry matched a newer turn")
	}

	runtimeFallback := db.SessionWork{
		TurnAt: now, WakeAt: &wake,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "PR checks pending", WakeAt: wake},
	}
	if !IsSystemCIWatch(sess, runtimeFallback, true) {
		t.Fatal("runtime external wait fallback was not recognized as system CI watch")
	}

	manualEntry := db.SessionWork{
		TurnAt: now, WakeAt: &wake,
		Work: proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "model", Wait: "deploy approval", WakeAt: wake},
	}
	if IsSystemCIWatch(sess, manualEntry, true) {
		t.Fatal("non-CI scheduled wake was misclassified as system CI watch")
	}

	zombie := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, By: "rule", Wait: "PR checks pending", Line: "PR checks pending"}
	if !IsZombieRuntimeExternalWait(zombie, false) {
		t.Fatal("zombie runtime external wait was not detected")
	}
	if IsZombieRuntimeExternalWait(zombie, true) {
		t.Fatal("active waiting task was misclassified as zombie")
	}
	zombie.WakeAt = wake
	if IsZombieRuntimeExternalWait(zombie, false) {
		t.Fatal("scheduled wake was misclassified as wake_at=nil zombie")
	}
}
