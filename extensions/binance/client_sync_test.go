package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func testBinanceSigner(t *testing.T) *signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return &signer{apiKey: "SYNTH_BINANCE_KEY_CLIENT_TEST", priv: priv}
}

type racingTraceRoundTripper struct {
	serverTime int64
}

func (rt racingTraceRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	trace := httptrace.ContextClientTrace(req.Context())
	if trace != nil && trace.WroteRequest != nil {
		// Simulate net/http's writeLoop invoking WroteRequest concurrently with
		// response delivery returning to the caller goroutine.
		go trace.WroteRequest(httptrace.WroteRequestInfo{})
	}
	body := `{"serverTime":1798449000000}`
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

// TestSyncTimeWroteRequestRaceFree verifies that concurrent WroteRequest callbacks from
// net/http's writeLoop do not race with syncTime reading wroteAt.
func TestSyncTimeWroteRequestRaceFree(t *testing.T) {
	c := newClient(&http.Client{Transport: racingTraceRoundTripper{serverTime: 1798449000000}}, nil)
	for range 32 {
		c.mu.Lock()
		c.offsetAt = time.Time{}
		c.mu.Unlock()
		if err := c.syncTime(t.Context()); err != nil {
			t.Fatalf("syncTime failed: %v", err)
		}
	}
}

// TestSignedDoesNotMutateCallerQueryAndRedactsRequestError verifies that c.signed clones
// caller url.Values before adding timestamp/recvWindow, and scrubs signed URLs if
// http.NewRequestWithContext fails.
func TestSignedDoesNotMutateCallerQueryAndRedactsRequestError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v3/time":
			_, _ = w.Write([]byte(`{"serverTime":1798449000000}`))
		case "/api/v3/account":
			_, _ = w.Write([]byte(`{"balances":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	s := testBinanceSigner(t)
	c := newClient(srv.Client(), s)
	c.hostURL = func(string) string { return srv.URL }

	callerQuery := url.Values{"omitZeroBalances": {"true"}}
	var out map[string]any
	if err := c.signed(t.Context(), hostSpot, "GET", "/api/v3/account", callerQuery, &out); err != nil {
		t.Fatalf("signed failed: %v", err)
	}
	if callerQuery.Has("timestamp") || callerQuery.Has("recvWindow") || callerQuery.Has("signature") {
		t.Fatalf("signed mutated caller url.Values: %v", callerQuery)
	}

	// Concurrent signed calls sharing one caller url.Values map must not race or panic.
	shared := url.Values{"omitZeroBalances": {"true"}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var res map[string]any
			if err := c.signed(t.Context(), hostSpot, "GET", "/api/v3/account", shared, &res); err != nil {
				t.Errorf("concurrent signed failed: %v", err)
			}
		}()
	}
	wg.Wait()

	// Invalid hostURL triggers http.NewRequestWithContext error on a signed URL:
	// the returned error must not expose signature=... or timestamp=....
	bad := newClient(srv.Client(), s)
	bad.mu.Lock()
	bad.offsetAt = time.Now()
	bad.mu.Unlock()
	bad.hostURL = func(string) string { return "http://[::1]:badport" }
	err := bad.signed(t.Context(), hostSpot, "GET", "/api/v3/account", url.Values{"omitZeroBalances": {"true"}}, &out)
	if err == nil {
		t.Fatal("expected error for invalid hostURL")
	}
	if strings.Contains(err.Error(), "signature=") {
		t.Fatalf("NewRequestWithContext error leaked signature query param: %v", err)
	}
}

// TestNoteNeverShortensActiveBanUntilAndCapsRetryAfter verifies that a shorter 429
// Retry-After never shortens an active longer 418 ban, and that a huge Retry-After
// does not overflow int64 to a negative duration.
func TestNoteNeverShortensActiveBanUntilAndCapsRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	c := newClient(http.DefaultClient, nil)
	c.now = func() time.Time { return now }

	// First receive a 418 IP ban with Retry-After: 600s.
	c.note(hostSpot, &http.Response{
		StatusCode: http.StatusTeapot,
		Header:     http.Header{"Retry-After": []string{"600"}},
	})
	wantLong := now.Add(600 * time.Second)
	c.mu.Lock()
	got1 := c.banUntil
	c.mu.Unlock()
	if !got1.Equal(wantLong) {
		t.Fatalf("after 418: banUntil=%v, want %v", got1, wantLong)
	}

	// A concurrent 429 with Retry-After: 60s finishing later must NOT shorten banUntil.
	c.note(hostSpot, &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"60"}},
	})
	c.mu.Lock()
	got2 := c.banUntil
	c.mu.Unlock()
	if got2.Before(wantLong) {
		t.Fatalf("shorter 429 shortened active 418 banUntil from %v to %v", wantLong, got2)
	}

	// A huge Retry-After must not overflow int64 to a negative duration (falling back to 1m).
	c2 := newClient(http.DefaultClient, nil)
	c2.now = func() time.Time { return now }
	c2.note(hostSpot, &http.Response{
		StatusCode: http.StatusTeapot,
		Header:     http.Header{"Retry-After": []string{"99999999999"}},
	})
	c2.mu.Lock()
	gotHuge := c2.banUntil
	c2.mu.Unlock()
	if gotHuge.Sub(now) <= time.Minute {
		t.Fatalf("huge Retry-After overflowed and collapsed to %v", gotHuge.Sub(now))
	}
}

// TestBanUntilMonotonicAndQueryCloneRapidProperties checks monotonic banUntil extension
// and caller query immutability across arbitrary generated sequences.
func TestBanUntilMonotonicAndQueryCloneRapidProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		c := newClient(http.DefaultClient, nil)
		c.now = func() time.Time { return now }

		var maxBan time.Time
		steps := rapid.IntRange(1, 20).Draw(rt, "steps")
		for range steps {
			advanceSec := rapid.IntRange(0, 30).Draw(rt, "advanceSec")
			now = now.Add(time.Duration(advanceSec) * time.Second)
			status := rapid.SampledFrom([]int{http.StatusOK, http.StatusTooManyRequests, http.StatusTeapot}).Draw(rt, "status")
			hdr := http.Header{}
			if rapid.Bool().Draw(rt, "hasRetryAfter") {
				raw := rapid.SampledFrom([]string{"0", "30", "60", "120", "600", " 180 ", "99999999999", "invalid", "-5"}).Draw(rt, "retryAfter")
				hdr.Set("Retry-After", raw)
			}
			c.note(hostSpot, &http.Response{StatusCode: status, Header: hdr})
			c.mu.Lock()
			got := c.banUntil
			c.mu.Unlock()
			if got.Before(maxBan) {
				rt.Fatalf("banUntil regressed from %v to %v (status=%d hdr=%q)", maxBan, got, status, hdr.Get("Retry-After"))
			}
			if got.After(maxBan) {
				maxBan = got
			}
			if status == http.StatusTooManyRequests || status == http.StatusTeapot {
				if got.Before(now.Add(time.Minute)) {
					rt.Fatalf("rate-limit banUntil %v is less than minimum 1m from %v", got, now)
				}
			}
		}
	})
}
