package sessioncache

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func instantWait(_ context.Context, _ time.Duration) error { return nil }

func reconcileAfterPage(history string, from, to int, moreAfter bool, items ...proto.Item) Page {
	return Page{
		items:     items,
		moreAfter: moreAfter,
		span:      NewSpan(history, ptr(from), ptr(to), nil),
	}
}

func TestBacklogReconcileHotCacheDeliversFinalReplyWithoutNodeRPC(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-reconcile-1")
	sess := NewSession(true, false, false, 7)

	// Simulate an in-progress turn pushing intermediate steps (seq 1..3) and then
	// completing with the final assistant reply (seq 4..5) while a client is disconnected.
	c.ApplyPush(k, sess, NewSpan("hist-a", ptr(0), ptr(3), nil), false, []proto.Item{
		userItem(1, "summarize the build logs"),
		assistantItem(2, "checking step one"),
		assistantItem(3, "intermediate progress update"),
	})
	c.ApplyPush(k, sess, NewSpan("hist-a", ptr(3), ptr(5), nil), false, []proto.Item{
		assistantItem(4, "checked remaining steps"),
		assistantItem(5, "final complete reply"),
	})

	rpcCalls := 0
	page, err := c.BacklogReconcile(
		context.Background(), k, sess, "conv-reconcile-1",
		3, 3, 0, true, true, false,
		BacklogRetryPolicy{delays: DefaultBacklogRetryDelays, wait: instantWait},
		func(_ context.Context, _ map[string]any, _ *Page) error {
			rpcCalls++
			return context.DeadlineExceeded
		},
	)
	if err != nil {
		t.Fatalf("expected hot-cache catch-up hit, got err: %v", err)
	}
	if rpcCalls != 0 {
		t.Fatalf("expected 0 node RPCs on hot-cache hit, got %d", rpcCalls)
	}
	if page.Stale() || page.Partial() || page.Fallback() {
		t.Fatalf("hot-cache hit must not be marked stale/partial/fallback: %+v", page)
	}
	if len(page.Items()) != 2 || page.Items()[0].Seq != 4 || page.Items()[1].Seq != 5 || page.Items()[1].Text != "final complete reply" {
		t.Fatalf("unexpected catch-up items: %+v", page.Items())
	}
}

func TestBacklogReconcileRetriesTransientFailureThenWarmsCache(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-reconcile-2")
	sess := NewSession(true, false, false, 9)

	attempts := 0
	var waited []time.Duration
	policy := BacklogRetryPolicy{
		delays: []time.Duration{150 * time.Millisecond, 350 * time.Millisecond},
		wait: func(_ context.Context, d time.Duration) error {
			waited = append(waited, d)
			return nil
		},
	}

	page, err := c.BacklogReconcile(
		context.Background(), k, sess, "conv-reconcile-2",
		10, 10, 0, true, false, false, policy,
		func(_ context.Context, params map[string]any, out *Page) error {
			attempts++
			if params["after_seq"] != 10 {
				return errors.New("unexpected after_seq")
			}
			if attempts < 3 {
				return errors.New("rpc: connection closed")
			}
			*out = reconcileAfterPage("hist-b", 10, 12, false,
				assistantItem(11, "tool wrap-up"),
				assistantItem(12, "final recovered reply"),
			)
			return nil
		},
	)
	if err != nil {
		t.Fatalf("expected retry recovery, got err: %v", err)
	}
	if attempts != 3 || len(waited) != 2 {
		t.Fatalf("attempts=%d waited=%v, want 3 attempts and 2 backoff waits", attempts, waited)
	}
	if len(page.Items()) != 2 || page.Items()[1].Text != "final recovered reply" {
		t.Fatalf("unexpected recovered page: %+v", page.Items())
	}

	// Second reconnect after recovery must be served directly from the warmed hot cache.
	secondCalls := 0
	cached, err := c.BacklogFetch(k, sess, "conv-reconcile-2", 10, 10, 0, true, false, func(_ map[string]any, _ *Page) error {
		secondCalls++
		return errors.New("should not hit node")
	})
	if err != nil || secondCalls != 0 || len(cached.Items()) != 2 {
		t.Fatalf("warmed since>0 cache miss: calls=%d err=%v items=%d", secondCalls, err, len(cached.Items()))
	}
}

func TestBacklogReconcileSinceGtZeroStaleFallbackAndIncompleteTail(t *testing.T) {
	t.Run("contiguous_complete_tail_falls_back_when_node_times_out", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-1")
		oldSess := NewSession(true, false, false, 4)
		newerSess := NewSession(true, false, false, 5) // rev advanced while node became unavailable

		c.ApplyPush(k, oldSess, NewSpan("hist-c", ptr(10), ptr(13), nil), false, []proto.Item{
			assistantItem(11, "step a"),
			assistantItem(12, "step b"),
			assistantItem(13, "cached final reply"),
		})

		page, err := c.BacklogReconcile(
			context.Background(), k, newerSess, "conv-stale-1",
			10, 10, 0, true, false, false,
			BacklogRetryPolicy{delays: []time.Duration{time.Millisecond}, wait: instantWait},
			func(_ context.Context, _ map[string]any, _ *Page) error { return context.DeadlineExceeded },
		)
		if err != nil {
			t.Fatalf("expected fenced stale fallback for since>0, got err: %v", err)
		}
		if !page.Stale() || !page.Fallback() || !page.Partial() || !page.MoreAfter() {
			t.Fatalf("expected stale+fallback+partial+more_after flags, got %+v", page)
		}
		if len(page.Items()) != 3 || page.Items()[2].Seq != 13 {
			t.Fatalf("unexpected stale catch-up items: %+v", page.Items())
		}

		// Even when tipSeq matches coveredTo (13), stale atEnd fallback must keep more_after=true
		// because the unreachable node's newer rev may hold items beyond seq 13.
		nextAfter, more, moreAfter, batchMore := BacklogFrameState(10, 0, BacklogMaxPages, page, 13)
		if nextAfter != 0 || more || !moreAfter || batchMore {
			t.Fatalf("BacklogFrameState(atEnd stale) = (%d,%v,%v,%v), want (0,false,true,false)", nextAfter, more, moreAfter, batchMore)
		}
	})

	t.Run("at_end_zero_progress_when_rev_lags_fails_and_emits_error_frame", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-at-end-zero")
		oldSess := NewSession(true, false, false, 4)
		newerSess := NewSession(true, false, false, 5)

		// e.atEnd == true, coveredTo == 13, e.rev == 4 != newerSess.rev == 5.
		c.ApplyPush(k, oldSess, NewSpan("hist-c2", ptr(10), ptr(13), nil), false, []proto.Item{
			assistantItem(11, "step a"),
			assistantItem(13, "cached tail"),
		})

		var delivered int
		var errAfter int
		var gotErr error
		c.RunBacklog(
			context.Background(), k, newerSess, "conv-stale-at-end-zero", 13, true, false, false, 13,
			BacklogRetryPolicy{delays: []time.Duration{time.Millisecond}, wait: instantWait},
			NewBacklogCallbacks(
				func(_ context.Context, _ map[string]any, _ *Page) error { return context.DeadlineExceeded },
				func(_ Page, _, _ bool) bool {
					delivered++
					return true
				},
				func(after int, err error) {
					errAfter, gotErr = after, err
				},
			),
		)
		if delivered != 0 {
			t.Fatalf("zero-progress stale atEnd tail must not deliver empty items, delivered=%d", delivered)
		}
		if errAfter != 13 || !errors.Is(gotErr, context.DeadlineExceeded) {
			t.Fatalf("OnError = (after=%d, err=%v), want (13, DeadlineExceeded)", errAfter, gotErr)
		}
		tip := BuildBacklogTip(&c, k, 13, "hist-c2", "done", "idle", 5)
		raw, _ := json.Marshal(map[string]any{"error": "request timed out", "code": "timeout"})
		frame := BacklogErrorFrame(raw, "node-alpha", "conv-stale-at-end-zero", 13, errAfter, gotErr, tip)
		if frame["type"] != "error" || frame["backlog"] != true || frame["incomplete"] != true || frame["retryable"] != true {
			t.Fatalf("unexpected zero-progress error frame: %+v", frame)
		}
	})

	t.Run("contiguous_incomplete_push_tail_preserves_more_after_and_stops_paging", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-2")
		sess := NewSession(true, false, false, 6)

		// Node pushed an intermediate batch (batchMore=true) and then dropped before sending the tail.
		c.ApplyPushFrame(k, sess, NewSpan("hist-d", ptr(20), ptr(22), nil), false, true, nil, []proto.Item{
			assistantItem(21, "partial batch item 1"),
			assistantItem(22, "partial batch item 2"),
		})

		page, err := c.BacklogReconcile(
			context.Background(), k, sess, "conv-stale-2",
			20, 20, 0, true, false, false,
			BacklogRetryPolicy{},
			func(_ context.Context, _ map[string]any, _ *Page) error { return context.DeadlineExceeded },
		)
		if err != nil {
			t.Fatalf("expected contiguous incomplete stale fallback, got err: %v", err)
		}
		if !page.Stale() || !page.Fallback() || !page.Partial() || !page.MoreAfter() {
			t.Fatalf("expected stale+fallback+partial+more_after, got %+v", page)
		}
		if len(page.Items()) != 2 || page.Items()[0].Seq != 21 || page.Items()[1].Seq != 22 {
			t.Fatalf("unexpected incomplete stale items: %+v", page.Items())
		}

		// Stale pages must not trigger another loop iteration against an unavailable node.
		nextAfter, more, moreAfter, batchMore := BacklogFrameState(20, 0, BacklogMaxPages, page, 22)
		if nextAfter != 0 || more || !moreAfter || batchMore {
			t.Fatalf("BacklogFrameState(stale incomplete) = (%d,%v,%v,%v), want (0,false,true,false)", nextAfter, more, moreAfter, batchMore)
		}
	})

	t.Run("fenced_invalidation_blocks_since_gt_zero_stale_fallback", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-stale-3")
		oldSess := NewSession(true, false, false, 2)
		newerSess := NewSession(true, false, false, 3)
		c.ApplyPush(k, oldSess, NewSpan("hist-e", ptr(5), ptr(8), nil), false, []proto.Item{
			assistantItem(6, "old history item"),
		})

		_, err := c.BacklogReconcile(
			context.Background(), k, newerSess, "conv-stale-3",
			5, 5, 0, true, false, false,
			BacklogRetryPolicy{},
			func(_ context.Context, _ map[string]any, _ *Page) error {
				c.Invalidate("node-alpha", "conv-stale-3")
				c.ApplyPush(k, newerSess, NewSpan("hist-f", ptr(5), ptr(8), nil), false, []proto.Item{
					assistantItem(6, "post-clear item"),
				})
				return context.DeadlineExceeded
			},
		)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("invalidated ticket must refuse stale fallback, got %v", err)
		}
	})
}

func TestRunBacklogEmitsStructuredIncompleteErrorMetadataWhenCatchUpFails(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-err-1")
	sess := NewSession(true, false, false, 15)

	// Page 0 succeeds with batch_more=true; page 1 fails persistently with a timeout.
	var delivered []struct {
		page      Page
		moreAfter bool
		batchMore bool
	}
	var errAfter int
	var gotErr error

	c.RunBacklog(
		context.Background(), k, sess, "conv-err-1", 10, true, false, false, 30,
		BacklogRetryPolicy{delays: []time.Duration{time.Millisecond}, wait: instantWait},
		NewBacklogCallbacks(
			func(_ context.Context, params map[string]any, out *Page) error {
				if params["after_seq"] == 10 {
					*out = reconcileAfterPage("hist-g", 10, 15, true, assistantItem(15, "mid-turn output"))
					return nil
				}
				return context.DeadlineExceeded
			},
			func(p Page, moreAfter, batchMore bool) bool {
				delivered = append(delivered, struct {
					page      Page
					moreAfter bool
					batchMore bool
				}{p, moreAfter, batchMore})
				return true
			},
			func(after int, err error) {
				errAfter, gotErr = after, err
			},
		),
	)

	if len(delivered) != 1 || !delivered[0].batchMore || delivered[0].moreAfter {
		t.Fatalf("page 0 delivery = %+v, want 1 batch_more page", delivered)
	}
	if errAfter != 15 || !errors.Is(gotErr, context.DeadlineExceeded) {
		t.Fatalf("OnError = (after=%d, err=%v), want (15, DeadlineExceeded)", errAfter, gotErr)
	}

	tip := BuildBacklogTip(&c, k, 30, "hist-g", "done", "idle", 15)
	raw, _ := json.Marshal(map[string]any{"error": "request timed out", "code": "timeout"})
	frame := BacklogErrorFrame(raw, "node-alpha", "conv-err-1", 10, errAfter, gotErr, tip)
	if frame["type"] != "error" || frame["backlog"] != true || frame["incomplete"] != true || frame["retryable"] != true {
		t.Fatalf("unexpected error frame flags: %+v", frame)
	}
	if frame["since_seq"] != 10 || frame["after_seq"] != 15 || frame["latest_seq"] != 30 {
		t.Fatalf("unexpected error frame cursors: %+v", frame)
	}
	if frame["history"] != "hist-g" || frame["session_status"] != "done" || frame["session_state"] != "idle" || frame["session_rev"] != int64(15) {
		t.Fatalf("unexpected error frame session metadata: %+v", frame)
	}

	// Definite protocol refusals are flagged incomplete but not retryable.
	notFound := &rpc.Error{Code: "not_found", Message: "session missing"}
	nonRetry := BacklogErrorFrame(raw, "node-alpha", "conv-err-1", 10, 10, notFound, tip)
	if nonRetry["retryable"] != false || nonRetry["incomplete"] != true || nonRetry["backlog"] != true {
		t.Fatalf("not_found frame should be non-retryable: %+v", nonRetry)
	}
}

func TestBacklogReconcileOfflineServesStaleWithoutCallingNode(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-offline-1")
	sess := NewSession(true, false, false, 3)
	c.ApplyPush(k, sess, NewSpan("hist-off", ptr(1), ptr(4), nil), false, []proto.Item{
		assistantItem(2, "step one"),
		assistantItem(4, "cached complete reply"),
	})

	calls := 0
	page, err := c.BacklogReconcile(
		context.Background(), k, sess, "conv-offline-1",
		1, 1, 0, true, false, true,
		BacklogRetryPolicy{delays: []time.Duration{time.Second}, wait: instantWait},
		func(_ context.Context, _ map[string]any, _ *Page) error {
			calls++
			return errors.New("offline node must not be called")
		},
	)
	if err != nil {
		t.Fatalf("offline backlog should serve cached stale tail, got err: %v", err)
	}
	if calls != 0 || !page.Stale() || !page.Partial() || !page.Fallback() || len(page.Items()) != 2 {
		t.Fatalf("unexpected offline stale response: calls=%d page=%+v", calls, page)
	}
}

func TestBuildItemsFrameMapPreservesReconciliationFields(t *testing.T) {
	hasMore := true
	committed := 12
	m := BuildItemsFrameMap(NewItemsFrameParams(
		"node-alpha",
		"conv-frame-1",
		[]proto.Item{assistantItem(13, "reply")},
		NewSpan("hist-z", ptr(10), ptr(13), ptr(2)),
		&committed,
		true, true, true, true,
		&hasMore,
		true, true, true, false,
	))
	if m["type"] != "items" || m["backlog"] != true || m["partial"] != true || m["fallback"] != true || m["stale"] != true {
		t.Fatalf("missing status flags: %+v", m)
	}
	if m["has_more"] != true || m["more_after"] != true || m["committed_to_seq"] != 12 || m["clear_floor_seq"] != 2 {
		t.Fatalf("missing paging/span fields: %+v", m)
	}
	if _, hasBatch := m["batch_more"]; hasBatch {
		t.Fatalf("batch_more must be omitted when IncludeBatchMore=false: %+v", m)
	}
}

func TestBacklogReconcileAttemptTimeoutAndOuterBudget(t *testing.T) {
	var c Cache
	k := NewKey("node-alpha", "conv-timeout-1")
	sess := NewSession(true, false, false, 11)

	outerCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var attemptDeadlines []time.Duration
	policy := BacklogRetryPolicy{
		delays:         []time.Duration{time.Millisecond, time.Millisecond},
		attemptTimeout: 2 * time.Second,
		wait:           instantWait,
	}
	attempts := 0
	page, err := c.BacklogReconcile(
		outerCtx, k, sess, "conv-timeout-1",
		5, 5, 0, true, false, false, policy,
		func(callCtx context.Context, _ map[string]any, out *Page) error {
			attempts++
			deadline, ok := callCtx.Deadline()
			if !ok {
				return errors.New("expected bounded attempt deadline")
			}
			attemptDeadlines = append(attemptDeadlines, time.Until(deadline))
			if attempts == 1 {
				return context.DeadlineExceeded
			}
			*out = reconcileAfterPage("hist-t", 5, 6, false, assistantItem(6, "recovered"))
			return nil
		},
	)
	if err != nil || len(page.Items()) != 1 {
		t.Fatalf("expected recovery within bounded attempt timeout, got page=%+v err=%v", page, err)
	}
	if len(attemptDeadlines) != 2 {
		t.Fatalf("attempt count = %d, want 2", len(attemptDeadlines))
	}
	for i, rem := range attemptDeadlines {
		if rem <= 0 || rem > 3*time.Second {
			t.Fatalf("attempt %d remaining deadline = %v, want bounded <= ~2s", i, rem)
		}
	}

	// When outer ctx is already expired after attempt 0, BacklogReconcile must not retry.
	expiredCtx, expiredCancel := context.WithCancel(context.Background())
	expiredAttempts := 0
	_, err = c.BacklogReconcile(
		expiredCtx, k, NewSession(true, false, false, 12), "conv-timeout-1",
		6, 6, 0, true, false, false, policy,
		func(_ context.Context, _ map[string]any, _ *Page) error {
			expiredAttempts++
			expiredCancel()
			return context.DeadlineExceeded
		},
	)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", err)
	}
	if expiredAttempts != 1 {
		t.Fatalf("expired outer ctx retried %d times, want 1 attempt only", expiredAttempts)
	}
}

func TestRunBacklogAdvancesAcrossEmptyFilteredPagesAndStopsOnNonAdvancingCursor(t *testing.T) {
	t.Run("empty_advancing_page_continues_catchup", func(t *testing.T) {
		var c Cache
		k := NewKey("node-alpha", "conv-empty-advance")
		sess := NewSession(true, false, false, 15)

		var requestedAfter []int
		type deliveredFrame struct {
			items     int
			moreAfter bool
			batchMore bool
		}
		var delivered []deliveredFrame

		c.RunBacklog(
			context.Background(), k, sess, "conv-empty-advance",
			10, true, false, false, 70, BacklogRetryPolicy{},
			NewBacklogCallbacks(
				func(_ context.Context, params map[string]any, out *Page) error {
					after := params["after_seq"].(int)
					requestedAfter = append(requestedAfter, after)
					switch after {
					case 10:
						// Filtered/hidden transcript span: 0 visible items, but to_seq advanced to 50 with more_after=true.
						*out = reconcileAfterPage("hist-empty", 10, 50, true)
					case 50:
						*out = reconcileAfterPage("hist-empty", 50, 70, false,
							assistantItem(60, "after filtered span"),
							assistantItem(70, "latest reply"),
						)
					default:
						return errors.New("unexpected after_seq")
					}
					return nil
				},
				func(p Page, moreAfter, batchMore bool) bool {
					delivered = append(delivered, deliveredFrame{
						items: len(p.Items()), moreAfter: moreAfter, batchMore: batchMore,
					})
					return true
				},
				func(after int, err error) {
					t.Fatalf("unexpected RunBacklog error at after=%d: %v", after, err)
				},
			),
		)

		if len(requestedAfter) != 2 || requestedAfter[0] != 10 || requestedAfter[1] != 50 {
			t.Fatalf("requested after_seq = %v, want [10 50]", requestedAfter)
		}
		if len(delivered) != 2 {
			t.Fatalf("delivered %d frames, want 2: %+v", len(delivered), delivered)
		}
		if delivered[0] != (deliveredFrame{items: 0, moreAfter: false, batchMore: true}) {
			t.Fatalf("frame 0 = %+v, want {items:0 moreAfter:false batchMore:true}", delivered[0])
		}
		if delivered[1] != (deliveredFrame{items: 2, moreAfter: false, batchMore: false}) {
			t.Fatalf("frame 1 = %+v, want {items:2 moreAfter:false batchMore:false}", delivered[1])
		}
	})

	t.Run("non_advancing_or_regressing_page_stops_and_preserves_more_after", func(t *testing.T) {
		cases := []struct {
			name      string
			page1     Page
			wantItems int
		}{
			{
				name:      "regressing_cursor_on_page_1",
				page1:     reconcileAfterPage("hist-reset", 0, 40, true, assistantItem(40, "truncated")),
				wantItems: 1,
			},
			{
				name:      "stalled_cursor_equal_to_after",
				page1:     reconcileAfterPage("hist-stall", 50, 50, true, assistantItem(50, "same")),
				wantItems: 1,
			},
			{
				name:      "empty_page_without_advancing_to_seq",
				page1:     Page{moreAfter: true, span: NewSpan("hist-empty-no-to", ptr(50), nil, nil)},
				wantItems: 0,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var c Cache
				k := NewKey("node-alpha", "conv-nonadv-"+tc.name)
				sess := NewSession(true, false, false, 20)

				var requestedAfter []int
				var lastMoreAfter, lastBatchMore bool
				var deliveredCount int

				c.RunBacklog(
					context.Background(), k, sess, "conv-nonadv-"+tc.name,
					10, true, false, false, 100, BacklogRetryPolicy{},
					NewBacklogCallbacks(
						func(_ context.Context, params map[string]any, out *Page) error {
							after := params["after_seq"].(int)
							requestedAfter = append(requestedAfter, after)
							if len(requestedAfter) == 1 {
								*out = reconcileAfterPage("hist-1", 10, 50, true, assistantItem(50, "page 0"))
								return nil
							}
							*out = tc.page1
							return nil
						},
						func(p Page, moreAfter, batchMore bool) bool {
							deliveredCount++
							lastMoreAfter = moreAfter
							lastBatchMore = batchMore
							return true
						},
						func(after int, err error) {
							t.Fatalf("unexpected RunBacklog error at after=%d: %v", after, err)
						},
					),
				)

				if len(requestedAfter) != 2 || requestedAfter[0] != 10 || requestedAfter[1] != 50 {
					t.Fatalf("requested after_seq = %v, want [10 50] (must not loop or regress)", requestedAfter)
				}
				if deliveredCount != 2 || !lastMoreAfter || lastBatchMore {
					t.Fatalf("delivered=%d last=(moreAfter:%v batchMore:%v), want 2 with (true, false)", deliveredCount, lastMoreAfter, lastBatchMore)
				}
			})
		}
	})

	t.Run("initial_since_zero_preserves_more_after", func(t *testing.T) {
		p := latestPage("hist-init", false, assistantItem(10, "head"))
		p.moreAfter = true
		next, more, moreAfter, batchMore := BacklogFrameState(0, 0, BacklogMaxPages, p, 10)
		if next != 0 || more || !moreAfter || batchMore {
			t.Fatalf("BacklogFrameState(since=0, moreAfter=true) = (%d,%v,%v,%v), want (0,false,true,false)", next, more, moreAfter, batchMore)
		}
	})
}

func TestRapidRunBacklogCursorProgression(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		since := rapid.IntRange(1, 50).Draw(rt, "since")
		numPages := rapid.IntRange(1, BacklogMaxPages+2).Draw(rt, "numPages")
		type pageSpec struct {
			empty     bool
			itemSeq   int
			hasTo     bool
			toSeq     int
			moreAfter bool
		}
		specs := make([]pageSpec, numPages)
		for i := range numPages {
			specs[i] = pageSpec{
				empty:     rapid.Bool().Draw(rt, "empty"),
				itemSeq:   rapid.IntRange(0, 500).Draw(rt, "itemSeq"),
				hasTo:     rapid.Bool().Draw(rt, "hasTo"),
				toSeq:     rapid.IntRange(0, 500).Draw(rt, "toSeq"),
				moreAfter: rapid.Bool().Draw(rt, "moreAfter"),
			}
		}

		var c Cache
		k := NewKey("node-rapid", "conv-rapid")
		sess := NewSession(false, false, false, 0)

		var cursors []int
		type frame struct {
			pageMoreAfter bool
			moreAfter     bool
			batchMore     bool
		}
		var frames []frame

		c.RunBacklog(
			context.Background(), k, sess, "conv-rapid",
			since, true, false, false, 0, BacklogRetryPolicy{},
			NewBacklogCallbacks(
				func(_ context.Context, params map[string]any, out *Page) error {
					idx := len(cursors)
					cursors = append(cursors, params["after_seq"].(int))
					sp := specs[min(idx, len(specs)-1)]
					var items []proto.Item
					if !sp.empty {
						items = []proto.Item{assistantItem(sp.itemSeq, "x")}
					}
					var to *int
					if sp.hasTo {
						v := sp.toSeq
						to = &v
					}
					*out = Page{
						items:     items,
						moreAfter: sp.moreAfter,
						span:      NewSpan("hist-r", ptr(params["after_seq"].(int)), to, nil),
					}
					return nil
				},
				func(p Page, moreAfter, batchMore bool) bool {
					frames = append(frames, frame{
						pageMoreAfter: p.MoreAfter(),
						moreAfter:     moreAfter,
						batchMore:     batchMore,
					})
					return true
				},
				func(after int, err error) {
					rt.Fatalf("unexpected error at after=%d: %v", after, err)
				},
			),
		)

		if len(cursors) < 1 || len(cursors) > BacklogMaxPages {
			rt.Fatalf("fetched %d pages, want in [1, %d]", len(cursors), BacklogMaxPages)
		}
		if len(frames) != len(cursors) {
			rt.Fatalf("delivered %d frames != fetched %d pages", len(frames), len(cursors))
		}
		if cursors[0] != since {
			rt.Fatalf("first cursor = %d, want %d", cursors[0], since)
		}
		for i := 1; i < len(cursors); i++ {
			if cursors[i] <= cursors[i-1] {
				rt.Fatalf("cursors not strictly increasing: %v", cursors)
			}
		}
		for i, f := range frames {
			isLast := i == len(frames)-1
			if !isLast {
				if !f.batchMore || f.moreAfter {
					rt.Fatalf("intermediate frame %d has batchMore=%v moreAfter=%v, want true/false", i, f.batchMore, f.moreAfter)
				}
			} else {
				if f.batchMore {
					rt.Fatalf("final frame %d has batchMore=true, want false", i)
				}
				if f.pageMoreAfter && !f.moreAfter {
					rt.Fatalf("final frame %d dropped page.MoreAfter()=true", i)
				}
			}
		}
	})
}
