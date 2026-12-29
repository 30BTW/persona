package voice

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type posterRoundTripFunc func(*http.Request) (*http.Response, error)

func (f posterRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAvatarPosterRefreshCoalescesConcurrentInvalidation(t *testing.T) {
	img1 := pngOf(t, 64, 64, 40)
	img2 := pngOf(t, 64, 64, 200)

	var (
		mu          sync.Mutex
		curBody     = img1
		curETag     = `"look-v1"`
		reqCount    atomic.Int32
		inFlight    atomic.Int32
		maxInFlight atomic.Int32
	)
	entered1 := make(chan struct{})
	release1 := make(chan struct{})
	changedCh := make(chan string, 8)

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
			n := reqCount.Add(1)
			mu.Lock()
			body, etag := curBody, curETag
			mu.Unlock()
			if n == 1 {
				close(entered1)
				select {
				case <-release1:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
			}
			if r.Header.Get("If-None-Match") == etag {
				return &http.Response{StatusCode: http.StatusNotModified, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"image/png"}, "Etag": {etag}},
				Body:       io.NopCloser(bytes.NewReader(body)),
			}, nil
		}),
	}

	var p *avatarPosters
	p = &avatarPosters{
		url:    "http://avatar.invalid/poster",
		client: client,
		logf:   func(string, ...any) {},
		base:   context.Background,
		changed: func() {
			changedCh <- p.version()
		},
	}

	// Start first fetch; wait until it has snapshot v1 and is blocked in flight.
	p.refresh()
	select {
	case <-entered1:
	case <-time.After(5 * time.Second):
		t.Fatal("first poster fetch never started")
	}

	// Simulate change_look completing while fetch #1 is still in flight, issuing concurrent refreshes.
	mu.Lock()
	curBody, curETag = img2, `"look-v2"`
	mu.Unlock()
	p.refresh()
	p.refresh()

	// Release fetch #1; ask() must apply v1 and immediately coalesce a single follow-up fetch for v2.
	close(release1)

	waitForWithin(t, 5*time.Second, "poster coalesced to look-v2", func() bool {
		return p.hasETag(`"look-v2"`)
	})
	waitForWithin(t, 5*time.Second, "poster worker finished", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.asking
	})

	if got := maxInFlight.Load(); got != 1 {
		t.Fatalf("max concurrent poster fetches = %d, want 1", got)
	}
	if got := reqCount.Load(); got != 2 {
		t.Fatalf("total poster fetches = %d, want 2 (coalesced)", got)
	}
	// Verify changed() was notified with the v2 version.
	sawV2 := false
	v2 := p.version()
	for len(changedCh) > 0 {
		if <-changedCh == v2 {
			sawV2 = true
		}
	}
	if !sawV2 {
		t.Fatalf("changed callback never observed final v2 version %q", v2)
	}
}

func TestAvatarPosterRefreshCoalesceStopsOnCancelledBase(t *testing.T) {
	img1 := pngOf(t, 32, 32, 80)
	entered1 := make(chan struct{})
	release1 := make(chan struct{})
	var reqCount atomic.Int32

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := &http.Client{
		Transport: posterRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			if reqCount.Add(1) == 1 {
				close(entered1)
				<-release1
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"image/png"}, "Etag": {`"v1"`}},
				Body:       io.NopCloser(bytes.NewReader(img1)),
			}, nil
		}),
	}
	p := &avatarPosters{
		url:    "http://avatar.invalid/poster",
		client: client,
		logf:   func(string, ...any) {},
		base:   func() context.Context { return ctx },
	}

	p.refresh()
	select {
	case <-entered1:
	case <-time.After(5 * time.Second):
		t.Fatal("first poster fetch never started")
	}
	p.refresh() // queues coalesced follow-up
	cancel()    // base context stops before fetch #1 completes
	close(release1)

	waitForWithin(t, 5*time.Second, "poster worker exited on cancelled base", func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return !p.asking
	})
	if got := reqCount.Load(); got != 1 {
		t.Fatalf("poster fetches after cancelled base = %d, want 1", got)
	}
}
