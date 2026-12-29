package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionlist"
)

type exactCall func(context.Context, assistantwire.FleetSessionLookupParams) (assistantwire.FleetSessionLookupResult, error)

func (call exactCall) Call(ctx context.Context, method string, params, out any) error {
	if method != assistantwire.MethodFleetSessionLookup {
		return errors.New("unexpected lookup method")
	}
	res, err := call(ctx, params.(assistantwire.FleetSessionLookupParams))
	*out.(*assistantwire.FleetSessionLookupResult) = res
	return err
}

func exactOptions(sid string) sessionlist.Options {
	return sessionlist.Options{Machine: "box", ID: sessionlist.ListID("box", sid), Limit: 1}
}

func lookupSource(t *testing.T, call exactCall, notified *atomic.Int32) ExactSource {
	return ExactSource{
		Recent: &RecentStarts{}, Caller: call,
		Archived: func() (proto.Session, bool) { return proto.Session{}, false },
		Deleted:  func() bool { return false }, Listed: func() bool { return false },
		Hidden: func(proto.Session) bool { return false },
		Told:   func(row proto.Session) proto.Session { return row },
		Notify: func(ctx context.Context, owner, event string, p any) error {
			if owner != "owner" || event != assistantwire.EventFleetSessionsResync || p != (assistantwire.FleetSessionsResync{MachineID: "box"}) {
				t.Errorf("unexpected notification to %s: %s %+v", owner, event, p)
			}
			notified.Add(1)
			return nil
		},
	}
}

func TestExactLookupSharesOnlyTheManagerRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lookup ExactLookup
		var calls, notified atomic.Int32
		release := make(chan struct{})
		src := lookupSource(t, func(ctx context.Context, p assistantwire.FleetSessionLookupParams) (assistantwire.FleetSessionLookupResult, error) {
			calls.Add(1)
			select {
			case <-ctx.Done():
				return assistantwire.FleetSessionLookupResult{}, ctx.Err()
			case <-release:
			}
			return assistantwire.FleetSessionLookupResult{Found: true, Session: &proto.Session{
				MachineID: string(p.MachineID), SessionID: string(p.SessionID), Title: "Shared", Queued: []string{"Detail"},
			}}, nil
		}, &notified)
		open := func(ctx context.Context, source ExactSource, summary bool) <-chan proto.Session {
			result := make(chan proto.Session, 1)
			go func() {
				opts := exactOptions("chat")
				opts.Summary = summary
				v, ok := lookup.Resolve(ctx, opts, "box", "owner", "chat", source)
				var row proto.Session
				if ok {
					data, err := json.Marshal(v)
					if err != nil || json.Unmarshal(data, &row) != nil {
						t.Error("invalid exact row")
					}
				}
				result <- row
			}()
			return result
		}
		ctx, cancel := context.WithCancel(t.Context())
		first := open(ctx, src, false)
		synctest.Wait()
		full := open(t.Context(), src, false)
		redacted := src
		redacted.Told = func(row proto.Session) proto.Session { row.Title = "Filtered"; return row }
		brief := open(t.Context(), redacted, true)
		synctest.Wait()
		cancel()
		if row := <-first; row.SessionID != "" {
			t.Error("cancelled request returned a row")
		}
		close(release)
		if row := <-full; row.Title != "Shared" || len(row.Queued) != 1 {
			t.Errorf("full row lost its details: %q, %q", row.Title, row.Queued)
		}
		if row := <-brief; row.Title != "Filtered" || len(row.Queued) != 0 {
			t.Errorf("unexpected summary: %q, %q", row.Title, row.Queued)
		}
		synctest.Wait()
		if calls.Load() != 1 || notified.Load() != 1 {
			t.Fatalf("got %d reads and %d resyncs", calls.Load(), notified.Load())
		}
	})
}

func TestExactLookupExpiryAndResyncCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lookup ExactLookup
		var calls, notified atomic.Int32
		src := lookupSource(t, func(_ context.Context, p assistantwire.FleetSessionLookupParams) (assistantwire.FleetSessionLookupResult, error) {
			calls.Add(1)
			return assistantwire.FleetSessionLookupResult{Found: true, Session: &proto.Session{SessionID: string(p.SessionID), Assistant: true, Archived: true}}, nil
		}, &notified)
		open := func(sid string, wantCalls, wantNotified int32) {
			t.Helper()
			if _, ok := lookup.Resolve(t.Context(), exactOptions(sid), "box", "owner", sid, src); !ok {
				t.Fatal("missing conversation", sid)
			}
			synctest.Wait()
			if calls.Load() != wantCalls || notified.Load() != wantNotified {
				t.Fatalf("got %d reads and %d resyncs, want %d and %d", calls.Load(), notified.Load(), wantCalls, wantNotified)
			}
		}
		src.Recent.Record("box", proto.Session{SessionID: "chat"}, time.Now())
		open("chat", 0, 0)
		<-time.After(RecentStartTTL)
		open("chat", 1, 1)
		<-time.After(5*time.Second - time.Nanosecond)
		open("another", 2, 1)
		<-time.After(time.Nanosecond)
		open("chat", 3, 2)
		<-time.After(5 * time.Second)
		src.Listed = func() bool { return true }
		open("listed", 4, 2)
	})
}

func TestExactLookupBoundsDetachedWork(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lookup ExactLookup
		var notified atomic.Int32
		src := lookupSource(t, func(ctx context.Context, _ assistantwire.FleetSessionLookupParams) (assistantwire.FleetSessionLookupResult, error) {
			<-ctx.Done()
			return assistantwire.FleetSessionLookupResult{}, ctx.Err()
		}, &notified)
		start := time.Now()
		if _, ok := lookup.Resolve(t.Context(), exactOptions("chat"), "box", "owner", "chat", src); ok || time.Since(start) != 3*time.Second || notified.Load() != 0 {
			t.Fatal("an unavailable manager must time out without a resync")
		}
		src.Caller = exactCall(func(context.Context, assistantwire.FleetSessionLookupParams) (assistantwire.FleetSessionLookupResult, error) {
			return assistantwire.FleetSessionLookupResult{Found: true, Session: &proto.Session{SessionID: "chat"}}, nil
		})
		src.Notify = func(ctx context.Context, _, _ string, _ any) error {
			<-ctx.Done()
			notified.Add(1)
			return ctx.Err()
		}
		start = time.Now()
		if _, ok := lookup.Resolve(t.Context(), exactOptions("chat"), "box", "owner", "chat", src); !ok || time.Since(start) != 0 {
			t.Fatal("a slow resync blocked the lookup")
		}
		<-time.After(3 * time.Second)
		synctest.Wait()
		if notified.Load() != 1 {
			t.Fatal("resync did not time out")
		}
	})
}

func TestExactLookupRejectsUnsafeResults(t *testing.T) {
	for _, name := range []string{"empty machine", "empty session", "no owner", "other manager", "deleted", "cancelled", "deleted during lookup", "hidden", "tombstone", "wrong machine", "wrong session", "absent", "nil row", "archived flag", "archived row", "private", "agents only", "error"} {
		t.Run(name, func(t *testing.T) {
			var lookup ExactLookup
			var calls, notified atomic.Int32
			row := proto.Session{SessionID: "chat", Assistant: true}
			res := assistantwire.FleetSessionLookupResult{Found: true, Session: &row}
			var fault error
			src := lookupSource(t, func(context.Context, assistantwire.FleetSessionLookupParams) (assistantwire.FleetSessionLookupResult, error) {
				calls.Add(1)
				return res, fault
			}, &notified)
			sid, owner, opts := "chat", "owner", exactOptions("chat")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := int32(1)
			switch name {
			case "empty machine":
				opts.Machine, want = "", 0
			case "empty session":
				sid, want = "", 0
			case "no owner":
				owner, want = "", 0
			case "other manager":
				opts.Manager, want = "another", 0
			case "deleted":
				src.Deleted, want = func() bool { return true }, 0
			case "cancelled":
				cancel()
				want = 0
			case "deleted during lookup":
				src.Deleted = func() bool { return calls.Load() > 0 }
			case "hidden":
				src.Hidden = func(proto.Session) bool { return true }
			case "tombstone":
				row.SetDeleted(true)
			case "wrong machine":
				row.MachineID = "other"
			case "wrong session":
				row.SessionID = "other"
			case "absent":
				res.Found = false
			case "nil row":
				res.Session = nil
			case "archived flag":
				res.Archived = true
			case "archived row":
				row.Assistant, row.Archived = false, true
			case "private":
				row.Space, opts.NoPrivate = "private", true
			case "agents only":
				opts.AgentsOnly = true
			case "error":
				fault = errors.New("unknown method")
			}
			v, ok := lookup.Resolve(ctx, opts, "box", owner, sid, src)
			if ok || v != nil || calls.Load() != want || notified.Load() != 0 {
				t.Fatalf("found = %v, reads = %d, resyncs = %d", ok, calls.Load(), notified.Load())
			}
		})
	}
}
