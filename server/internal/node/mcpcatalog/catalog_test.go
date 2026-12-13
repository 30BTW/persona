package mcpcatalog

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestLeaderToolWatchRechecksLatePaneIdentity(t *testing.T) {
	for _, tc := range []struct{ name, previous, current, want string }{
		{"still unknown", "", "", "revision"},
		{"late leader", "", "leader", ""},
		{"same leader", "leader", "leader", "revision"},
		{"pane reused", "leader", "worker", ""},
		{"identity lost", "leader", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"revision": "revision", "session": tc.previous})
			got := Query(raw, tc.current, false, true)
			if got.Revision != tc.want || got.SessionID.String() != tc.current || got.Assistant || !got.Guest {
				t.Fatalf("watch changed caller identity or reused a stale cursor: %v", got)
			}
		})
	}
}

func TestCatalogProbe(t *testing.T) {
	for _, tc := range []struct {
		name, digest, want string
		err                error
	}{
		{"current", "new", "new", nil},
		{"legacy", "", "", nil},
		{"failed", "partial", "", errors.New("disconnected")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			discover := func(ctx context.Context, q assistantwire.MCPToolsQuery) (assistantwire.MCPToolsReply, error) {
				if _, ok := ctx.Deadline(); !ok || !q.CatalogOnly || !q.WithVisibility || !q.Assistant || q.SessionID != "session" || q.ToolSet != "restricted" || !q.Guest || q.CallerCwd != "workspace" {
					t.Fatalf("wrong scope: %+v", q)
				}
				return assistantwire.MCPToolsReply{CatalogDigest: tc.digest}, tc.err
			}
			if got := Probe(t.Context(), discover, "session", "workspace", "restricted", true); got != tc.want {
				t.Fatalf("got %q", got)
			}
		})
	}
}
