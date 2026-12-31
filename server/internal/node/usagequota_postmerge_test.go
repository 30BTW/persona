package node

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// A fresh data directory has no usage/ parent yet. The quota owner's atomic
// writer must create it with the historical 0700 mode before the first write.

// The first cold launcher discovery populates the discovered scripts while
// n.launchers runs. The quota binding must read that map after discovery, not
// the empty map snapshotted before it.
func TestUsageAgyLaunchersReturnsScriptsFromColdDiscovery(t *testing.T) {
	saveAndRestoreNodeLauncherState(t)
	emptyLauncherCache(t)
	lastPathScan.Lock()
	lastPathScan.got = nil
	lastPathScan.running = false
	lastPathScan.Unlock()

	bin := t.TempDir()
	fakeexe.Write(t, filepath.Join(bin, "agy-research"), `#!/bin/sh
exec agy --remote-agent --project research-1 "$@"
`)

	// The framed helper segment is empty; the PATH segment carries the bin dir
	// so the shell discovery scans the wrapper and fills the discovered scripts.
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		fields := []string{"", "", "", "", "", "", "", "", "", bin}
		return []byte(launcherBegin + "\n" + strings.Join(fields, "\x1d") + launcherEnd), nil
	}

	n := &Node{home: t.TempDir()}
	list, scripts := n.usageAgyLaunchers(t.Context())
	if len(list) == 0 {
		t.Fatal("cold discovery returned no launchers")
	}
	got, ok := scripts["agy-research"]
	if !ok || got != filepath.Join(bin, "agy-research") {
		t.Fatalf("scripts = %+v, want agy-research -> %s", scripts, filepath.Join(bin, "agy-research"))
	}
}

// RuntimeHost still forwards usage.windows events to the quota owner with the
// connection's locked report snapshot.
func TestRuntimeHostUsageWindowsWiring(t *testing.T) {
	n, _ := testNode(t)
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.ready = true
	h.hello.Runtime = "agy"
	saidHello(h)
	host := &RuntimeHost{reg: n.runtimes}
	host.hub.Bind(n)

	body, err := json.Marshal(proto.UsageAccount{
		Provider: "agy", Name: "Antigravity", SampledAt: time.Now().UTC().Truncate(time.Second),
		Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 40}},
	})
	if err != nil {
		t.Fatal(err)
	}
	host.event(h, "usage.windows", body)
	snap := n.quotaWindows().Snapshot()
	if !snap.Enabled || len(snap.Accounts) != 1 || snap.Accounts[0].Windows[0].UsedPercent != 40 {
		t.Fatalf("usage.windows event did not reach quota owner: %+v", snap)
	}
}
