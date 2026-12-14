package extmgr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/githubwire"
)

func TestGitHubChecksUsesOnlyTheWatchedHost(t *testing.T) {
	for _, tc := range []struct {
		host    string
		allowed bool
	}{
		{"", true}, {"GITHUB.COM", true}, {"github.example.com", false},
	} {
		c := newTestGitHub(t, githubwire.Config{Auth: githubwire.AuthConfig{Host: tc.host}}, "", nil)
		if got := githubChecksPublicHost(c); got != tc.allowed {
			t.Errorf("host %q allowed %v, want %v", tc.host, got, tc.allowed)
		}
	}
}

func TestGitHubChecksDoesNotQueryOtherHost(t *testing.T) {
	var otherCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"login":"tester"}`))
			return
		}
		otherCalls.Add(1)
		_, _ = w.Write([]byte(`{"head":{"sha":"abc"}}`))
	}))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newTestGitHub(t, githubwire.Config{Auth: githubwire.AuthConfig{Host: "github.example.com", FromMachine: "box"}, APIRoot: server.URL}, "box", func(context.Context, string) (string, error) { return "fake-token", nil })
	go c.Run(ctx)
	waitLong(t, "GitHub connector sign-in", func() bool { return c.Status(ctx).State == connector.StateOK })
	h := newTestManager(t)
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(c); err != nil {
		t.Fatal(err)
	}
	_, _, available, err := h.PRChecks(ctx, "example/repo", 12)
	if err != nil || available || otherCalls.Load() != 0 {
		t.Fatalf("available %v, error %v, wrong-host calls %d", available, err, otherCalls.Load())
	}
}

// Both the in-process and installed connector must go through snapshot v1,
// including the host's validation and stable check identity.
func TestPRChecksVersionedReaderParity(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	var limited atomic.Bool
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			_, _ = w.Write([]byte(`{"login":"tester"}`))
			return
		}
		calls.Add(1)
		if limited.Load() {
			w.Header().Set("Retry-After", "180")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"secondary rate limit"}`))
			return
		}
		switch r.URL.Path {
		case "/repos/example/repo/pulls/12":
			_, _ = w.Write([]byte(`{"head":{"sha":"` + head + `"}}`))
		case "/repos/example/repo/commits/" + head + "/check-runs":
			_, _ = w.Write([]byte(`{"total_count":1,"check_runs":[{"id":1,"name":"lint","status":"completed","conclusion":"failure","app":{"slug":"github-actions"},"output":{"title":"details"}}]}`))
		case "/repos/example/repo/commits/" + head + "/status":
			_, _ = w.Write([]byte(`{"total_count":1,"statuses":[{"context":"preview","state":"pending"}]}`))
		default:
			t.Errorf("unexpected snapshot request %s", r.URL)
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := newTestGitHub(t, githubwire.Config{Auth: githubwire.AuthConfig{FromMachine: "box"}, APIRoot: upstream.URL}, "box",
		func(context.Context, string) (string, error) { return "example-token", nil })
	go c.Run(ctx)
	waitLong(t, "GitHub sign-in", func() bool { return c.Status(ctx).State == connector.StateOK })
	h := newTestManager(t)
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(c); err != nil {
		t.Fatal(err)
	}
	want, ok := parseGitHubSnapshot(validSnapshot, "example/repo", 12)
	got, reset, available, err := h.PRChecks(ctx, "example/repo", 12)
	if !ok || err != nil || !available || !reset.IsZero() || calls.Load() != 4 || !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot=%+v want=%+v available=%v reset=%v calls=%d err=%v", got, want, available, reset, calls.Load(), err)
	}
	limited.Store(true)
	for range 2 {
		_, reset, available, err = h.PRChecks(ctx, "example/repo", 12)
		if err != nil || !available || calls.Load() != 5 || reset.Before(time.Now().Add(2*time.Minute)) || reset.After(time.Now().Add(4*time.Minute)) {
			t.Fatalf("rate limit: available=%v reset=%v calls=%d err=%v", available, reset, calls.Load(), err)
		}
	}
}
