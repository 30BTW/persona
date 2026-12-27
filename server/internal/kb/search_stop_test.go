package kb

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func TestClassifySearchStopSeparatesEmptyAdmissionScanResultsAndCancellation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		ctxErr      error
		interrupted bool
		hits        int
		truncated   bool
		admission   error
		wantReason  string
		wantCause   string
	}{
		{name: "completed empty", wantReason: kbwire.SearchStopComplete, wantCause: kbwire.SearchCauseNone},
		{name: "queue deadline", admission: context.DeadlineExceeded, wantReason: kbwire.SearchStopQueueTimeout, wantCause: kbwire.SearchCauseDeadline},
		{name: "scan deadline zero hits", ctxErr: context.DeadlineExceeded, interrupted: true, wantReason: kbwire.SearchStopScanTruncated, wantCause: kbwire.SearchCauseDeadline},
		{name: "scan deadline with hits", ctxErr: context.DeadlineExceeded, interrupted: true, hits: 3, wantReason: kbwire.SearchStopPartialResults, wantCause: kbwire.SearchCauseDeadline},
		{name: "result cap with hits", truncated: true, hits: 3, wantReason: kbwire.SearchStopResultLimit, wantCause: kbwire.SearchCauseResultLimit},
		{name: "parent canceled", ctxErr: context.Canceled, interrupted: true, wantReason: kbwire.SearchStopCanceled, wantCause: kbwire.SearchCauseCanceled},
		{name: "unknown stop does not blame load", ctxErr: errors.New("unobserved stop"), interrupted: true, wantReason: kbwire.SearchStopIncomplete, wantCause: kbwire.SearchCauseUnknown},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var reason, cause string
			if tc.admission != nil {
				reason, cause = classifySearchAdmission(t.Context(), tc.admission)
			} else {
				reason, cause = classifySearchStop(tc.ctxErr, tc.interrupted, tc.hits, tc.truncated)
			}
			if reason != tc.wantReason || cause != tc.wantCause {
				t.Fatalf("got %s/%s, want %s/%s", reason, cause, tc.wantReason, tc.wantCause)
			}
		})
	}
}

func TestSearchCoverageQueueTimeoutDoesNotScan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &Engine{Store: &Store{Dir: t.TempDir()}}
		first, err := e.beginSearch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer first()
		second, err := e.beginSearch(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer second()

		var reads atomic.Int64
		oldHook := findReadHook
		findReadHook = func(string) { reads.Add(1) }
		t.Cleanup(func() { findReadHook = oldHook })

		for _, tc := range []struct {
			parentLimit time.Duration
			want        string
		}{
			{2 * searchQueueBudget, kbwire.SearchStopQueueTimeout},
			{25 * time.Millisecond, kbwire.SearchStopIncomplete},
		} {
			ctx, cancel := context.WithTimeout(t.Context(), tc.parentLimit)
			start := time.Now()
			_, _, _, _, _, _, _, reason, cause, err := e.SearchCoverageContextOutcome(ctx, "needle", "", false, 10, nil)
			waited := time.Since(start)
			parentErr := ctx.Err()
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("admission error = %v, want deadline", err)
			}
			if reason != tc.want || cause != kbwire.SearchCauseDeadline || waited != min(tc.parentLimit, searchQueueBudget) {
				t.Fatalf("parent %s: stop = %s/%s after %s, want %s/deadline", tc.parentLimit, reason, cause, waited, tc.want)
			}
			if (parentErr == nil) != (reason == kbwire.SearchStopQueueTimeout) {
				t.Fatalf("parent error %v, reason %s", parentErr, reason)
			}
		}
		if reads.Load() != 0 {
			t.Fatalf("queued search read %d files", reads.Load())
		}
	})
}

func TestSearchCoverageInterruptedScanOutcomes(t *testing.T) {
	tests := []struct {
		name           string
		content        string
		cancel         bool
		wantReason     string
		wantCause      string
		wantCandidates string
	}{
		{name: "deadline zero hits", content: "ordinary text without the term\n", wantReason: kbwire.SearchStopScanTruncated, wantCause: kbwire.SearchCauseDeadline, wantCandidates: "zero"},
		// A matching line observed before cancellation can still be absent from the ranked report. The expected
		// outcome therefore follows the actual returned hits instead of assuming one scheduling order.
		{name: "deadline with a match before stop", content: "one line containing needle\n", wantCause: kbwire.SearchCauseDeadline, wantCandidates: "positive"},
		{name: "parent cancellation", content: "ordinary text without the term\n", cancel: true, wantReason: kbwire.SearchStopCanceled, wantCause: kbwire.SearchCauseCanceled},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e, dir := tierTestEngine(t)
			tierWrite(t, dir, "docs/synthetic-search.md", tc.content)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if tc.cancel {
				time.AfterFunc(25*time.Millisecond, cancel)
			} else {
				var deadlineCancel context.CancelFunc
				ctx, deadlineCancel = context.WithTimeout(context.Background(), 25*time.Millisecond)
				defer deadlineCancel()
			}

			oldHook := findReadHook
			findReadHook = func(path string) {
				if strings.HasSuffix(path, "synthetic-search.md") {
					<-ctx.Done()
				}
			}
			t.Cleanup(func() { findReadHook = oldHook })

			_, total, hitCount, _, _, _, partial, reason, cause, err := e.SearchCoverageContextOutcome(ctx, "needle", "", false, 10, nil)
			if err != nil {
				t.Fatal(err)
			}
			wantReason := tc.wantReason
			if wantReason == "" {
				if hitCount > 0 {
					wantReason = kbwire.SearchStopPartialResults
				} else {
					wantReason = kbwire.SearchStopScanTruncated
				}
			}
			if reason != wantReason || cause != tc.wantCause || !partial {
				t.Fatalf("stop = %s/%s partial=%v hits=%d, want %s/%s partial=true", reason, cause, partial, hitCount, wantReason, tc.wantCause)
			}
			if reason == kbwire.SearchStopScanTruncated && hitCount != 0 {
				t.Fatalf("scan-truncated zero-result outcome returned %d hits", hitCount)
			}
			if reason == kbwire.SearchStopPartialResults && hitCount == 0 {
				t.Fatal("partial-results outcome had no returned hits")
			}
			switch tc.wantCandidates {
			case "zero":
				if total != 0 {
					t.Fatalf("zero-hit truncation counted %d candidates", total)
				}
			case "positive":
				if total == 0 {
					t.Fatal("an observed but unreturned match was not counted in coverage")
				}
			}
		})
	}
}

func slowField(t *testing.T, line, name string) int {
	t.Helper()
	pattern := regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `=(-?\d+)`)
	match := pattern.FindStringSubmatch(line)
	if match == nil {
		t.Fatalf("numeric field %s is missing:\n%s", name, line)
	}
	value, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatalf("field %s is not numeric: %v", name, err)
	}
	return value
}

func TestSlowSearchLogHasOnlyNumbersEnumsAndNoQueryOrPath(t *testing.T) {
	e, dir := tierTestEngine(t)
	const query = "needle-private-query-term"
	const sensitivePath = "sensitive-fixture-directory"
	tierWrite(t, dir, "docs/"+sensitivePath+".md", "one line containing "+query+"\n")

	var mu sync.Mutex
	var logs []string
	e.Logf = func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	}
	e.searchSlowAfter = -1 // force the aggregate line for this small synthetic search

	_, _, _, _, _, _, _, reason, cause, err := e.SearchCoverageContextOutcome(context.Background(), query, "", false, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reason != kbwire.SearchStopComplete || cause != kbwire.SearchCauseNone {
		t.Fatalf("stop = %s/%s", reason, cause)
	}
	mu.Lock()
	joined := strings.Join(logs, "\n")
	mu.Unlock()
	for _, field := range []string{
		"total_ms=", "wait_slot_ms=", "index_ms=", "walk_ms=", "scan_ms=", "read_ms=",
		"files_total=", "index_excluded=", "stat_checked=", "files_read=", "hits=",
		"matched_candidates=", "stop_reason=", "stop_cause=",
	} {
		if !strings.Contains(joined, field) {
			t.Fatalf("slow log lacks %s:\n%s", field, joined)
		}
	}
	if slowField(t, joined, "files_total") < 1 || slowField(t, joined, "files_read") < 1 {
		t.Fatalf("slow log did not count the synthetic file reads:\n%s", joined)
	}
	if slowField(t, joined, "hits") != 1 || slowField(t, joined, "matched_candidates") != 1 {
		t.Fatalf("unexpected synthetic hit counts:\n%s", joined)
	}
	for _, private := range []string{query, sensitivePath, dir} {
		if strings.Contains(joined, private) {
			t.Fatalf("slow log contains private fixture text %q:\n%s", private, joined)
		}
	}
}
