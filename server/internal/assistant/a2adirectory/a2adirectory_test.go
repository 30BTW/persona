package a2adirectory

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestResolveScopeDefaults(t *testing.T) {
	cases := []struct {
		name        string
		callerSpace string
		requested   string
		want        string
		wantErr     bool
	}{
		{"space caller default closes to space", "qa-notes", "", ScopeSpace, false},
		{"space caller explicit space", "qa-notes", "space", ScopeSpace, false},
		{"main caller default keeps all", "", "", ScopeAll, false},
		{"runtime peer default keeps all", "  ", "", ScopeAll, false},
		{"explicit all from space", "qa-notes", "all", ScopeAll, false},
		{"explicit main", "qa-notes", "main", ScopeMain, false},
		{"unknown rejected", "qa-notes", "everything", "", true},
		{"case and space trimmed", "qa-notes", " All ", ScopeAll, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveScope(tc.callerSpace, tc.requested)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("scope = %q, want %q", got, tc.want)
			}
		})
	}
	if !strings.Contains(ErrInvalidScope.Error(), "scope") {
		t.Fatalf("invalid scope error should name the parameter: %v", ErrInvalidScope)
	}
}

func peer(machine, session, space, title string) assistantwire.A2ASessionPeer {
	return assistantwire.A2ASessionPeer{MachineID: machine, SessionID: session, Title: title, Status: "idle", Space: space}
}

func TestFilterScopeOrderLimit(t *testing.T) {
	peers := []assistantwire.A2ASessionPeer{
		peer("mac", "space-b", "qa-notes", "B"),
		peer("mac", "main-1", "", "Main"),
		peer("box", "peer-1", "", "Peer"),
		peer("mac", "space-a", "qa-notes", "A"),
		peer("mac", "other-space", "qa-other", "Other"),
	}
	kept, total, truncated := Filter(peers, "qa-notes", ScopeSpace, 0)
	if total != 2 || truncated || len(kept) != 2 {
		t.Fatalf("space filter = %d total %d trunc %v", len(kept), total, truncated)
	}
	if kept[0].SessionID != "space-a" || kept[1].SessionID != "space-b" {
		t.Fatalf("deterministic order = %s, %s", kept[0].SessionID, kept[1].SessionID)
	}

	mainOnly, total, _ := Filter(peers, "qa-notes", ScopeMain, 0)
	// Deterministic order is machine id first: box/peer-1 before mac/main-1.
	if total != 2 || mainOnly[0].SessionID != "peer-1" || mainOnly[1].SessionID != "main-1" {
		t.Fatalf("main scope = %+v total %d", mainOnly, total)
	}

	all, total, truncated := Filter(peers, "qa-notes", ScopeAll, 3)
	if total != 5 || !truncated || len(all) != 3 {
		t.Fatalf("all limit = len %d total %d trunc %v", len(all), total, truncated)
	}
	// session_limit above the hard cap is clamped, not honored beyond MaxSessionLimit.
	big := make([]assistantwire.A2ASessionPeer, MaxSessionLimit+50)
	for i := range big {
		big[i] = peer("m", "s", "", "t")
	}
	_, _, trunc := Filter(big, "", ScopeAll, 99999)
	if !trunc {
		t.Fatal("the hard session cap must truncate oversized requests")
	}
}

// The large-directory contract: a large directory of long-titled historical sessions, after the
// default scope/limit and byte cap, serializes well under the budget that used to blow the
// tool output (~85,000 characters).
func TestDefaultResponseStaysUnderByteBudget(t *testing.T) {
	peers := make([]assistantwire.A2ASessionPeer, 250)
	for i := range peers {
		peers[i] = assistantwire.A2ASessionPeer{
			MachineID: "machine-" + string(rune('a'+i%4)),
			SessionID: "historical-session-id-" + strings.Repeat("x", 24) + "-" + strconv.Itoa(i),
			Title:     "A very long historical conversation title with lots of context " + strings.Repeat("y", 120),
			Agent:     "claude",
			Status:    "idle",
			Space:     "",
		}
	}
	kept, total, truncated := Filter(peers, "", ScopeAll, DefaultSessionLimit)
	if total != 250 || !truncated || len(kept) != DefaultSessionLimit {
		t.Fatalf("default limit: kept=%d total=%d trunc=%v", len(kept), total, truncated)
	}
	kept, bytes := CapToBytes(kept, MaxPeerJSONBytes)
	if bytes > MaxPeerJSONBytes {
		t.Fatalf("peer array is %d bytes, over budget %d", bytes, MaxPeerJSONBytes)
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > MaxPeerJSONBytes {
		t.Fatalf("marshaled peers %d bytes over budget", len(raw))
	}
	if len(raw) > 20000 {
		t.Fatalf("default session payload still too large: %d bytes", len(raw))
	}
}

func TestCapToBytesKeepsPrefixAndFits(t *testing.T) {
	peers := make([]assistantwire.A2ASessionPeer, 100)
	for i := range peers {
		peers[i] = peer("m", "s-"+strconv.Itoa(i), "", strings.Repeat("t", 200))
	}
	kept, n := CapToBytes(peers, 2000)
	if n > 2000 {
		t.Fatalf("capped encoding %d > 2000", n)
	}
	if len(kept) == 0 || len(kept) == len(peers) {
		t.Fatalf("cap should trim the prefix: kept %d of %d", len(kept), len(peers))
	}
}
