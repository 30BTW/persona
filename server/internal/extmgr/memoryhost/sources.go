package memoryhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/memoryrpc"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Memory sources (docs/extensions/extensions.md "Memory sources", #13532, #13586): a memory extension's
// memory_sources contribution answers memory.entries, read here for the assistant's memory assembler, which maps the
// pages (memoryExtensionBatchOf) and decides which entries reach which scene. Every call is bounded, every page's own
// fields are checked before any of it is used, and an extension whose read fails gives no entries this time: never its
// text instead. Once an extension declares the contribution (extension.DeclaresMemorySources), its text outlets are
// no longer delivered directly: its assistant instructions (extensionInstructions), its project and Inbox context
// (projectContext, inboxContext), its connectors' read tools in the assistant's conversations (memoryWithheld), its
// own MCP servers in the assistant (assistantMCPServers) and the skills in its data directory (extensionSkills).

type MemoryReadBounds = extwire.MemoryReadBounds

// MemoryTimeoutScope re-exports the caller-budget attribution carried by bounds.
type MemoryTimeoutScope = extwire.MemoryTimeoutScope

const (
	MemoryTimeoutScopeUnspecified = extwire.MemoryTimeoutScopeUnspecified
	MemoryTimeoutScopeMain        = extwire.MemoryTimeoutScopeMain
	MemoryTimeoutScopeSearch      = extwire.MemoryTimeoutScopeSearch
)

// MemorySourceRead adds the host revocation check to the cross-manager result.
type MemorySourceRead extwire.MemorySourceRead

// DefaultMemoryReadBounds bounds the complete provider read before caching or assembly.
func DefaultMemoryReadBounds() MemoryReadBounds {
	return MemoryReadBounds{
		PageLimit: 200, MaxPages: 250, ReadTimeout: 2 * time.Minute,
		TotalMost: 128 << 20, CallTimeout: 10 * time.Second, AnswerMost: 1 << 20,
	}
}

// The bounds of one page as memory.schema.json states them: a page's own fields beyond them fail the answer.
const (
	memoryPageEntriesMost = memoryrpc.PageEntriesMost
	memoryAfterMost       = memoryrpc.AfterMost
)

type memorySourceKey struct {
	extension    string
	contribution string
}

type memoryScopeBackoff struct {
	failures   int
	retryAt    time.Time
	probing    bool
	probeOrder uint64
	settled    uint64
}

type memorySourceState struct {
	runtime           Runtime
	procGen           uint64
	epoch             uint64
	lifetime          context.Context
	cancel            context.CancelFunc
	nextRead, settled uint64
	failures          int
	retryAt           time.Time
	probing           bool
	probeOrder        uint64
	// timeouts holds independent caller-budget backoff per MemoryTimeoutScope.
	timeouts map[MemoryTimeoutScope]*memoryScopeBackoff
}

type Tracker struct {
	mu      sync.Mutex
	entries map[memorySourceKey]*memorySourceState
	engines *Config

	now            func() time.Time
	openCaller     func(extension string) Caller
	generationOf   func(Runtime) uint64
	policyRevision uint64
	sceneLifetime  context.Context
	cancelScene    context.CancelFunc

	// methodMu guards optional-method downgrades and confirmations, keyed by process generation.
	methodMu    sync.Mutex
	methodCache map[memoryMethodCacheKey]memoryMethodCacheState
}

// Uncached v1 scene reads have no pool lease. Invalidate them on a
// configuration or policy change while the request is in flight.
// Both methods run under mu.
func (t *Tracker) sceneContext() context.Context {
	if t.sceneLifetime == nil {
		t.sceneLifetime, t.cancelScene = context.WithCancel(context.Background())
	}
	return t.sceneLifetime
}

func (t *Tracker) invalidateScenes() {
	if t.cancelScene != nil {
		t.cancelScene()
		t.sceneLifetime, t.cancelScene = nil, nil
	}
}

func (t *Tracker) fence(revision uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if revision > t.policyRevision {
		t.invalidateScenes()
		for _, st := range t.entries {
			st.cancel()
		}
		t.entries = nil
		t.policyRevision = revision
	}
}

func (t *Tracker) procGeneration(hp Runtime) uint64 {
	if t.generationOf != nil {
		return t.generationOf(hp)
	}
	if hp == nil || hp.MemoryProcess() == nil {
		return 0
	}
	return hp.MemoryProcess().Generation()
}

func (t *Tracker) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

func (t *Tracker) DropExtension(ids ...string) {
	t.mu.Lock()
	t.invalidateScenes()
	for key := range t.entries {
		if slices.Contains(ids, key.extension) {
			t.entries[key].cancel()
			delete(t.entries, key)
		}
	}
	t.mu.Unlock()
	// Take the method cache lock only after releasing the entry lock.
	t.dropMethods(ids...)
}

func (t *Tracker) markProcessUp(hp Runtime, keys []memorySourceKey) {
	procGen := t.procGeneration(hp)
	if procGen == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	changed := false
	for _, key := range keys {
		st := t.entries[key]
		if st == nil || (st.runtime == hp && st.procGen == procGen) {
			continue
		}
		if st.runtime == hp && st.procGen == 0 {
			st.procGen = procGen
			continue
		}
		t.sourceState(key, hp, procGen, st.epoch)
		changed = true
	}
	if changed {
		t.invalidateScenes()
	}
}

// sourceState is called with mu held. A new run or settings revision owns
// its own circuit breaker.
func (t *Tracker) sourceState(key memorySourceKey, hp Runtime, procGen, epoch uint64) *memorySourceState {
	st := t.entries[key]
	if st != nil && st.runtime == hp && st.procGen == procGen && st.epoch == epoch {
		return st
	}
	if st != nil {
		st.cancel()
	}
	lifetime, cancel := context.WithCancel(context.Background())
	st = &memorySourceState{runtime: hp, procGen: procGen, epoch: epoch, lifetime: lifetime, cancel: cancel}
	if t.entries == nil {
		t.entries = map[memorySourceKey]*memorySourceState{}
	}
	t.entries[key] = st
	return st
}

type memoryReadLease struct {
	state       *memorySourceState
	ctx         context.Context
	order       uint64
	scope       MemoryTimeoutScope
	scopeState  *memoryScopeBackoff
	sharedProbe bool
	scopeProbe  bool
}

func (t *Tracker) beginRead(key memorySourceKey, hp Runtime, gen, epoch uint64, cfg *Config, scene bool, scope MemoryTimeoutScope, current func() bool) (memoryReadLease, error) {
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.engines != cfg || !current() {
		return memoryReadLease{}, ErrSourceChanged
	}
	prev := t.entries[key]
	restarted := prev != nil && (prev.runtime != hp || prev.procGen != gen)
	if scene && cfg == nil && (prev == nil || restarted || prev.epoch != epoch) {
		return memoryReadLease{ctx: t.sceneContext()}, nil
	}
	st := t.sourceState(key, hp, gen, epoch)
	lease := memoryReadLease{state: st, ctx: st.lifetime, scope: scope}
	// Evaluate the shared breaker and the caller-budget scope without mutating
	// probe state. Only after both admit a read are probe slots claimed, so a
	// rejected scope read never leaves the shared probing flag set.
	sharedBlocked := !st.retryAt.IsZero() && (now.Before(st.retryAt) || st.probing)
	sharedDue := !st.retryAt.IsZero() && !now.Before(st.retryAt) && !st.probing
	var scopeState *memoryScopeBackoff
	scopeBlocked, scopeDue := false, false
	if scope != MemoryTimeoutScopeUnspecified {
		scopeState = st.timeoutState(scope)
		lease.scopeState = scopeState
		scopeBlocked = !scopeState.retryAt.IsZero() && (now.Before(scopeState.retryAt) || scopeState.probing)
		scopeDue = !scopeState.retryAt.IsZero() && !now.Before(scopeState.retryAt) && !scopeState.probing
	}
	if sharedBlocked || scopeBlocked {
		return lease, ErrSourceBackoff
	}
	if sharedDue {
		st.probing = true
		lease.sharedProbe = true
	}
	if scopeDue {
		scopeState.probing = true
		lease.scopeProbe = true
	}
	st.nextRead++
	lease.order = st.nextRead
	if lease.sharedProbe {
		st.probeOrder = lease.order
	}
	if lease.scopeProbe && lease.scopeState != nil {
		lease.scopeState.probeOrder = lease.order
	}
	return lease, nil
}

func (st *memorySourceState) timeoutState(scope MemoryTimeoutScope) *memoryScopeBackoff {
	if st.timeouts == nil {
		st.timeouts = map[MemoryTimeoutScope]*memoryScopeBackoff{}
	}
	s := st.timeouts[scope]
	if s == nil {
		s = &memoryScopeBackoff{}
		st.timeouts[scope] = s
	}
	return s
}

// timeoutBackoffDelay mirrors the shared breaker's exponential schedule.
func timeoutBackoffDelay(failures int) time.Duration {
	delay := time.Second << min(failures-memoryFailuresBeforeBackoff, 6)
	return min(delay, time.Minute)
}

// scopeLabel renders an in-process timeout scope for logs.
func scopeLabel(scope MemoryTimeoutScope) string {
	if scope == "" {
		return "unspecified"
	}
	return string(scope)
}

func (t *Tracker) finishRead(lease memoryReadLease, read MemorySourceRead, tried bool, parentErr error) {
	now := t.clock()
	t.mu.Lock()
	defer t.mu.Unlock()
	st := lease.state
	if lease.order == 0 {
		return
	}
	releaseSharedProbe := func() {
		if lease.sharedProbe && st.probeOrder == lease.order {
			st.probing = false
		}
	}
	releaseScopeProbe := func() {
		if lease.scopeProbe && lease.scopeState != nil && lease.scopeState.probeOrder == lease.order {
			lease.scopeState.probing = false
		}
	}
	// A source-lifetime fence invalidates the read. Release only the probes this
	// lease owns and never account for its outcome.
	if lease.ctx.Err() != nil {
		releaseSharedProbe()
		releaseScopeProbe()
		return
	}
	deadline := errors.Is(parentErr, context.DeadlineExceeded)
	canceled := errors.Is(parentErr, context.Canceled)
	// A caller deadline in a named scope belongs to that scope's breaker only.
	scopeTimeout := deadline && lease.scope != MemoryTimeoutScopeUnspecified
	accounted := tried && !canceled

	// Scope ordering is independent of the shared watermark: a handoff timeout
	// or a later read in another scope must never make this scope's outcome
	// look stale. Each scope only accepts a newer order than its own settled.
	if ss := lease.scopeState; ss != nil && lease.order > ss.settled {
		switch {
		case scopeTimeout:
			ss.settled = lease.order
			ss.failures++
			if ss.failures >= memoryFailuresBeforeBackoff {
				ss.retryAt = now.Add(timeoutBackoffDelay(ss.failures))
			}
		case accounted && read.Err == nil:
			ss.settled = lease.order
			ss.failures, ss.retryAt = 0, time.Time{}
		case accounted && !deadline && read.Err != nil:
			// A real error closes this scope's order without adding a timeout
			// count; the shared breaker below owns the failure.
			ss.settled = lease.order
		}
	}

	// The shared settled watermark advances only on outcomes the shared
	// breaker counts (success or a real connection/protocol error). Exempt
	// handoff deadlines, canceled reads and reads that never ran leave it
	// untouched, so a later-finishing earlier read is not shadowed.
	if accounted && !scopeTimeout && lease.order > st.settled {
		switch {
		case deadline:
			// An unattributed caller budget (handoff/pool read) is exempt.
		case read.Err == nil:
			st.settled = lease.order
			st.failures, st.retryAt = 0, time.Time{}
		default:
			st.settled = lease.order
			st.failures++
			if st.failures >= memoryFailuresBeforeBackoff {
				st.retryAt = now.Add(timeoutBackoffDelay(st.failures))
			}
		}
	}
	releaseSharedProbe()
	releaseScopeProbe()
}

var memorySourceGeneration atomic.Uint64

// memorySourcesChanged is told by changed: the memory sources are read again at the next assembly.
func memorySourcesChanged() { memorySourceGeneration.Add(1) }

// ConfigChanged invalidates active reads for the changed extension and bumps the configuration generation.
func (ps *Sources) ConfigChanged(c extension.Change) {
	if ps != nil {
		if c.Old != nil && c.Old.Record.ID != "" && c.Old.Record.ID != c.ID {
			ps.tracker.DropExtension(c.ID, c.Old.Record.ID)
		} else {
			ps.tracker.DropExtension(c.ID)
		}
	}
	memorySourcesChanged()
}

// MemorySourcesGeneration tracks configuration and purge changes across a read.
func (h *Service) MemorySourcesGeneration() uint64 {
	if h.started() && h.sources != nil {
		ps := h.sources
		ps.tracker.fence(memorypurge.Revision())
		ps.tracker.mu.Lock()
		for key, st := range ps.tracker.entries {
			if !ps.memorySourceCurrent(key.extension, st.runtime, st.epoch, st.procGen) {
				st.cancel()
				delete(ps.tracker.entries, key)
				memorySourcesChanged()
			}
		}
		ps.tracker.mu.Unlock()
	}
	return memorySourceGeneration.Load() + memorypurge.Revision()
}

// Changed accepts legacy notifications. Reads fetch current entries on demand.
func (*Sources) Changed(Runtime, *extension.Extension, json.RawMessage) {}

func (ps *Sources) SourceUp(hp Runtime, p *extension.Extension) {
	if ps == nil || hp == nil || p == nil || ps.get(p.Record.ID) != hp || !ps.sameRevision(ps.registry.SnapshotExact(p.Record.ID), p) || !extension.DeclaresMemorySources(p) {
		return
	}
	var keys []memorySourceKey
	for _, src := range ps.registry.MemorySources() {
		if src.On && src.Extension == p.Record.ID {
			keys = append(keys, memorySourceKey{extension: src.Extension, contribution: src.Contribution})
		}
	}
	if len(keys) > 0 {
		ps.tracker.markProcessUp(hp, keys)
	}
}

// errMemoryNotStarted is the one read before the extensions have started: nothing can be told yet, so the caller asks
// again soon rather than keeping "no memory sources".
var errMemoryNotStarted = errors.New("the extensions have not started")

var (
	ErrSourceChanged = errors.New("the memory source changed during the read")
	ErrSourceBackoff = errors.New("the memory source is backing off")
)

const memoryFailuresBeforeBackoff = 2

type memorySceneRead struct {
	wire.MemoryEntriesParams
	includeAssistantOnly bool
}

// MemorySourceReads reads active unfiltered v1 sources on demand, ordered by extension id.
func (h *Service) MemorySourceReads(ctx context.Context, b MemoryReadBounds) []MemorySourceRead {
	return h.memoryReads(ctx, b, nil, false)
}

// MemorySceneReads asks for candidates.
// The assembler checks visibility for both paths and matches the unfiltered fallback locally.
func (h *Service) MemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams) []MemorySourceRead {
	return h.memoryReads(ctx, b, &memorySceneRead{MemoryEntriesParams: scene}, false)
}

// PrimaryMemorySceneReads sends a query only to the selected primary engine.
func (h *Service) PrimaryMemorySceneReads(ctx context.Context, b MemoryReadBounds, scene wire.MemoryEntriesParams, includeAssistantOnly bool) []MemorySourceRead {
	return h.memoryReads(ctx, b, &memorySceneRead{MemoryEntriesParams: scene, includeAssistantOnly: includeAssistantOnly}, true)
}

func (h *Service) memoryReads(ctx context.Context, b MemoryReadBounds, scene *memorySceneRead, primaryOnly bool) []MemorySourceRead {
	if !h.started() {
		return []MemorySourceRead{{Err: errMemoryNotStarted}}
	}
	if h.sources == nil {
		return nil
	}
	ps := h.sources
	st := memorypurge.StoreOf(h.store)
	var ledger assistantwire.PurgeLedger
	if st != nil {
		var err error
		ledger, err = memorypurge.Load(ctx, st)
		if err != nil {
			return []MemorySourceRead{{Err: err}}
		}
	}
	if scene == nil {
		h.MemorySourcesGeneration()
	} else {
		ps.tracker.fence(memorypurge.Revision())
	}
	purgeRevision := memorypurge.Revision()
	cfg, targets := ps.memoryEngineTargets(primaryOnly)
	if cfg != nil && scene == nil {
		return nil
	}
	results := make([]memoryReadResult, len(targets))
	var work sync.WaitGroup
	for i, target := range targets {
		read := func() {
			if st != nil && !ps.memoryPurgeReadAllowed(ledger, target) {
				results[i] = memoryReadResult{read: MemorySourceRead{
					Extension: target.source.Extension, Contribution: target.source.Contribution,
					Name: target.source.ExtensionName, Err: memorypurge.ErrRevoked,
				}}
				return
			}
			results[i] = ps.readMemorySource(ctx, b, scene, cfg, target)
		}
		if cfg == nil {
			read()
		} else {
			work.Go(read)
		}
	}
	work.Wait()
	budget := 0
	if cfg != nil {
		budget = cfg.MaxBytes
	}
	out := make([]MemorySourceRead, 0, len(results))
	for i, result := range results {
		r := result.read
		if r.Err == nil && !ps.validMemoryRead(result) {
			r.Err = ErrSourceChanged
		}
		if r.Err != nil {
			r.Pages, r.Drops = nil, nil
			switch {
			case errors.Is(r.Err, ErrSourceBackoff):
				// A skipped source is otherwise invisible: record the reason with
				// extension/contribution/scope only, never entry text or query content.
				ps.logf("plugin %s contribution %s scope %s: memory.entries skipped: source backing off",
					r.Extension, r.Contribution, scopeLabel(b.TimeoutScope))
			case errors.Is(r.Err, ErrReadNotGranted):
			case cfg == nil:
				ps.logf("plugin %s: memory.entries: none of its entries used this time: %v", r.Extension, r.Err)
			default:
				ps.logf("plugin %s: memory.entries: configured source unavailable", r.Extension)
			}
		} else if cfg != nil {
			budget -= trimMemoryEngineRead(&r, scene.Space, min(budget, targets[i].binding.MaxBytes), !primaryOnly, primaryOnly && b.TimeoutScope == extwire.MemoryTimeoutScopeSearch)
		}
		if len(r.Drops) > 0 {
			ps.logf("plugin %s: memory.entries: ignored undecodable applicability dimensions (entries kept): %s",
				r.Extension, memoryDropsSummary(r.Drops))
		}
		out = append(out, r)
	}
	if st != nil {
		err := memorypurge.Check(ctx, st, ledger.Epoch)
		if memorypurge.Revision() != purgeRevision || err != nil {
			// Never return pages after a failed fence. Preserve a scene deadline
			// separately so the caller can retain its independently fenced local pool.
			if scene != nil && !primaryOnly && ctx.Err() == context.DeadlineExceeded && errors.Is(err, context.DeadlineExceeded) && memorypurge.Revision() == purgeRevision && !slices.ContainsFunc(out, MemorySourceRead.Revoked) {
				return []MemorySourceRead{{Err: context.DeadlineExceeded}}
			}
			return []MemorySourceRead{{Err: memorypurge.ErrRevoked}}
		}
	}
	return out
}

func (ps *Sources) memoryPurgeReadAllowed(ledger assistantwire.PurgeLedger, target memoryEngineTarget) bool {
	p := ps.registry.Snapshot(target.source.Extension)
	for _, candidate := range memoryPurgeTargets(p) {
		if candidate.Dataset == target.source.Contribution {
			if target.binding != nil {
				candidate.Dataset = target.binding.Dataset
			} else {
				// An unscoped read could expose any fenced dataset on this installation.
				for _, writer := range ledger.Installations {
					if writer.Installation == candidate.Installation && memorypurge.TargetBlocked(ledger, writer) {
						return false
					}
				}
			}
			return !memorypurge.TargetBlocked(ledger, candidate)
		}
	}
	return false
}

var ErrReadNotGranted = errors.New("memory read is outside the grant")

type memoryReadResult struct {
	read              MemorySourceRead
	hp                Runtime
	epoch, generation uint64
	lease             memoryReadLease
}

func memoryRuntimeEpoch(hp Runtime, epoch uint64) bool {
	return hp == nil || hp.MemoryEpoch() == nil || *hp.MemoryEpoch() == epoch
}

func (ps *Sources) memorySourceCurrent(id string, hp Runtime, epoch, gen uint64) bool {
	return !ps.registry.SettingsMoved(id, epoch) && ps.lookup(id) == hp && ps.tracker.procGeneration(hp) == gen
}

func (ps *Sources) validMemoryRead(r memoryReadResult) bool {
	return r.lease.ctx != nil && r.lease.ctx.Err() == nil && ps.memorySourceCurrent(r.read.Extension, r.hp, r.epoch, r.generation)
}

func (ps *Sources) readMemorySource(ctx context.Context, b MemoryReadBounds, scene *memorySceneRead, cfg *Config, target memoryEngineTarget) (out memoryReadResult) {
	src, binding := target.source, target.binding
	r := &out.read
	*r = MemorySourceRead{Extension: src.Extension, Contribution: src.Contribution, Name: src.ExtensionName}
	p, epoch := ps.registry.SnapshotExactWithSettingsEpoch(src.Extension)
	if p == nil || epoch&1 != 0 || !p.Record.Enabled || p.Problem != "" ||
		p.Manifest == nil || !slices.Contains(p.Manifest.Items("memory_sources"), src.Contribution) {
		r.Err = ErrSourceChanged
		return out
	}
	if binding != nil {
		r.Dataset = binding.Dataset
		if !allows(*binding, p, scene) {
			r.Err = ErrReadNotGranted
			return out
		}
		b.ReadTimeout = engineReadTimeout(b, *binding)
	}
	callCtx, cancel := context.WithTimeout(ctx, b.ReadTimeout)
	defer cancel()
	out.hp, out.epoch = ps.lookup(src.Extension), epoch
	if !memoryRuntimeEpoch(out.hp, epoch) {
		r.Err = ErrSourceChanged
		return out
	}
	startCtx, stopStart := context.WithTimeout(callCtx, b.CallTimeout)
	caller, gen, capabilities, err := ps.tracker.processCaller(out.hp, src.Extension, startCtx)
	stopStart()
	if err != nil {
		r.Err = err
		return out
	}
	out.generation = gen
	key := memorySourceKey{extension: src.Extension, contribution: src.Contribution}
	out.lease, r.Err = ps.tracker.beginRead(key, out.hp, gen, epoch, cfg, scene != nil, b.TimeoutScope, func() bool {
		return ps.memorySourceCurrent(key.extension, out.hp, epoch, gen)
	})
	lease := out.lease
	if r.Err != nil || !ps.validMemoryRead(out) {
		if r.Err == nil {
			r.Err = ErrSourceChanged
		}
		return out
	}
	readCtx, stop := memoryReadContext(callCtx, lease.ctx)
	defer stop()
	if process, ok := caller.(memoryProcessCaller); ok {
		var bound bool
		readCtx, stop, bound = process.proc.BindRun(readCtx)
		if !bound || process.proc.Generation() != gen {
			r.Err = ErrSourceChanged
			return out
		}
		defer stop()
	}
	caller = fencedMemoryCaller{caller, func() bool { return ps.validMemoryRead(out) }}
	tried := false
	switch {
	case binding != nil:
		tried = readMemoryEngine(readCtx, caller, capabilities, b, *binding, *scene, r)
	case scene != nil && out.hp != nil && ps.tracker.readScene(readCtx, out.hp, gen, caller, b, scene.MemoryEntriesParams, r):
		tried = true
	default:
		tried = true
		r.Pages, _, r.Err = readMemoryQueryCounted(readCtx, caller, &wire.MemoryEntriesParams{Contribution: src.Contribution}, b, &r.Drops)
	}
	if binding == nil && scene == nil && gen == 0 && r.Err == nil {
		ps.tracker.mu.Lock()
		cur := ps.tracker.procGeneration(out.hp)
		if lease.ctx.Err() == nil && memoryrpc.InitialProcReady(gen, lease.state.procGen, cur) {
			lease.state.procGen, out.generation = cur, cur
		}
		ps.tracker.mu.Unlock()
	}
	if !ps.validMemoryRead(out) {
		r.Err = ErrSourceChanged
		return out
	}
	ps.tracker.finishRead(lease, *r, tried, ctx.Err())
	return out
}

// readScene returns false to restart at the beginning of the unfiltered pool.
// Capability belongs to a running extension, across all of its contributions.
func (t *Tracker) readScene(ctx context.Context, hp Runtime, gen uint64, caller Caller, b MemoryReadBounds, p wire.MemoryEntriesParams, r *MemorySourceRead) bool {
	if old := hp.MemorySignals().legacy.Load(); old != nil && *old == gen {
		return false
	}
	memoryrpc.PrepareSceneParams(&p, r.Contribution)
	r.Pages, r.Err = readMemoryQuery(ctx, caller, &p, b, &r.Drops)
	if t.procGeneration(hp) != gen {
		r.Pages = nil
		r.Err = errors.New("memory source restarted")
		return true
	}
	if r.Err == nil {
		r.SceneMatched = strings.TrimSpace(p.Query) != ""
		return true
	}
	// An invalid cursor or a rejected value is not a capability signal.
	// Retry from the pool this turn, but probe again next turn.
	if p.After == "" && strings.Contains(strings.ToLower(r.Err.Error()), "unknown field") {
		hp.MemorySignals().legacy.Store(&gen)
	}
	r.Err, r.Pages, r.Drops = nil, nil, nil
	return false
}

// Caller is the program a contribution's calls go to (a *host.Proc; a test's).
type Caller interface {
	Call(ctx context.Context, method string, params, out any) error
}

type fencedMemoryCaller struct {
	Caller
	current func() bool
}

func (c fencedMemoryCaller) Call(ctx context.Context, method string, params, out any) error {
	if !c.current() {
		return ErrSourceChanged
	}
	return c.Caller.Call(ctx, method, params, out)
}

// readMemoryPages follows the contribution's existing opaque cursors until the source ends. A failed page, repeated
// cursor or exhausted resource budget fails the whole read: never return a partial result.
// readMemoryPages follows the contribution's cursors without collecting
// dimension diagnostics (tests and callers that do not log them).
func readMemoryPages(ctx context.Context, proc Caller, contribution string, b MemoryReadBounds) ([]wire.MemoryEntriesResult, error) {
	return readMemoryPagesCollect(ctx, proc, contribution, b, nil)
}

// readMemoryPagesCollect is readMemoryPages plus aggregate JSON dimension
// counters when drops is non-nil.
func readMemoryPagesCollect(ctx context.Context, proc Caller, contribution string, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, error) {
	return readMemoryQuery(ctx, proc, &wire.MemoryEntriesParams{Contribution: contribution}, b, drops)
}

func readMemoryQuery(ctx context.Context, proc Caller, p *wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, error) {
	pages, _, err := readMemoryQueryCounted(ctx, proc, p, b, drops)
	return pages, err
}

func readMemoryQueryCounted(ctx context.Context, proc Caller, p *wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) ([]wire.MemoryEntriesResult, int, error) {
	ctx, cancel := context.WithTimeout(ctx, b.ReadTimeout)
	defer cancel()
	var pages []wire.MemoryEntriesResult
	sent := map[string]bool{}
	after, total := "", 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, len(pages), fmt.Errorf("incomplete memory read: %w", err)
		}
		p.Limit, p.After = b.PageLimit, after
		page, size, err := memoryPage(ctx, proc, *p, b, drops)
		if err != nil {
			return nil, len(pages), err
		}
		total += size
		if total > b.TotalMost {
			return nil, len(pages), fmt.Errorf("incomplete memory read: answers over %d bytes", b.TotalMost)
		}
		pages = append(pages, page)
		if !page.HasMore || page.After == "" {
			return pages, len(pages), nil
		}
		if b.MaxPages > 0 && len(pages) >= b.MaxPages {
			return nil, len(pages), fmt.Errorf("incomplete memory read: over %d pages", b.MaxPages)
		}
		if sent[page.After] {
			return nil, len(pages), errors.New("incomplete memory read: repeated cursor")
		}
		sent[page.After] = true
		after = page.After
	}
}

// memoryPage is one memory.entries call within b.CallTimeout, its answer checked (memoryPageOf).
func memoryPage(ctx context.Context, proc Caller, params wire.MemoryEntriesParams, b MemoryReadBounds, drops *map[string]int) (wire.MemoryEntriesResult, int, error) {
	cctx, cancel := context.WithTimeout(ctx, b.CallTimeout)
	defer cancel()
	raw, err := buswire.Call(cctx, proc, extwire.MemoryEntriesMethod, params)
	if err != nil {
		var re *rpc.Error
		switch {
		case ctx.Err() != nil:
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("canceled: %w", ctx.Err())
		case cctx.Err() != nil:
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("no answer in %s", b.CallTimeout)
		case errors.Is(err, errSharedProjectsUnsupported):
			return wire.MemoryEntriesResult{}, 0, errSharedProjectsUnsupported
		case errors.As(err, &re):
			return wire.MemoryEntriesResult{}, 0, fmt.Errorf("%s: %s", re.Code, responseWords(re.Message))
		}
		return wire.MemoryEntriesResult{}, 0, errors.New(responseWords(err.Error()))
	}
	v2, negotiated := proc.(memoryV2Caller)
	if !negotiated {
		page, err := memoryPageOfCollect(raw, b.AnswerMost, drops)
		return page, len(raw), err
	}
	page, err := decodeMemoryPage(raw, b.AnswerMost, drops, &params, v2.includeAssistantOnly)
	page.AllSharedProjects = params.AllSharedProjects
	return page, len(raw), err
}

// memoryPageOf is raw as a page: refused whole when it is over most bytes or its own fields (entries as an array of at
// most 500, tagged, has_more, after of at most 512 characters, standing_bytes of at least 0) do not hold to the schema. An entry that is not an
// entry object is dropped alone; memoryExtensionBatchOf (the assistant's) checks the rest of each entry's rules.
func memoryPageOf(raw json.RawMessage, most int) (wire.MemoryEntriesResult, error) {
	return memoryrpc.DecodePage(raw, most, nil)
}

// memoryPageOfCollect is memoryPageOf plus aggregate counters for applicability
// blocks whose JSON shape cannot decode. The blocks are first taken as raw
// messages, so one wrong-typed dimension never fails the entry's outer decode.
func memoryPageOfCollect(raw json.RawMessage, most int, drops *map[string]int) (wire.MemoryEntriesResult, error) {
	return decodeMemoryPage(raw, most, drops, nil, false)
}

func decodeMemoryPage(raw json.RawMessage, most int, drops *map[string]int, params *wire.MemoryEntriesParams, owner bool) (wire.MemoryEntriesResult, error) {
	if params == nil {
		return memoryrpc.DecodePage(raw, most, drops)
	}
	return memoryrpc.DecodePageFiltered(raw, most, drops, func(data json.RawMessage, w *wire.MemoryEntry) bool {
		var labels memoryEntryJSON
		if json.Unmarshal(data, &labels) != nil {
			return false
		}
		labels.SourceRef, labels.OriginSpace, labels.Categories = w.SourceRef, w.OriginSpace, w.Categories
		if !labels.allowed(*params, owner) {
			return false
		}
		if params.AllSharedProjects && labels.Project != "" && !strings.HasPrefix(w.SourceRef, "project:") {
			// Shared document references do not encode a slug. Require a matching
			// location so the host can check the label against the live document.
			var location struct {
				Where *wire.MemoryWhere `json:"where"`
			}
			if json.Unmarshal(data, &location) != nil || location.Where == nil || location.Where.Mode != "limited" || len(location.Where.Places) != 1 {
				return false
			}
			place := location.Where.Places[0]
			if place.Kind != "project" || string(place.ID) != labels.Project {
				return false
			}
		}
		if labels.Space != "" {
			w.OriginSpace = labels.Space
		}
		w.OriginSpace = mainSpace(w.OriginSpace)
		return true
	})
}

type memoryEntryJSON struct {
	Space       string   `json:"space"`
	Project     string   `json:"project"`
	Visibility  string   `json:"visibility"`
	SourceRef   string   `json:"-"`
	OriginSpace string   `json:"-"`
	Categories  []string `json:"-"`
}

// Check v2 labels before converting to the legacy wire entry. Older replies
// still pass through the source and applicability checks in Assistant.
func (e memoryEntryJSON) allowed(p wire.MemoryEntriesParams, owner bool) bool {
	owner = owner && mainSpace(p.Space) == ""
	if e.Space != "" && (mainSpace(e.Space) != mainSpace(p.Space) || e.OriginSpace != "" && mainSpace(e.Space) != mainSpace(e.OriginSpace)) {
		return false
	}
	if p.AllSharedProjects {
		if owner || mainSpace(p.Space) != "" || len(p.Projects) != 0 || ext.NormalizeMemoryVisibility(e.Visibility) != ext.MemoryShared || len(e.Categories) != 0 {
			return false
		}
	} else if e.Project != "" && !(owner && len(p.Projects) == 0) && !slices.Contains(p.Projects, e.Project) {
		return false
	}
	if !owner && strings.HasPrefix(e.SourceRef, "project:") {
		// Historical project summaries were private. Never promote a legacy
		// response just because a project with that name is still active.
		if e.Project == "" || e.SourceRef != "project:"+e.Project || ext.NormalizeMemoryVisibility(e.Visibility) != ext.MemoryShared {
			return false
		}
	}
	if e.Visibility == "" {
		return true
	}
	switch ext.NormalizeMemoryVisibility(e.Visibility) {
	case ext.MemoryShared:
		return len(e.Categories) == 0
	case ext.MemoryPrivate:
		return owner
	}
	return false
}

// memoryDropsSummary renders sorted "dimension/reason=count" pairs for one log
// line. It contains no entry ids or text.
func memoryDropsSummary(drops map[string]int) string {
	return memoryrpc.FormatDropsSummary(drops)
}

// Revoked separates a lost grant from an unavailable optional scene read.
func (r MemorySourceRead) Revoked() bool {
	return errors.Is(r.Err, memorypurge.ErrRevoked) || errors.Is(r.Err, ErrReadNotGranted) || errors.Is(r.Err, ErrSourceChanged)
}

func memoryPurgeTargets(p *extension.Extension) []assistantwire.PurgeTarget {
	if p == nil {
		return nil
	}
	m := p.Full
	if m == nil {
		m = p.Manifest
	}
	var out []assistantwire.PurgeTarget
	for _, item := range m.MemorySources() {
		out = append(out, assistantwire.PurgeTarget{
			Installation: db.ExtensionInstallationScope(p.Record.StorageKey(), p.Record.InstalledAt),
			Dataset:      item.ID,
		})
	}
	return out
}

// Limit provider errors to one line without control characters.
func responseWords(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return textfmt.Clip(strings.Join(strings.Fields(s), " "), 199)
}

// These dependencies are bound during fixture setup, before any reads.
func (t *Tracker) BindClock(now func() time.Time)          { t.now = now }
func (t *Tracker) BindCaller(open func(string) Caller)     { t.openCaller = open }
func (t *Tracker) BindGeneration(gen func(Runtime) uint64) { t.generationOf = gen }
