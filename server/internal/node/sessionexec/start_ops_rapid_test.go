package sessionexec

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestRapidStartOpsModel drives the log and a plain model of it through the same steps: at most one start of an op_id
// runs, a call beside it waits, a session answers every later call until it is forgotten and its record takes over, and
// a start that ended without a session leaves nothing behind.
func TestRapidStartOpsModel(t *testing.T) {
	type started struct {
		session string
		at      time.Time
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	rapid.Check(t, func(t *rapid.T) {
		now := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
		log := StartOps{now: func() time.Time { return now }}
		running, done, records := map[string]func(*proto.Session){}, map[string]started{}, map[string]string{}
		forget := func() {
			for op, s := range done {
				if now.Sub(s.at) > startOpKeep {
					delete(done, op)
				}
			}
		}
		op := rapid.SampledFrom([]string{"a", "b", "c"})
		session := rapid.SampledFrom([]string{"s1", "s2", "s3"})
		t.Repeat(map[string]func(*rapid.T){
			"begin": func(t *rapid.T) {
				op := op.Draw(t, "op")
				looked := false
				existing, finish, err := log.Begin(cancelled, op, func() (proto.Session, bool) {
					looked = true
					return proto.Session{SessionID: records[op]}, records[op] != ""
				})
				forget()
				if running[op] != nil {
					if !errors.Is(err, context.Canceled) || existing != nil || finish != nil || looked {
						t.Fatalf("beside a running start: %v, may start %v, %v", existing, finish != nil, err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				s, known := done[op]
				if looked == known {
					t.Fatalf("read the records: %v, the log knows the start: %v", looked, known)
				}
				if !known && records[op] != "" {
					s, known = started{records[op], now}, true
					done[op] = s
				}
				if !known {
					if existing != nil || finish == nil {
						t.Fatalf("a first start got %v", existing)
					}
					running[op] = finish
					return
				}
				if existing == nil || finish != nil || existing.SessionID != s.session {
					t.Fatalf("got %v, want session %s", existing, s.session)
				}
				existing.SessionID = "changed by the caller"
			},
			"finish": func(t *rapid.T) {
				op := op.Draw(t, "op")
				finish := running[op]
				if finish == nil {
					t.Skip("not running")
				}
				delete(running, op)
				switch rapid.SampledFrom([]string{"started", "failed", "unnamed"}).Draw(t, "outcome") {
				case "started":
					s := proto.Session{SessionID: session.Draw(t, "session")}
					done[op] = started{s.SessionID, now}
					finish(&s)
					s.SessionID = "changed by the caller"
				case "failed":
					finish(nil)
				default:
					finish(&proto.Session{})
				}
			},
			"record": func(t *rapid.T) { records[op.Draw(t, "op")] = session.Draw(t, "session") },
			"wait": func(t *rapid.T) {
				now = now.Add(rapid.SampledFrom([]time.Duration{time.Hour, startOpKeep, startOpKeep + 1}).Draw(t, "for"))
			},
			"": func(t *rapid.T) {
				forget()
				for _, op := range []string{"a", "b", "c"} {
					if s, r := log.State(op); s != done[op].session || r != (running[op] != nil) {
						t.Fatalf("%s: session %q, running %v; want %q, %v", op, s, r, done[op].session, running[op] != nil)
					}
				}
			},
		})
	})
}

// TestRapidStartOpsConcurrentCallsStartOnce has calls of one op_id race: starts that fail are followed by one more start
// each, never beside another, and the first session is what every call left gets.
func TestRapidStartOpsConcurrentCallsStartOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		calls, failures := rapid.IntRange(1, 12).Draw(t, "calls"), rapid.IntRange(0, 12).Draw(t, "failures")
		var log StartOps
		var starts, active, beside, told atomic.Int32
		var wg sync.WaitGroup
		for range calls {
			wg.Go(func() {
				existing, finish, err := log.Begin(context.Background(), "op", func() (proto.Session, bool) { return proto.Session{}, false })
				if err != nil {
					return
				}
				if finish == nil {
					if existing.SessionID == "s" {
						told.Add(1)
					}
					return
				}
				if active.Add(1) > 1 {
					beside.Add(1)
				}
				nth := int(starts.Add(1))
				runtime.Gosched() // lets the others arrive while this one runs
				active.Add(-1)
				if nth <= failures {
					finish(nil)
				} else {
					finish(&proto.Session{SessionID: "s"})
				}
			})
		}
		wg.Wait()
		want := min(calls, failures+1)
		if int(starts.Load()) != want || beside.Load() != 0 || int(told.Load()) != calls-want {
			t.Fatalf("%d starts, %d beside another, %d told the session; want %d, 0, %d", starts.Load(), beside.Load(), told.Load(), want, calls-want)
		}
	})
}
