// Package probe owns the process-wide launcher discovery cache and probe
// details. This file owns the login-shell discovery state: the list, the
// derived maps and paths, the freshness clock, the refresh ordering gate and
// the singleflight scan loop. The shell scan and output parsing stay in the
// node package and are injected as DiscoveryScanner, because they depend on
// the node's shell and launcher parsers.

package probe

import (
	"context"
	"log"
	"maps"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"golang.org/x/sync/singleflight"
)

// DiscoveryListTTL, DiscoveryRCCheck and DiscoveryRetry are the single source
// of the discovery freshness rules shared by the root executable book and tests.
const (
	DiscoveryListTTL = 10 * time.Minute
	DiscoveryRCCheck = time.Minute
	DiscoveryRetry   = time.Minute
)

// DiscoveryScan is one login-shell discovery result: the launcher list and the
// derived codex/settings/script/agy maps and canonical paths. The node package
// supplies it through DiscoveryScanner; the cache publishes the whole value.
type DiscoveryScan struct {
	list         []proto.Launcher
	settings     map[string]string
	scripts      map[string]string
	codex        map[string][]string
	codexAliases map[string]bool
	codexBin     string
	codexScript  string
	shellPath    string
	agyBin       string
	agyEnvs      map[string]map[string]string
}

// NewDiscoveryScan starts a scan result from the list, its --settings values and its wrapper scripts.
func NewDiscoveryScan(list []proto.Launcher, settings, scripts map[string]string) DiscoveryScan {
	return DiscoveryScan{list: list, settings: settings, scripts: scripts}
}

// WithCodex adds the argv of each codex launcher and which of them the shell itself defines.
func (s DiscoveryScan) WithCodex(argv map[string][]string, aliases map[string]bool) DiscoveryScan {
	s.codex, s.codexAliases = argv, aliases
	return s
}

// WithCodexPaths adds the canonical codex binary, its wrapper script and the login shell's PATH.
func (s DiscoveryScan) WithCodexPaths(bin, script, shellPath string) DiscoveryScan {
	s.codexBin, s.codexScript, s.shellPath = bin, script, shellPath
	return s
}

// WithAgy adds the agy binary and the environment of each Antigravity wrapper.
func (s DiscoveryScan) WithAgy(bin string, envs map[string]map[string]string) DiscoveryScan {
	s.agyBin, s.agyEnvs = bin, envs
	return s
}

// DiscoveryScanner runs one login-shell discovery and parses its framed output.
// The node package supplies it; the cache owner never shells out itself.
type DiscoveryScanner func(ctx context.Context) (DiscoveryScan, error)

// RCStampFunc reports the size and time stamp of the login shell startup files.
type RCStampFunc func() string

// Discovery is the private owner of launcher discovery state. Readers get
// independent copies; no caller holds the mutex.
type Discovery struct {
	mu        sync.Mutex
	now       func() time.Time
	scan      DiscoveryScan
	at        time.Time
	failed    bool
	rc        string
	rcAt      time.Time
	rcChecked time.Time

	generation  uint64
	gate        LauncherRefreshGate
	lookups     uint64
	invalidated uint64

	fetch    singleflight.Group
	fetching bool
}

// NewDiscovery builds an owner with the clock used for freshness and stamps.
// Product code passes time.Now; tests pass a controlled clock.
func NewDiscovery(now func() time.Time) *Discovery {
	if now == nil {
		now = time.Now
	}
	return &Discovery{now: now}
}

// DefaultDiscovery is the process-wide discovery cache.
var DefaultDiscovery = NewDiscovery(time.Now)

type discoveryResult struct {
	list        []proto.Launcher
	generation  uint64
	scanSeq     uint64
	invalidated uint64
	published   bool
}

// Refresh runs the ordered discovery state machine: observe the generation,
// reuse a fresh accepted list, otherwise start one scan per request group and
// publish only a scan that matches the current invalidation and ticket.
func (d *Discovery) Refresh(ctx context.Context, forced bool, scan DiscoveryScanner, stamp RCStampFunc, observer func()) ([]proto.Launcher, error) {
	d.mu.Lock()
	ticket := d.gate.Observe(d.generation)
	cached := slices.Clone(d.scan.list)
	fresh := d.freshLocked(d.now(), stamp)
	d.mu.Unlock()
	if !forced && fresh && cached != nil {
		return cached, nil
	}

	read := func() (any, error) {
		// A scan may have completed between the initial cache read and entry into the group.
		d.mu.Lock()
		inv := d.invalidated
		current := discoveryResult{
			list:        slices.Clone(d.scan.list),
			generation:  d.generation,
			scanSeq:     d.gate.PublishedScan(),
			invalidated: inv,
			published:   true,
		}
		fresh := d.freshLocked(d.now(), stamp)
		wrong := d.at.IsZero() // invalidated or made wrong by an rc edit: the login shell may now find more
		if current.list != nil && fresh && d.gate.Accepts(ticket, forced, current.generation, current.scanSeq) {
			d.mu.Unlock()
			return current, nil
		}
		if err := ctx.Err(); err != nil {
			d.mu.Unlock()
			return nil, err
		}
		scanSeq := d.gate.BeginScan()
		d.mu.Unlock()

		// Only a scan that has started outlives its caller. It can still populate the cache for a later ask.
		scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		rc := stamp() // before the read: an edit during it reads again
		result, err := scan(scanCtx)
		if err != nil {
			return nil, err
		}

		d.mu.Lock()
		published := d.invalidated == inv
		var evictProbe map[string]bool
		if published {
			evictProbe = make(map[string]bool, len(d.scan.scripts)+len(result.scripts)+1)
			for name := range d.scan.scripts {
				evictProbe[name] = true
			}
			for name := range result.scripts {
				evictProbe[name] = true
			}
			if d.scan.codexScript != "" || result.codexScript != "" || d.scan.codexBin != result.codexBin {
				evictProbe["codex"] = true
			}
			if wrong || !reflect.DeepEqual(d.scan.list, result.list) { // an unchanged background read keeps the misses
				d.lookups++
			}
			now := d.now()
			d.at = now
			d.scan = result
			d.failed, d.rc = false, rc
			d.rcAt, d.rcChecked = now, now
			d.generation++
			d.gate.MarkPublished(scanSeq)
		}
		current = discoveryResult{
			list:        result.list,
			generation:  d.generation,
			scanSeq:     scanSeq,
			invalidated: inv,
			published:   published,
		}
		d.mu.Unlock()
		if published && len(evictProbe) > 0 {
			DefaultLauncherCache.EvictMany(slices.Sorted(maps.Keys(evictProbe)))
		}
		return current, nil
	}

	return WaitSingleflightRefresh(ctx, &d.fetch, "shell", observer, read,
		func(err error) ([]proto.Launcher, error, bool) {
			if forced {
				return nil, err, false
			}
			list, outErr := d.lastList(err)
			return list, outErr, false
		},
		func(v any) ([]proto.Launcher, bool) {
			got := v.(discoveryResult)
			d.mu.Lock()
			accept := got.published && got.invalidated == d.invalidated &&
				d.gate.Accepts(ticket, forced, got.generation, got.scanSeq)
			if accept && forced { // a refresh looks again for what the login shell missed, also through another's read
				d.lookups++
			}
			d.mu.Unlock()
			return slices.Clone(got.list), accept
		},
	)
}

// CachedWithSettings returns independent copies of the last list and the
// Claude --settings map, starting one background refresh when the list is
// missing or stale and no refresh is running. changed receives the previous
// and new list after a successful background read.
func (d *Discovery) CachedWithSettings(scan DiscoveryScanner, stamp RCStampFunc, changed func(old, fresh []proto.Launcher)) ([]proto.Launcher, map[string]string) {
	d.mu.Lock()
	if (d.scan.list == nil || !d.freshLocked(d.now(), stamp)) && !d.fetching {
		d.fetching = true
		old := slices.Clone(d.scan.list)
		go func() {
			list, err := d.Refresh(context.Background(), false, scan, stamp, nil)
			if err == nil && changed != nil {
				changed(old, list)
			}
			d.mu.Lock()
			d.fetching = false
			d.mu.Unlock()
		}()
	}
	list := slices.Clone(d.scan.list)
	settings := maps.Clone(d.scan.settings)
	d.mu.Unlock()
	return list, settings
}

// CachedForRequest implements the launchers.list cache branch: an ordinary
// request may answer from cache-only, fresh or never-populated state; a
// forced refresh never reuses the list here.
func (d *Discovery) CachedForRequest(forced, cacheOnly bool, stamp RCStampFunc) (list []proto.Launcher, use bool) {
	if forced {
		return nil, false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if cacheOnly {
		return slices.Clone(d.scan.list), true
	}
	if d.freshLocked(d.now(), stamp) || !d.at.IsZero() {
		return slices.Clone(d.scan.list), true
	}
	return nil, false
}

// Invalidate clears the freshness and bumps the invalidation generation after
// local PATH/config changes. The probe detail epoch is invalidated here too,
// inside the owner.
func (d *Discovery) Invalidate() {
	d.mu.Lock()
	d.at = time.Time{}
	d.failed = false
	d.scan.shellPath = ""
	d.invalidated++
	d.mu.Unlock()
	DefaultLauncherCache.BumpEpoch()
}

// lastList answers a failed read with the last list kept for discoveryRetry.
func (d *Discovery) lastList(failed error) ([]proto.Launcher, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scan.list == nil {
		return nil, failed
	}
	log.Printf("node: %v; keeping the last %d launchers", failed, len(d.scan.list))
	d.at, d.failed = d.now(), true
	return slices.Clone(d.scan.list), nil
}

// freshLocked reports whether the cached list may be answered at now. It also
// re-checks the startup files at most every discoveryRCCheck and clears the
// timestamp when one changed. Caller holds d.mu.
func (d *Discovery) freshLocked(now time.Time, stamp RCStampFunc) bool {
	if !d.failed && d.rcAt.Equal(d.at) && now.Sub(d.rcChecked) >= DiscoveryRCCheck {
		d.rcChecked = now
		if stamp() != d.rc {
			d.at = time.Time{}
			return false
		}
	}
	ttl := DiscoveryListTTL
	if d.failed {
		ttl = DiscoveryRetry
	}
	return now.Sub(d.at) < ttl
}

// NeedsRefresh reports the force-refresh predicate used by native Agy account
// verification: explicit refresh, no successful read, a failed read, an expired
// list or a changed startup-file stamp.
func (d *Discovery) NeedsRefresh(rc string, explicit bool) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return explicit || d.at.IsZero() || d.failed || d.now().Sub(d.at) >= DiscoveryListTTL || rc != d.rc
}

// List returns an independent copy of the cached launcher list.
func (d *Discovery) List() []proto.Launcher {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.scan.list)
}

// Loaded reports whether a discovery has populated the cache.
func (d *Discovery) Loaded() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.at.IsZero()
}

// Settings returns the cached --settings value for one launcher.
func (d *Discovery) Settings(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.scan.settings[name]
}

// ScriptPath returns the wrapper script path for name, falling back to the
// canonical codex script for codex after a discovery.
func (d *Discovery) ScriptPath(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p := d.scan.scripts[name]; p != "" {
		return p
	}
	if name == "codex" && !d.at.IsZero() {
		return d.scan.codexScript
	}
	return ""
}

// CodexArgv returns an independent copy of the discovered argv for a codex alias.
func (d *Discovery) CodexArgv(name string) ([]string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	words, ok := d.scan.codex[name]
	if !ok {
		return nil, false
	}
	return append([]string(nil), words...), true
}

// CodexMap returns an independent copy of the codex argv map.
func (d *Discovery) CodexMap() map[string][]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneStringSliceMap(d.scan.codex)
}

// CodexAliasConfigured reports whether codex itself is an alias or otherwise
// appears in the codex provenance map.
func (d *Discovery) CodexAliasConfigured() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.scan.codexAliases == nil {
		// Test fixtures and a start before the first discovery carry no provenance map.
		_, configured := d.scan.codex["codex"]
		return configured
	}
	return d.scan.codexAliases["codex"]
}

// CodexCanonicalInfo returns whether discovery loaded, whether codex is a
// configured alias and the canonical codex path.
func (d *Discovery) CodexCanonicalInfo() (loaded, hasAlias bool, bin string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.at.IsZero(), d.scan.codexAliases["codex"], d.scan.codexBin
}

// CodexLookupInfo returns whether discovery loaded and the login-shell PATH.
func (d *Discovery) CodexLookupInfo() (loaded bool, shellPath string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return !d.at.IsZero(), d.scan.shellPath
}

// Counters returns the remembered-miss and invalidation counters used by the
// executable lookup book.
func (d *Discovery) Counters() (lookups, invalidated uint64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lookups, d.invalidated
}

// AgyEnv returns an independent copy of one agy wrapper environment.
func (d *Discovery) AgyEnv(name string) (map[string]string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	env, ok := d.scan.agyEnvs[name]
	if !ok {
		return nil, false
	}
	return maps.Clone(env), true
}

// AgyEnvs returns an independent copy of the Antigravity wrapper environments.
func (d *Discovery) AgyEnvs() map[string]map[string]string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneNestedStringMap(d.scan.agyEnvs)
}

// AgySnapshot returns the agy binary, the rc stamp captured with it and the
// verified discovery snapshot inputs in one locked read. ready is false before a
// successful read or after a failed one.
func (d *Discovery) AgySnapshot() (bin, rc string, ready bool, list []proto.Launcher, scripts map[string]string, envs map[string]map[string]string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ready = !d.at.IsZero() && !d.failed
	return d.scan.agyBin, d.rc, ready, slices.Clone(d.scan.list), maps.Clone(d.scan.scripts), cloneNestedStringMap(d.scan.agyEnvs)
}

// AgyCanonicalState reports whether the canonical agy row is unusable for the
// canonical-shell decision: no successful read, a failed read, an on-PATH
// wrapper script, or the shell taking agy itself.
func (d *Discovery) AgyCanonicalState(name string) (failed, shellTaken bool, bin string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	failed = d.at.IsZero() || d.failed || d.scan.scripts[name] != ""
	_, proxySafe := d.scan.agyEnvs[name]
	bin = d.scan.agyBin
	if !failed && !proxySafe {
		for _, l := range d.scan.list {
			if l.Name == name && l.Agent == name && l.Source == "zshrc" && !l.RuntimeFallback {
				shellTaken = true
				break
			}
		}
	}
	return failed, shellTaken, bin
}

// AgentType returns the agent type of a discovered launcher name.
func (d *Discovery) AgentType(name string) (string, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.scan.list {
		if l.Name == name && l.Agent != "" {
			return l.Agent, true
		}
	}
	return "", false
}

// ModelOf returns the discovered model for a launcher name.
func (d *Discovery) ModelOf(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.scan.list {
		if l.Name == name {
			return l.Model
		}
	}
	return ""
}

// StampScriptPaths returns the wrapper scripts the shell stamp must watch for
// one launcher, including the canonical codex script.
func (d *Discovery) StampScriptPaths(launcher string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var paths []string
	if p := d.scan.scripts[launcher]; p != "" {
		paths = append(paths, p)
	}
	if launcher == "codex" && d.scan.codexScript != "" {
		paths = append(paths, d.scan.codexScript)
	}
	return paths
}

// SecretLaunch returns the source and wrapper script of the non-external,
// agent-less launcher named launcher, when discovery knows it.
func (d *Discovery) SecretLaunch(name string) (source, script string, found bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, l := range d.scan.list {
		if l.Name != name || l.Agent != "" || l.External != nil {
			continue
		}
		return l.Source, d.scan.scripts[name], true
	}
	return "", "", false
}

func cloneStringSliceMap(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func cloneNestedStringMap(in map[string]map[string]string) map[string]map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]map[string]string, len(in))
	for k, v := range in {
		out[k] = maps.Clone(v)
	}
	return out
}

// ScriptFileProber supplies the wrapper-script path part of Prober from the
// discovery owner, so node-side adapters only provide the machine-specific
// fingerprint and probe execution.
type ScriptFileProber struct{}

// ScriptFile returns the discovered wrapper script path for name.
func (ScriptFileProber) ScriptFile(name string) string {
	return DefaultDiscovery.ScriptPath(name)
}
