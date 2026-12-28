package program

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	gh "github.com/nwverse/persona/server/extensions/github"
)

func connectorMethods(t *testing.T, c *connector) ext.Handler {
	t.Helper()
	var manifest wire.Manifest
	if err := json.Unmarshal(gh.Manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	return c.methods(manifest).For(id)
}

func invokeMethod(t *testing.T, h ext.Handler, ctx context.Context, method string, params any) (any, error) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	return h(ctx, method, raw)
}

// TestRecallDoRetriesTransientFailuresWithSameRequestID verifies that bundled
// recall.do only caches terminal known-gone outcomes (done / already_recalled)
// and lets explicit retries with the same stable request_id run again after
// unavailable, unknown, or refused outcomes.
func TestRecallDoRetriesTransientFailuresWithSameRequestID(t *testing.T) {
	c, s := newCommentsServer(t)
	h := connectorMethods(t, c)
	ctx := t.Context()

	cases := []struct {
		name      string
		failCode  int
		wantState string
	}{
		{"unavailable_401", http.StatusUnauthorized, wire.ConnectorRecallOutcomeUnavailable},
		{"unknown_500", http.StatusInternalServerError, wire.ConnectorRecallOutcomeUnknown},
		{"refused_403", http.StatusForbidden, wire.ConnectorRecallOutcomeRefused},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reqID := "recall-retry-" + strconv.Itoa(i)
			params := wire.ConnectorRecallDoParams{
				Contribution: id,
				RequestID:    reqID,
				Action:       "github_comment",
				MessageRef:   commentID,
				Target:       map[string]json.RawMessage{"ref": json.RawMessage(`"example-org/example-repo#12"`)},
			}

			// First attempt fails with a non-terminal recall outcome.
			s.mu.Lock()
			s.answer = answering(tc.failCode, "failure")
			s.mu.Unlock()
			c.acct.Replace(oldToken)
			c.acct.Adopt(c.acct.Generation(), "example-user", "github.com")

			before := len(s.requests())
			outAny, err := invokeMethod(t, h, ctx, "recall.do", params)
			if err != nil {
				t.Fatalf("first recall.do error: %v", err)
			}
			out := outAny.(wire.ConnectorRecallDoResult)
			if out.Status != tc.wantState {
				t.Fatalf("first recall.do status = %q, want %q", out.Status, tc.wantState)
			}

			// Recover credentials and server, then explicitly retry with the same request_id.
			c.acct.Replace(oldToken)
			c.acct.Adopt(c.acct.Generation(), "example-user", "github.com")
			s.mu.Lock()
			s.answer = answering(http.StatusNoContent, "")
			s.mu.Unlock()

			outAny, err = invokeMethod(t, h, ctx, "recall.do", params)
			if err != nil {
				t.Fatalf("retry recall.do error: %v", err)
			}
			out = outAny.(wire.ConnectorRecallDoResult)
			if out.Status != wire.ConnectorRecallOutcomeDone {
				t.Fatalf("retry recall.do status = %q, want %q (stale failure was cached)", out.Status, wire.ConnectorRecallOutcomeDone)
			}
			afterRetry := len(s.requests())
			if afterRetry <= before+1 {
				t.Fatalf("retry did not hit GitHub: requests before=%d after=%d", before, afterRetry)
			}

			// Subsequent replay of the now-succeeded request_id must be deduplicated.
			outAny, err = invokeMethod(t, h, ctx, "recall.do", params)
			if err != nil {
				t.Fatalf("replay recall.do error: %v", err)
			}
			if got := outAny.(wire.ConnectorRecallDoResult).Status; got != wire.ConnectorRecallOutcomeDone {
				t.Fatalf("replay status = %q, want done", got)
			}
			if len(s.requests()) != afterRetry {
				t.Fatalf("succeeded recall was not deduplicated: requests %d -> %d", afterRetry, len(s.requests()))
			}
		})
	}
}

// TestActionsDoAndRecallDoRejectMismatchedRequestIDAndBlankID verifies that
// whitespace-only request_ids are rejected and reusing a request_id with a
// different action or arguments fails with a conflict error instead of silently
// replaying the prior write's result, while canonical-equivalent JSON replays.
func TestActionsDoAndRecallDoRejectMismatchedRequestIDAndBlankID(t *testing.T) {
	t.Run("actions_do", func(t *testing.T) {
		c, posted := fakeWrites(t)
		h := connectorMethods(t, c)
		ctx := t.Context()

		if _, err := invokeMethod(t, h, ctx, "actions.do", wire.ConnectorDoParams{
			Contribution: id,
			RequestID:    "   \t\n ",
			Name:         "github_comment",
			Args:         json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"first"}`),
		}); err == nil {
			t.Fatal("actions.do accepted whitespace-only request_id")
		}

		first := wire.ConnectorDoParams{
			Contribution: id,
			RequestID:    "act-1",
			Name:         "github_comment",
			Args:         json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"first"}`),
		}
		res1, err := invokeMethod(t, h, ctx, "actions.do", first)
		if err != nil {
			t.Fatalf("first actions.do: %v", err)
		}

		// Same semantics with reordered JSON keys must replay without re-posting.
		reordered := first
		reordered.Args = json.RawMessage(`{"body":"first","number":12,"repo":"example-org/example-repo"}`)
		res2, err := invokeMethod(t, h, ctx, "actions.do", reordered)
		if err != nil {
			t.Fatalf("canonical replay error: %v", err)
		}
		got1, got2 := res1.(wire.ConnectorCallResult), res2.(wire.ConnectorCallResult)
		if got2.Text != got1.Text || got2.MessageRef != got1.MessageRef {
			t.Fatalf("canonical replay: got %+v, want %+v", got2, got1)
		}

		// Reusing the same request_id with different body or action must return conflict.
		for _, mismatch := range []wire.ConnectorDoParams{
			{
				Contribution: id,
				RequestID:    "act-1",
				Name:         "github_comment",
				Args:         json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"DIFFERENT"}`),
			},
			{
				Contribution: id,
				RequestID:    "act-1",
				Name:         "github_review",
				Args:         json.RawMessage(`{"repo":"example-org/example-repo","number":12,"event":"APPROVE"}`),
			},
		} {
			_, err := invokeMethod(t, h, ctx, "actions.do", mismatch)
			var extErr *ext.Error
			if !errors.As(err, &extErr) || extErr.Code != "conflict" {
				t.Fatalf("mismatched reuse (%s): err=%v, want *ext.Error with code=conflict", mismatch.Name, err)
			}
		}
		if len(*posted) != 1 {
			t.Fatalf("expected exactly 1 upstream POST, got %d: %v", len(*posted), *posted)
		}
	})

	t.Run("recall_do", func(t *testing.T) {
		c, s := newCommentsServer(t)
		h := connectorMethods(t, c)
		ctx := t.Context()

		if _, err := invokeMethod(t, h, ctx, "recall.do", wire.ConnectorRecallDoParams{
			Contribution: id,
			RequestID:    "   ",
			Action:       "github_comment",
			MessageRef:   commentID,
			Target:       map[string]json.RawMessage{"ref": json.RawMessage(`"example-org/example-repo#12"`)},
		}); err == nil {
			t.Fatal("recall.do accepted whitespace-only request_id")
		}

		first := wire.ConnectorRecallDoParams{
			Contribution: id,
			RequestID:    "rec-1",
			Action:       "github_comment",
			MessageRef:   commentID,
			Target:       map[string]json.RawMessage{"ref": json.RawMessage(`"example-org/example-repo#12"`)},
		}
		if _, err := invokeMethod(t, h, ctx, "recall.do", first); err != nil {
			t.Fatalf("first recall.do: %v", err)
		}

		// Different message_ref under the same request_id must fail with conflict.
		mismatch := first
		mismatch.MessageRef = "9999999999"
		_, err := invokeMethod(t, h, ctx, "recall.do", mismatch)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != "conflict" {
			t.Fatalf("mismatched recall reuse: err=%v, want *ext.Error with code=conflict", err)
		}
		if got := len(s.requests()); got != 1 {
			t.Fatalf("expected 1 upstream DELETE, got %d", got)
		}
	})
}

// TestWritesPanicCleansInflightAndRespectsWaiterCancel verifies that a panic in
// an in-flight write releases the request_id cleanly instead of poisoning it
// permanently, and that a duplicate waiter honors its own context cancellation.
func TestWritesPanicCleansInflightAndRespectsWaiterCancel(t *testing.T) {
	t.Run("panic_cleanup", func(t *testing.T) {
		var w writes[wire.ConnectorCallResult]
		panicked := false
		func() {
			defer func() {
				if recover() != nil {
					panicked = true
				}
			}()
			_, _ = w.do("panic-req", func() (wire.ConnectorCallResult, error) {
				panic("boom")
			})
		}()
		if !panicked {
			t.Fatal("expected run panic to propagate")
		}

		// Subsequent attempt with the same request_id must run cleanly instead of re-panicking.
		var ran atomic.Int32
		res, err := w.do("panic-req", func() (wire.ConnectorCallResult, error) {
			ran.Add(1)
			return wire.ConnectorCallResult{Text: "recovered"}, nil
		})
		if err != nil || res.Text != "recovered" || ran.Load() != 1 {
			t.Fatalf("after panic: res=%+v err=%v ran=%d", res, err, ran.Load())
		}
	})

	t.Run("waiter_context_cancel", func(t *testing.T) {
		c, _ := fakeWrites(t)
		h := connectorMethods(t, c)
		block := make(chan struct{})
		entered := make(chan struct{})
		defer close(block)

		// Replace transport with one that blocks the first POST so a duplicate
		// waiter enters while request_id is in flight.
		orig := c.client.Transport
		c.client.Transport = roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost {
				close(entered)
				<-block
			}
			if orig != nil {
				return orig.RoundTrip(req)
			}
			return http.DefaultTransport.RoundTrip(req)
		})

		p := wire.ConnectorDoParams{
			Contribution: id,
			RequestID:    "inflight-cancel",
			Name:         "github_comment",
			Args:         json.RawMessage(`{"repo":"example-org/example-repo","number":12,"body":"hi"}`),
		}
		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			_, _ = invokeMethod(t, h, context.Background(), "actions.do", p)
		}()
		<-entered

		waitCtx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := invokeMethod(t, h, waitCtx, "actions.do", p)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter got err=%v, want context.Canceled", err)
		}
	})
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestWritesIdempotencyProperty verifies bounded state-machine invariants of
// actions.do and recall.do across randomized sequences of requests, retries,
// payload conflicts, and transient vs terminal recall outcomes.
func TestWritesIdempotencyProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		c, s := newCommentsServer(t)
		h := connectorMethods(t, c)
		ctx := context.Background()

		// Track expected cached terminal recalls: reqID -> messageRef.
		terminal := map[string]string{}
		steps := rapid.IntRange(4, 24).Draw(rt, "steps")
		for step := range steps {
			reqID := "r-" + strconv.Itoa(rapid.IntRange(0, 4).Draw(rt, "id"))
			msgRef := strconv.Itoa(rapid.IntRange(1, 3).Draw(rt, "ref"))
			succeed := rapid.Bool().Draw(rt, "succeed")

			s.mu.Lock()
			if succeed {
				s.answer = answering(http.StatusNoContent, "")
			} else {
				s.answer = answering(http.StatusInternalServerError, "transient")
			}
			s.mu.Unlock()

			params := wire.ConnectorRecallDoParams{
				Contribution: id,
				RequestID:    reqID,
				Action:       "github_comment",
				MessageRef:   msgRef,
				Target:       map[string]json.RawMessage{"ref": json.RawMessage(`"example-org/example-repo#12"`)},
			}
			beforeReqs := len(s.requests())
			outAny, err := invokeMethod(t, h, ctx, "recall.do", params)
			afterReqs := len(s.requests())

			if prevRef, ok := terminal[reqID]; ok {
				if prevRef != msgRef {
					var extErr *ext.Error
					if !errors.As(err, &extErr) || extErr.Code != "conflict" {
						rt.Fatalf("step %d: mismatched reuse of terminal %q (%s vs %s) got err=%v, want conflict", step, reqID, prevRef, msgRef, err)
					}
					if afterReqs != beforeReqs {
						rt.Fatalf("step %d: conflicting reuse hit GitHub", step)
					}
				} else {
					if err != nil {
						rt.Fatalf("step %d: replay of terminal %q failed: %v", step, reqID, err)
					}
					if outAny.(wire.ConnectorRecallDoResult).Status != wire.ConnectorRecallOutcomeDone {
						rt.Fatalf("step %d: replay status=%q, want done", step, outAny.(wire.ConnectorRecallDoResult).Status)
					}
					if afterReqs != beforeReqs {
						rt.Fatalf("step %d: terminal replay re-executed upstream request", step)
					}
				}
				continue
			}

			if err != nil {
				rt.Fatalf("step %d: unexpected rpc error: %v", step, err)
			}
			out := outAny.(wire.ConnectorRecallDoResult)
			if succeed {
				if out.Status != wire.ConnectorRecallOutcomeDone {
					rt.Fatalf("step %d: expected done, got %+v", step, out)
				}
				terminal[reqID] = msgRef
			} else {
				if out.Status != wire.ConnectorRecallOutcomeUnknown {
					rt.Fatalf("step %d: expected unknown, got %+v", step, out)
				}
				if afterReqs <= beforeReqs {
					rt.Fatalf("step %d: non-terminal recall was cached instead of executing", step)
				}
			}
		}
	})
}
