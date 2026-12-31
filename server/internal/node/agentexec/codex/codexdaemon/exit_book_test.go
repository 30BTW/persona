package codexdaemon_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"pgregory.net/rapid"
)

func TestExitBookGraceFlapReleaseTransientAndUnload(t *testing.T) {
	b := codexdaemon.NewExitBook()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	b.SetClock(func() time.Time { return now })
	b.SetTiming(5*time.Second, 2*time.Second, 10*time.Second, 60*time.Second)

	const id = "01900000-0000-7000-8000-000000000010"
	// Observed live in pane.
	if exited := b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/codex")}, now, nil); len(exited) != 0 {
		t.Fatalf("live thread exited: %v", exited)
	}
	// Disappears from pane, then flaps back before grace expires.
	now = now.Add(time.Second)
	if exited := b.Observe(nil, now, nil); len(exited) != 0 || b.IsExited(id) {
		t.Fatalf("exited before grace: %v", exited)
	}
	now = now.Add(3 * time.Second)
	if exited := b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/codex")}, now, nil); len(exited) != 0 || b.IsExited(id) {
		t.Fatalf("flapped thread marked exited: %v", exited)
	}

	// Capture JoinFence before grace expires to verify P1-3 writeback guard.
	exitedBefore, fenceEpoch := b.JoinFence(id)
	if exitedBefore || !b.CanRememberJoin(id, fenceEpoch) {
		t.Fatalf("live thread fence rejected remember: exited=%v", exitedBefore)
	}

	// Exits again and stays gone past grace.
	now = now.Add(time.Second)
	b.Observe(nil, now, nil)
	now = now.Add(4 * time.Second)
	if exited := b.Observe(nil, now, nil); len(exited) != 0 || b.IsExited(id) {
		t.Fatalf("exited early at 4s: %v", exited)
	}
	now = now.Add(time.Second)
	exited := b.Observe(nil, now, nil)
	if len(exited) != 1 || exited[0] != id || !b.IsExited(id) {
		t.Fatalf("expected exit at 5s grace, got %v (exited=%v)", exited, b.IsExited(id))
	}
	if b.CanRememberJoin(id, fenceEpoch) {
		t.Fatal("join started before grace expiry must not be allowed to persist config.Joined after grace")
	}

	// While busy (turn running), PlanRelease defers unsubscribe.
	due := b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", false, true, true)
	})
	if len(due) != 0 {
		t.Fatalf("busy thread scheduled for release: %v", due)
	}

	// Once idle, PlanRelease schedules unsubscribe.
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("idle exited thread not scheduled: %v", due)
	}

	// Simulate timeout/unanswered unsubscribe: retains exited state and backs off.
	tok, ok := b.StartRelease(id, "gen1", now)
	if !ok {
		t.Fatal("StartRelease failed")
	}
	if _, ok := b.StartRelease(id, "gen1", now); ok {
		t.Fatal("concurrent StartRelease succeeded while busy")
	}
	b.EndRelease(id, "gen1", tok, context.DeadlineExceeded, now)
	if !b.IsExited(id) {
		t.Fatal("failed unsubscribe cleared exited mark")
	}
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 0 {
		t.Fatalf("retried immediately during backoff: %v", due)
	}

	// After backoff elapses, retry succeeds and marks gen1 released.
	now = now.Add(20 * time.Second)
	due = b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("did not retry after backoff: %v", due)
	}
	tok, ok = b.StartRelease(id, "gen1", now)
	if !ok {
		t.Fatal("StartRelease after backoff failed")
	}
	b.EndRelease(id, "gen1", tok, nil, now)

	// Same generation, still loaded and idle: both PlanRelease AND direct event-driven
	// StartRelease must reject duplicate unsubscribe on already-released gen1.
	if _, ok := b.StartRelease(id, "gen1", now.Add(time.Second)); ok {
		t.Fatal("event-driven StartRelease bypassed releasedGen dedup on gen1")
	}
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 0 {
		t.Fatalf("spammed unsubscribe on already released generation: %v", due)
	}

	// Phone sends a message later -> transient join clears releasedGen -> once idle, releases again.
	b.NoteTransientJoin(id)
	// Concurrent transient join during an in-flight release invalidates its completion token
	// so EndRelease clears busy without marking releasedGen.
	inFlightTok, ok := b.StartRelease(id, "gen1", now.Add(2*time.Second))
	if !ok {
		t.Fatal("StartRelease after NoteTransientJoin failed")
	}
	b.NoteTransientJoin(id)
	b.EndRelease(id, "gen1", inFlightTok, nil, now.Add(2*time.Second))
	due = b.PlanRelease(now.Add(2*time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(true, "srv1", "gen1", true, true, true)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("transient phone turn overlapping release did not re-arm release once idle: %v", due)
	}

	// NoteUnloadedFenced must compare expectedEpoch strictly (0 is NOT a wildcard).
	b.NoteUnloadedFenced(id, "srv1", 0)
	if !b.IsExited(id) || !b.Tracked(id) {
		t.Fatal("NoteUnloadedFenced treated expectedEpoch=0 as a wildcard and deleted exited entry")
	}

	// Once confirmed unloaded on a ready server with matching epoch, tracking is cleaned up,
	// AND tombstones keep rejecting the pre-exit JoinFence even if the thread reappears.
	b.NoteUnloadedFenced(id, "srv1", b.Epoch(id))
	if b.IsExited(id) || b.Tracked(id) {
		t.Fatal("unloaded thread remained tracked")
	}
	if b.CanRememberJoin(id, fenceEpoch) {
		t.Fatal("stale pre-exit JoinFence allowed remember after NoteUnloadedFenced")
	}
	b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/codex")}, now.Add(3*time.Second), nil)
	if b.CanRememberJoin(id, fenceEpoch) {
		t.Fatal("stale pre-exit JoinFence allowed remember after thread reappeared")
	}
}

func TestLoadedListValidationAndReadinessGuards(t *testing.T) {
	// Missing data field and explicit null data in thread/loaded/list must return an error.
	for _, payload := range []string{`{}`, `{"data":null}`, `{"data":"bad"}`} {
		if _, err := codexdaemon.ListLoadedThreads(context.Background(), func(_ context.Context, _ string, _, reply any) error {
			return json.Unmarshal([]byte(payload), reply)
		}); err == nil {
			t.Fatalf("ListLoadedThreads accepted invalid payload %s", payload)
		}
	}
	if ids, err := codexdaemon.ListLoadedThreads(context.Background(), func(_ context.Context, _ string, _, reply any) error {
		return json.Unmarshal([]byte(`{"data":[]}`), reply)
	}); err != nil || len(ids) != 0 {
		t.Fatalf("ListLoadedThreads rejected valid empty array: ids=%v err=%v", ids, err)
	}

	// Empty serverHomes with unknown serverID must NOT vacuously report ready.
	if codexdaemon.EvaluateServerReadiness("", "/codex-a", map[string]bool{}, map[string]string{}) {
		t.Fatal("EvaluateServerReadiness reported ready on empty serverHomes")
	}
	if codexdaemon.EvaluateServerReadiness("", "/codex-a", map[string]bool{"srv2": true}, map[string]string{"srv2": "/codex-b"}) {
		t.Fatal("EvaluateServerReadiness reported ready with no matching home")
	}
	if !codexdaemon.EvaluateServerReadiness("", "/codex-a", map[string]bool{"srv1": true}, map[string]string{"srv1": "/codex-a"}) {
		t.Fatal("EvaluateServerReadiness failed to report ready when matching server is ready")
	}
}

func TestExitBookRetainsTrackingAcrossReconnectAndReadFailureAndPrunes(t *testing.T) {
	b := codexdaemon.NewExitBook()
	now := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	b.SetTiming(5*time.Second, 2*time.Second, 10*time.Second, 60*time.Second)

	const (
		id      = "01900000-0000-7000-8000-000000000020"
		otherID = "01900000-0000-7000-8000-000000000021"
	)
	b.Observe(map[string]codexdaemon.LiveThread{
		id:      codexdaemon.NewLiveThread("srv1", "/codex-a"),
		otherID: codexdaemon.NewLiveThread("srv2", "/codex-b"),
	}, now, nil)

	// Both panes exit.
	now = now.Add(time.Second)
	b.Observe(nil, now, nil)

	// Grace expires while srv1 is reconnecting (hasOwner=false, serverReady=false).
	now = now.Add(5 * time.Second)
	exited := b.Observe(nil, now, nil)
	if len(exited) != 2 {
		t.Fatalf("expected 2 exited threads, got %v", exited)
	}
	due := b.PlanRelease(now, func(tid, sid, _ string) codexdaemon.ReleaseTarget {
		if tid == id && sid != "srv1" {
			t.Errorf("lost remembered serverID: got %q", sid)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false, false)
	})
	if len(due) != 0 {
		t.Fatalf("scheduled release while server disconnected: %v", due)
	}
	if !b.IsExited(id) || !b.Tracked(id) {
		t.Fatal("CRITICAL: exit tracking dropped while app-server was reconnecting during grace expiry")
	}

	// P1-1: Server reconnects (ready=true), thread/loaded/list contains id,
	// but initial thread/read fails (hasOwner=false, serverReady=true, stillLoaded=true).
	// Tracking MUST be retained!
	now = now.Add(time.Second)
	due = b.PlanRelease(now, func(tid, sid, _ string) codexdaemon.ReleaseTarget {
		if tid == id {
			return codexdaemon.NewReleaseTarget(false, sid, "gen2", false, true, true)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false, false)
	})
	if len(due) != 0 {
		t.Fatalf("scheduled release before thread/read succeeded: %v", due)
	}
	if !b.IsExited(id) || !b.Tracked(id) {
		t.Fatal("P1-1: exit tracking dropped when thread/loaded/list still included thread after read failure")
	}

	// Next refresh thread/read succeeds -> MUST schedule unsubscribe on gen2!
	now = now.Add(time.Second)
	due = b.PlanRelease(now, func(tid, sid, _ string) codexdaemon.ReleaseTarget {
		if tid == id {
			return codexdaemon.NewReleaseTarget(true, "srv1", "gen2", true, true, true)
		}
		return codexdaemon.NewReleaseTarget(false, sid, "", true, false, false)
	})
	if len(due) != 1 || due[0] != id {
		t.Fatalf("after reconnect read succeeded, expected due=[%s], got %v", id, due)
	}

	// P2-1: Explicit home/server removal prunes srv2/codex-b without touching srv1/codex-a.
	b.Prune(func(h string) bool { return h == "/codex-b" }, map[string]bool{"srv2": true})
	if b.Tracked(otherID) {
		t.Fatal("P2-1: Prune did not remove explicitly removed home/server entry")
	}
	if !b.Tracked(id) || !b.IsExited(id) {
		t.Fatal("P2-1: Prune removed unrelated server entry")
	}

	// Confirmed unloaded on a ready server (stillLoaded=false, serverReady=true) cleans up id.
	due = b.PlanRelease(now.Add(time.Second), func(string, string, string) codexdaemon.ReleaseTarget {
		return codexdaemon.NewReleaseTarget(false, "srv1", "", true, true, false)
	})
	if len(due) != 0 || b.Tracked(id) || b.IsExited(id) {
		t.Fatalf("confirmed unloaded thread was not cleaned up: due=%v tracked=%v exited=%v", due, b.Tracked(id), b.IsExited(id))
	}
}

func TestExitBookRapidInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		b := codexdaemon.NewExitBook()
		grace := 5 * time.Second
		b.SetTiming(grace, time.Second, 10*time.Second, 30*time.Second)
		now := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
		const id = "01900000-0000-7000-8000-000000000099"
		gens := []string{"gen1", "gen2"}

		var (
			live              bool
			seen              bool
			missingSince      time.Time
			exited            bool
			busy              bool
			releaseTok        uint64
			tokenInvalidated  bool
			releasedGen       string
			liveFences        []uint64
			invalidatedFences []uint64
		)

		steps := rapid.IntRange(20, 70).Draw(rt, "steps")
		for range steps {
			op := rapid.IntRange(0, 8).Draw(rt, "op")
			now = now.Add(time.Duration(rapid.IntRange(0, 6).Draw(rt, "dt")) * time.Second)
			switch op {
			case 0: // Observe live
				b.Observe(map[string]codexdaemon.LiveThread{id: codexdaemon.NewLiveThread("srv1", "/h1")}, now, nil)
				seen, live, exited, missingSince, releasedGen = true, true, false, time.Time{}, ""
				if b.IsExited(id) {
					rt.Fatalf("live thread reported exited")
				}
				for _, ep := range invalidatedFences {
					if b.CanRememberJoin(id, ep) {
						rt.Fatalf("invalidated fence %d allowed remember after reappear", ep)
					}
				}
			case 1: // Observe absent
				got := b.Observe(nil, now, nil)
				wasExited := exited
				if seen && live {
					live = false
					missingSince = now
				}
				if seen && !live && !exited && !missingSince.IsZero() && now.Sub(missingSince) >= grace {
					exited = true
				}
				if exited != b.IsExited(id) {
					rt.Fatalf("exited mismatch: model=%v got=%v", exited, b.IsExited(id))
				}
				if !wasExited && exited {
					if len(got) != 1 || got[0] != id {
						rt.Fatalf("expected newlyExited=[%s], got %v", id, got)
					}
					invalidatedFences = append(invalidatedFences, liveFences...)
					liveFences = nil
					for _, ep := range invalidatedFences {
						if b.CanRememberJoin(id, ep) {
							rt.Fatalf("old fence epoch %d still allowed remember after exit", ep)
						}
					}
				}
			case 2: // Capture JoinFence while live
				ex, ep := b.JoinFence(id)
				if ex != exited {
					rt.Fatalf("JoinFence exited=%v, model=%v", ex, exited)
				}
				if !ex && seen {
					liveFences = append(liveFences, ep)
				}
			case 3: // PlanRelease with reconnect or stillLoaded -> must NEVER drop exited tracking
				stillLoaded := rapid.Bool().Draw(rt, "stillLoaded")
				serverReady := rapid.Bool().Draw(rt, "serverReady")
				if !stillLoaded && serverReady {
					stillLoaded = true
				}
				b.PlanRelease(now, func(string, string, string) codexdaemon.ReleaseTarget {
					return codexdaemon.NewReleaseTarget(false, "srv1", "", false, serverReady, stillLoaded)
				})
				if exited && !b.Tracked(id) {
					rt.Fatalf("PlanRelease dropped exited thread when serverReady=%v stillLoaded=%v", serverReady, stillLoaded)
				}
				if !serverReady {
					releasedGen = ""
				}
			case 4: // StartRelease on gen
				gen := gens[rapid.IntRange(0, len(gens)-1).Draw(rt, "gen")]
				tok, started := b.StartRelease(id, gen, now)
				if started {
					if !exited || live || busy || releasedGen == gen {
						rt.Fatalf("StartRelease violated guard: exited=%v live=%v busy=%v releasedGen=%q gen=%q",
							exited, live, busy, releasedGen, gen)
					}
					busy = true
					releaseTok = tok
					tokenInvalidated = false
				}
			case 5: // EndRelease
				if busy {
					gen := gens[rapid.IntRange(0, len(gens)-1).Draw(rt, "endGen")]
					failed := rapid.Bool().Draw(rt, "failed")
					var err error
					if failed {
						err = context.DeadlineExceeded
					}
					b.EndRelease(id, gen, releaseTok, err, now)
					busy = false
					if exited && !live && !failed && !tokenInvalidated {
						releasedGen = gen
					}
					tokenInvalidated = false
				}
			case 6: // NoteTransientJoin
				b.NoteTransientJoin(id)
				if exited && !live {
					releasedGen = ""
					if busy {
						tokenInvalidated = true
					}
				}
			case 7: // NoteUnloadedFenced
				b.NoteUnloadedFenced(id, "srv1", b.Epoch(id))
				if exited && !live && !busy {
					seen, exited, missingSince, releasedGen = false, false, time.Time{}, ""
					invalidatedFences = append(invalidatedFences, liveFences...)
					liveFences = nil
				}
				if busy && exited && !b.Tracked(id) {
					rt.Fatalf("NoteUnloadedFenced deleted busy entry")
				}
				for _, ep := range invalidatedFences {
					if b.CanRememberJoin(id, ep) {
						rt.Fatalf("invalidated fence %d allowed remember after NoteUnloadedFenced", ep)
					}
				}
			case 8: // Prune matching server
				if !busy {
					b.Prune(nil, map[string]bool{"srv1": true})
					seen, live, exited, missingSince, releasedGen = false, false, false, time.Time{}, ""
					invalidatedFences = append(invalidatedFences, liveFences...)
					liveFences = nil
					for _, ep := range invalidatedFences {
						if b.CanRememberJoin(id, ep) {
							rt.Fatalf("invalidated fence %d allowed remember after Prune", ep)
						}
					}
				}
			}
		}
	})
}
