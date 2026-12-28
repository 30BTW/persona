//go:build !node_shard || node_launcher

package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

func stubAgyUsagePolling(t *testing.T) {
	t.Helper()
}

func TestAgyUsagePollsMultipleWrappersAndBacksOff(t *testing.T) {
	cacheAgyUsageLaunchers(t, []proto.Launcher{
		{Name: "agy", Agent: "agy", Source: "path"},
		{Name: "agy-a", Agent: "agy", Source: "path"},
		{Name: "agy-b", Agent: "agy", Source: "zshrc"},
		{Name: "agy-idle", Agent: "agy", Source: "path"},
		{Name: "other", Agent: "claude", Source: "path"},
		{Name: "agy-managed", Agent: "agy", Source: "managed"},
	}, map[string]string{"agy-a": "/example/bin/agy-a", "agy-b": "/example/bin/shadowed"}, time.Now())
	now := time.Now().UTC()
	var mu sync.Mutex
	calls := map[string]int{}
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	n.usageWin.now = func() time.Time { return now }
	n.usageWin.agyProbe = func(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("wrapper probe has no deadline")
		}
		mu.Lock()
		calls[launcher.name]++
		mu.Unlock()
		if launcher.name == "agy-idle" {
			return proto.UsageNodeAccount{}
		}
		if (launcher.name == "agy-a" && launcher.path != "/example/bin/agy-a") || (launcher.name == "agy-b" && launcher.path != "") {
			t.Errorf("wrong script for launcher %+v", launcher)
		}
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{
				Provider: "agy", Name: launcher.name, SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300}, {Label: "7d", WindowMinutes: 10080}},
			},
			AccountKey: usagequota.HashKey("agy:" + launcher.name + "@example.com"),
		}
	}
	n.refreshUsageWindows(t.Context())
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 2 || snap.Accounts[0].AccountKey == snap.Accounts[1].AccountKey {
		t.Fatalf("expected distinct wrapper accounts, got %+v", snap.Accounts)
	}
	for _, a := range snap.Accounts {
		if a.SourceKey != usagequota.AgyUsagePrefix+usagequota.HashKey(a.AccountLabel)[:16] || len(a.Windows) != 2 {
			t.Errorf("wrong wrapper sample %+v", a)
		}
	}
	now = now.Add(orchestrator.AgyMinInterval - time.Second)
	n.refreshUsageWindows(t.Context())
	if want := map[string]int{"agy-a": 1, "agy-b": 1, "agy-idle": 1}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls before minimum interval = %v, want %v", calls, want)
	}
	now = now.Add(time.Second)
	n.refreshUsageWindows(t.Context())
	if want := map[string]int{"agy-a": 2, "agy-b": 2, "agy-idle": 1}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls at minimum interval = %v, want %v", calls, want)
	}
	now = now.Add(orchestrator.AgyErrorBackoff - orchestrator.AgyMinInterval)
	n.refreshUsageWindows(t.Context())
	if want := map[string]int{"agy-a": 3, "agy-b": 3, "agy-idle": 2}; !reflect.DeepEqual(calls, want) {
		t.Errorf("calls after idle backoff = %v, want %v", calls, want)
	}
}

func TestAgyUsageWithOnlyPlainLauncherDoesZeroWork(t *testing.T) {
	cacheAgyUsageLaunchers(t, []proto.Launcher{{Name: "agy", Agent: "agy", Source: "path"}}, nil, time.Time{})
	oldScan := scanLaunchersFunc
	scanLaunchersFunc = func(context.Context) ([]byte, error) {
		t.Error("plain agy triggered a launcher scan")
		return nil, errors.New("unexpected launcher scan")
	}
	t.Cleanup(func() { scanLaunchersFunc = oldScan })
	n := &Node{}
	n.usageWin.agyProbe = func(context.Context, agyUsageLauncher) proto.UsageNodeAccount {
		t.Error("plain agy was probed")
		return proto.UsageNodeAccount{}
	}
	found := map[string]proto.UsageNodeAccount{}
	if updates := n.collectAgyWrapperUsage(t.Context(), nil, nil, found, false); len(updates) != 0 || len(found) != 0 {
		t.Fatalf("plain agy produced probe state %v or accounts %v", updates, found)
	}
	launcherCache.Lock()
	scanning := launcherCache.fetching
	launcherCache.Unlock()
	if scanning {
		t.Error("plain agy started a background scan")
	}
}

func TestAgyUsageDisableCancelsProbesAndClearsState(t *testing.T) {
	launchers := make([]proto.Launcher, agyUsageParallel+2)
	for i := range launchers {
		launchers[i] = proto.Launcher{Name: fmt.Sprintf("agy-%d", i), Agent: "agy", Source: "zshrc"}
	}
	cacheAgyUsageLaunchers(t, launchers, nil, time.Now())
	started := make(chan string, len(launchers))
	canceled := make(chan string, len(launchers))
	n := &Node{home: t.TempDir(), dir: t.TempDir()}
	n.usageWin.agyProbe = func(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
		started <- launcher.name
		<-ctx.Done()
		canceled <- launcher.name
		return proto.UsageNodeAccount{}
	}
	n.usageWin.agyProbes = map[string]agyUsageProbe{"agy-old": {next: time.Now().Add(time.Hour)}}
	n.usageWin.accounts = map[string]proto.UsageNodeAccount{"agy-old": {AccountKey: "old"}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.refreshUsageWindows(ctx)
	}()
	defer func() { cancel(); <-done }()
	for range agyUsageParallel {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("wrapper probes did not start")
		}
	}
	n.setUsageWindows(false)
	n.setUsageWindows(true)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("disabling usage did not stop the poll")
	}
	if len(canceled) != agyUsageParallel || len(started) != 0 {
		t.Errorf("canceled %d running probes and started %d queued probes", len(canceled), len(started))
	}
	if n.usageWin.agyProbes != nil || n.usageWin.accounts != nil || !n.usageWin.at.IsZero() {
		t.Error("disabling usage left probe or account state behind")
	}
}

func TestAgyUsageSnapshotKeepsFreshestAccountSample(t *testing.T) {
	n := &Node{}
	now := time.Now().UTC()
	n.usageWin.accounts = map[string]proto.UsageNodeAccount{}
	put := func(source, key string, offset time.Duration) {
		n.usageWin.accounts[source] = proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{Provider: "agy", SampledAt: now.Add(offset)}, SourceKey: source, AccountKey: key,
		}
	}
	put("agy-launcher:a", "same-account", -time.Second)
	put("agy-launcher:b", "same-account", time.Second)
	put("runtime:agy:same-account", "same-account", 0)
	put("agy-launcher:c", "other-account", 0)
	put("runtime:agy:other-account", "other-account", 0)
	put("agy-launcher:unknown", "", 0)
	put("runtime:agy-local", "", 0)
	want := []string{"agy-launcher:b", "agy-launcher:unknown", "runtime:agy-local", "runtime:agy:other-account"}
	var got []string
	for _, account := range n.usageSnapshot().Accounts {
		got = append(got, account.SourceKey)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("snapshot sources = %v, want %v", got, want)
	}
	if len(n.usageWin.accounts) != 7 {
		t.Error("snapshot modified the stored samples")
	}
}

func TestBackfillAgyWrapperLaunchersResolvesHashedSources(t *testing.T) {
	launcherCache.Lock()
	prevList := launcherCache.list
	launcherCache.list = []proto.Launcher{
		{Name: "agy-acct-b", Agent: agyAgent, Source: "path"},
	}
	launcherCache.Unlock()
	t.Cleanup(func() {
		launcherCache.Lock()
		launcherCache.list = prevList
		launcherCache.Unlock()
	})

	sourceB := proto.AgyLauncherUsageSource("agy-acct-b")
	n := &Node{}
	n.usageWin.accounts = map[string]proto.UsageNodeAccount{
		sourceB: {
			UsageAccount: proto.UsageAccount{Provider: "antigravity", SampledAt: time.Now().UTC()},
			SourceKey:    sourceB,
			AccountKey:   "acct-b",
		},
	}
	snap := n.usageSnapshot()
	if len(snap.Accounts) != 1 || !reflect.DeepEqual(snap.Accounts[0].Launchers, []string{"agy-acct-b"}) {
		t.Fatalf("snapshot launchers = %+v, want [agy-acct-b]", snap.Accounts)
	}
}

// TestAgyUsageProbeACPFromLoginShell verifies the root agyWrapperCommand login-shell alias path
// end-to-end against a fake ACP worker; the direct-script, status-failure and cancellation modes
// live in agentexec/usagequota/orchestrator/agy_usage_test.go.
func TestAgyUsageProbeACPFromLoginShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ACP launcher uses a POSIX shell")
	}
	fixture := t.TempDir()
	logFile, pidFile, tokenFile := filepath.Join(fixture, "log-path"), filepath.Join(fixture, "pid"), filepath.Join(fixture, "csrf")
	t.Setenv("PERSONA_TEST_AGY_LOG_PATH", logFile)
	t.Setenv("PERSONA_TEST_AGY_PID", pidFile)
	t.Setenv("PERSONA_TEST_AGY_TOKEN_FILE", tokenFile)
	t.Setenv(agyinput.ServerTokenEnv, "stale-parent-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wantTokRaw, _ := os.ReadFile(tokenFile)
		wantTok := strings.TrimSpace(string(wantTokRaw))
		if r.Method != http.MethodPost || len(wantTok) != 64 || wantTok == "stale-parent-token" || r.Header.Get("X-Codeium-Csrf-Token") != wantTok {
			t.Errorf("unexpected native request %s %s (csrf len=%d)", r.Method, r.URL.Path, len(wantTok))
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case quota.NativeService + "RetrieveUserQuotaSummary":
			_, _ = io.WriteString(w, `{"response":{"groups":[{"displayName":"Example Models","buckets":[{"window":"5h","remainingFraction":0.75},{"window":"weekly","remainingFraction":0.5}]}]}}`)
		case quota.NativeService + "GetUserStatus":
			_, _ = io.WriteString(w, `{"userStatus":{"email":"  ACCOUNT-A@Example.COM  ","userTier":{"name":"Pro"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("PERSONA_TEST_AGY_PORT", strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port))

	launcher := writeExecutable(t, filepath.Join(fixture, "agy-a"), `#!/bin/sh
[ "$#" -eq 3 ] && [ "$1" = acp ] && [ "$2" = --log-file ] || exit 2
[ -f "$3" ] && [ -f ./native.log ] || exit 3
IFS= read -r request || exit 4
printf '%s\n' "$$" > "$PERSONA_TEST_AGY_PID"
printf '%s\n' "$3" > "$PERSONA_TEST_AGY_LOG_PATH"
printf '%s\n' "$ANTIGRAVITY_SERVER_CSRF_TOKEN" > "$PERSONA_TEST_AGY_TOKEN_FILE"
printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
IFS= read -r request || exit 6
printf 'random port at %s for HTTP\n' "$PERSONA_TEST_AGY_PORT" >> "$3"
printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessions":[]}}'
while IFS= read -r request; do :; done
`)
	t.Setenv("HOME", fixture)
	t.Setenv("SHELL", "/bin/bash")
	writeFile(t, filepath.Join(fixture, ".bashrc"), "alias agy-a="+shellQuote(shellQuote(launcher))+"\n")

	n := &Node{}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	account := n.probeAgyWrapperUsage(ctx, agyUsageLauncher{name: "agy-a"})
	wantKey := usagequota.HashKey("agy:account-a@example.com")
	if account.Provider != "agy" || account.Name != "Pro" || account.AccountLabel != "ACCOUNT-A@Example.COM" || account.Plan != "Pro" ||
		account.AccountKey != wantKey || len(account.Windows) != 2 || account.Windows[0].UsedPercent != 25 || account.Windows[1].UsedPercent != 50 {
		t.Fatalf("unexpected account %+v", account)
	}
	path, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(strings.TrimSpace(string(path)))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("probe left the native log directory behind: %v", err)
	}
	pidData, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil || osproc.Alive(pid) {
		t.Errorf("probe left the ACP process running: %q (%v)", pidData, err)
	}
}

func TestAgyUsageManualRefreshBypassesBackoffAndReverifiesIdentity(t *testing.T) {
	cacheAgyUsageLaunchers(t, []proto.Launcher{
		{Name: "agy-a", Agent: "agy", Source: "path"},
		{Name: "agy-b", Agent: "agy", Source: "path"},
	}, map[string]string{
		"agy-a": "/example/bin/agy-a",
		"agy-b": "/example/bin/agy-b",
	}, time.Now())

	now := time.Now().UTC().Truncate(time.Second)
	resetA := now.Add(3 * time.Hour)
	resetB := now.Add(4 * time.Hour)
	var mu sync.Mutex
	calls := map[string][]string{}
	identities := map[string]usagequota.AgyIdentity{
		"agy-a": {Name: "old-a@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("old-a@example.com")},
	}
	resets := map[string]*time.Time{
		"agy-a": &resetA,
		"agy-b": &resetB,
	}
	bHasWindows := false

	n := &Node{home: t.TempDir(), dir: t.TempDir(), cdirs: newClaudeDirs()}
	n.cdirs.scan = func() map[int]procEnv { return nil }
	n.usageWin.now = func() time.Time { return now }
	n.usageWin.agyCLIProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, int) {
		mu.Lock()
		calls[launcher.name] = append(calls[launcher.name], "cli")
		hasWin := launcher.name != "agy-b" || bHasWindows
		r := resets[launcher.name]
		mu.Unlock()
		if !hasWin {
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{Provider: agyAgent, Name: "Antigravity", SampledAt: now}}, quota.CLIStatusRead
		}
		return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
			Provider: agyAgent, Name: "Antigravity", SampledAt: now,
			Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: r, Model: "Gemini Models"}},
		}}, quota.CLIStatusRead
	}
	n.usageWin.agyACPProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
		mu.Lock()
		calls[launcher.name] = append(calls[launcher.name], "acp")
		hasWin := launcher.name != "agy-b" || bHasWindows
		id := identities[launcher.name]
		r := resets[launcher.name]
		mu.Unlock()
		if !hasWin {
			return proto.UsageNodeAccount{}, usagequota.AgyIdentity{}, false
		}
		return proto.UsageNodeAccount{
			UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: id.Name, Plan: id.Plan, SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 40, ResetsAt: r, Model: "Gemini Models"}},
			},
			AccountKey: id.AccountKey,
		}, id, true
	}

	// Round 1 (scheduled): agy-a learns old-a@example.com via ACP; agy-b returns empty windows and backs off 30m.
	n.refreshUsageWindows(t.Context())
	if got := calls; !reflect.DeepEqual(got, map[string][]string{"agy-a": {"acp"}, "agy-b": {"acp", "cli"}}) {
		t.Fatalf("round 1 calls = %v", got)
	}

	// Still inside both 5m interval (agy-a) and 30m backoff (agy-b): scheduled poll skips both.
	calls = map[string][]string{}
	now = now.Add(time.Minute)
	n.refreshUsageWindows(t.Context())
	if len(calls) != 0 {
		t.Fatalf("scheduled poll inside interval/backoff should skip both wrappers, got %v", calls)
	}

	// User switches agy-a's sign-in and re-authenticates agy-b, then triggers manual Refresh now.
	mu.Lock()
	identities["agy-a"] = usagequota.AgyIdentity{Name: "new-a@example.com", Plan: "Ultra", AccountKey: usagequota.AgyAccountKey("new-a@example.com")}
	identities["agy-b"] = usagequota.AgyIdentity{Name: "recovered-b@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("recovered-b@example.com")}
	bHasWindows = true
	mu.Unlock()

	snap, err := n.usageWindowsRefresh(t.Context(), struct{}{})
	if err != nil {
		t.Fatalf("manual refresh error: %v", err)
	}
	if !reflect.DeepEqual(calls, map[string][]string{"agy-a": {"acp"}, "agy-b": {"acp"}}) {
		t.Fatalf("manual refresh calls = %v, want ACP re-verification for both wrappers", calls)
	}
	names := map[string]string{}
	for _, a := range snap.Accounts {
		names[a.AccountLabel] = a.AccountKey
	}
	if names["new-a@example.com"] != usagequota.AgyAccountKey("new-a@example.com") ||
		names["recovered-b@example.com"] != usagequota.AgyAccountKey("recovered-b@example.com") ||
		len(snap.Accounts) != 2 {
		t.Fatalf("manual refresh snapshot = %+v", snap.Accounts)
	}

	// Scheduled polling keeps respecting the normal 5m interval and resumes fast CLI with the verified identities.
	calls = map[string][]string{}
	now = now.Add(orchestrator.AgyMinInterval - time.Second)
	n.refreshUsageWindows(t.Context())
	if len(calls) != 0 {
		t.Fatalf("scheduled poll before minimum interval after manual refresh got calls %v", calls)
	}
	now = now.Add(time.Second)
	n.refreshUsageWindows(t.Context())
	if !reflect.DeepEqual(calls, map[string][]string{"agy-a": {"cli"}, "agy-b": {"cli"}}) {
		t.Fatalf("scheduled poll after interval calls = %v, want fast CLI for both wrappers", calls)
	}
}

func TestAgyUsageTimedResetCollisionRechecksViaACP(t *testing.T) {
	setup := func(t *testing.T, launchers []proto.Launcher, scripts map[string]string) (*Node, time.Time, *time.Time) {
		t.Helper()
		cacheAgyUsageLaunchers(t, launchers, scripts, time.Now())
		now := time.Now().UTC().Truncate(time.Second)
		n := &Node{home: t.TempDir(), dir: t.TempDir(), cdirs: newClaudeDirs()}
		n.cdirs.scan = func() map[int]procEnv { return nil }
		n.usageWin.now = func() time.Time { return now }
		return n, now, &now
	}

	t.Run("colliding wrappers re-verify via ACP and deduplicate", func(t *testing.T) {
		n, now, nowPtr := setup(t, []proto.Launcher{
			{Name: "agy-a", Agent: "agy", Source: "path"},
			{Name: "agy-b", Agent: "agy", Source: "path"},
		}, map[string]string{"agy-a": "/example/bin/agy-a", "agy-b": "/example/bin/agy-b"})
		idA := usagequota.AgyIdentity{Name: "a@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("a@example.com")}
		idB := usagequota.AgyIdentity{Name: "b@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("b@example.com")}
		n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-a", path: "/example/bin/agy-a"}), idA, true, now)
		n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-b", path: "/example/bin/agy-b"}), idB, true, now)

		reset5hA := now.Add(3 * time.Hour).Add(100 * time.Millisecond)
		reset5hB := now.Add(3 * time.Hour).Add(900 * time.Millisecond) // same second
		reset7d := now.Add(5 * 24 * time.Hour)
		var mu sync.Mutex
		calls := map[string][]string{}
		n.usageWin.agyCLIProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, int) {
			mu.Lock()
			calls[launcher.name] = append(calls[launcher.name], "cli")
			mu.Unlock()
			r5 := reset5hA
			if launcher.name == "agy-b" {
				r5 = reset5hB
			}
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: *nowPtr,
				Windows: []proto.UsageWindow{
					{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: &r5, Model: "Gemini Models"},
					{Label: "7d", WindowMinutes: 10080, UsedPercent: 50, ResetsAt: &reset7d, Model: "Gemini Models"},
					{Label: "5h", WindowMinutes: 300, UsedPercent: 0, Model: "Claude and GPT models"},
				},
			}}, quota.CLIStatusRead
		}
		n.usageWin.agyACPProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			mu.Lock()
			calls[launcher.name] = append(calls[launcher.name], "acp")
			mu.Unlock()
			// ACP reveals agy-a actually switched to b@example.com.
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{
					Provider: agyAgent, Name: idB.Name, Plan: idB.Plan, SampledAt: *nowPtr,
					Windows: []proto.UsageWindow{
						{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: &reset5hB, Model: "Gemini Models"},
						{Label: "7d", WindowMinutes: 10080, UsedPercent: 50, ResetsAt: &reset7d, Model: "Gemini Models"},
						{Label: "5h", WindowMinutes: 300, UsedPercent: 0, Model: "Claude and GPT models"},
					},
				},
				AccountKey: idB.AccountKey,
			}, idB, true
		}

		n.refreshUsageWindows(t.Context())
		if !reflect.DeepEqual(calls, map[string][]string{"agy-a": {"cli", "acp"}, "agy-b": {"cli", "acp"}}) {
			t.Fatalf("calls = %v, want one CLI pass followed by one ACP recheck", calls)
		}
		snap := n.usageSnapshot()
		if len(snap.Accounts) != 1 || snap.Accounts[0].AccountLabel != idB.Name || snap.Accounts[0].Name != idB.Plan || snap.Accounts[0].AccountKey != idB.AccountKey {
			t.Fatalf("expected deduplicated b@example.com after ACP recheck, got %+v", snap.Accounts)
		}
	})

	t.Run("wrapper colliding with existing runtime:agy entry triggers ACP recheck", func(t *testing.T) {
		n, now, nowPtr := setup(t, []proto.Launcher{
			{Name: "agy-a", Agent: "agy", Source: "path"},
		}, map[string]string{"agy-a": "/example/bin/agy-a"})
		idA := usagequota.AgyIdentity{Name: "a@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("a@example.com")}
		idB := usagequota.AgyIdentity{Name: "b@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("b@example.com")}
		n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-a", path: "/example/bin/agy-a"}), idA, true, now)

		reset5h := now.Add(2 * time.Hour)
		var calls []string
		n.usageWin.agyCLIProbe = func(_ context.Context, _ agyUsageLauncher) (proto.UsageNodeAccount, int) {
			calls = append(calls, "cli")
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: *nowPtr,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &reset5h, Model: "Gemini Models"}},
			}}, quota.CLIStatusRead
		}
		n.usageWin.agyACPProbe = func(_ context.Context, _ agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			calls = append(calls, "acp")
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{
					Provider: agyAgent, Name: idB.Name, Plan: idB.Plan, SampledAt: *nowPtr,
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &reset5h, Model: "Gemini Models"}},
				},
				AccountKey: idB.AccountKey,
			}, idB, true
		}

		n.usageWin.accounts = map[string]proto.UsageNodeAccount{
			"runtime:agy:" + idB.AccountKey: {
				UsageAccount: proto.UsageAccount{
					Provider: agyAgent, Name: idB.Name, Plan: idB.Plan, SampledAt: now.Add(-time.Minute),
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 25, ResetsAt: &reset5h, Model: "Gemini Models"}},
				},
				AccountKey: idB.AccountKey,
				SourceKey:  "runtime:agy:" + idB.AccountKey,
			},
		}
		n.refreshUsageWindows(t.Context())
		if !reflect.DeepEqual(calls, []string{"cli", "acp"}) {
			t.Fatalf("calls = %v, want [cli acp]", calls)
		}
		snap := n.usageSnapshot()
		if len(snap.Accounts) != 1 || snap.Accounts[0].AccountLabel != idB.Name || snap.Accounts[0].Name != idB.Plan {
			t.Fatalf("expected deduplicated runtime/wrapper account, got %+v", snap.Accounts)
		}
	})

	t.Run("persistent collision is bounded to at most one ACP recheck per round", func(t *testing.T) {
		n, now, nowPtr := setup(t, []proto.Launcher{
			{Name: "agy-a", Agent: "agy", Source: "path"},
			{Name: "agy-b", Agent: "agy", Source: "path"},
		}, map[string]string{"agy-a": "/example/bin/agy-a", "agy-b": "/example/bin/agy-b"})
		idA := usagequota.AgyIdentity{Name: "a@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("a@example.com")}
		idB := usagequota.AgyIdentity{Name: "b@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("b@example.com")}
		n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-a", path: "/example/bin/agy-a"}), idA, true, now)
		n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-b", path: "/example/bin/agy-b"}), idB, true, now)

		reset5h := now.Add(2 * time.Hour)
		var mu sync.Mutex
		calls := map[string][]string{}
		n.usageWin.agyCLIProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, int) {
			mu.Lock()
			calls[launcher.name] = append(calls[launcher.name], "cli")
			mu.Unlock()
			return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
				Provider: agyAgent, Name: "Antigravity", SampledAt: *nowPtr,
				Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &reset5h, Model: "Gemini Models"}},
			}}, quota.CLIStatusRead
		}
		n.usageWin.agyACPProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			mu.Lock()
			calls[launcher.name] = append(calls[launcher.name], "acp")
			mu.Unlock()
			id := idA
			if launcher.name == "agy-b" {
				id = idB
			}
			return proto.UsageNodeAccount{
				UsageAccount: proto.UsageAccount{
					Provider: agyAgent, Name: id.Name, Plan: id.Plan, SampledAt: *nowPtr,
					Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 30, ResetsAt: &reset5h, Model: "Gemini Models"}},
				},
				AccountKey: id.AccountKey,
			}, id, true
		}

		n.refreshUsageWindows(t.Context())
		if !reflect.DeepEqual(calls, map[string][]string{"agy-a": {"cli", "acp"}, "agy-b": {"cli", "acp"}}) {
			t.Fatalf("calls = %v, want bounded single ACP recheck", calls)
		}
	})

	t.Run("open windows without ResetsAt and non-matching resets do not recheck", func(t *testing.T) {
		_, now, nowPtr := setup(t, []proto.Launcher{
			{Name: "agy-a", Agent: "agy", Source: "path"},
			{Name: "agy-b", Agent: "agy", Source: "path"},
		}, map[string]string{"agy-a": "/example/bin/agy-a", "agy-b": "/example/bin/agy-b"})
		idA := usagequota.AgyIdentity{Name: "a@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("a@example.com")}
		idB := usagequota.AgyIdentity{Name: "b@example.com", Plan: "Pro", AccountKey: usagequota.AgyAccountKey("b@example.com")}

		resetA := now.Add(2 * time.Hour)
		resetB := resetA.Add(time.Second) // differs by 1 second
		cases := []struct {
			name string
			winA []proto.UsageWindow
			winB []proto.UsageWindow
		}{
			{
				name: "open full windows only",
				winA: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 0, Model: "Gemini Models"}},
				winB: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 0, Model: "Gemini Models"}},
			},
			{
				name: "resets differ by one second",
				winA: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: &resetA, Model: "Gemini Models"}},
				winB: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 20, ResetsAt: &resetB, Model: "Gemini Models"}},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				calls := map[string][]string{}
				n := &Node{home: t.TempDir(), dir: t.TempDir(), cdirs: newClaudeDirs()}
				n.cdirs.scan = func() map[int]procEnv { return nil }
				n.usageWin.now = func() time.Time { return *nowPtr }
				n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-a", path: "/example/bin/agy-a"}), idA, true, now)
				n.usageWin.agyWrapper.StoreIdentity(agyWrapperStateKey(agyUsageLauncher{name: "agy-b", path: "/example/bin/agy-b"}), idB, true, now)
				n.usageWin.agyCLIProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, int) {
					mu.Lock()
					calls[launcher.name] = append(calls[launcher.name], "cli")
					mu.Unlock()
					wins := tc.winA
					if launcher.name == "agy-b" {
						wins = tc.winB
					}
					return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
						Provider: agyAgent, Name: "Antigravity", SampledAt: *nowPtr, Windows: wins,
					}}, quota.CLIStatusRead
				}
				n.usageWin.agyACPProbe = func(_ context.Context, launcher agyUsageLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
					mu.Lock()
					calls[launcher.name] = append(calls[launcher.name], "acp")
					mu.Unlock()
					return proto.UsageNodeAccount{}, usagequota.AgyIdentity{}, false
				}
				n.refreshUsageWindows(t.Context())
				if !reflect.DeepEqual(calls, map[string][]string{"agy-a": {"cli"}, "agy-b": {"cli"}}) {
					t.Fatalf("%s: calls = %v, want CLI only", tc.name, calls)
				}
			})
		}
	})
}
