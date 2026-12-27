package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

type recordingNodes struct {
	worker *nodeWorker
	params nodeSyncParams
	calls  int
}

func (f *recordingNodes) Call(ctx context.Context, machine, method string, params, out any) error {
	f.calls++
	if p, ok := params.(nodeSyncParams); ok {
		f.params = p
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	sub, ok := strings.CutPrefix(method, "vitals.")
	if !ok {
		return ext.UnknownMethod(method)
	}
	res, err := f.worker.rpc(ctx, sub, raw)
	if err != nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

// TestHubResolvesOneTimezoneForEveryNode proves that with an empty timezone setting the Hub
// derives one concrete zone, sends it to every node, and keeps a row near midnight that the
// node's own different local zone would otherwise date past the Hub's cutoff.
func TestHubResolvesOneTimezoneForEveryNode(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("UTC-08:00", -8*3600)
	defer func() { time.Local = oldLocal }()
	oldTZ, hadTZ := os.LookupEnv("TZ")
	if err := os.Setenv("TZ", ""); err != nil {
		t.Fatalf("set TZ: %v", err)
	}
	defer func() {
		if hadTZ {
			_ = os.Setenv("TZ", oldTZ)
		} else {
			_ = os.Unsetenv("TZ")
		}
	}()

	// 2026-12-27 07:30 UTC == 2026-12-26 23:30 in the Hub's resolved UTC-08:00 zone.
	now := time.Date(2026, 12, 27, 7, 30, 0, 0, time.UTC)
	home := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "node-data")
	// 06:30 UTC == 2026-12-26 22:30 UTC-08:00, but 2026-12-27 in the node's UTC config.
	writeCodexSample(t, home, "2026-12-27T06:30:00Z", "s-zone", "model-a", "high", 100, 0, 500)

	worker := newNodeWorker(home, dataDir, configSpec{Timezone: "UTC"})
	worker.now = func() time.Time { return now }

	nodes := &recordingNodes{worker: worker}
	lister := &fakeLister{machines: []hubMachine{{ID: "m1", Name: "A", Online: true}}}
	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m1"}, Timezone: ""}
	a.nodes = nodes
	a.lister = lister

	if changed := a.syncAll(context.Background(), 10*time.Second); !changed {
		t.Fatalf("expected syncAll to change state")
	}
	if nodes.calls != 1 {
		t.Fatalf("expected one node call, got %d", nodes.calls)
	}
	if nodes.params.Timezone != "UTC-08:00" {
		t.Fatalf("Hub must send one resolved concrete timezone, got %q", nodes.params.Timezone)
	}

	snap := a.mergedSnapshot(context.Background())
	if snap.Zone != "UTC-08:00" {
		t.Fatalf("merged snapshot zone = %q, want UTC-08:00", snap.Zone)
	}
	if snap.Today != "2026-12-26" {
		t.Fatalf("hub today = %q, want 2026-12-26", snap.Today)
	}
	if len(snap.Rows) != 1 {
		t.Fatalf("expected the near-midnight row to survive, got %d rows: %+v", len(snap.Rows), snap.Rows)
	}
	if snap.Rows[0].Date != "2026-12-26" {
		t.Fatalf("row date = %q, want 2026-12-26 (Hub and node must share the resolved zone)", snap.Rows[0].Date)
	}
}
