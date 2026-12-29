package serve

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/channel"
)

func runWithPanicGuard(fn func()) (panicked bool) {
	defer func() {
		if recover() != nil {
			panicked = true
		}
	}()
	fn()
	return false
}

func waitOrTimeout(t testing.TB, done <-chan struct{}, label string) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		t.Fatalf("%s deadlocked waiting for single-flight entry", label)
	}
}

func TestSingleFlightDedupPanicDoesNotDeadlock(t *testing.T) {
	t.Run("writes.do releases concurrent waiter and replays panic failure", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var w writes
			entered := make(chan struct{})
			release := make(chan struct{})

			firstDone := make(chan bool, 1)
			go func() {
				firstDone <- runWithPanicGuard(func() {
					_, _ = w.do("req-1", func() (CallResult, error) {
						close(entered)
						<-release
						panic("boom action")
					})
				})
			}()
			<-entered

			waiterErr := make(chan error, 1)
			waiterDone := make(chan struct{})
			go func() {
				defer close(waiterDone)
				_, err := w.do("req-1", func() (CallResult, error) {
					return CallResult{Text: "unexpected"}, nil
				})
				waiterErr <- err
			}()
			synctest.Wait()
			close(release)
			if !<-firstDone {
				t.Fatal("expected first writes.do call to panic")
			}
			waitOrTimeout(t, waiterDone, "concurrent writes.do waiter")
			if err := <-waiterErr; err == nil {
				t.Fatal("expected non-nil error for concurrent waiter when primary call panicked")
			}

			// A later duplicate must replay the failure instead of running the write again.
			retryDone := make(chan struct{})
			var retryRes CallResult
			var retryErr error
			retryRan := false
			go func() {
				defer close(retryDone)
				retryRes, retryErr = w.do("req-1", func() (CallResult, error) {
					retryRan = true
					return CallResult{Text: "ok"}, nil
				})
			}()
			waitOrTimeout(t, retryDone, "post-panic writes.do retry")
			if retryErr == nil || retryRan {
				t.Fatalf("post-panic duplicate = (%+v, %v), ran=%v; want cached error without another run", retryRes, retryErr, retryRan)
			}
		})
	})

	t.Run("recallRuns.do releases concurrent waiter and clears entry on panic", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var r recallRuns
			entered := make(chan struct{})
			release := make(chan struct{})

			firstDone := make(chan bool, 1)
			go func() {
				firstDone <- runWithPanicGuard(func() {
					_ = r.do("rec-1", func() RecallDoResult {
						close(entered)
						<-release
						panic("boom recall")
					})
				})
			}()
			<-entered

			waiterRes := make(chan RecallDoResult, 1)
			waiterDone := make(chan struct{})
			go func() {
				defer close(waiterDone)
				waiterRes <- r.do("rec-1", func() RecallDoResult {
					return RecallDoResult{Status: RecallDone}
				})
			}()
			synctest.Wait()
			close(release)
			if !<-firstDone {
				t.Fatal("expected first recallRuns.do call to panic")
			}
			waitOrTimeout(t, waiterDone, "concurrent recallRuns.do waiter")
			got := <-waiterRes
			if got.Status != RecallUnknown {
				t.Fatalf("concurrent waiter got status %q, want %q", got.Status, RecallUnknown)
			}

			retryDone := make(chan struct{})
			var retryRes RecallDoResult
			go func() {
				defer close(retryDone)
				retryRes = r.do("rec-1", func() RecallDoResult {
					return RecallDoResult{Status: RecallDone}
				})
			}()
			waitOrTimeout(t, retryDone, "post-panic recallRuns.do retry")
			if retryRes.Status != RecallDone {
				t.Fatalf("post-panic retry status = %q, want %q", retryRes.Status, RecallDone)
			}
		})
	})

	t.Run("sentRefs.do releases concurrent waiter and clears entry on panic", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var s sentRefs
			entered := make(chan struct{})
			release := make(chan struct{})

			firstDone := make(chan bool, 1)
			go func() {
				firstDone <- runWithPanicGuard(func() {
					_, _ = s.do("ref-1", func() (channel.SendResult, error) {
						close(entered)
						<-release
						panic("boom send")
					})
				})
			}()
			<-entered

			waiterErr := make(chan error, 1)
			waiterDone := make(chan struct{})
			go func() {
				defer close(waiterDone)
				_, err := s.do("ref-1", func() (channel.SendResult, error) {
					return channel.SendResult{MessageID: "unexpected"}, nil
				})
				waiterErr <- err
			}()
			synctest.Wait()
			close(release)
			if !<-firstDone {
				t.Fatal("expected first sentRefs.do call to panic")
			}
			waitOrTimeout(t, waiterDone, "concurrent sentRefs.do waiter")
			if err := <-waiterErr; err == nil {
				t.Fatal("expected non-nil error for concurrent waiter when primary send panicked")
			}

			retryDone := make(chan struct{})
			var retryRes channel.SendResult
			var retryErr error
			go func() {
				defer close(retryDone)
				retryRes, retryErr = s.do("ref-1", func() (channel.SendResult, error) {
					return channel.SendResult{MessageID: "msg-1"}, nil
				})
			}()
			waitOrTimeout(t, retryDone, "post-panic sentRefs.do retry")
			if retryErr != nil || retryRes.MessageID != "msg-1" {
				t.Fatalf("post-panic retry = (%+v, %v), want (MessageID:msg-1, nil)", retryRes, retryErr)
			}
		})
	})
}

func TestSingleFlightDedupMixedOutcomesProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var (
			w writes
			r recallRuns
			s sentRefs
		)
		nOps := rapid.IntRange(1, 24).Draw(rt, "nOps")
		nKeys := rapid.IntRange(1, 5).Draw(rt, "nKeys")

		for op := range nOps {
			key := fmt.Sprintf("k-%d", rapid.IntRange(0, nKeys-1).Draw(rt, fmt.Sprintf("key_%d", op)))
			mode := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("mode_%d", op)) // 0=ok, 1=err/refused, 2=panic
			conc := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("conc_%d", op))

			runWave := func(label string, fn func()) {
				done := make(chan struct{})
				go func() {
					defer close(done)
					var wg sync.WaitGroup
					for range conc {
						wg.Add(1)
						go func() {
							defer wg.Done()
							runWithPanicGuard(fn)
						}()
					}
					wg.Wait()
				}()
				timer := time.NewTimer(2 * time.Second)
				defer timer.Stop()
				select {
				case <-done:
				case <-timer.C:
					rt.Fatalf("%s wave %d (key=%s mode=%d) deadlocked", label, op, key, mode)
				}
			}

			runWave("writes", func() {
				_, _ = w.do(key, func() (CallResult, error) {
					switch mode {
					case 0:
						return CallResult{Text: "ok"}, nil
					case 1:
						return CallResult{}, errors.New("fail")
					default:
						panic("boom")
					}
				})
			})
			runWave("recall", func() {
				_ = r.do(key, func() RecallDoResult {
					switch mode {
					case 0:
						return RecallDoResult{Status: RecallDone}
					case 1:
						return RecallDoResult{Status: RecallRefused}
					default:
						panic("boom")
					}
				})
			})
			runWave("sentRefs", func() {
				_, _ = s.do(key, func() (channel.SendResult, error) {
					switch mode {
					case 0:
						return channel.SendResult{MessageID: key}, nil
					case 1:
						return channel.SendResult{}, errors.New("fail")
					default:
						panic("boom")
					}
				})
			})
		}

		// After all waves complete, every remaining map entry must have a closed done channel
		// and map sizes must never exceed doneMost.
		w.mu.Lock()
		if len(w.runs) > doneMost || len(w.order) > doneMost {
			rt.Fatalf("writes cache exceeded bound: runs=%d order=%d", len(w.runs), len(w.order))
		}
		for k, entry := range w.runs {
			select {
			case <-entry.done:
			default:
				rt.Fatalf("writes left unclosed entry for key %q", k)
			}
		}
		w.mu.Unlock()

		r.mu.Lock()
		if len(r.runs) > doneMost || len(r.order) > doneMost {
			rt.Fatalf("recallRuns cache exceeded bound: runs=%d order=%d", len(r.runs), len(r.order))
		}
		for k, entry := range r.runs {
			select {
			case <-entry.done:
			default:
				rt.Fatalf("recallRuns left unclosed entry for key %q", k)
			}
		}
		r.mu.Unlock()

		s.mu.Lock()
		if len(s.sent) > doneMost || len(s.order) > doneMost {
			rt.Fatalf("sentRefs cache exceeded bound: sent=%d order=%d", len(s.sent), len(s.order))
		}
		for k, entry := range s.sent {
			select {
			case <-entry.done:
			default:
				rt.Fatalf("sentRefs left unclosed entry for key %q", k)
			}
		}
		s.mu.Unlock()
	})
}
