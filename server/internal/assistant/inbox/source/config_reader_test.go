package source

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestConfigReaderCoalescesConcurrentReadsByMode(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reader ConfigReader
		var freshCalls, cachedCalls atomic.Int32
		freshStarted := make(chan struct{})
		cachedStarted := make(chan struct{})
		release := make(chan struct{})

		fetch := func(ctx context.Context, params assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
			if params.Cached {
				if cachedCalls.Add(1) == 1 {
					close(cachedStarted)
				}
				<-release
				return assistantwire.InboxConfig{Rules: "cached"}, nil
			}
			if freshCalls.Add(1) == 1 {
				close(freshStarted)
			}
			<-release
			return assistantwire.InboxConfig{Rules: "fresh"}, nil
		}

		const workers = 6
		var wg sync.WaitGroup
		errs := make(chan error, workers*2)
		for range workers {
			wg.Add(2)
			go func() {
				defer wg.Done()
				cfg, err := reader.Do(t.Context(), false, 1, fetch, nil)
				if err != nil || cfg.Rules != "fresh" {
					errs <- fmt.Errorf("fresh got cfg=%+v err=%v", cfg, err)
				}
			}()
			go func() {
				defer wg.Done()
				cfg, err := reader.Do(t.Context(), true, 1, fetch, nil)
				if err != nil || cfg.Rules != "cached" {
					errs <- fmt.Errorf("cached got cfg=%+v err=%v", cfg, err)
				}
			}()
		}

		<-freshStarted
		<-cachedStarted
		synctest.Wait()
		close(release)
		wg.Wait()
		close(errs)

		for err := range errs {
			t.Fatal(err)
		}
		if got := freshCalls.Load(); got != 1 {
			t.Fatalf("fresh fetch calls = %d, want 1", got)
		}
		if got := cachedCalls.Load(); got != 1 {
			t.Fatalf("cached fetch calls = %d, want 1", got)
		}
	})
}

func TestConfigReaderCallerCancelDoesNotAbortSiblingWaiter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reader ConfigReader
		var calls atomic.Int32
		started := make(chan struct{})
		release := make(chan struct{})
		var fetchCtxErr atomic.Value

		fetch := func(ctx context.Context, _ assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
			if calls.Add(1) == 1 {
				close(started)
			}
			<-release
			if err := ctx.Err(); err != nil {
				fetchCtxErr.Store(err)
				return assistantwire.InboxConfig{}, err
			}
			return assistantwire.InboxConfig{Agent: assistantwire.InboxAgentConfig{Enabled: true}}, nil
		}

		ctx1, cancel1 := context.WithCancel(t.Context())
		res1 := make(chan error, 1)
		go func() {
			_, err := reader.Do(ctx1, false, 7, fetch, nil)
			res1 <- err
		}()
		<-started

		type result struct {
			cfg assistantwire.InboxConfig
			err error
		}
		res2 := make(chan result, 1)
		go func() {
			cfg, err := reader.Do(t.Context(), false, 7, fetch, nil)
			res2 <- result{cfg, err}
		}()
		synctest.Wait()

		cancel1()
		if err := <-res1; !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled caller err = %v, want context.Canceled", err)
		}

		close(release)
		got2 := <-res2
		if got2.err != nil || !got2.cfg.Agent.Enabled {
			t.Fatalf("sibling waiter got cfg=%+v err=%v, want enabled config", got2.cfg, got2.err)
		}
		if v := fetchCtxErr.Load(); v != nil {
			t.Fatalf("shared fetch context was cancelled: %v", v)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("fetch calls = %d, want 1", got)
		}
	})
}

func TestConfigReaderRateLimitsFailureLogsAndResetsOnRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var reader ConfigReader
		var logs []string
		logf := func(format string, args ...any) {
			logs = append(logs, fmt.Sprintf(format, args...))
		}

		failErr := errors.New("hub disconnected")
		failFetch := func(context.Context, assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
			return assistantwire.InboxConfig{}, failErr
		}
		okFetch := func(context.Context, assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
			return assistantwire.InboxConfig{Rules: "ok"}, nil
		}

		// 10 consecutive identical failures within the suppression window emit 1 log line.
		for range 10 {
			if _, err := reader.Do(t.Context(), false, 1, failFetch, logf); !errors.Is(err, failErr) {
				t.Fatalf("err = %v, want %v", err, failErr)
			}
		}
		if len(logs) != 1 {
			t.Fatalf("logs during burst = %d (%v), want 1", len(logs), logs)
		}

		// After the suppression interval passes, the next identical failure logs once with the suppressed count.
		<-time.After(configErrLogInterval + time.Second)
		if _, err := reader.Do(t.Context(), false, 1, failFetch, logf); !errors.Is(err, failErr) {
			t.Fatalf("err after window = %v, want %v", err, failErr)
		}
		if len(logs) != 2 || !strings.Contains(logs[1], "suppressed=9") {
			t.Fatalf("logs after window = %v, want 2nd entry with suppressed=9", logs)
		}

		// A distinct error signature logs immediately even inside the suppression window.
		otherErr := errors.New("empty inbox configuration response")
		if _, err := reader.Do(t.Context(), false, 1, func(context.Context, assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
			return assistantwire.InboxConfig{}, otherErr
		}, logf); !errors.Is(err, otherErr) {
			t.Fatalf("distinct err = %v, want %v", err, otherErr)
		}
		if len(logs) != 3 {
			t.Fatalf("logs after distinct error = %v, want 3", logs)
		}

		// Recovery clears suppression state so a subsequent recurrence logs immediately without a stale suppressed count.
		if cfg, err := reader.Do(t.Context(), false, 1, okFetch, logf); err != nil || cfg.Rules != "ok" {
			t.Fatalf("recovery got cfg=%+v err=%v", cfg, err)
		}
		if _, err := reader.Do(t.Context(), false, 1, failFetch, logf); !errors.Is(err, failErr) {
			t.Fatalf("post-recovery err = %v, want %v", err, failErr)
		}
		if len(logs) != 4 || strings.Contains(logs[3], "suppressed=") {
			t.Fatalf("logs after recovery = %v, want 4th entry with reset suppression", logs)
		}
	})
}

func TestConfigReaderAlreadyCancelledDoesNotLaunchFetch(t *testing.T) {
	var reader ConfigReader
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	var logged int
	logf := func(string, ...any) { logged++ }
	fetch := func(context.Context, assistantwire.InboxConfigParams) (assistantwire.InboxConfig, error) {
		t.Fatal("fetch must not run for an already-cancelled caller")
		return assistantwire.InboxConfig{}, nil
	}

	if _, err := reader.Do(ctx, true, 1, fetch, logf); !errors.Is(err, context.Canceled) {
		t.Fatalf("cached cancelled err = %v", err)
	}
	if logged != 0 {
		t.Fatalf("cached context.Canceled should not log, got %d", logged)
	}
	if _, err := reader.Do(ctx, false, 1, fetch, logf); !errors.Is(err, context.Canceled) {
		t.Fatalf("fresh cancelled err = %v", err)
	}
	if logged != 1 {
		t.Fatalf("fresh context.Canceled should log once, got %d", logged)
	}
}
