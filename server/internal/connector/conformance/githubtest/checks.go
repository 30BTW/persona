package githubtest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/proto"
)

// SnapshotHead is the pull request head the fixture serves.
const SnapshotHead = "0123456789abcdef0123456789abcdef01234567"

// SnapshotTool is the hidden versioned CI snapshot tool name.
const SnapshotTool = "github_ci_snapshot_v1"

// ChecksHandler serves the versioned snapshot endpoints for example/repo#12. It counts only requests under the
// repository API; background inbox polls of a real program answer empty lists and are not part of the contract.
// When limited is true every snapshot request answers 403 with Retry-After: 180.
func ChecksHandler(t *testing.T, limited *atomic.Bool, calls *atomic.Int32) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Local service discovery probes the server root without credentials.
		if r.Method == http.MethodGet && r.URL.Path == "/" && r.Header.Get("Authorization") == "" {
			http.NotFound(w, r)
			return
		}
		path := strings.TrimPrefix(r.URL.Path, "/api/v3")
		if path == "/user" {
			_, _ = w.Write([]byte(`{"login":"tester"}`))
			return
		}
		if !strings.HasPrefix(path, "/repos/example/repo/") {
			if strings.Contains(path, "/notifications") {
				_, _ = w.Write([]byte("[]"))
			} else {
				http.NotFound(w, r)
			}
			return
		}
		calls.Add(1)
		if limited.Load() {
			w.Header().Set("Retry-After", "180")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"secondary rate limit"}`))
			return
		}
		switch path {
		case "/repos/example/repo/pulls/12":
			_, _ = w.Write([]byte(`{"head":{"sha":"` + SnapshotHead + `"}}`))
		case "/repos/example/repo/commits/" + SnapshotHead + "/check-runs":
			_, _ = w.Write([]byte(`{"total_count":1,"check_runs":[{"id":1,"name":"lint","status":"completed","conclusion":"failure","app":{"slug":"github-actions"},"output":{"title":"details"}}]}`))
		case "/repos/example/repo/commits/" + SnapshotHead + "/status":
			_, _ = w.Write([]byte(`{"total_count":1,"statuses":[{"context":"preview","state":"pending"}]}`))
		default:
			t.Errorf("unexpected snapshot request %s", path)
			http.NotFound(w, r)
		}
	})
}

// LegacyRateLimitedConnector models an older marketplace GitHub package: its status reports rate limiting but the
// snapshot tool's error carries no retry_after data, so the server keeps the one-hour fallback.
type LegacyRateLimitedConnector struct {
	Err   error
	Calls atomic.Int32
}

func (c *LegacyRateLimitedConnector) ID() string   { return "github" }
func (c *LegacyRateLimitedConnector) Name() string { return "GitHub" }

func (c *LegacyRateLimitedConnector) Manifest() connector.Manifest {
	return connector.Manifest{Hosts: []string{"github.com"}, Capabilities: []connector.Capability{
		connector.CapStatus, connector.CapTools,
	}}
}

func (c *LegacyRateLimitedConnector) Status(context.Context) connector.Status {
	return connector.Status{State: connector.StateRateLimited}
}

func (c *LegacyRateLimitedConnector) Tools() []proto.Tool {
	return []proto.Tool{{Name: SnapshotTool}}
}

func (c *LegacyRateLimitedConnector) Call(context.Context, string, json.RawMessage) (string, error) {
	c.Calls.Add(1)
	if c.Err != nil {
		return "", c.Err
	}
	return "", errors.New("GitHub GET /repos/example/repo/pulls/12: 403 rate limit")
}
