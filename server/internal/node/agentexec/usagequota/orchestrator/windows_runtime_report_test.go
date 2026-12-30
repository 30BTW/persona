package orchestrator

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// The runtime connection report matrix moved with the state machine to the
// quota owner (#50308 post-merge). It covers normalization, reconnect
// replacement, daemon suppression, invalid/malformed samples and the off
// switch at the owner boundary; the root keeps only the RuntimeHost event
// wiring test.
func TestRuntimeReportMatrix(t *testing.T) {
	n := newTestNode(t, t.TempDir(), t.TempDir())
	h := &runtimeConn{hello: testHello{Runtime: "agy"}}
	now := time.Now().UTC().Truncate(time.Second)
	account := func(used float64) proto.UsageAccount {
		return proto.UsageAccount{
			Provider: "agy", Name: "Antigravity", SampledAt: now.Add(-time.Minute),
			Windows: []proto.UsageWindow{
				{Label: "7d", WindowMinutes: 10080, UsedPercent: 75},
				{Label: "5h", WindowMinutes: 300, UsedPercent: used, ResetsAt: timePtr(now.Add(5 * time.Hour))},
			},
		}
	}
	push := func(value any) {
		body, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		n.runtimeUsageWindows(h, body, now)
	}
	push(account(125))
	snapshot := n.usageSnapshot()
	if !snapshot.Enabled || len(snapshot.Accounts) != 1 {
		t.Fatalf("runtime account missing: %+v", snapshot)
	}
	got := snapshot.Accounts[0]
	if got.Provider != "agy" || got.Name != "Antigravity" || got.SourceKey != "runtime:agy" || len(got.Windows) != 2 {
		t.Fatalf("runtime account: %+v", got)
	}
	if got.Windows[0].Label != "5h" || got.Windows[0].UsedPercent != 100 || got.Windows[1].Label != "7d" {
		t.Errorf("normalized windows: %+v", got.Windows)
	}

	// A reconnecting connection replaces the same source, not a second account.
	h2 := &runtimeConn{hello: testHello{Runtime: "agy"}}
	n.runtimeUsageWindows(h2, mustJSON(t, account(40)), now)
	if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Windows[0].UsedPercent != 40 {
		t.Fatalf("reconnect duplicated or did not replace the source: %+v", snapshot)
	}

	// A daemon (remote runtime) report is ignored, as is its empty report.
	daemon := &runtimeConn{hello: testHello{Runtime: "agy"}, daemon: "remote"}
	n.runtimeUsageWindows(daemon, mustJSON(t, account(90)), now)
	if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Windows[0].UsedPercent != 40 {
		t.Fatalf("daemon report replaced the local account: %+v", snapshot)
	}
	n.runtimeUsageWindows(daemon, mustJSON(t, proto.UsageAccount{Provider: "agy", Name: "Antigravity", SampledAt: now, Windows: []proto.UsageWindow{}}), now)
	if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Windows[0].UsedPercent != 40 {
		t.Fatalf("daemon empty report cleared the local account: %+v", snapshot)
	}

	for _, invalid := range []proto.UsageAccount{
		{Provider: "", Name: "Antigravity", SampledAt: now, Windows: account(90).Windows},
		{Provider: "agy", Name: "Antigravity", SampledAt: now.Add(-4 * 24 * time.Hour), Windows: account(90).Windows},
		{Provider: "agy", Name: "Antigravity", SampledAt: now.Add(time.Hour), Windows: account(90).Windows},
		{Provider: "agy", Name: "Antigravity", SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 90}}},
		{Provider: "agy", Name: "Antigravity", SampledAt: now, Windows: nil},
	} {
		push(invalid)
		if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Windows[0].UsedPercent != 40 {
			t.Fatalf("invalid report replaced the good sample: %+v", snapshot)
		}
	}
	n.runtimeUsageWindows(h, []byte(`{"provider":`), now)
	if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 {
		t.Fatalf("malformed JSON cleared the good sample: %+v", snapshot)
	}
	missing, _ := json.Marshal(map[string]any{"provider": "agy", "name": "Antigravity", "sampled_at": now.Format(time.RFC3339)})
	n.runtimeUsageWindows(h, missing, now)
	if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Windows[0].UsedPercent != 40 {
		t.Fatalf("missing windows cleared the good sample: %+v", snapshot)
	}
	for _, window := range []map[string]any{
		{"window_minutes": 300},
		{"window_minutes": 300, "used_percent": nil},
	} {
		malformed, _ := json.Marshal(map[string]any{
			"provider": "agy", "name": "Antigravity", "sampled_at": now.Format(time.RFC3339),
			"windows": []any{window},
		})
		n.runtimeUsageWindows(h, malformed, now)
		if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 1 || snapshot.Accounts[0].Windows[0].UsedPercent != 40 {
			t.Fatalf("missing or null used_percent replaced the good sample: %+v", snapshot)
		}
	}

	push(proto.UsageAccount{Provider: "agy", Name: "Antigravity", SampledAt: now, Windows: []proto.UsageWindow{}})
	if snapshot = n.usageSnapshot(); len(snapshot.Accounts) != 0 {
		t.Fatalf("empty snapshot did not clear the source: %+v", snapshot)
	}

	n.setUsageWindows(false)
	push(account(10))
	if snapshot = n.usageSnapshot(); snapshot.Enabled || len(snapshot.Accounts) != 0 {
		t.Fatalf("disabled collection accepted a runtime report: %+v", snapshot)
	}
}

func timePtr(value time.Time) *time.Time { return &value }

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
