package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const assistantContributionID = "macro-radar"

// hubNotifier is the subset of *ext.Hub this extension calls. Keeping it as an
// interface and only assigning a non-nil concrete pointer prevents a typed-nil
// *ext.Hub from satisfying the interface and panicking on method calls.
type hubNotifier interface {
	Invalidate(string) error
	ConnectorChanged(string, string) error
	Badge(string, string, string) error
}

type app struct {
	mu          sync.RWMutex
	cfg         Config
	store       *Store
	fetcher     *Fetcher
	hub         hubNotifier
	loc         *time.Location
	dataDir     string
	token       string
	socket      string
	now         func() time.Time
	disableAuto bool // tests can disable background polling
	gen         uint64
	lastSyncErr string
}

func newApp() *app {
	return &app{
		cfg:     defaultConfig(),
		fetcher: newFetcher(),
		socket:  ext.Env().Socket,
		now:     time.Now,
	}
}

func (a *app) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	cfg := defaultConfig()
	if err := in.Config(&cfg); err != nil {
		// A rejected configuration must not leave the previous store, hub or
		// credential live. Close idle transports so no old connection remains.
		a.resetRuntime()
		return nil, err
	}
	cfg = cfg.normalized()

	dir := strings.TrimSpace(in.Info().DataDir)
	if dir == "" {
		dir = strings.TrimSpace(ext.Env().Data)
	}
	if dir == "" {
		a.resetRuntime()
		return nil, errors.New("扩展数据目录不可用")
	}

	tz := strings.TrimSpace(in.Hub.Timezone)
	loc, err := time.LoadLocation(tz)
	if tz == "" || err != nil {
		loc, err = time.LoadLocation("Asia/Shanghai")
		if err != nil {
			loc = time.Local
		}
	}

	if err := a.setup(dir, loc, cfg, hub); err != nil {
		a.resetRuntime()
		return nil, err
	}

	// Start background sync loop without blocking initialize or test shutdown.
	if !a.disableAuto && a.fetcher != nil {
		go a.syncLoop(ctx)
	}
	return nil, nil
}

// resetRuntime drops every in-memory runtime handle and invalidates any
// in-flight generation. Idle HTTP connections are closed outside the lock.
func (a *app) resetRuntime() {
	a.mu.Lock()
	old := a.fetcher
	a.store = nil
	a.hub = nil
	a.lastSyncErr = ""
	a.gen++
	a.mu.Unlock()
	if old != nil && old.Client != nil {
		old.Client.CloseIdleConnections()
	}
}

func (a *app) setup(dir string, loc *time.Location, cfg Config, hub *ext.Hub) error {
	st, err := openStore(dir, loc, a.now)
	if err != nil {
		return err
	}
	tok, err := loadOrCreateToken(dir)
	if err != nil {
		return err
	}
	var notifier hubNotifier
	if hub != nil {
		notifier = hub
	}
	a.mu.Lock()
	a.store = st
	a.dataDir = dir
	a.token = tok
	a.loc = loc
	a.cfg = cfg.normalized()
	a.hub = notifier
	a.lastSyncErr = ""
	a.gen++
	a.mu.Unlock()
	return nil
}

func (a *app) currentGeneration() uint64 {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.gen
}

// atomicState reads every runtime handle under a single lock so status and
// notifications never observe a half-replaced generation.
func (a *app) atomicState() (cfg Config, st *Store, loc *time.Location, hub hubNotifier, token, lastErr string, gen uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg, a.store, a.loc, a.hub, a.token, a.lastSyncErr, a.gen
}

func (a *app) getStore() *Store {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.store
}

func (a *app) getConfig() Config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

func (a *app) getLoc() *time.Location {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.loc != nil {
		return a.loc
	}
	return time.Local
}

// handleCredentials injects Unix socket path and Bearer token into macro-radar-api for the assistant.
func (a *app) handleCredentials(ctx context.Context, _ ext.Empty) (map[string]any, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	env := map[string]string{}
	if a.socket != "" && a.token != "" {
		env["MACRO_RADAR_API_SOCKET"] = a.socket
		env["MACRO_RADAR_API_TOKEN"] = a.token
	}
	return map[string]any{"env": env}, nil
}

func (a *app) syncLoop(ctx context.Context) {
	// Wait briefly before first sync so short-lived conformance tests exit cleanly without triggering network I/O.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return
	case <-timer.C:
	}

	a.syncNow(ctx)

	interval := time.Duration(a.getConfig().SyncIntervalMinutes) * time.Minute
	if interval < 15*time.Minute {
		interval = 15 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.syncNow(ctx)
		}
	}
}

func (a *app) syncNow(ctx context.Context) (int, int, map[string]SourceSync) {
	st := a.getStore()
	if st == nil || a.fetcher == nil {
		return 0, 0, nil
	}
	gen := a.currentGeneration()
	d := st.Snapshot()
	cfg := a.getConfig()
	now := a.now()
	loc := a.getLoc()

	syncCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	fetched, markets, stats := a.fetcher.SyncAll(syncCtx, cfg, d.ThemeRules, now, loc)

	// A caller cancellation (shutdown or re-init) must not be persisted as a
	// source failure or merged into state. The error chain stays intact in the
	// fetcher; here we only branch on the context, never string-match it.
	if errors.Is(syncCtx.Err(), context.Canceled) {
		return 0, 0, stats
	}
	// A re-init replaced the store while this refresh was in flight. Discard
	// the late result instead of writing the old generation's data.
	if a.currentGeneration() != gen || a.getStore() != st {
		return 0, 0, stats
	}

	a.redactStats(stats)
	added, updated, err := st.MergeSynced(fetched, markets, stats)
	if err == nil {
		a.recordSyncHealth(stats)
		a.notifyUpdated()
	} else {
		a.setLastSyncErr(a.sanitizeError(err.Error()))
	}
	return added, updated, stats
}

// redactStats strips credentials from every per-source health error before it
// is persisted or returned over the local API.
func (a *app) redactStats(stats map[string]SourceSync) {
	for name, stat := range stats {
		if stat.LastError != "" {
			stat.LastError = clipRunes(a.sanitizeError(stat.LastError), 300)
			stats[name] = stat
		}
	}
}

// recordSyncHealth keeps the most recent non-empty source error for status.
func (a *app) recordSyncHealth(stats map[string]SourceSync) {
	lastErr := ""
	for _, stat := range stats {
		if stat.LastError != "" {
			lastErr = stat.LastError
			break
		}
	}
	a.mu.Lock()
	a.lastSyncErr = lastErr
	a.mu.Unlock()
}

func (a *app) setLastSyncErr(msg string) {
	a.mu.Lock()
	a.lastSyncErr = clipRunes(msg, 200)
	a.mu.Unlock()
}

func (a *app) notifyUpdated() {
	a.mu.RLock()
	hub := a.hub
	st := a.store
	cfg := a.cfg
	loc := a.loc
	a.mu.RUnlock()
	if hub == nil {
		return
	}
	_ = hub.Invalidate("")
	_ = hub.ConnectorChanged(connectorID, wire.ConnectorScopeInbox)
	if st != nil {
		sum := summarizeData(st.Snapshot(), cfg, a.now(), loc)
		if sum.NextFocusTitle != "" && sum.NextFocusDays >= 0 && sum.NextFocusDays <= cfg.RemindDays {
			tone := wire.ToneCaution
			if sum.NextFocusDays <= 1 {
				tone = wire.ToneDanger
			}
			_ = hub.Badge(uiNavID, strconv.Itoa(max(1, sum.Upcoming7dHighCount)), tone)
		} else {
			_ = hub.Badge(uiNavID, "", "")
		}
	}
}

const maxTokenBytes = 1 << 10

func loadOrCreateToken(dir string) (string, error) {
	p := filepath.Join(dir, "api-token")
	if lstat, err := os.Lstat(p); err == nil {
		if lstat.Mode()&os.ModeSymlink != 0 || !lstat.Mode().IsRegular() || lstat.Size() > maxTokenBytes {
			return "", errors.New("本地调用令牌文件不安全")
		}
		if f, err := os.Open(p); err == nil {
			info, statErr := f.Stat()
			raw, readErr := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
			_ = f.Close()
			if statErr == nil && readErr == nil && info.Mode().IsRegular() &&
				info.Size() <= maxTokenBytes && os.SameFile(lstat, info) {
				if t := strings.TrimSpace(string(raw)); len(t) >= 32 && validTokenText(t) {
					return t, nil
				}
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b)
	if err := pluginkit.WriteFileAtomic(p, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	return tok, nil
}

// validTokenText ensures a token read from disk is plain hex/base64-ish text
// without control or bidi spoofing characters.
func validTokenText(t string) bool {
	for _, r := range t {
		if unicode.IsControl(r) || isBidiControl(r) {
			return false
		}
	}
	return true
}
