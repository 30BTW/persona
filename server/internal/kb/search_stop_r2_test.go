package kb

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestWalkLockTimeoutIsInterruptedAndCounted(t *testing.T) {
	tests := []struct {
		name   string
		search func(*Engine, context.Context) (string, string)
	}{
		{name: "filtered lines", search: func(e *Engine, ctx context.Context) (string, string) {
			_, reason, cause, err := e.SearchFilteredContextOutcome(ctx, "needle", false, 10, nil)
			if err == nil {
				t.Fatal("deadline produced a successful line search")
			}
			return reason, cause
		}},
		{name: "kind lines", search: func(e *Engine, ctx context.Context) (string, string) {
			_, reason, cause, err := e.SearchKindFilteredContextOutcome(ctx, "needle", KindDoc, false, 10, nil)
			if err == nil {
				t.Fatal("deadline produced a successful line search")
			}
			return reason, cause
		}},
		{name: "ranked results", search: func(e *Engine, ctx context.Context) (string, string) {
			_, reason, cause := e.FindContextOutcome(ctx, "needle", 10)
			return reason, cause
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, _ := tierTestEngine(t)
			e.searchSlowAfter = -1
			var mu sync.Mutex
			var logs []string
			e.Logf = func(format string, args ...any) {
				mu.Lock()
				logs = append(logs, fmt.Sprintf(format, args...))
				mu.Unlock()
			}
			e.find.walkMu.Lock()
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Millisecond)
			reason, cause := tc.search(e, ctx)
			e.find.walkMu.Unlock()
			cancel()
			if reason != kbwire.SearchStopScanTruncated || cause != kbwire.SearchCauseDeadline {
				t.Fatalf("walk-lock timeout = %s/%s, want scan_truncated/deadline", reason, cause)
			}
			mu.Lock()
			joined := strings.Join(logs, "\n")
			mu.Unlock()
			if got := slowField(t, joined, "walk_ms"); got < 20 {
				t.Fatalf("walk_ms = %d, want the observed lock-wait duration:\n%s", got, joined)
			}
		})
	}
}

func TestWalkRoundFileCountUsesLargestRound(t *testing.T) {
	stats := newSearchRunStats()
	stats.walkRound(time.Millisecond, 10)
	stats.walkRound(time.Millisecond, 4)
	stats.walkRound(time.Millisecond, 16)
	line := stats.slowLine(0, 0, kbwire.SearchStopComplete, kbwire.SearchCauseNone)
	if got := slowField(t, line, "files_total"); got != 16 {
		t.Fatalf("files_total = %d, want the largest single round (16), not a sum:\n%s", got, line)
	}
}

func TestExtraDirFilesEnterRoundTotal(t *testing.T) {
	e, dir := tierTestEngine(t)
	tierWrite(t, dir, "docs/archive-note.md", "ordinary archive text\n")
	extra := t.TempDir()
	tierWrite(t, extra, "extra-note.md", "ordinary external text\n")

	run := func(withExtra bool) int {
		e.ExtraDirs = nil
		if withExtra {
			e.ExtraDirs = []string{extra}
		}
		var mu sync.Mutex
		var logs []string
		e.Logf = func(format string, args ...any) {
			mu.Lock()
			logs = append(logs, fmt.Sprintf(format, args...))
			mu.Unlock()
		}
		e.searchSlowAfter = -1
		_, _, _, _, _, _, _, reason, _, err := e.SearchCoverageContextOutcome(context.Background(), "needle", "", false, 10, nil)
		if err != nil || reason != kbwire.SearchStopComplete {
			t.Fatalf("search err=%v reason=%s", err, reason)
		}
		mu.Lock()
		joined := strings.Join(logs, "\n")
		mu.Unlock()
		return slowField(t, joined, "files_total")
	}
	base := run(false)
	withExtra := run(true)
	if withExtra < base+1 {
		t.Fatalf("files_total with an extra directory = %d, base = %d; want at least one more", withExtra, base)
	}
}
