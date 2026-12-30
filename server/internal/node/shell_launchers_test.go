package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	mprobe "github.com/nwverse/persona/server/internal/node/machineops/probe"
	"github.com/nwverse/persona/server/internal/proto"
)

// shellLaunchers sets the login shell's launcher list the node has from a minute ago.
func shellLaunchers(t *testing.T, names ...string) {
	t.Helper()
	list := make([]proto.Launcher, 0, len(names))
	for _, name := range names {
		list = append(list, proto.Launcher{Name: name})
	}
	shellLaunchersOf(t, list...)
}

// ensureTestShellLaunchers prevents herdr/codex fixtures from scanning the host's login shell when unset.
func ensureTestShellLaunchers(t *testing.T) {
	t.Helper()
	if !testDiscovery.loaded {
		shellLaunchers(t)
	}
}

// discoveryFixture is what the discovery owner of the test binary holds. The arranged scan reaches the owner through the
// real Refresh, and its clock only moves forward (tkAgeDiscovery), so a list expires the way it does in production.
type discoveryFixture struct {
	arrangedDiscovery
	owner *mprobe.Discovery
	inUse bool

	mu     sync.Mutex
	offset time.Duration
	zero   bool
}

type arrangedDiscovery struct {
	loaded                           bool // false: the list is there, but no read has completed
	list                             []proto.Launcher
	settings, scripts                map[string]string
	codex                            map[string][]string
	codexAliases                     map[string]bool
	codexBin, codexScript, shellPath string
	agyBin                           string
	agyEnvs                          map[string]map[string]string
}

func (a arrangedDiscovery) scan(context.Context) (mprobe.DiscoveryScan, error) {
	return mprobe.NewDiscoveryScan(a.list, a.settings, a.scripts).WithCodex(a.codex, a.codexAliases).
		WithCodexPaths(a.codexBin, a.codexScript, a.shellPath).WithAgy(a.agyBin, a.agyEnvs), nil
}

// testDiscovery stays the same owner for every test: goroutines a test leaves behind still read mprobe.DefaultDiscovery.
var testDiscovery = func() *discoveryFixture {
	f := &discoveryFixture{}
	f.owner = mprobe.NewDiscovery(f.now)
	mprobe.DefaultDiscovery = f.owner
	return f
}()

// useTestDiscovery lets the test arrange the discovery, starting from what an enclosing fixture arranged, and puts that
// back after it.
func useTestDiscovery(t *testing.T) {
	t.Helper()
	f := testDiscovery
	arranged, inUse := f.arrangedDiscovery, f.inUse
	f.inUse = true
	f.publish()
	t.Cleanup(func() {
		f.arrangedDiscovery, f.inUse = arranged, inUse
		f.publish()
	})
}

func (f *discoveryFixture) now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.zero {
		return time.Time{}
	}
	return time.Now().Add(f.offset)
}

func (f *discoveryFixture) setZero(zero bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.zero = zero
}

func (f *discoveryFixture) publish() {
	f.setZero(!f.loaded)
	defer f.setZero(false)
	_, _ = f.owner.Refresh(context.Background(), true, f.scan, launcherRCStamp, nil)
}

func arrangeDiscovery(change func(f *arrangedDiscovery)) {
	if !testDiscovery.inUse {
		panic("call useTestDiscovery(t) before arranging the discovery")
	}
	change(&testDiscovery.arrangedDiscovery)
	testDiscovery.publish()
}

func tkSetDiscoveryLoaded(loaded bool) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.loaded = loaded })
}

func tkSetDiscoveryList(list []proto.Launcher) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.list = list })
}

func tkSetDiscoverySettings(settings map[string]string) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.settings = settings })
}

func tkSetDiscoveryScripts(scripts map[string]string) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.scripts = scripts })
}

func tkSetDiscoveryCodex(codex map[string][]string) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.codex = codex })
}

func tkSetDiscoveryCodexAliases(aliases map[string]bool) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.codexAliases = aliases })
}

func tkSetDiscoveryCodexPaths(bin, script, shellPath string) {
	arrangeDiscovery(func(f *arrangedDiscovery) {
		f.codexBin, f.codexScript, f.shellPath = bin, script, shellPath
	})
}

func tkSetDiscoveryAgyEnvs(envs map[string]map[string]string) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.agyEnvs = envs })
}

func tkSetDiscoveryAgyBin(bin string) {
	arrangeDiscovery(func(f *arrangedDiscovery) { f.agyBin = bin })
}

// tkAgeDiscovery lets d go by since the last read.
func tkAgeDiscovery(d time.Duration) {
	testDiscovery.mu.Lock()
	defer testDiscovery.mu.Unlock()
	testDiscovery.offset += d
}

// tkFailDiscovery leaves the owner as a failed read of an expired list does: the last list, kept for DiscoveryRetry.
func tkFailDiscovery() {
	for failed := false; !failed; {
		tkAgeDiscovery(mprobe.DiscoveryListTTL)
		_, _ = testDiscovery.owner.Refresh(context.Background(), false, func(context.Context) (mprobe.DiscoveryScan, error) {
			failed = true
			return mprobe.DiscoveryScan{}, errors.New("simulated shell failure")
		}, launcherRCStamp, nil)
	}
}

// tkEditRCFile edits the startup file and lets the interval pass in which an edit may go unnoticed.
func tkEditRCFile(t *testing.T, home, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	tkAgeDiscovery(mprobe.DiscoveryRCCheck)
}

func tkInvalidated() uint64 {
	_, invalidated := mprobe.DefaultDiscovery.Counters()
	return invalidated
}
