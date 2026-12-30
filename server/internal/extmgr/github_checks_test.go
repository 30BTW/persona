//go:build !persona_without_github && !persona_core_only

package extmgr

import (
	"context"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/conformance/githubtest"
	"github.com/nwverse/persona/server/internal/connector/proc"
	"github.com/nwverse/persona/server/internal/githubwire"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestGitHubChecksUsesOnlyTheWatchedHost(t *testing.T) {
	for _, tc := range []struct {
		host    string
		allowed bool
	}{
		{"", true}, {"GITHUB.COM", true}, {"github.example.com", false},
	} {
		c := proc.New(proc.Config{ID: "github", Manifest: connector.Manifest{Capabilities: []connector.Capability{connector.CapStatus}, Hosts: []string{githubAuthHost(tc.host)}}})
		if got := githubChecksPublicHost(c); got != tc.allowed {
			t.Errorf("host %q allowed %v, want %v", tc.host, got, tc.allowed)
		}
	}
}

func TestGitHubChecksDoesNotQueryOtherHost(t *testing.T) {
	var otherCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Local service discovery probes the server root without credentials.
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.Header.Get("Authorization") == "" {
			http.NotFound(w, r)
			return
		}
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
	c := githubtest.Open(t, server.URL)
	h := newTestManager(t)
	h.cfg.GitHub = &githubwire.Config{Auth: githubwire.AuthConfig{Host: "github.example.com"}}
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(c); err != nil {
		t.Fatal(err)
	}
	_, _, available, err := h.PRChecks(ctx, "example/repo", 12)
	if err != nil || available || otherCalls.Load() != 0 {
		t.Fatalf("available %v, error %v, wrong-host calls %d", available, err, otherCalls.Load())
	}
}

// The standard program must go through snapshot v1, including the host's validation and stable check identity.
// The same test runs against the built-in program and a real compiled marketplace extension binary.
func TestPRChecksVersionedReaderParity(t *testing.T) {
	for _, mode := range []struct {
		name string
		open func(*testing.T, http.Handler) *proc.Conn
	}{
		{"builtin", githubtest.OpenHandler},
		{"marketplace", githubtest.Marketplace},
	} {
		t.Run(mode.name, func(t *testing.T) {
			var limited atomic.Bool
			var count atomic.Int32
			c := mode.open(t, githubtest.ChecksHandler(t, &limited, &count))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			h := newTestManager(t)
			h.connectors = connector.NewRegistry(nil)
			if err := h.connectors.Add(c); err != nil {
				t.Fatal(err)
			}
			want, ok := parseGitHubSnapshot(validSnapshot, "example/repo", 12)
			got, reset, available, err := h.PRChecks(ctx, "example/repo", 12)
			if !ok || err != nil || !available || !reset.IsZero() || count.Load() != 4 || !reflect.DeepEqual(got, want) {
				t.Fatalf("snapshot=%+v want=%+v available=%v reset=%v calls=%d err=%v", got, want, available, reset, count.Load(), err)
			}
			limited.Store(true)
			_, reset, available, err = h.PRChecks(ctx, "example/repo", 12)
			if err != nil || !available || count.Load() != 5 ||
				reset.Before(time.Now().Add(2*time.Minute)) || reset.After(time.Now().Add(4*time.Minute)) {
				t.Fatalf("rate limit: available=%v reset=%v calls=%d err=%v", available, reset, count.Load(), err)
			}
			// With the connector's cached status rate-limited, PRChecks still asks the tool for its window.
			githubtest.WaitRateLimited(t, c)
			_, reset, available, err = h.PRChecks(ctx, "example/repo", 12)
			if err != nil || !available || count.Load() != 5 ||
				reset.Before(time.Now().Add(2*time.Minute)) || reset.After(time.Now().Add(4*time.Minute)) {
				t.Fatalf("rate-limited status: available=%v reset=%v calls=%d err=%v", available, reset, count.Load(), err)
			}
		})
	}
}

// An older marketplace package reports the rate-limited status but its error has no retry_after: the plugin is
// still called, and the server keeps the original one-hour wait.
func TestPRChecksRateLimitedWithoutRetryAfterKeepsHour(t *testing.T) {
	c := &githubtest.LegacyRateLimitedConnector{}
	h := newTestManager(t)
	h.connectors = connector.NewRegistry(nil)
	if err := h.connectors.Add(c); err != nil {
		t.Fatal(err)
	}
	_, reset, available, err := h.PRChecks(t.Context(), "example/repo", 12)
	if err != nil || !available || c.Calls.Load() != 1 ||
		reset.Before(time.Now().Add(59*time.Minute)) || reset.After(time.Now().Add(61*time.Minute)) {
		t.Fatalf("available=%v reset=%v calls=%d err=%v", available, reset, c.Calls.Load(), err)
	}
}
