package orchestrator

import (
	"context"
	"maps"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Windows is the single owner of this machine's subscription quota-window
// state for the built-in and runtime agents (#2432, docs/server/usage-windows.md).
// All fields are private and every mutation goes through Windows methods; the
// node root only supplies results owned by other subsystems (Codex/Claude
// directories, launcher and runtime lists) through Sources.
type Windows struct {
	round         sync.Mutex // one refresh round at a time: the schedule's and usage.windows.refresh's
	localFileScan sync.Mutex // a slow filesystem must not leave a new outstanding read on every round
	restore       sync.Once
	disk          sync.Mutex // orders saves and removal without holding mu during disk writes
	mu            sync.Mutex
	pathMu        sync.RWMutex // guards home, dir and store; bound once at construction, changed only by SyncPaths

	sources Sources
	ports   Ports

	home string
	dir  string // node data directory; "" disables persistence

	writeAtomic        func(path string, data []byte) error
	off                bool // the hub said usage_windows false
	awaitingConfig     bool // Cursor probing waits for the manager's usage settings
	cancel             context.CancelFunc
	cancelCursor       context.CancelFunc
	disabledProviders  []string
	at                 time.Time
	accounts           map[string]proto.UsageNodeAccount // by reporting source
	dirty              bool                              // accounts need saving
	scanRestored       bool                              // still need to scan local files over the restored samples
	scanGen            uint64                            // bumps on completed local/poll scans so concurrent snapshots keep runtime updates
	builtinAgyInferred bool                              // current built-in runtime:agy entry came from local-status backfill (legacy companion)
	agyIdentity        *agyIdentity
	claudeProbes       map[string]claudeProbeState // by realPath(configDir): last probe time and next reset
	agyProbes          map[string]agyProbeState    // by launcher name
	agyWrapper         usagequota.AgyWrapperMemory // per-node wrapper identity/CLI/usagedir cache
	agyProbe           func(context.Context, agyLauncher) proto.UsageNodeAccount
	agyCLIProbe        func(context.Context, agyLauncher) (proto.UsageNodeAccount, int)
	agyACPProbe        func(context.Context, agyLauncher) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool)
	agyAfterUseProbe   func(context.Context, agyLauncher) proto.UsageNodeAccount
	agyLocalStatus     func(context.Context, AgyOrigin) (usagequota.AgyIdentity, bool)
	cursorProbe        cursor.UsageProbe // local cursor-agent CLI probe state
	afterUseOnce       sync.Once
	afterUse           *AfterUseQueue // profile after-use queue + due wake state (windows_afteruse.go)
	agyWorking         map[string]agyWorkingSession
	codexCLI           func() (string, error) // nil disables external Codex app-server probes; immutable after construction
	claudeCommandFn    ClaudeUsageCommand
	now                func() time.Time // nil uses time.Now; immutable after construction

	store *Store
	logf  func(format string, args ...any)
}

// NewWindows constructs the quota owner. home is the user home used for
// ~/.claude paths and dir is the node data directory; an empty dir disables
// persistence. writeAtomic binds the node's atomic file writer and logf
// receives persistence errors; both may be nil.
func NewWindows(sources Sources, ports Ports, home, dir string, writeAtomic func(string, []byte) error, logf func(string, ...any), now func() time.Time) *Windows {
	w := &Windows{
		sources: sources,
		ports:   ports,
		home:    home,
		dir:     dir,
		now:     now,
		logf:    logf,
		store:   newWindowsStore(dir, writeAtomic),
	}
	w.claudeCommandFn = w.defaultClaudeCommand
	w.writeAtomic = writeAtomic
	return w
}

func newWindowsStore(dir string, writeAtomic func(string, []byte) error) *Store {
	// NewStore binds the pure normalizers even when persistence is disabled.
	store := NewStore(dir)
	if dir == "" {
		store.Path = ""
		store.WriteAtomic = nil
		return store
	}
	if writeAtomic != nil {
		store.WriteAtomic = writeAtomic
	}
	return store
}

// Dir returns the bound node data directory.
func (w *Windows) Dir() string {
	w.pathMu.RLock()
	defer w.pathMu.RUnlock()
	return w.dir
}

// Home returns the bound user home.
func (w *Windows) Home() string {
	w.pathMu.RLock()
	defer w.pathMu.RUnlock()
	return w.home
}

// currentStore loads the store pointer under pathMu so a concurrent SyncPaths
// swap never races the read.
func (w *Windows) currentStore() *Store {
	w.pathMu.RLock()
	defer w.pathMu.RUnlock()
	return w.store
}

// SetCodexCLI binds the optional Codex app-server CLI lookup.
func (w *Windows) SetCodexCLI(lookup func() (string, error)) { w.codexCLI = lookup }

// SyncPaths keeps the home/data directory values current with the node. It is
// safe to call concurrently with snapshots and refreshes.
func (w *Windows) SyncPaths(home, dir string) {
	w.pathMu.Lock()
	defer w.pathMu.Unlock()
	w.home = home
	w.dir = dir
	w.store = newWindowsStore(dir, w.writeAtomic)
}

// EnsurePaths updates the bound paths only when they changed, so the hot
// per-call check can run without rebuilding the store or racing readers.
func (w *Windows) EnsurePaths(home, dir string) {
	w.pathMu.RLock()
	same := w.home == home && w.dir == dir
	w.pathMu.RUnlock()
	if same {
		return
	}
	w.SyncPaths(home, dir)
}

// clock returns the effective clock.
func (w *Windows) clock() func() time.Time {
	if w.now != nil {
		return w.now
	}
	return time.Now
}

func (w *Windows) nowTime() time.Time {
	return w.clock()()
}

// SetEnabled is the hub's word (node.configure usage_windows): whether the node
// reads the windows at all. Off forgets what was read.
func (w *Windows) SetEnabled(on bool) {
	if !on {
		w.restore.Do(func() {}) // Skip any startup restore that has not started.
	}
	w.disk.Lock()
	defer w.disk.Unlock()
	w.mu.Lock()
	w.off, w.awaitingConfig = !on, false
	q := w.afterUseQueue()
	q.SetOff(!on)
	if !on {
		if w.cancel != nil {
			w.cancel()
		}
		w.at, w.accounts, w.claudeProbes = time.Time{}, nil, nil
		w.agyProbes, w.cursorProbe = nil, cursor.UsageProbe{}
		q.Reset()
		w.agyWorking, w.agyIdentity = nil, nil
		w.dirty, w.scanRestored, w.builtinAgyInferred = false, false, false
	}
	w.mu.Unlock()
	if !on {
		w.removeCache()
	}
}

// SetDisabledProviders applies the hub provider opt-out list. Disabling
// cursor releases the pending config wait and drops cursor readings at once.
func (w *Windows) SetDisabledProviders(providers []string) {
	providers = usagequota.NormalizeProviderNames(providers)
	cursorOff := containsString(providers, "cursor")
	if cursorOff {
		w.Restore(time.Now())
	}
	w.mu.Lock()
	w.disabledProviders, w.awaitingConfig = providers, false
	if cursorOff {
		if w.cancelCursor != nil {
			w.cancelCursor()
		}
		w.cursorProbe = cursor.UsageProbe{}
		accounts := usagequota.WithoutCursorCLIUsage(w.accounts)
		w.dirty = w.dirty || len(accounts) != len(w.accounts)
		w.accounts = accounts
	}
	w.mu.Unlock()
	if cursorOff {
		w.persist()
	}
}

// ConfigReady releases the wait for the manager's usage settings.
func (w *Windows) ConfigReady() {
	w.mu.Lock()
	w.awaitingConfig = false
	w.mu.Unlock()
}

// AwaitConfig marks that the manager's usage settings have not arrived yet.
func (w *Windows) AwaitConfig() {
	w.mu.Lock()
	w.awaitingConfig = true
	w.mu.Unlock()
}

// Run polls on a schedule so that an answer is never a cold scan for the hub.
func (w *Windows) Run(ctx context.Context) {
	w.Restore(time.Now())
	go w.RunAgyAfterUse(ctx)
	t := time.NewTimer(usageWindowsFirst)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		w.Refresh(ctx, Scheduled)
		t.Reset(usageWindowsEvery)
	}
}

// Snapshot answers usage.windows: the last poll, or local files until the first
// poll finishes.
func (w *Windows) backfillWrapperLaunchers(view map[string]proto.UsageNodeAccount) {
	usagequota.BackfillAgyWrapperLaunchers(view, w.sources.cachedLaunchers)
}

// Snapshot answers usage.windows: the last poll, or local files until the first poll finishes.
func (w *Windows) Snapshot() proto.UsageSnapshot {
	w.Restore(time.Now())
	w.mu.Lock()
	if w.off {
		w.mu.Unlock()
		return proto.UsageSnapshot{Accounts: []proto.UsageNodeAccount{}}
	}
	if w.accounts != nil && !w.scanRestored {
		view := maps.Clone(w.accounts)
		at := w.at
		w.mu.Unlock()
		w.backfillWrapperLaunchers(view)
		w.filterAgyProfileUsage(view)
		return usagequota.FormatSnapshot(view, at, w.nowTime().UTC())
	}
	gen := w.scanGen
	w.mu.Unlock()

	now := time.Now()
	found := w.collectLocalWindowFiles(now)

	w.mu.Lock()
	if w.off {
		w.mu.Unlock()
		return proto.UsageSnapshot{Accounts: []proto.UsageNodeAccount{}}
	}
	scanned := false
	if w.scanGen == gen {
		w.setAccounts(usagequota.MergeUsage(w.accounts, found, now), now)
		w.scanRestored = false
		w.scanGen++
		scanned = true
	}
	view := maps.Clone(w.accounts)
	at := w.at
	w.mu.Unlock()
	if scanned {
		w.persist()
	}
	w.backfillWrapperLaunchers(view)
	w.filterAgyProfileUsage(view)
	return usagequota.FormatSnapshot(view, at, w.nowTime().UTC())
}

// Restore runs the one-time windows.json restore before a poll, report or
// snapshot can use the accounts.
func (w *Windows) Restore(now time.Time) {
	w.restore.Do(func() {
		store := w.currentStore()
		if store.Path == "" {
			return
		}
		res := store.Restore(now)
		if !res.Usable {
			return
		}
		w.mu.Lock()
		w.dirty = len(res.Accounts) != res.Count || res.Sanitized
		if len(res.Accounts) != 0 {
			w.accounts, w.at, w.scanRestored = res.Accounts, res.At, true
			w.builtinAgyInferred = res.BuiltinAgyInferred && usagequota.HasBuiltinAgyNamedOrKeyedEntry(w.accounts)
		}
		w.mu.Unlock()
	})
}

func (w *Windows) setAccounts(accounts map[string]proto.UsageNodeAccount, at time.Time) {
	dirty, inferred, _ := w.currentStore().SetAccounts(w.accounts, accounts, at, w.dirty, w.builtinAgyInferred)
	w.dirty = dirty
	w.builtinAgyInferred = inferred
	w.accounts, w.at = accounts, at
}

func (w *Windows) copyAccounts() map[string]proto.UsageNodeAccount {
	accounts := make(map[string]proto.UsageNodeAccount, len(w.accounts)+1)
	for k, v := range w.accounts {
		accounts[k] = v
	}
	return accounts
}

func (w *Windows) persist() {
	store := w.currentStore()
	if store.Path == "" {
		return
	}
	w.disk.Lock()
	defer w.disk.Unlock()
	w.mu.Lock()
	if w.off || !w.dirty {
		w.mu.Unlock()
		return
	}
	accounts, inferred := w.accounts, w.builtinAgyInferred
	w.dirty = false
	w.mu.Unlock()
	if err := store.WriteWithAgyOrigin(accounts, inferred); err != nil {
		w.mu.Lock()
		w.dirty = true
		w.mu.Unlock()
		if w.logf != nil {
			w.logf("write usage windows: %v", err)
		}
	}
}

func (w *Windows) removeCache() {
	store := w.currentStore()
	if store.Path == "" {
		return
	}
	if err := store.RemoveCache(); err != nil && w.logf != nil {
		w.logf("remove usage windows: %v", err)
	}
}

// WriteAccounts writes a full account map (tests/diagnostics).
func (w *Windows) WriteAccounts(accounts map[string]proto.UsageNodeAccount) error {
	return w.currentStore().Write(accounts)
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
