package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/github/internal/connector"
)

const snapshotArgs = `{"repo":"example/repo","number":12}`

// snapshotFixture serves the PR head and check endpoints, counting snapshot requests. rateLimit answers every
// snapshot request with 403 + Retry-After; quotaLow marks core quota low on successful snapshot responses.
func snapshotFixture(t *testing.T, rateLimit *atomic.Bool, quotaLow bool) (*Connector, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	reset := time.Now().Add(time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"login":"tester"}`))
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/repos/example/repo/") {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		if quotaLow {
			w.Header().Set("X-RateLimit-Limit", "5000")
			w.Header().Set("X-RateLimit-Remaining", "10")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
		}
		if rateLimit.Load() {
			w.Header().Set("Retry-After", "180")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"secondary rate limit"}`))
			return
		}
		switch r.URL.Path {
		case "/repos/example/repo/pulls/12":
			_, _ = w.Write([]byte(`{"head":{"sha":"` + manySHA + `"}}`))
		case "/repos/example/repo/commits/" + manySHA + "/check-runs":
			_, _ = w.Write([]byte(`{"total_count":1,"check_runs":[]}`))
		case "/repos/example/repo/commits/" + manySHA + "/status":
			_, _ = w.Write([]byte(`{"total_count":0,"statuses":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.check(context.Background())
	return c, &calls
}

func wantWait(t *testing.T, until time.Time, min, max time.Duration) {
	t.Helper()
	wait := time.Until(until)
	if wait < min || wait > max {
		t.Fatalf("retry wait %s, want between %s and %s (until=%v)", wait, min, max, until)
	}
}

// A 403 with Retry-After records the pause; the snapshot fails, reports the same window Status shows, and a second
// call is refused locally without another request to GitHub.
func TestSnapshotReportsRetryAfterDuringPause(t *testing.T) {
	var limited atomic.Bool
	limited.Store(true)
	c, calls := snapshotFixture(t, &limited, false)
	ctx := context.Background()
	if _, err := c.Snapshot(ctx, json.RawMessage(snapshotArgs)); err == nil {
		t.Fatal("first snapshot call should fail under rate limit")
	}
	until, message := c.RateLimit()
	wantWait(t, until, 2*time.Minute, 4*time.Minute)
	if st := c.Status(ctx); st.State != connector.StateRateLimited || st.Error != message {
		t.Fatalf("status=%+v, want rate limited with %q", st, message)
	}
	before := calls.Load()
	if _, err := c.Snapshot(ctx, json.RawMessage(snapshotArgs)); err == nil {
		t.Fatal("second snapshot call should be refused while paused")
	}
	if calls.Load() != before {
		t.Fatalf("second call reached GitHub: requests %d -> %d", before, calls.Load())
	}
	until2, _ := c.RateLimit()
	wantWait(t, until2, 2*time.Minute, 4*time.Minute)
	if until2.After(until) {
		t.Fatalf("remaining window grew: %v after %v", until2, until)
	}
}

// Low core quota behaves the same: the successful PR read records the hour reset, and the next snapshot page is
// refused locally without a request.
func TestSnapshotReportsQuotaReset(t *testing.T) {
	var limited atomic.Bool
	c, calls := snapshotFixture(t, &limited, true)
	if _, err := c.Snapshot(context.Background(), json.RawMessage(snapshotArgs)); err == nil {
		t.Fatal("snapshot should stop once the core quota is low")
	}
	until, _ := c.RateLimit()
	wantWait(t, until, 50*time.Minute, 65*time.Minute)
	if calls.Load() != 1 {
		t.Fatalf("only the PR head may be read before the local quota gate, got %d requests", calls.Load())
	}
	if _, err := c.Snapshot(context.Background(), json.RawMessage(snapshotArgs)); err == nil {
		t.Fatal("second snapshot call should be refused while quota is low")
	}
	if calls.Load() != 1 {
		t.Fatalf("second call reached GitHub: requests=%d", calls.Load())
	}
}

// An ordinary failure neither pauses nor reports a retry window.
func TestSnapshotFailureWithoutRateLimitHasNoWindow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"login":"tester"}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"boom"}`))
	}))
	t.Cleanup(srv.Close)
	c := New(Config{Auth: AuthConfig{FromMachine: "mac"}}, "Mac", (&machine{tokens: []string{oldToken}}).fetch)
	c.api = srv.URL
	c.check(context.Background())
	if _, err := c.Snapshot(context.Background(), json.RawMessage(snapshotArgs)); err == nil {
		t.Fatal("expected the server error")
	}
	if until, _ := c.RateLimit(); !until.IsZero() {
		t.Fatalf("ordinary failure set a rate-limit window: %v", until)
	}
	if st := c.Status(context.Background()); st.State != connector.StateOK {
		t.Fatalf("status=%s, want ok", st.State)
	}
}
