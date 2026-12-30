//go:build !node_shard || node_host

package node

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
)

// Pure Subscriptions / Watch urgency and NextChange white-box tests moved to
// agentexec/termhost/herdr/classic/hostherdr_watch_test.go and
// agentexec/termhost/herdr/signals_test.go. This file keeps Node-bound
// resubscribe, hostDue, backoff and refresh tests.

func TestPanesChangedResubscribes(t *testing.T) {
	n := &Node{panes: panes.SeededForTest(nil, map[string]host.Agent{"s1": {PaneID: "w1:p1"}}, nil), events: newHerdrEvents()}
	cancelled := 0
	n.events.SetSubscription("w1:p1", func() { cancelled++ })
	n.panesChanged()
	if cancelled != 0 {
		t.Fatal("same panes must keep the subscription")
	}
	seedLiveAgent(n, "s2", host.Agent{PaneID: "w2:p1"})
	n.panesChanged()
	if cancelled != 1 || !n.events.Resubbed() || n.events.Panes() != "w1:p1 w2:p1" {
		t.Fatalf("cancelled %d resubbed %v panes %q", cancelled, n.events.Resubbed(), n.events.Panes())
	}
}

func TestHostDue(t *testing.T) {
	herdrSig, coreSig := newWatcherSignals(), newWatcherSignals()
	n := &Node{
		panes:   panes.SeededForTest(nil, map[string]host.Agent{"s1": {Agent: "claude", PaneID: "w1:p1"}}, nil),
		hostSig: map[string]*watcherSignals{host.Herdr: herdrSig, host.HerdrCore: coreSig},
	}
	now := time.Now()
	// Without a live stream an inventory host is polled every tick.
	if !n.hostDue(host.Herdr, now, false) {
		t.Fatal("without an event stream herdr is polled every tick")
	}
	herdrSig.SetLive(herdrSig.WatcherID())
	coreSig.SetLive(coreSig.WatcherID())
	if n.hostDue(host.Herdr, now, false) {
		t.Fatal("with events, a fresh snapshot is enough")
	}
	if !n.hostDue(host.Herdr, now.Add(-slowSnapshot), false) {
		t.Fatal("the slow snapshot still runs")
	}
	if !n.hostDue(host.HerdrCore, now, true) || n.hostDue(host.Herdr, now, false) {
		t.Fatal("only the kicked host is due")
	}
	// a compatible CLI state lives in the title spinner, which sends no event: its own host stays due, the other one not.
	seedLiveAgent(n, "t1", host.Agent{Agent: traexAgent, PaneID: "herdr-core:t9"})
	if n.hostDue(host.Herdr, now, false) {
		t.Fatal("TRAE CLI in herdr-core must not make herdr poll")
	}
	if !n.hostDue(host.HerdrCore, now, false) {
		t.Fatal("TRAE CLI in herdr-core keeps it polling")
	}
}

func TestHostsWithoutWatchers(t *testing.T) {
	n := &Node{hosts: host.NewRegistry(newTmuxHost())}
	now := time.Now()
	if !n.hostDue(host.Orca, now, false) || n.hostDue(host.Tmux, now, false) {
		t.Fatal("poll inventory hosts only")
	}
	if !n.hostDue(host.Tmux, time.Time{}, false) || !n.hostDue(host.Tmux, now, true) {
		t.Fatal("passive host lost its initial or requested refresh")
	}
}

func TestRefreshHostsWithFailuresReportsOnlyFailingHosts(t *testing.T) {
	n, _, _ := herdrNode(t)
	failErr := fmt.Errorf("herdr socket unavailable")
	hFail := &inventoryHost{bareHost: bareHost{kind: host.Herdr}, snapshotErr: failErr, listErr: failErr}
	hNotRunning := &inventoryHost{bareHost: bareHost{kind: host.HerdrCore}, snapshotErr: host.ErrNotRunning, listErr: host.ErrNotRunning}
	hOK := &inventoryHost{bareHost: bareHost{kind: host.Orca}}
	n.hosts = host.NewRegistry(hFail, hNotRunning, hOK)

	failed, err := n.refreshHostsWithFailures(context.Background())
	if err != nil {
		t.Fatalf("unexpected error when some hosts answered: %v", err)
	}
	if !failed[host.Herdr] {
		t.Fatalf("expected failing host to be marked failed: %v", failed)
	}
	if failed[host.HerdrCore] || failed[host.Orca] {
		t.Fatalf("answered or ErrNotRunning hosts must not be marked failed: %v", failed)
	}
}
