package voice

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestAvatarPosterCoalesceProperty(t *testing.T) {
	// Precompute small distinct valid PNG bodies for shades 0..15.
	images := make([][]byte, 16)
	for i := range images {
		images[i] = pngOf(t, 16, 16, uint8(i*15))
	}

	rapid.Check(t, func(rt *rapid.T) {
		nSteps := rapid.IntRange(1, 8).Draw(rt, "nSteps")
		type step struct {
			bumpLook   bool
			burstCalls int // refreshes fired while current fetch is in flight
		}
		steps := make([]step, nSteps)
		for i := range nSteps {
			steps[i] = step{
				bumpLook:   rapid.Bool().Draw(rt, fmt.Sprintf("bump_%d", i)),
				burstCalls: rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("burst_%d", i)),
			}
		}

		var (
			mu          sync.Mutex
			ver         = 1
			inFlight    atomic.Int32
			maxInFlight atomic.Int32
			fetches     atomic.Int32
		)
		entered := make(chan struct{}, 32)
		release := make(chan struct{}, 32)

		client := &http.Client{
			Transport: posterRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				cur := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					prev := maxInFlight.Load()
					if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
						break
					}
				}
				fetches.Add(1)
				mu.Lock()
				v := ver
				mu.Unlock()
				entered <- struct{}{}
				select {
				case <-release:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				etag := fmt.Sprintf(`"look-%d"`, v)
				if r.Header.Get("If-None-Match") == etag {
					return &http.Response{StatusCode: http.StatusNotModified, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil))}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"image/png"}, "Etag": {etag}},
					Body:       io.NopCloser(bytes.NewReader(images[v%len(images)])),
				}, nil
			}),
		}

		p := &avatarPosters{
			url:    "http://avatar.invalid/poster",
			client: client,
			logf:   func(string, ...any) {},
			base:   context.Background,
		}

		// Kick off initial fetch and step through controlled in-flight invalidation bursts.
		p.refresh()
		for _, st := range steps {
			select {
			case <-entered:
			case <-time.After(2 * time.Second):
				rt.Fatal("timed out waiting for poster fetch to start")
			}
			if st.bumpLook {
				mu.Lock()
				ver++
				mu.Unlock()
			}
			for range st.burstCalls {
				p.refresh()
			}
			release <- struct{}{}
		}

		// Drain any remaining coalesced follow-up fetch triggered by the last step.
		deadline := time.Now().Add(2 * time.Second)
		for {
			select {
			case <-entered:
				release <- struct{}{}
			case <-time.After(time.Millisecond):
				p.mu.Lock()
				idle := !p.asking
				p.mu.Unlock()
				if idle {
					goto settled
				}
				if time.Now().After(deadline) {
					rt.Fatal("timed out waiting for poster worker to settle")
				}
			}
		}

	settled:
		if got := maxInFlight.Load(); got != 1 {
			rt.Fatalf("max concurrent poster fetches = %d, want 1", got)
		}
		mu.Lock()
		wantETag := fmt.Sprintf(`"look-%d"`, ver)
		mu.Unlock()
		if !p.hasETag(wantETag) {
			cur := p.current()
			gotETag := ""
			if cur != nil {
				gotETag = cur.etag
			}
			rt.Fatalf("stale poster after coalesced refreshes: got ETag %q, want %q (fetches=%d)", gotETag, wantETag, fetches.Load())
		}
	})
}
