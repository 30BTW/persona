package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodexListKeepsCompletedRolloutsDuringOlderRefresh(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		n.hosts = host.NewRegistry(&fakeTakeoverLauncherHost{kind: host.Herdr})
		n.takeovers.lockHeld = func(codexSource) bool { return false }
		home := canonicalCodexHome(n.codexHome(), n.home)
		const (
			known   = "bef00000-0000-4000-8000-000000000001"
			other   = "bef00000-0000-4000-8000-000000000002"
			resumed = "bef00000-0000-4000-8000-000000000003"
			moved   = "bef00000-0000-4000-8000-000000000005"
			aged    = "bef00000-0000-4000-8000-000000000007"
			title   = "Named history"
		)
		now := time.Now()
		path := writeCodexTestRollout(t, home, known, n.home, "codex-tui", "cli", now)
		otherPath := writeCodexTestRollout(t, home, other, n.home, "codex-tui", "cli", now.Add(-time.Second))
		agedPath := writeCodexTestRollout(t, home, aged, n.home, "codex-tui", "cli", now.AddDate(0, 0, -31))
		n.registerCanonicalCodex(home, aged, agedPath)
		if err := os.WriteFile(filepath.Join(home, "session_index.jsonl"),
			[]byte(`{"id":"`+known+`","thread_name":"`+title+`"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		list := func() []proto.Session { return n.sessionList(context.Background(), false) }
		baseline := list()
		row := requireCodexSession(t, baseline, known)
		if row.Status != proto.StatusOffline || row.SourceKind != "codex_history" || row.Title != title ||
			!row.Capabilities.Read || !row.Capabilities.Terminal {
			t.Fatalf("baseline is not resumable history with its indexed title: %+v (%+v)", row, row.Capabilities)
		}
		requireCodexSession(t, baseline, other)
		if row := requireCodexSession(t, baseline, aged); !row.Capabilities.Terminal {
			t.Fatal("history outside the rollout window should use its on-demand metadata")
		}
		encode := func(rows []proto.Session) []byte {
			t.Helper()
			data, err := json.Marshal(rows)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		want := encode(baseline)

		// A thread resumed in a previously unlisted older day needs the full relist to appear.
		resumedPath := writeCodexTestRollout(t, home, resumed, n.home, "codex-tui", "cli", now.AddDate(0, 0, -30))
		if err := os.Chtimes(resumedPath, now, now); err != nil {
			t.Fatal(err)
		}
		expireRollouts(home, true)
		index := &n.codices.index
		const grace = 2 * time.Second
		index.mu.Lock()
		index.homes[home].fresh = time.Time{}
		index.refreshGrace = grace
		index.mu.Unlock()
		entered, release := blockCodexGlobsFor(t, n, home, &rolloutRefreshGlob)
		first := encode(list())
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("older-day refresh did not reach the glob hook")
		}
		refresh := rolloutCacheFor(home).refresh.Load()
		synctest.Sleep(750 * time.Millisecond)
		if !n.codexHomeStalled(home) {
			t.Fatal("fixture did not exceed the home index wait")
		}

		// Force one row to use the completed byID rather than its registry path.
		n.cacheCodexSourcePath(other, otherPath, "")
		start := time.Now()
		if during := encode(list()); !bytes.Equal(during, want) {
			t.Fatalf("list changed during the slow older-day refresh\nbefore: %s\nduring: %s", want, during)
		}
		if waited := time.Since(start); waited != 0 {
			t.Fatalf("list waited %v on the older-day refresh", waited)
		}
		if !bytes.Equal(first, want) {
			t.Fatalf("list changed when it started the older-day refresh\nbefore: %s\nfirst: %s", want, first)
		}
		panePass := newCodexListPass()
		panePass.index = index
		if n.liveCodexHomeReady(known, time.Now().Add(codexHomeListWait), panePass) ||
			!panePass.refreshingRollouts(home) || panePass.homeUnavailable(home) {
			t.Fatal("pane lookup did not defer decoration while leaving history available")
		}

		pass := newCodexListPass()
		pass.index = index
		before, byThread, ok := rolloutsWithIndexIn(home, pass)
		if !ok || len(before) != 2 || byThread[known] != path || byThread[other] == "" || byThread[resumed] != "" {
			t.Fatalf("busy rollout index = %v, %v (ok=%v), want the two completed rows", before, byThread, ok)
		}
		beforeCopy, byThreadCopy := slices.Clone(before), maps.Clone(byThread)

		unavailable := newCodexListPass()
		unavailable.index = index
		unavailable.markHomeUnavailable(home, codexHomeFailure{reason: codexHomeError})
		if _, _, ok := rolloutsWithIndexIn(home, unavailable); ok {
			t.Fatal("the refresh snapshot overrode a home already marked unavailable")
		}

		// A miss in that snapshot is inconclusive. It cannot erase a remembered path.
		movedPath := filepath.Join(filepath.Dir(path), "rollout-moved-"+moved+".jsonl")
		n.registerCanonicalCodex(home, moved, movedPath)
		src, _ := n.codexSource(moved)
		n.listedCodexSource(moved, src, pass)
		if after, _ := n.codexSource(moved); after.path != movedPath {
			t.Fatal("an in-progress relist erased a remembered path")
		}

		// The same unfinished scan loses the fallback after the rollout grace.
		synctest.Sleep(grace - time.Since(refresh.started) + time.Millisecond)
		expired := newCodexListPass()
		expired.index = index
		if ok, absent, _ := n.codexListHomeStatus(home, time.Now().Add(codexHomeListWait), expired); ok || absent {
			t.Fatalf("home after rollout grace = (%t, %t), want unavailable", ok, absent)
		}
		stalledRows := list()
		for _, id := range []string{known, other, aged} {
			assertCodexRefreshUnavailable(t, requireCodexSession(t, stalledRows, id))
		}

		unchanged := make(chan bool, 1)
		go func() { unchanged <- slices.Equal(before, beforeCopy) && maps.Equal(byThread, byThreadCopy) }()
		release()
		if row := requireCodexSession(t, list(), resumed); row.Status != proto.StatusOffline || !row.Capabilities.Read {
			t.Fatalf("newly discovered rollout did not become readable: %+v", row)
		}
		// release waits for the bubble to settle, including the buffered comparison send.
		select {
		case same := <-unchanged:
			if !same {
				t.Fatal("the completed slice or index changed during the next refresh")
			}
		default:
			t.Fatal("snapshot comparison did not finish after releasing the refresh")
		}
		if !slices.Equal(before, beforeCopy) || !maps.Equal(byThread, byThreadCopy) {
			t.Fatal("the completed slice or index changed after publication of the next refresh")
		}
	})
}

func TestCodexListRejectsFirstRolloutRefreshWithoutSnapshot(t *testing.T) {
	t.Setenv("CODEX_HOME", "")
	synctest.Test(t, func(t *testing.T) {
		n := boundedTestNode(t)
		home := canonicalCodexHome(n.codexHome(), n.home)
		const id = "bef00000-0000-4000-8000-000000000004"
		path := writeCodexTestRollout(t, home, id, n.home, "codex-tui", "cli", time.Now())
		n.registerCanonicalCodex(home, id, path)
		n.codices.lastRows = map[string]proto.Session{id: {
			SessionID: id, SourceThreadID: id, SourceKind: "codex_history", Status: proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true},
		}}
		// Independently verify the home to exercise the missing rollout snapshot guard.
		index := &n.codices.index
		if !index.available(home, time.Now().Add(codexHomeListWait), func() (time.Duration, bool) { return time.Second, true }) {
			t.Fatal("could not prime index readiness")
		}
		entered, release := blockCodexGlobsFor(t, n, home, &rolloutRefreshGlob)
		done := make(chan struct{})
		go func() {
			defer close(done)
			rollouts(home)
		}()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("first refresh did not reach the glob hook")
		}
		pass := newCodexListPass()
		pass.index = index
		if _, _, ok := rolloutsWithIndexIn(home, pass); ok || !pass.homeUnavailable(home) {
			t.Fatal("the first refresh has no snapshot and should mark the home unavailable")
		}
		assertCodexRefreshUnavailable(t, requireCodexSession(t, n.codexSessions(map[string]bool{}), id))
		if got := n.firstMessageRollouts(home, time.Time{}); len(got) != 0 {
			t.Fatalf("first-message lookup saw an incomplete index: %v", got)
		}
		// The segment reader takes the cache mutex. Release the hook and finish the
		// first scan before starting it so the hook cannot strand a mutex waiter.
		release()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("first refresh did not finish after releasing the glob hook")
		}
		if got := rolloutSegments(home); len(got) != 1 || got[0].path != path {
			t.Fatalf("segment lookup = %v, want %s", got, path)
		}
	})
}

func TestCodexRolloutSnapshotRequiresHealthyHomeIndex(t *testing.T) {
	for _, tc := range []struct {
		name, reason               string
		rows, scan, probe, refresh int
	}{
		{name: "no rollout snapshot", reason: "no_rollout_snapshot"},
		{name: "unverified", reason: "no_home_snapshot", rows: 3},
		{name: "failed", reason: "snapshot_failed", rows: 3},
		{name: "absent", reason: "snapshot_absent", rows: 3},
		{name: "expired", reason: "snapshot_expired", rows: 3},
		{name: "stalled scan", reason: "scan_or_probe_stalled", rows: 3, scan: 100},
		{name: "probe in progress", reason: "probe_running", rows: 3, probe: 20},
		{name: "stalled rollout refresh", reason: "refresh_past_grace", rows: 3, refresh: 15000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				home := t.TempDir()
				now := time.Now()
				var logs bytes.Buffer
				scan := &codexHomeScan{ok: true, fresh: now.Add(time.Second)}
				index := &codexHomeIndex{
					homes: map[string]*codexHomeScan{home: scan},
					logf:  log.New(&logs, "", 0).Printf,
				}
				started := now
				previous := &rolloutSnapshot{rollouts: make([]codexRollout, 3)}
				switch tc.name {
				case "no rollout snapshot":
					previous = nil
				case "unverified":
					delete(index.homes, home)
				case "failed":
					scan.ok, scan.fresh, scan.run = false, time.Time{}, &codexHomeRun{started: now}
				case "absent":
					scan.absent = true
				case "expired":
					scan.fresh = now
				case "stalled scan":
					scan.fresh, scan.run = time.Time{}, &codexHomeRun{started: now.Add(-codexHomeScanWait)}
				case "probe in progress":
					index.probes = map[string]*codexHomeRun{home: {started: now.Add(-20 * time.Millisecond)}}
				case "stalled rollout refresh":
					started = now.Add(-rolloutRefreshGrace)
				}
				pass := newCodexListPass()
				pass.index = index
				c := rolloutCacheFor(home)
				c.mu.Lock()
				defer c.mu.Unlock()
				c.refresh.Store(&rolloutRefresh{started: started, previous: previous})
				defer c.refresh.Store(nil)
				if _, _, ok := rolloutsWithIndexIn(home, pass); ok || !pass.homeUnavailable(home) {
					t.Fatal("an unverified home returned the previous rollout snapshot")
				}
				want := fmt.Sprintf("codex home unavailable home=%q reason=%s snapshot_rows=%d scan_ms=%d probe_ms=%d refresh_ms=%d suppressed=0\n",
					home, tc.reason, tc.rows, tc.scan, tc.probe, tc.refresh)
				if got := logs.String(); got != want {
					t.Fatalf("log = %q, want %q", got, want)
				}
			})
		})
	}
}

func TestCodexListUsesCachedAppReadersDuringRolloutRefresh(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000006"
	src := codexSource{home: home, thread: id}
	app := &codexAppState{}
	codexAppStates.Store(home, codexAppStateCache{state: app})
	codexAppDBs.Lock()
	codexAppDBs.byHome[home] = &codexAppDB{byID: map[string]codexAppThread{id: {ID: id}}}
	codexAppDBs.Unlock()
	codexPagedDBs.Lock()
	codexPagedDBs.byHome[home] = &codexAppDB{byID: map[string]codexAppThread{id: {ID: id, Paginated: true}}}
	codexPagedDBs.Unlock()

	appGlob, numberedGlob := codexAppDBGlob, codexNumberedDBGlob
	noGlob := func(pattern string) ([]string, error) {
		t.Errorf("App reader started a filesystem glob during rollout refresh: %s", pattern)
		return nil, nil
	}
	codexAppDBGlob, codexNumberedDBGlob = noGlob, noGlob
	t.Cleanup(func() {
		codexAppDBGlob, codexNumberedDBGlob = appGlob, numberedGlob
		codexAppStates.Delete(home)
		codexAppDBs.Lock()
		delete(codexAppDBs.byHome, home)
		codexAppDBs.Unlock()
		codexPagedDBs.Lock()
		delete(codexPagedDBs.byHome, home)
		codexPagedDBs.Unlock()
	})
	pass := newCodexListPass()
	pass.refreshingHomes = map[string]bool{home: true}
	if got := pass.appState(home); got != app {
		t.Fatal("missing cached App state")
	}
	if tdb, ok := codexAppThreadOfIn(src, pass); !ok || tdb.ID != id {
		t.Fatal("missing cached App thread")
	}
	if tdb, ok := pass.paginatedThreadOf(src); !ok || !tdb.Paginated {
		t.Fatal("missing cached paginated App thread")
	}
}

func assertCodexRefreshUnavailable(t *testing.T, row proto.Session) {
	t.Helper()
	if row.Status != proto.StatusUnknown || row.Capabilities == nil || *row.Capabilities != (proto.SessionCapabilities{}) {
		t.Fatalf("unavailable row = %+v (%+v), want unknown with no capabilities", row, row.Capabilities)
	}
}
