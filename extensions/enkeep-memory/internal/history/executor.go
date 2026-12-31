package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/provenance"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

// History-lane executor for the structured observation contract. It consumes
// the queue/sidecar infrastructure (TypedQueue, MonthlyRawArchive, day
// fingerprints), applies the lane dual rate limits (concurrency ≤2, RPM ≤8),
// the 240 MiB memory yield and the daily-lane yield signal, runs the SAME daily
// extraction contract and the SAME internal/settle pure settler, stamps every
// history evidence row with era=history, and keeps extraction-done markers
// strictly separate from queue collection/ack progress.
//
// The executor is a library engine over injected ports: KBReader reads day
// content, ContractCaller performs the model call (production adapter wraps
// model.Model), HistorySink persists entries/decisions into the extension
// state (the app wiring adapts the curator/store), and SlotPopulationProvider
// supplies the existing slot population so history-era isolation adjudicates
// against live incumbents. The package never writes state.json itself and never
// implements a read-time write-back state machine: reads never mutate entries.

// Checkpoint batching. The executor no longer rewrites the full memory state after every
// unit: commits stay in the store's in-memory entry map and become durable at round end,
// cancellation/exit, every five minutes of a long round, or when the pending serialized
// entry bytes reach the cap. A typical projected entry with text, impact and a few evidence
// rows is roughly 2-4 KiB of JSON, so 4 MiB represents about one to two thousand units and
// bounds the extra heap retained while saves are failing. These are internal safety
// limits, not configuration defaults, and do not change the unit/rate/time-window gates.
const (
	HistoryCheckpointInterval    = 5 * time.Minute
	HistoryMaxPendingCommitBytes = int64(4 << 20)
	historyCheckpointStopReason  = "checkpoint_save_failed"
)

const pendingInvalidOutput = "invalid_output"

// historyCheckpointDue decides whether one checkpoint trigger fired. Round-end and
// cancellation pass force=true; otherwise only the elapsed interval or the pending-byte
// cap starts a save.
func historyCheckpointDue(now, lastAttempt time.Time, pendingBytes int64, force bool) bool {
	if force || pendingBytes >= HistoryMaxPendingCommitBytes {
		return true
	}
	return !lastAttempt.IsZero() && now.Sub(lastAttempt) >= HistoryCheckpointInterval
}

// RunMode is the safe operating mode of one executor run.
type RunMode string

const (
	// ModeShadow extracts, archives, marks done and settles for the quality
	// comparison, but never commits entries to the memory state and never Acks
	// queue items. Archived answers are reusable by pilot/active with zero
	// model calls.
	ModeShadow RunMode = "shadow"
	// ModePilot runs the full pipeline but only for ExecConfig.PilotMonths /
	// PilotChats allow-lists; commits via Sink and Acks processed items.
	ModePilot RunMode = "pilot"
	// ModeActive runs the full queue under the per-run unit budget and gates.
	ModeActive RunMode = "active"
)

// NormalizeRunMode canonicalizes a mode string; unknown values safely default
// to shadow (the most conservative mode).
func NormalizeRunMode(s string) RunMode {
	switch RunMode(strings.ToLower(strings.TrimSpace(s))) {
	case ModePilot:
		return ModePilot
	case ModeActive:
		return ModeActive
	case ModeShadow:
		return ModeShadow
	default:
		return ModeShadow
	}
}

// ExecConfig tunes one RunExecute round. Zero values are filled by
// withDefaults; the whole lane remains off unless the app invokes the executor
// (the existing history_lane.enabled default false is the production gate).
type ExecConfig struct {
	Mode RunMode

	// Now is the run clock (defaults to time.Now); tests pin it.
	Now func() time.Time
	// Sleep injects the rate-limiter wait (tests use a fake advancing clock).
	Sleep SleepFunc

	// Dual rate limits; defaults are the locked 2 / 8.
	MaxConcurrency int
	MaxRPM         int

	// Memory yield threshold in MiB (default 240). MemorySample is the
	// optional deterministic sampler port; nil selects the production live
	// VmRSS sampler with the throttled GC recheck inside NewMemoryGuard.
	MemoryYieldMiB int64
	MemorySample   MemorySampler

	// MaxUnitsPerRun bounds the ranked EXECUTION batch of one round (default
	// 60, aligned with the HistoryLaneConfig MaxDaysPerNight default). Remaining items stay
	// pending for later rounds.
	MaxUnitsPerRun int

	// Horizon is the configured history/active day boundary. When non-empty, pending
	// current-era items left by older builds are terminated at round start because this
	// executor consumes only EraHistory. Empty keeps the legacy empty-horizon behavior.
	Horizon string

	// RankScanLimit bounds the larger deterministic SCAN window used to compute
	// event-priority signals before the four-level ranking and the top
	// MaxUnitsPerRun execution cut. It defaults to max(MaxUnitsPerRun*8, 500):
	// enough to lift early high-priority units out of a multi-year backlog,
	// while each scanned day's full text is released immediately so the
	// planning phase never retains hundreds of KBDay pages in memory.
	RankScanLimit int

	// Sources is the optional KB source allow-list applied to queued items in
	// every run mode. An empty list or a "*" entry allows every source. The
	// wiring passes a defensive copy of the hot-reloaded lane configuration.
	Sources []string

	// PrivacyKeywords and BlockSenders remove matching message lines before
	// event-word scoring and before any model request. BlockChats excludes a
	// whole queued conversation by chat id or readable display name. All three
	// use the shared triage matchers. Empty lists preserve the legacy read,
	// replay and request path unchanged; excluded chats stay pending.
	PrivacyKeywords []string
	BlockChats      []string
	BlockSenders    []string

	// OwnerAliases supplements kb.owner for speaker attribution on fresh
	// history extractions, matching the daily lane's OwnerAliases config.
	OwnerAliases []string

	// Pilot scope (ModePilot): only items whose month is in PilotMonths or
	// whose chat is in PilotChats are processed. Empty lists mean no
	// restriction on that dimension.
	PilotMonths []string
	PilotChats  []string

	// EventPriorityEnabled enables four-tier event-priority ordering; false
	// falls back to the plain uniform baseline order (no four-tier reordering).
	EventPriorityEnabled bool

	// Language is the BCP-47 target language for the contract input.
	Language string

	// InWindow, when set, gates the whole run to configured low-peak windows;
	// a false result defers the run without processing anything.
	InWindow func(now time.Time) bool

	// YieldCheck is the seamless daily-run / pause cooperation signal.
	YieldCheck YieldFunc

	// VacantSlots supplies currently empty core slot bare names for tier ②.
	VacantSlots func() map[string]bool

	// Corrections is the shared corrections.jsonl log for settlement.
	Corrections []settle.CorrectionEvent
	// Aliases is the deterministic entity alias map applied at settlement.
	Aliases map[string]string

	// Ports.
	Sink          HistorySink
	Population    SlotPopulationProvider
	Model         ContractCaller
	DailyPipeline DailyPipeline

	Logf func(format string, args ...any)
}

// DefaultExecConfig returns the engine config with the locked safe defaults:
// shadow mode (no state writes), concurrency 2, RPM 8, 240 MiB live-RSS yield
// with the throttled GC recheck (a nil MemorySample selects the production
// sampler inside NewMemoryGuard), 60 units/run, event-priority ordering on,
// English contract language. Callers override Mode and the ports as needed;
// the production app wiring maps curate.HistoryLaneConfig onto this struct.
func DefaultExecConfig() ExecConfig {
	return ExecConfig{
		Mode:                 ModeShadow,
		MaxConcurrency:       DefaultExecConcurrency,
		MaxRPM:               DefaultExecRPM,
		MemoryYieldMiB:       DefaultMemoryYieldMiB,
		MaxUnitsPerRun:       60,
		EventPriorityEnabled: true,
		Language:             "en",
		Now:                  time.Now,
		Sleep:                realSleep,
		Logf:                 func(string, ...any) {},
	}
}

func (c ExecConfig) withDefaults() ExecConfig {
	if c.Mode == "" {
		c.Mode = ModeShadow
	}
	c.Mode = NormalizeRunMode(string(c.Mode))
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.MaxConcurrency <= 0 {
		c.MaxConcurrency = DefaultExecConcurrency
	}
	if c.MaxRPM <= 0 {
		c.MaxRPM = DefaultExecRPM
	}
	if c.MemoryYieldMiB <= 0 {
		c.MemoryYieldMiB = DefaultMemoryYieldMiB
	}
	// MemorySample stays nil when the caller did not inject a sampler;
	// NewMemoryGuard then selects DefaultCurrentMemoryMiB (live VmRSS) plus
	// the throttled GC recheck. A non-nil injected sampler stays pure.
	if c.MaxUnitsPerRun <= 0 {
		c.MaxUnitsPerRun = 60
	}
	if c.RankScanLimit <= 0 {
		c.RankScanLimit = max(c.MaxUnitsPerRun*8, 500)
	}
	if c.Language == "" {
		c.Language = "en"
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
	return c
}

// ExecDeps are the injected dependencies of RunExecute.
type ExecDeps struct {
	Store *Store
	KB    KBReader
	// Queue defaults to Store.TypedQueue().
	Queue  *TypedQueue
	Config ExecConfig
}

// UnitOutcome is the per-unit result recorded in ExecReport.
type UnitOutcome struct {
	Chat        string `json:"chat"`
	Day         string `json:"day"`
	Fingerprint string `json:"fingerprint"`
	Key         string `json:"key"`
	Tier        int    `json:"tier"`
	Status      string `json:"status"` // processed | replayed | shadow | yielded | error | skipped
	Replayed    bool   `json:"replayed,omitempty"`
	ModelCalls  int    `json:"model_calls"`
	Entries     int    `json:"entries"`
	Slots       int    `json:"slots"`
	Current     int    `json:"current_values"`
	Historical  int    `json:"historical_values"`
	Acked       bool   `json:"acked"`
	Reason      string `json:"reason,omitempty"`
	Error       string `json:"error,omitempty"`
}

// ExecReport is the structured, deterministic outcome of one executor round.
type ExecReport struct {
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Mode       string `json:"mode"`

	QueueTailRepaired bool `json:"queue_tail_repaired"`
	DoneTailRepaired  bool `json:"done_tail_repaired"`
	DeferredWindow    bool `json:"deferred_window"`

	BaselineHistoryItems int `json:"baseline_history_items"`
	// ExcludedBySource counts history-era pending items rejected by the
	// configured Sources allow-list before pilot scoping, ranking, reads,
	// extraction and queue terminal events. They remain pending.
	ExcludedBySource int `json:"excluded_by_source"`
	// ExcludedByBlockedChat counts items removed before planning because the
	// chat id or readable display name matched BlockChats. They remain pending
	// and are not counted as processing errors.
	ExcludedByBlockedChat int `json:"excluded_by_blocked_chat,omitempty"`
	// ExcludedByChatMetaError counts items excluded fail-closed because a
	// display-name block could not be evaluated after a non-not-found metadata
	// error. They also remain pending.
	ExcludedByChatMetaError int `json:"excluded_by_chat_meta_error,omitempty"`
	// SkippedByPrivacy counts ranked units with no visible message lines after
	// privacy-keyword/blocked-sender filtering. Such units never call a model,
	// replay an archive or commit.
	SkippedByPrivacy int `json:"skipped_by_privacy,omitempty"`
	// SkippedUnsafeArchive counts done-covered units whose old archived answer
	// may have been produced from text now excluded by the configured privacy
	// lists. They are skipped fail-closed instead of replayed.
	SkippedUnsafeArchive int `json:"skipped_unsafe_archive,omitempty"`
	// SkippedByRefusal counts units permanently skipped and acknowledged after a
	// content-policy refusal so later rounds never retry the refused input.
	SkippedByRefusal int `json:"skipped_by_refusal,omitempty"`
	// SkippedMissingDay counts units durably skipped because KB.ReadDay returned
	// ErrDayNotFound.
	SkippedMissingDay int `json:"skipped_missing_day,omitempty"`
	// SkippedBotChat counts bot conversations (meta.Kind == "bot") durably
	// skipped before ranking or model calls.
	SkippedBotChat int `json:"skipped_bot_chat,omitempty"`
	// SkippedNoOwnerGroup counts group conversations where resolved owner
	// attribution confirmed zero owner turns.
	SkippedNoOwnerGroup int `json:"skipped_no_owner_group,omitempty"`
	// SkippedShortFragment counts units whose visible message body is empty or
	// below MinHistoryBodyRunes.
	SkippedShortFragment int `json:"skipped_short_fragment,omitempty"`
	Scanned              int `json:"scanned"`
	Planned              int `json:"planned"`
	Processed            int `json:"processed"`
	// Committed counts units whose projection reached the sink, even if the
	// later durable checkpoint/queue acknowledgement did not complete.
	Committed        int `json:"committed"`
	Shadow           int `json:"shadow"`
	Replayed         int `json:"replayed"`
	ModelCalls       int `json:"model_calls"`
	Archived         int `json:"archived"`
	DoneMarked       int `json:"done_marked"`
	PendingOutput    int `json:"pending_output,omitempty"`
	EntriesProduced  int `json:"entries_produced"`
	SlotResults      int `json:"slot_results"`
	CurrentValues    int `json:"current_values"`
	HistoricalValues int `json:"historical_values"`
	Acked            int `json:"acked"`
	// CheckpointSaves counts full state saves performed by the history sink during this
	// round. It is zero in shadow mode and is independent of the number of units.
	CheckpointSaves         int `json:"checkpoint_saves"`
	CheckpointFlushFailures int `json:"checkpoint_flush_failures"`
	CurrentEraSkipped       int `json:"current_era_skipped"`

	Yielded       bool   `json:"yielded"`
	YieldReason   string `json:"yield_reason,omitempty"`
	MemoryPeakMiB int64  `json:"memory_peak_mib"`
	MemoryYields  int    `json:"memory_yields"`

	Outcomes []UnitOutcome `json:"outcomes"`
	Errors   []string      `json:"errors,omitempty"`
}

// HistorySink persists one processed unit's projection. The production adapter applies
// entries to the shared in-memory store immediately but deliberately defers the expensive
// full state save; tests use MemorySink.
type HistorySink interface {
	CommitHistoryUnit(ctx context.Context, p *UnitProjection, mode RunMode) error
	// FlushHistory makes all commits since the previous flush durable with one checkpoint
	// and publishes the updated snapshot once. saved reports that this call performed the
	// full state write; a save completed by another path may make it unnecessary. On error
	// the staged commits remain in memory and the executor must not acknowledge their queue
	// items.
	FlushHistory() (saved bool, err error)
	// PendingHistoryBytes estimates serialized entry bytes staged since the last observed
	// durable save. It is used only for the failure/backlog cap.
	PendingHistoryBytes() int64
	// NeedsHistoryPublish reports that at least one history commit remains unpublished
	// even if an external save already made its bytes durable.
	NeedsHistoryPublish() bool
}

// CommittedEntriesReporter is an optional HistorySink extension returning the
// exact merged entries written by the most recent CommitHistoryUnit call so the
// executor updates its round slot-population index strictly with entries that
// actually entered state (excluding skipped/protected entries).
type CommittedEntriesReporter interface {
	LastCommittedEntries() []*entry.Entry
}

// SlotPopulationProvider supplies the existing entries (live lane plus
// previously committed pilot/active entries) that settle alongside a new unit.
type SlotPopulationProvider interface {
	SlotPopulation(ctx context.Context) ([]*entry.Entry, error)
}

// SourceAllowed reports whether source is covered by a lane source allow-list.
// An empty list or a "*" entry allows every source. Otherwise surrounding
// whitespace is ignored and matching is case-insensitive. Under a restrictive
// list an empty item source is rejected, even if the raw configuration contains
// a blank entry. curate.HistoryLaneConfig.SourceAllowed delegates here so the
// discovery and execution paths share one implementation.
func SourceAllowed(sources []string, source string) bool {
	if len(sources) == 0 {
		return true
	}
	source = strings.TrimSpace(source)
	for _, raw := range sources {
		pattern := strings.TrimSpace(raw)
		if pattern == "*" {
			return true
		}
		if source != "" && pattern != "" && strings.EqualFold(pattern, source) {
			return true
		}
	}
	return false
}

// filterSourceScope keeps items whose source passes SourceAllowed and returns
// the number rejected by that filter.
func filterSourceScope(items []QueueItem, sources []string) ([]QueueItem, int) {
	if len(sources) == 0 {
		return items, 0
	}
	out := make([]QueueItem, 0, len(items))
	excluded := 0
	for _, it := range items {
		if SourceAllowed(sources, it.Source) {
			out = append(out, it)
		} else {
			excluded++
		}
	}
	return out, excluded
}

// FilterExecutionScope applies the source allow-list first and then the pilot
// month/chat scope. Both the executor and history-status use it so the
// read-only preflight counts exactly the queue population a round would plan.
func FilterExecutionScope(items []QueueItem, cfg ExecConfig) ([]QueueItem, int) {
	sourceKept, excluded := filterSourceScope(items, cfg.Sources)
	return filterPilotScope(sourceKept, cfg), excluded
}

// filterPilotScope keeps items inside the configured pilot months/chats.
func filterPilotScope(items []QueueItem, cfg ExecConfig) []QueueItem {
	if cfg.Mode != ModePilot || (len(cfg.PilotMonths) == 0 && len(cfg.PilotChats) == 0) {
		return items
	}
	months := map[string]bool{}
	for _, m := range cfg.PilotMonths {
		months[strings.TrimSpace(m)] = true
	}
	chats := map[string]bool{}
	for _, c := range cfg.PilotChats {
		chats[strings.TrimSpace(c)] = true
	}
	out := make([]QueueItem, 0, len(items))
	for _, it := range items {
		if len(months) > 0 && !months[it.Day[:min(7, len(it.Day))]] {
			continue
		}
		if len(chats) > 0 && !chats[it.Chat] {
			continue
		}
		out = append(out, it)
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// RunExecute runs one history executor round. Per-unit errors are recorded in the
// report and do not abort the round (mirroring RunDiscover); fatal setup errors
// return a non-nil error together with the partial report.
func RunExecute(ctx context.Context, deps ExecDeps) (*ExecReport, error) {
	if deps.Store == nil {
		return nil, errors.New("history: RunExecute requires a Store")
	}
	if deps.KB == nil {
		return nil, errors.New("history: RunExecute requires a KBReader")
	}
	cfg := deps.Config.withDefaults()
	now := cfg.Now()
	nowRFC := now.UTC().Format(time.RFC3339Nano)
	guardID := privacyGuardID(cfg.PrivacyKeywords, cfg.BlockSenders)
	rep := &ExecReport{
		StartedAt: nowRFC,
		Mode:      string(cfg.Mode),
		Outcomes:  []UnitOutcome{},
		Errors:    []string{},
	}
	logf := cfg.Logf
	var errMu sync.Mutex
	addError := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		errMu.Lock()
		rep.Errors = append(rep.Errors, msg)
		errMu.Unlock()
		logf("history executor: %s", msg)
	}
	var committedUnits atomic.Int64
	finish := func() *ExecReport {
		rep.FinishedAt = cfg.Now().UTC().Format(time.RFC3339Nano)
		// Persist only the numeric/enum round summary. In particular this must
		// never carry chat ids, paths, answer text or error bodies.
		summary := LastRoundSummary{
			StartedAt:               rep.StartedAt,
			FinishedAt:              rep.FinishedAt,
			Mode:                    rep.Mode,
			EffectiveMemoryYieldMiB: cfg.MemoryYieldMiB,
			MemoryPeakMiB:           rep.MemoryPeakMiB,
			DeferredWindow:          rep.DeferredWindow,
			Yielded:                 rep.Yielded,
			YieldReason:             safeLastRoundYieldReason(rep.YieldReason),
			ExcludedBySource:        rep.ExcludedBySource,
			ExcludedByBlockedChat:   rep.ExcludedByBlockedChat,
			ExcludedByChatMetaError: rep.ExcludedByChatMetaError,
			SkippedByPrivacy:        rep.SkippedByPrivacy,
			SkippedUnsafeArchive:    rep.SkippedUnsafeArchive,
			SkippedMissingDay:       rep.SkippedMissingDay,
			SkippedBotChat:          rep.SkippedBotChat,
			SkippedNoOwnerGroup:     rep.SkippedNoOwnerGroup,
			SkippedShortFragment:    rep.SkippedShortFragment,
			Processed:               rep.Processed,
			Replayed:                rep.Replayed,
			ModelCalls:              rep.ModelCalls,
			Scanned:                 rep.Scanned,
			Archived:                rep.Archived,
			PendingOutput:           rep.PendingOutput,
			Committed:               int(committedUnits.Load()),
			ErrorCount:              len(rep.Errors),
		}
		if werr := writeLastRound(deps.Store, summary); werr != nil {
			addError("write last-round summary: %v", werr)
		}
		return rep
	}

	queue := deps.Queue
	if queue == nil {
		queue = deps.Store.TypedQueue()
	}
	done := deps.Store.ExtractDone()
	refusalSkipStore := deps.Store.RefusalSkips()
	refusalSkipsLoaded := false
	if _, serr := refusalSkipStore.RepairTornTail(); serr != nil {
		addError("repair refusal skip tail: %v", serr)
	}
	if serr := refusalSkipStore.Load(); serr != nil {
		addError("load refusal skip markers: %v", serr)
	} else {
		refusalSkipsLoaded = true
	}
	privacySkipStore := deps.Store.PrivacySkips()
	privacySkipsLoaded := false
	if guardID != "" {
		// The skip log is an optional liveness cache. A failure is reported but
		// never weakens per-unit content filtering; it only means this round may
		// re-evaluate already known skips.
		if _, serr := privacySkipStore.RepairTornTail(); serr != nil {
			addError("repair privacy skip tail: %v", serr)
		}
		if serr := privacySkipStore.Load(); serr != nil {
			addError("load privacy skip markers: %v", serr)
		} else {
			privacySkipsLoaded = true
		}
	}

	if repaired, err := queue.RepairTornTail(); err != nil {
		return finish(), fmt.Errorf("repair queue tail: %w", err)
	} else {
		rep.QueueTailRepaired = repaired
	}
	if repaired, err := done.RepairTornTail(); err != nil {
		return finish(), fmt.Errorf("repair extract-done tail: %w", err)
	} else {
		rep.DoneTailRepaired = repaired
	}

	// With a horizon configured, current-era days are owned by the online lane. Terminate
	// any stale pending current items left by older builds before loading the queue. The
	// distinct skip reason is durable and the log line contains only counts.
	if validHorizon(cfg.Horizon) {
		skipped, serr := queue.SkipPendingEra(EraCurrent, SkipReasonCurrentEra)
		if serr != nil {
			return finish(), fmt.Errorf("skip current-era queue items: %w", serr)
		}
		rep.CurrentEraSkipped = skipped
		if skipped > 0 {
			logf("history queue: skipped %d pending current-era item(s), reason=%s", skipped, SkipReasonCurrentEra)
		}
	}
	if compacted, kept, cerr := queue.CompactIfNeeded(); cerr != nil {
		addError("automatic queue compaction: %v", cerr)
	} else if compacted {
		logf("history queue: compacted to %d pending item(s)", kept)
	}

	// Window gate: outside a configured low-peak window the round defers.
	if cfg.InWindow != nil && !cfg.InWindow(now) {
		rep.DeferredWindow = true
		logf("history executor: outside execution window; deferring")
		return finish(), nil
	}

	// Memory pre-check (run start).
	guard := NewMemoryGuard(cfg.MemoryYieldMiB, cfg.MemorySample)
	if yield, miB := guard.ShouldYield(); yield {
		rep.Yielded = true
		rep.YieldReason = "memory_pressure"
		rep.MemoryPeakMiB = miB
		rep.MemoryYields = 1
		logf("history executor: resident memory %d MiB > %d; yielding before run", miB, guard.Threshold())
		return finish(), nil
	} else {
		rep.MemoryPeakMiB = miB
	}

	// Daily-lane / pause yield pre-check.
	ys := &yieldState{}
	if cfg.YieldCheck != nil {
		if y, reason := cfg.YieldCheck(ctx); y {
			rep.Yielded = true
			rep.YieldReason = reason
			return finish(), nil
		}
	}

	// If a previous round ended with save failures and reached the staging cap, retry that
	// cap-triggered flush before taking any new work. A persistent failure yields without
	// model calls instead of growing the in-memory backlog further.
	if cfg.Mode != ModeShadow && cfg.Sink != nil && cfg.Sink.PendingHistoryBytes() >= HistoryMaxPendingCommitBytes {
		saved, ferr := cfg.Sink.FlushHistory()
		if saved {
			rep.CheckpointSaves++
		}
		if ferr != nil {
			rep.CheckpointFlushFailures++
			addError("history checkpoint retry at round start: %v", ferr)
			rep.Yielded = true
			rep.YieldReason = historyCheckpointStopReason
			return finish(), nil
		}
	}

	pending, err := queue.Pending()
	if err != nil {
		return finish(), fmt.Errorf("load pending queue: %w", err)
	}
	historyItems := make([]QueueItem, 0, len(pending))
	for _, it := range pending {
		if it.Era == EraHistory {
			historyItems = append(historyItems, it)
		}
	}
	rep.BaselineHistoryItems = len(historyItems)
	scoped, excludedBySource := FilterExecutionScope(historyItems, cfg)
	rep.ExcludedBySource = excludedBySource
	// Blocked chats are removed before shadow-done filtering and the bounded
	// planning scan, so they cause neither day reads nor archive replay and
	// cannot consume an execution slot. They stay pending like source exclusions.
	chatNames := newChatNameResolver(deps.KB)
	speakerCtx := newSpeakerContextCache(deps.KB, cfg.OwnerAliases)
	scoped, excludedByBlockedChat, excludedByChatMetaError := filterBlockedChats(ctx, scoped, cfg.BlockChats, chatNames)
	rep.ExcludedByBlockedChat = excludedByBlockedChat
	rep.ExcludedByChatMetaError = excludedByChatMetaError
	if excludedByBlockedChat > 0 {
		logf("history executor: excluded %d pending item(s) from blocked chats", excludedByBlockedChat)
	}
	if excludedByChatMetaError > 0 {
		logf("history executor: excluded %d pending item(s) because blocked-chat metadata was unavailable", excludedByChatMetaError)
	}
	// Durable policy skips are removed before the scan-window cut as well.
	// Their exact (QueueKey, guardID) identity makes content and policy changes
	// automatically eligible for re-evaluation.
	if guardID != "" && privacySkipsLoaded {
		kept := make([]QueueItem, 0, len(scoped))
		for _, it := range scoped {
			key := QueueKey(it.Chat, it.Day, it.Fingerprint)
			if rec, ok := privacySkipStore.Match(key, guardID); ok {
				if rec.Reason == skipReasonUnsafeArchivedAnswer {
					rep.SkippedUnsafeArchive++
				} else {
					rep.SkippedByPrivacy++
				}
				continue
			}
			kept = append(kept, it)
		}
		scoped = kept
	}
	if refusalSkipsLoaded {
		kept := make([]QueueItem, 0, len(scoped))
		for _, it := range scoped {
			key := QueueKey(it.Chat, it.Day, it.Fingerprint)
			if refusalSkipStore.Has(key) {
				rep.SkippedByRefusal++
				if aerr := queue.Ack(it); aerr != nil {
					addError("ack previously refused queue item %s: %v", key, aerr)
				}
				continue
			}
			kept = append(kept, it)
		}
		scoped = kept
	}

	// Shadow rounds make cumulative progress across a large backlog: exclude
	// units that already have an extraction-done marker BEFORE bounding the
	// scan window. Otherwise, when the backlog exceeds RankScanLimit and the
	// first window is already done, later units could never enter the scan and
	// done units would still be re-read for signals. A done-lookup error fails
	// open (the unit stays eligible) so a sidecar hiccup cannot stall the lane.
	eligible := scoped
	if cfg.Mode == ModeShadow {
		filtered := make([]QueueItem, 0, len(scoped))
		for _, it := range scoped {
			has, herr := done.Has(QueueKey(it.Chat, it.Day, it.Fingerprint))
			if herr != nil {
				addError("done filter %s: %v", it.Chat, herr)
				filtered = append(filtered, it)
				continue
			}
			if !has {
				filtered = append(filtered, it)
			}
		}
		eligible = filtered
	}

	// Planning scan: walk a BOUNDED window of the eligible baseline order and
	// extract only lightweight priority signals. Each day's full KBDay text is
	// used for the scan and then released (never retained in a dayCache), so
	// the planning phase cannot pin hundreds of day pages against the 240 MiB
	// yield line. The four-level ranker then promotes high-priority units
	// (correction/conflict, core-slot vacancy, event lexicon) from anywhere in
	// the scan window before the execution cut.
	scanWindow := eligible
	if len(scanWindow) > cfg.RankScanLimit {
		scanWindow = scanWindow[:cfg.RankScanLimit]
	}
	rep.Scanned = len(scanWindow)
	signals := make(map[string]QueuePrioritySignal, len(scanWindow))
	dayTokens := make(map[string]int, len(scanWindow))
	scanHasDone := make(map[string]bool, len(scanWindow))
	inputPrivacy := InputPrivacy{
		Keywords:     cfg.PrivacyKeywords,
		BlockSenders: cfg.BlockSenders,
	}
	policySkipped := make(map[string]bool)
	scanPrivacySkips := 0
	scanUnsafeArchiveSkips := 0
	scanMissingDaySkips := 0
	scanShortFragmentSkips := 0
	recordTerminalSkip := func(it QueueItem, reason string) bool {
		if serr := queue.Skip(it, reason); serr != nil {
			addError("skip queue item %s (%s): %v", QueueKey(it.Chat, it.Day, it.Fingerprint), reason, serr)
			return false
		}
		return true
	}
	recordSkip := func(it QueueItem, reason string) {
		if guardID == "" {
			return
		}
		if werr := privacySkipStore.Append(PrivacySkipRecord{
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Guard: guardID,
			Reason: reason, At: nowRFC,
		}); werr != nil {
			addError("write privacy skip marker: %v", werr)
		}
	}
	for _, it := range scanWindow {
		key := QueueKey(it.Chat, it.Day, it.Fingerprint)
		day, derr := deps.KB.ReadDay(ctx, it.Chat, it.Day)
		if derr != nil {
			if errors.Is(derr, ErrDayNotFound) {
				if !inputPrivacy.contentActive() {
					_, has, lerr := done.Latest(it.Chat, it.Day, it.Fingerprint)
					if lerr != nil {
						addError("done lookup during missing-day scan %s: %v", key, lerr)
						signals[key] = QueuePrioritySignal{}
						continue
					}
					if has {
						// Preserve zero-model archive replay when no privacy
						// filter requires re-reading the day text.
						scanHasDone[key] = true
						signals[key] = QueuePrioritySignal{}
						continue
					}
				}
				if recordTerminalSkip(it, SkipReasonMissingDay) {
					policySkipped[key] = true
					scanMissingDaySkips++
				} else {
					signals[key] = QueuePrioritySignal{}
				}
				continue
			}
			addError("scan day for priority %s/%s: %v", it.Chat, it.Day, derr)
			signals[key] = QueuePrioritySignal{}
			continue
		}
		messages := day.Messages
		removedLines := 0
		hasDoneChecked := false
		hasDoneRecord := false
		if inputPrivacy.contentActive() {
			messages, removedLines = inputPrivacy.filterMessages(messages)
			if !dayHasVisibleText(messages) {
				// Persist the skip before ranking so this unit stops consuming a
				// scan-window slot in later rounds under the same guard.
				recordSkip(it, skipReasonPrivacyNoVisibleLines)
				policySkipped[key] = true
				scanPrivacySkips++
				continue
			}
			chatPrivate, _ := inputPrivacy.privateChatIdentity(it.Chat)
			rec, has, lerr := done.Latest(it.Chat, it.Day, it.Fingerprint)
			if lerr != nil {
				addError("done lookup during privacy scan %s: %v", key, lerr)
			} else {
				hasDoneChecked = true
				hasDoneRecord = has
				if has && rec.PrivacyGuard != guardID {
					unsafe := removedLines > 0 || chatPrivate
					var privReadErr error
					if !unsafe && rec.InputHasContext {
						unsafe, privReadErr = archiveMetadataUnsafe(ctx, deps.Store, chatNames, speakerCtx, it, rec, inputPrivacy)
					}
					if !unsafe && privReadErr == nil {
						unsafe, privReadErr = archiveSourceDaysUnsafe(ctx, deps.KB, deps.Store, it, rec, nil, inputPrivacy)
					}
					if privReadErr != nil {
						// R5-P1-1: never persist transient I/O or corrupt-archive
						// read failures as permanent privacy-skip markers; fail
						// closed for this round only (report count + error) so
						// subsequent rounds retry cleanly once the error clears.
						addError("privacy check archive %s: %v", key, privReadErr)
						policySkipped[key] = true
						scanUnsafeArchiveSkips++
						continue
					}
					if unsafe {
						// A legacy/differently guarded archive may contain newly
						// excluded lines (from this day or another contributing day of
						// a composite pack), a private chat id, or private metadata.
						recordSkip(it, skipReasonUnsafeArchivedAnswer)
						policySkipped[key] = true
						scanUnsafeArchiveSkips++
						continue
					}
				}
			}
		}
		if visibleBodyRunes(messages) < MinHistoryBodyRunes {
			if !hasDoneChecked {
				_, has, lerr := done.Latest(it.Chat, it.Day, it.Fingerprint)
				if lerr != nil {
					addError("done lookup during short-fragment scan %s: %v", key, lerr)
				} else {
					hasDoneChecked = true
					hasDoneRecord = has
				}
			}
			if !hasDoneChecked {
				// Fail open on done-lookup error so a sidecar hiccup cannot
				// terminally skip a replayable unit.
			} else if hasDoneRecord {
				// Preserve zero-model archive replay for same-fingerprint done units.
			} else if removedLines > 0 {
				// Guard-derived short fragment: record non-terminal privacy skip
				// so relaxing/removing the privacy filter restores this day.
				recordSkip(it, skipReasonPrivacyNoVisibleLines)
				policySkipped[key] = true
				scanPrivacySkips++
				continue
			} else {
				if recordTerminalSkip(it, SkipReasonShortFragment) {
					policySkipped[key] = true
					scanShortFragmentSkips++
				} else {
					signals[key] = QueuePrioritySignal{}
				}
				continue
			}
		}
		if !hasDoneChecked {
			if rec, has, lerr := done.Latest(it.Chat, it.Day, it.Fingerprint); lerr == nil {
				hasDoneChecked = true
				hasDoneRecord = has
				if has && !archiveWithinPilotMonths(cfg, it.Day, rec.SourceDays, nil) {
					hasDoneRecord = false
				}
			}
		} else if hasDoneRecord && cfg.Mode == ModePilot && len(cfg.PilotMonths) > 0 {
			if rec, has, lerr := done.Latest(it.Chat, it.Day, it.Fingerprint); lerr == nil && has {
				if !archiveWithinPilotMonths(cfg, it.Day, rec.SourceDays, nil) {
					hasDoneRecord = false
				}
			}
		}
		if hasDoneRecord {
			scanHasDone[key] = true
		}
		dayTokens[key] = dayBodyTokens(messages)
		text := strings.Join(CanonicalDayLines(messages), "\n")
		sig := ScanEventSignals(text)
		ps := QueuePrioritySignal{
			CorrectionConflict: ScanCorrectionConflict(text),
			EventHits:          sig.HitCount,
		}
		if cfg.VacantSlots != nil {
			ps.CoreSlotVacancy = UnitCoreVacancy(text, cfg.VacantSlots())
		}
		signals[key] = ps
		// day and text are local to this iteration and become unreachable here.
	}
	rankWindow := scanWindow
	if len(policySkipped) > 0 {
		rankWindow = make([]QueueItem, 0, len(scanWindow)-len(policySkipped))
		for _, it := range scanWindow {
			if !policySkipped[QueueKey(it.Chat, it.Day, it.Fingerprint)] {
				rankWindow = append(rankWindow, it)
			}
		}
	}
	signalFn := func(it QueueItem) QueuePrioritySignal {
		if s, ok := signals[QueueKey(it.Chat, it.Day, it.Fingerprint)]; ok {
			return s
		}
		return QueuePrioritySignal{}
	}
	ranked := RankQueueDetailed(rankWindow, signalFn, cfg.EventPriorityEnabled)
	rep.SkippedByPrivacy += scanPrivacySkips
	rep.SkippedUnsafeArchive += scanUnsafeArchiveSkips
	rep.SkippedMissingDay += scanMissingDaySkips
	rep.SkippedShortFragment += scanShortFragmentSkips
	if len(ranked) > cfg.MaxUnitsPerRun {
		ranked = ranked[:cfg.MaxUnitsPerRun]
	}
	rep.Planned = len(ranked)
	if len(ranked) == 0 {
		return finish(), nil
	}

	// R4-P1-3: run streaming, ctx-cancellable trailing-tear verification ONLY on
	// the target months actually needed by this round's ranked units, strictly
	// AFTER window/memory/yield/scope guards. Unrelated historical months are
	// never opened, and any month proven to have unrepairable corruption is
	// marked so subsequent Append calls refuse to write into it.
	if arch, aerr := deps.Store.RawArchive(); aerr == nil {
		targetMonthSet := make(map[string]bool, len(ranked))
		for _, r := range ranked {
			if len(r.Item.Day) >= 7 {
				targetMonthSet[r.Item.Day[:7]] = true
			}
			if rec, has, derr := done.Latest(r.Item.Chat, r.Item.Day, r.Item.Fingerprint); derr == nil && has && rec.Month != "" {
				targetMonthSet[rec.Month] = true
			}
		}
		targetMonths := make([]string, 0, len(targetMonthSet))
		for m := range targetMonthSet {
			targetMonths = append(targetMonths, m)
		}
		sort.Strings(targetMonths)
		for _, m := range targetMonths {
			if ctx.Err() != nil {
				return finish(), nil
			}
			if yield, miB := guard.ShouldYield(); yield {
				rep.Yielded = true
				rep.YieldReason = "memory_pressure"
				if miB > rep.MemoryPeakMiB {
					rep.MemoryPeakMiB = miB
				}
				rep.MemoryYields++
				return finish(), nil
			}
			if cfg.YieldCheck != nil {
				if y, reason := cfg.YieldCheck(ctx); y {
					rep.Yielded = true
					rep.YieldReason = reason
					return finish(), nil
				}
			}
			repaired, rerr := arch.EnsureMonthReady(ctx, m)
			if rerr != nil {
				if errors.Is(rerr, context.Canceled) || errors.Is(rerr, context.DeadlineExceeded) {
					return finish(), nil
				}
				addError("repair raw archive tail %s: %v", m, rerr)
			} else if repaired {
				logf("history raw archive: repaired torn trailing gzip member in %s", m)
			}
		}
	}

	gate := NewModelGate(cfg.MaxConcurrency, cfg.MaxRPM, cfg.Now, cfg.Sleep)
	var modelCalls atomic.Int64
	var archived atomic.Int64
	var doneMarked atomic.Int64
	var privacySkips atomic.Int64
	var unsafeArchiveSkips atomic.Int64
	var refusalSkips atomic.Int64
	var missingDaySkips atomic.Int64
	var shortFragmentSkips atomic.Int64
	var botChatSkips atomic.Int64
	var noOwnerGroupSkips atomic.Int64
	var memPeak atomic.Int64
	var memYields atomic.Int64
	memPeak.Store(rep.MemoryPeakMiB)
	// commitMu serializes the state-touching tail (population read + settle +
	// sink commit + checkpoint flush + queue Ack) across workers. The runtime store.State
	// is not thread-safe and two workers settling the same slot must observe each other's
	// committed population; the slow model calls and archive appends stay concurrent
	// outside this lock.
	var commitMu sync.Mutex

	// Queue acknowledgement is deferred until the state checkpoint covering the unit is
	// durable. pendingAcks contains committed items not yet known to be durable; all maps
	// and the slice are guarded by commitMu until the worker pool has finished.
	var (
		pendingAcks           []QueueItem
		committedKeys         = map[string]bool{}
		ackedKeys             = map[string]bool{}
		lastCheckpointAttempt = cfg.Now()
		checkpointErr         error
		checkpointStop        atomic.Bool
		popIdx                *populationSlotIndex
		popIdxLoaded          bool
	)
	var ackPendingLocked func() error
	var flushCheckpointLocked func(force bool, reason string) error

	ackPendingLocked = func() error {
		for i, it := range pendingAcks {
			if err := queue.Ack(it); err != nil {
				pendingAcks = pendingAcks[i:]
				return fmt.Errorf("ack queue item: %w", err)
			}
			ackedKeys[QueueKey(it.Chat, it.Day, it.Fingerprint)] = true
		}
		pendingAcks = nil
		return nil
	}

	flushCheckpointLocked = func(force bool, reason string) error {
		pendingBytes := cfg.Sink.PendingHistoryBytes()
		needsPublish := cfg.Sink.NeedsHistoryPublish()
		if pendingBytes == 0 && !needsPublish {
			// No entry mutation needs a full state write or snapshot publication (or an
			// external save already reset the sink): acknowledging is safe.
			if err := ackPendingLocked(); err != nil {
				checkpointErr = err
				return err
			}
			checkpointErr = nil
			return nil
		}
		now := cfg.Now()
		if !historyCheckpointDue(now, lastCheckpointAttempt, pendingBytes, force) {
			return nil
		}
		lastCheckpointAttempt = now
		saved, err := cfg.Sink.FlushHistory()
		if saved {
			rep.CheckpointSaves++
		}
		if err != nil {
			rep.CheckpointFlushFailures++
			checkpointErr = err
			addError("history checkpoint (%s): %v", reason, err)
			if pendingBytes >= HistoryMaxPendingCommitBytes {
				checkpointStop.Store(true)
				ys.trigger(historyCheckpointStopReason)
				logf("history executor: checkpoint save failed at the pending-byte cap; stopping new units")
			}
			return err
		}
		// H06: a deferred flush (for example while a daily pass transaction holds
		// Store.TxnActive()) returns (false, nil) without writing state.json. Never
		// Ack queue items while staged bytes or publication remain pending.
		if cfg.Sink.PendingHistoryBytes() > 0 || cfg.Sink.NeedsHistoryPublish() {
			if force {
				checkpointErr = errors.New("history checkpoint deferred: state save not yet durable")
			}
			return nil
		}
		if err := ackPendingLocked(); err != nil {
			checkpointErr = err
			addError("history checkpoint acknowledgement (%s): %v", reason, err)
			return err
		}
		checkpointErr = nil
		return nil
	}

	// Group ranked units into work items: done-covered units stay 1-item replay
	// units (zero model calls), while fresh days of the same chat pack into
	// chronological multi-day batches up to ~8K body tokens and 90-day span
	// (single-day is the exact 1-day special case).
	type execWorkItem struct {
		Items []RankedQueueItem
	}
	var workItems []execWorkItem
	var freshPackCands []packCandidate
	for _, r := range ranked {
		key := QueueKey(r.Item.Chat, r.Item.Day, r.Item.Fingerprint)
		if scanHasDone[key] {
			workItems = append(workItems, execWorkItem{Items: []RankedQueueItem{r}})
			continue
		}
		freshPackCands = append(freshPackCands, packCandidate{
			Ranked: r,
			Tokens: dayTokens[key],
		})
	}
	for _, pk := range buildChatDayPacks(freshPackCands, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays) {
		items := make([]RankedQueueItem, len(pk.Days))
		for i, d := range pk.Days {
			items[i] = d.Ranked
		}
		workItems = append(workItems, execWorkItem{Items: items})
	}

	// finalizeDay executes the serialized state-touching tail (settlement,
	// extraction-done marker, sink commit, periodic checkpoint flush) for one
	// projected day. Callers do not hold commitMu.
	finalizeDay := func(r RankedQueueItem, p *UnitProjection, raw, answerPrompt, month, archiveKey, archiveDigest, extractAt string,
		replayed, hadDone, skipDoneAppend, alreadySettled bool, preMarkedSlots int, existingRec ExtractDoneRecord, unitModelCalls int, sourceDays []string, sourceDayFPs map[string]string, viaDailyPipeline bool, nowRFCUnit string) UnitOutcome {
		it := r.Item
		oc := UnitOutcome{
			Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Tier: int(r.Tier),
			Replayed: replayed, ModelCalls: unitModelCalls,
		}
		commitMu.Lock()
		defer commitMu.Unlock()

		if !alreadySettled {
			if cfg.Population != nil && !popIdxLoaded {
				pop, perr := cfg.Population.SlotPopulation(ctx)
				if perr != nil {
					addError("slot population %s: %v", oc.Key, perr)
				} else {
					popIdx = indexPopulationBySlot(pop)
					popIdxLoaded = true
				}
			}
			asOf := cfg.Now().Format("2006-01-02")
			settleUnitProjectionWithIndex(p, popIdx, cfg.Corrections, asOf, cfg.Aliases)
		}

		cur, hist := 0, 0
		for _, sr := range p.SlotResults {
			cur += len(sr.Decision.Current)
			hist += len(sr.Decision.Historical)
		}
		oc.Entries = len(p.Entries)
		oc.Slots = len(p.SlotResults)
		oc.Current = cur
		oc.Historical = hist

		// R5-P1-3: if Phase A2 pre-marked Slots from a preview settlement and
		// live lock-held settlement produced a different slot count, append an
		// updated done marker preserving the immutable ExtractAt & ArchiveDigest.
		slotsDiverged := skipDoneAppend && preMarkedSlots >= 0 && len(p.SlotResults) != preMarkedSlots
		appendMarker := (!skipDoneAppend && (!replayed || (hadDone && existingRec.Mode != string(cfg.Mode)))) || slotsDiverged
		if appendMarker {
			donePrompt := answerPrompt
			if replayed && existingRec.Prompt != "" {
				donePrompt = existingRec.Prompt
			}
			guardForMarker := guardID
			inputHasContext := true
			markerSourceDays := sourceDays
			markerSourceDayFPs := sourceDayFPs
			markerViaDaily := viaDailyPipeline
			markerDigest := archiveDigest
			markerExtractAt := extractAt
			if markerExtractAt == "" {
				markerExtractAt = nowRFCUnit
			}
			if replayed {
				guardForMarker = existingRec.PrivacyGuard
				inputHasContext = existingRec.InputHasContext
				if len(markerSourceDays) == 0 {
					markerSourceDays = existingRec.SourceDays
				}
				if len(markerSourceDayFPs) == 0 {
					markerSourceDayFPs = existingRec.SourceDayFingerprints
				}
				if markerDigest == "" {
					markerDigest = existingRec.ArchiveDigest
				}
				// R5-P0-1: preserve the immutable extraction-batch timestamp
				// across mode-switch replays so peer-pack recovery still matches!
				if ea := existingRec.EffectiveExtractAt(); ea != "" {
					markerExtractAt = ea
				}
				markerViaDaily = markerViaDaily || existingRec.ViaDailyPipeline
			}
			doneRec := ExtractDoneRecord{
				Key: oc.Key, Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
				Batch: it.Batch, Mode: string(cfg.Mode), Prompt: donePrompt, At: nowRFCUnit, ExtractAt: markerExtractAt,
				Month: month, ArchiveKey: archiveKey, ArchiveDigest: markerDigest, AnswerBytes: len(raw),
				Observations: p.Observations, Facts: p.Facts, NonRealFiltered: p.NonRealFiltered,
				Entries: len(p.Entries), Slots: len(p.SlotResults),
				ModelCalls: unitModelCalls, Replayed: replayed,
				PrivacyGuard: guardForMarker, InputHasContext: inputHasContext,
				SourceDays: markerSourceDays, SourceDayFingerprints: markerSourceDayFPs, ViaDailyPipeline: markerViaDaily,
			}
			if derr := done.Append(doneRec); derr != nil {
				oc.Status = "error"
				oc.Error = "write done marker: " + derr.Error()
				return oc
			}
			doneMarked.Add(1)
		}

		if cfg.Mode == ModeShadow {
			oc.Status = "shadow"
			return oc
		}
		if cfg.Sink == nil {
			oc.Status = "error"
			oc.Error = "history executor: sink not configured for " + string(cfg.Mode) + " mode"
			return oc
		}
		if cerr := cfg.Sink.CommitHistoryUnit(ctx, p, cfg.Mode); cerr != nil {
			oc.Status = "error"
			oc.Error = "commit unit: " + cerr.Error()
			return oc
		}
		if popIdxLoaded {
			toIndex := p.Entries
			if repSink, ok := cfg.Sink.(CommittedEntriesReporter); ok {
				toIndex = repSink.LastCommittedEntries()
			}
			popIdx.appendEntries(toIndex)
		}
		committedKeys[oc.Key] = true
		committedUnits.Add(1)
		pendingAcks = append(pendingAcks, it)
		if ferr := flushCheckpointLocked(false, "periodic batch"); ferr != nil {
			checkpointErr = ferr
		}
		if replayed {
			oc.Status = "replayed"
		} else {
			oc.Status = "processed"
		}
		return oc
	}

	// prepareDay loads a day (or replays a safe archive / applies early skips).
	// When resolvedOutcome is non-nil the day is completely handled (replayed,
	// skipped, or errored); otherwise cand is ready for fresh model extraction.
	makePackOutcomes := func(days []packCandidate, status, reason, errMsg string, firstMC int) []UnitOutcome {
		out := make([]UnitOutcome, 0, len(days))
		for i, d := range days {
			mc := 0
			if i == 0 {
				mc = firstMC
			}
			out = append(out, UnitOutcome{
				Chat: d.Ranked.Item.Chat, Day: d.Ranked.Item.Day, Fingerprint: d.Ranked.Item.Fingerprint,
				Key: QueueKey(d.Ranked.Item.Chat, d.Ranked.Item.Day, d.Ranked.Item.Fingerprint), Tier: int(d.Ranked.Tier),
				Status: status, Reason: reason, Error: errMsg, ModelCalls: mc,
			})
		}
		return out
	}

	checkPackStop := func(days []packCandidate, checkYield bool) ([]UnitOutcome, bool) {
		if ctx.Err() != nil {
			return makePackOutcomes(days, "skipped", ctx.Err().Error(), "", 0), true
		}
		if cfg.Mode != ModeShadow && checkpointStop.Load() {
			return makePackOutcomes(days, "yielded", historyCheckpointStopReason, "", 0), true
		}
		// P1-5: honor any already-triggered global yield signal immediately.
		if ys.stopped() {
			return makePackOutcomes(days, "yielded", ys.reasonOr("yield_signal"), "", 0), true
		}
		if yield, miB := guard.ShouldYield(); yield {
			ys.trigger("memory_pressure")
			recordMemPeak(&memPeak, miB)
			memYields.Add(1)
			return makePackOutcomes(days, "yielded", "memory_pressure", "", 0), true
		}
		if checkYield && cfg.YieldCheck != nil {
			if y, reason := cfg.YieldCheck(ctx); y {
				ys.trigger(reason)
				return makePackOutcomes(days, "yielded", reason, "", 0), true
			}
		}
		return nil, false
	}

	prepareDay := func(r RankedQueueItem, nowRFCUnit string) (cand packCandidate, resolvedOutcome *UnitOutcome) {
		it := r.Item
		oc := UnitOutcome{
			Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
			Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Tier: int(r.Tier),
		}
		month := it.Day
		if len(month) >= 7 {
			month = month[:7]
		}
		var raw string
		answerPrompt := schema.DailyPrompt
		replayed := false
		archiveKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
		var existingRec ExtractDoneRecord
		hadDone := false
		privacy := inputPrivacy

		if rec, has, derr := done.Latest(it.Chat, it.Day, it.Fingerprint); derr != nil {
			addError("done lookup %s: %v", oc.Key, derr)
		} else if has {
			existingRec, hadDone = rec, true
		}

		var day KBDay
		var rawMessages []KBMessage
		dayLoaded := false
		removedLines := 0
		var archivedEntry RawEntry
		if hadDone {
			// R3-P0-1: load the exact RawEntry bound to existingRec.ArchiveDigest
			// (falling back to last valid row only for legacy done records without
			// ArchiveDigest) so a later uncommitted Phase-A archive row can never
			// be silently vouchsafed by an older done marker.
			if archived, aerr := loadArchivedAnswerForDone(ctx, deps.Store, existingRec); aerr == nil && archived.Text != "" {
				archivedEntry = archived
				raw = archived.Text
				replayed = true
				month = existingRec.Month
				archiveKey = existingRec.ArchiveKey
				answerPrompt = archived.Prompt
				if answerPrompt == "" {
					answerPrompt = existingRec.Prompt
				}
			} else if aerr != nil {
				addError("archive replay %s: %v", oc.Key, aerr)
			}
		} else if peerRaw, synthRec, ok := findPeerPackArchiveForDay(ctx, deps.Store, done, it); ok {
			// R4-P0-2 defense-in-depth: if a crash persisted a peer day's done
			// marker in a multi-day pack before this day's own done marker landed,
			// recover this day's exact archived cross-day RawEntry through the
			// full privacy / pilot-scope / verified-projection checks and write
			// this day's own ArchiveDigest-bound done marker in finalizeDay.
			archivedEntry = peerRaw
			existingRec = synthRec
			hadDone = true
			raw = peerRaw.Text
			replayed = true
			month = synthRec.Month
			archiveKey = synthRec.ArchiveKey
			answerPrompt = peerRaw.Prompt
			if answerPrompt == "" {
				answerPrompt = schema.DailyPrompt
			}
		}

		if privacy.contentActive() {
			var derr error
			day, derr = deps.KB.ReadDay(ctx, it.Chat, it.Day)
			if derr != nil {
				if errors.Is(derr, ErrDayNotFound) {
					commitMu.Lock()
					ok := recordTerminalSkip(it, SkipReasonMissingDay)
					commitMu.Unlock()
					if !ok {
						oc.Status = "error"
						oc.Error = "skip queue item (" + SkipReasonMissingDay + ") failed"
						return packCandidate{}, &oc
					}
					oc.Status = "skipped"
					oc.Reason = SkipReasonMissingDay
					missingDaySkips.Add(1)
					return packCandidate{}, &oc
				}
				oc.Status = "error"
				oc.Error = derr.Error()
				return packCandidate{}, &oc
			}
			dayLoaded = true
			rawMessages = day.Messages
			day.Messages, removedLines = privacy.filterMessages(day.Messages)
			if !dayHasVisibleText(day.Messages) {
				recordSkip(it, skipReasonPrivacyNoVisibleLines)
				oc.Status = "skipped"
				oc.Reason = skipReasonPrivacyNoVisibleLines
				privacySkips.Add(1)
				return packCandidate{}, &oc
			}
			chatPrivate, _ := privacy.privateChatIdentity(it.Chat)
			// R3-P0-1: ALWAYS validate the ACTUAL selected archivedEntry (not just
			// existingRec) whenever PrivacyGuard changed OR the selected archive
			// differs from existingRec's recorded source days (e.g. legacy done
			// record without ArchiveDigest pointing at a newly appended archive).
			needSourceCheck := hadDone && (existingRec.PrivacyGuard != guardID ||
				(replayed && !sameStringSlice(archivedEntry.SourceDays, existingRec.SourceDays)))
			if needSourceCheck {
				unsafe := removedLines > 0 || chatPrivate
				var privReadErr error
				if !unsafe && existingRec.InputHasContext {
					unsafe, privReadErr = archiveMetadataUnsafe(ctx, deps.Store, chatNames, speakerCtx, it, existingRec, privacy)
				}
				if !unsafe && privReadErr == nil {
					var archPtr *RawEntry
					if replayed {
						archPtr = &archivedEntry
					}
					unsafe, privReadErr = archiveSourceDaysUnsafe(ctx, deps.KB, deps.Store, it, existingRec, archPtr, privacy)
				}
				if privReadErr != nil {
					// R5-P1-1: never persist transient I/O or corrupt-archive
					// read failures as permanent privacy-skip markers.
					oc.Status = "error"
					oc.Error = "privacy check archive: " + privReadErr.Error()
					return packCandidate{}, &oc
				}
				if unsafe {
					recordSkip(it, skipReasonUnsafeArchivedAnswer)
					oc.Status = "skipped"
					oc.Reason = skipReasonUnsafeArchivedAnswer
					unsafeArchiveSkips.Add(1)
					return packCandidate{}, &oc
				}
			}
		}

		if replayed {
			// P0-3: in pilot mode with PilotMonths configured, NEVER reuse a
			// cross-month archive whose contributing SourceDays (or verified
			// entry evidence days) fall outside PilotMonths; fall through to
			// fresh in-scope extraction for it.Day instead.
			sourceDays := archivedEntry.SourceDays
			if len(sourceDays) == 0 {
				sourceDays = existingRec.SourceDays
			}
			sourceDayFPs := archivedEntry.SourceDayFingerprints
			if len(sourceDayFPs) == 0 {
				sourceDayFPs = existingRec.SourceDayFingerprints
			}

			var (
				p    *UnitProjection
				perr error
			)
			if archivedEntry.PipelineVersion != "" {
				// H03 & H04: new daily-pipeline archives carry their exact
				// verified projection (curate.EntryID, Era=history, cross-day
				// and Supply evidence, NonRealFiltered).
				p = restoreVerifiedProjection(it, archivedEntry, nowRFCUnit)
			} else {
				// P1-1: legacy archives (PipelineVersion == "") stay unified with
				// CLI history-replay on ProjectUnitWithOptions (h3- IDs) and NEVER
				// force a KB read when the old KB day has been deleted.
				var optLineBody map[int]string
				if dayLoaded {
					optLineBody = make(map[int]string, len(day.Messages))
					for _, m := range day.Messages {
						optLineBody[m.N] = norm.Parse(m.N, m.Text).Body
					}
				}
				p, perr = ProjectUnitWithOptions(it, raw, nowRFCUnit, ProjectOptions{
					PromptVersion:           answerPrompt,
					LineWho:                 archivedEntry.LineWho,
					LineSpeaker:             archivedEntry.LineSpeaker,
					LineBody:                optLineBody,
					VerifyObservationQuotes: optLineBody != nil,
				})
				if perr != nil {
					oc.Status = "error"
					oc.Error = "project answer: " + perr.Error()
					return packCandidate{}, &oc
				}
			}
			// P2-1: preserve recorded NonRealFiltered count across mode-switch replays.
			if p != nil && p.NonRealFiltered == 0 && existingRec.NonRealFiltered > 0 {
				p.NonRealFiltered = existingRec.NonRealFiltered
			}
			if !archiveWithinPilotMonths(cfg, it.Day, sourceDays, p) {
				// Cross-month shadow archive exceeds PilotMonths scope: refuse
				// to reuse it and fall through to fresh in-scope extraction.
				replayed = false
				archivedEntry = RawEntry{}
				raw = ""
			} else {
				// P0-2: check restored projection entries/evidence directly against
				// the active privacy policy (keywords + blocked senders) in addition
				// to source-day fingerprint/content checks.
				if privacy.contentActive() && projectionMatchesPrivacy(p, privacy) {
					recordSkip(it, skipReasonUnsafeArchivedAnswer)
					oc.Status = "skipped"
					oc.Reason = skipReasonUnsafeArchivedAnswer
					unsafeArchiveSkips.Add(1)
					return packCandidate{}, &oc
				}
				// R3-P1-3: enforce unified stop / YieldCheck check before committing
				// an existing-archive replay as well as fresh extractions.
				if stopped, ok := checkPackStop([]packCandidate{{Ranked: r}}, true); ok && len(stopped) > 0 {
					return packCandidate{}, &stopped[0]
				}
				extractAt := archivedEntry.At
				if ea := existingRec.EffectiveExtractAt(); ea != "" {
					extractAt = ea
				}
				doneOc := finalizeDay(r, p, raw, answerPrompt, month, archiveKey, ArchiveDigest(archivedEntry), extractAt, true, hadDone, false, false, -1, existingRec, 0, sourceDays, sourceDayFPs, p.ViaDailyPipeline, nowRFCUnit)
				return packCandidate{}, &doneOc
			}
		}

		if cfg.Model == nil {
			oc.Status = "error"
			oc.Error = "history executor: model caller not configured"
			return packCandidate{}, &oc
		}
		if !dayLoaded {
			var derr error
			day, derr = deps.KB.ReadDay(ctx, it.Chat, it.Day)
			if derr != nil {
				if errors.Is(derr, ErrDayNotFound) {
					commitMu.Lock()
					ok := recordTerminalSkip(it, SkipReasonMissingDay)
					commitMu.Unlock()
					if !ok {
						oc.Status = "error"
						oc.Error = "skip queue item (" + SkipReasonMissingDay + ") failed"
						return packCandidate{}, &oc
					}
					oc.Status = "skipped"
					oc.Reason = SkipReasonMissingDay
					missingDaySkips.Add(1)
					return packCandidate{}, &oc
				}
				oc.Status = "error"
				oc.Error = derr.Error()
				return packCandidate{}, &oc
			}
			rawMessages = day.Messages
		}
		rawFP := FingerprintDay(it.Chat, it.Day, CanonicalDayLines(rawMessages), time.Time{}).Fingerprint
		// H08: when a queue item carries a canonical SHA-256 day fingerprint, verify
		// that the freshly read KB day still matches it before packing/extracting so
		// stale-content answers are never archived under a drifted real fingerprint.
		if isCanonicalSHA256Hex(it.Fingerprint) && rawFP != it.Fingerprint {
			oc.Status = "error"
			oc.Error = "day content changed since enqueue (fingerprint mismatch)"
			return packCandidate{}, &oc
		}
		if visibleBodyRunes(day.Messages) < MinHistoryBodyRunes {
			if removedLines > 0 {
				recordSkip(it, skipReasonPrivacyNoVisibleLines)
				oc.Status = "skipped"
				oc.Reason = skipReasonPrivacyNoVisibleLines
				privacySkips.Add(1)
				return packCandidate{}, &oc
			}
			commitMu.Lock()
			ok := recordTerminalSkip(it, SkipReasonShortFragment)
			commitMu.Unlock()
			if !ok {
				oc.Status = "error"
				oc.Error = "skip queue item (" + SkipReasonShortFragment + ") failed"
				return packCandidate{}, &oc
			}
			oc.Status = "skipped"
			oc.Reason = SkipReasonShortFragment
			shortFragmentSkips.Add(1)
			return packCandidate{}, &oc
		}
		return packCandidate{
			Ranked:         r,
			Day:            day,
			RemovedLines:   removedLines,
			Tokens:         dayBodyTokens(day.Messages),
			RawFingerprint: rawFP,
		}, nil
	}

	var executeFreshPack func(days []packCandidate, meta KBMeta, ictx DailyInputContext, privacy InputPrivacy, depth int) []UnitOutcome
	executeFreshPack = func(days []packCandidate, meta KBMeta, ictx DailyInputContext, privacy InputPrivacy, depth int) []UnitOutcome {
		if len(days) == 0 {
			return nil
		}
		nowRFCUnit := cfg.Now().UTC().Format(time.RFC3339Nano)
		packModelCalls := 0
		bisect := func() []UnitOutcome {
			// H14: reconcile failed parent packModelCalls onto the returned outcomes
			// so sum(oc.ModelCalls) == rep.ModelCalls even across bisects or early stops.
			attachParentCalls := func(out []UnitOutcome) []UnitOutcome {
				if len(out) > 0 && packModelCalls > 0 {
					out[0].ModelCalls += packModelCalls
				}
				return out
			}
			// H09: check cancel / checkpointStop / memory / yield before BOTH left
			// and right subtrees so a stop signal never starts wasted bisect work.
			if stopped, ok := checkPackStop(days, true); ok {
				return attachParentCalls(stopped)
			}
			mid := len(days) / 2
			left := executeFreshPack(days[:mid], meta, ictx, privacy, depth+1)
			if stopped, ok := checkPackStop(days[mid:], true); ok {
				return attachParentCalls(append(left, stopped...))
			}
			right := executeFreshPack(days[mid:], meta, ictx, privacy, depth+1)
			return attachParentCalls(append(left, right...))
		}

		// H11: compute/preserve each day's own provenance (all days in one pack
		// share an equivalent provenancePackKey after buildChatDayPacks).
		dayProvs := make([]*schema.Provenance, len(days))
		for i, d := range days {
			if d.Provenance != nil {
				dayProvs[i] = d.Provenance
			} else {
				dayProvs[i] = archiveProvenance(ctx, deps, d.Ranked.Item, d.Day)
			}
		}
		first := days[0]
		prov := dayProvs[0]
		packSpace := strings.TrimSpace(ictx.Space)
		if packSpace == "" {
			packSpace = strings.TrimSpace(meta.Space)
		}
		if packSpace == "" && prov != nil {
			packSpace = strings.TrimSpace(prov.Space)
		}
		comp := buildCompositePackInput(days, ictx, cfg.Language, prov, privacy)

		// Chunking: reuse dailyParts via DailyPipeline.ChunkLines for single days
		// that exceed dailyBatchTokens; multi-day packs are already capped at ~8K
		// tokens and stay as 1 chunk (bisected by date on failure).
		var chunks []DailyChunk
		if len(days) == 1 && cfg.DailyPipeline != nil {
			chunks = cfg.DailyPipeline.ChunkLines(comp.ParsedLines)
		}
		if len(chunks) == 0 {
			allShown := make(map[int]bool, len(comp.ParsedLines))
			for _, l := range comp.ParsedLines {
				allShown[l.N] = true
			}
			chunks = []DailyChunk{{Shown: allShown}}
		}

		chunkRaws := make([]string, 0, len(chunks))
		var verifiedEntries []*entry.Entry
		totalObs, totalFacts, totalNonReal := 0, 0, 0
		nonRealByDay := map[string]int{}

		for chunkIdx, ch := range chunks {
			// H09/P2-1: check cancel / memory / yield / checkpointStop before subsequent
			// chunks, preserving already-incurred packModelCalls on early stop.
			if chunkIdx > 0 {
				if stopped, ok := checkPackStop(days, true); ok {
					if len(stopped) > 0 && packModelCalls > 0 {
						stopped[0].ModelCalls += packModelCalls
					}
					return stopped
				}
			}
			chunkIn := comp.Input
			if len(chunks) > 1 {
				chunkIn = filterDailyInputByChunk(comp.Input, ch.Shown)
			}
			req, rerr := RenderContractRequest(first.Ranked.Item, chunkIn)
			if rerr != nil {
				if ctx.Err() == nil && len(days) > 1 && depth < maxPackBisectDepth {
					return bisect()
				}
				return makePackOutcomes(days, "error", "", rerr.Error(), packModelCalls)
			}
			req.Multiple = len(ranked) >= 2
			call := func() (string, error) {
				release, err := gate.Acquire(ctx)
				if err != nil {
					return "", err
				}
				defer release()
				modelCalls.Add(1)
				packModelCalls++
				answer, err := cfg.Model.CallContract(ctx, req)
				if err != nil {
					return "", err
				}
				var head struct {
					Observations []json.RawMessage `json:"observations"`
					Facts        []json.RawMessage `json:"facts"`
				}
				if json.Unmarshal([]byte(extractContractJSON(answer)), &head) != nil || (head.Observations == nil && head.Facts == nil) {
					return "", &model.UnreadableOutputError{Message: "invalid history extraction JSON"}
				}
				return answer, nil
			}
			answer, merr := call()
			invalidOutput := errors.Is(merr, model.ErrUnreadableOutput)
			if len(days) == 1 && ctx.Err() == nil {
				if caller, ok := cfg.Model.(*ModelContractCaller); ok && invalidOutput && caller.canLowerEffort() {
					req.lowEffort = true
					answer, merr = call()
				}
			}
			if merr != nil {
				// H02: cancellation ALWAYS takes precedence over refusal/error classification
				// so a canceled multi-day request can never mark day 0 refused or Ack it.
				if ctx.Err() != nil || errors.Is(merr, context.Canceled) || errors.Is(merr, context.DeadlineExceeded) {
					reason := merr.Error()
					if ctx.Err() != nil {
						reason = ctx.Err().Error()
					}
					return makePackOutcomes(days, "skipped", reason, "", packModelCalls)
				}
				// H09: only content/payload/output failures bisect; rate-limit (429),
				// hub pause, and unavailable errors must NOT amplify load via bisecting.
				if len(days) > 1 && depth < maxPackBisectDepth && !isNonBisectableModelErr(merr) {
					return bisect()
				}
				// H02: permanent refusal skip + queue Ack is allowed ONLY after isolating
				// the refusal down to a single day (len(days) == 1).
				if len(days) == 1 && !invalidOutput && errors.Is(merr, model.ErrRefused) {
					oc := UnitOutcome{
						Chat: first.Ranked.Item.Chat, Day: first.Ranked.Item.Day, Fingerprint: first.Ranked.Item.Fingerprint,
						Key: QueueKey(first.Ranked.Item.Chat, first.Ranked.Item.Day, first.Ranked.Item.Fingerprint), Tier: int(first.Ranked.Tier),
						ModelCalls: packModelCalls, Status: "skipped", Reason: skipReasonModelRefused,
					}
					refusalSkips.Add(1)
					if werr := refusalSkipStore.Append(RefusalSkipRecord{
						Key:    oc.Key,
						Reason: skipReasonModelRefused,
						At:     nowRFCUnit,
					}); werr != nil {
						addError("write refusal skip marker %s: %v", oc.Key, werr)
					}
					commitMu.Lock()
					if aerr := queue.Ack(first.Ranked.Item); aerr != nil {
						addError("ack refused queue item %s: %v", oc.Key, aerr)
					} else {
						ackedKeys[oc.Key] = true
					}
					commitMu.Unlock()
					return []UnitOutcome{oc}
				}
				reason := ""
				if invalidOutput {
					reason = pendingInvalidOutput
				}
				return makePackOutcomes(days, "error", reason, merr.Error(), packModelCalls)
			}
			chunkRaws = append(chunkRaws, answer)

			if cfg.DailyPipeline != nil {
				vres, verr := cfg.DailyPipeline.VerifyAndProject(DailyVerifyRequest{
					Chat:          first.Ranked.Item.Chat,
					ChatName:      comp.Input.ChatName,
					Kind:          comp.Input.Kind,
					Source:        first.Ranked.Item.Source,
					Entity:        ictx.Entity,
					MailSourceID:  ictx.MailSourceID,
					Tags:          ictx.Tags,
					Space:         packSpace,
					Day:           comp.Input.Day,
					Language:      cfg.Language,
					PromptVersion: schema.DailyPrompt,
					NowRFC:        nowRFCUnit,
					OwnerNames:    comp.Input.Owner,
					Members:       ictx.Members,
					Projects:      ictx.Projects,
					Lines:         comp.ParsedLines,
					Shown:         ch.Shown,
					Who:           comp.Who,
					WhoAuthority:  comp.WhoAuthority,
					WhoReportedBy: comp.WhoReportedBy,
					LineDay:       comp.LineDay,
					LineOrigN:     comp.LineOrigN,
					RawAnswer:     answer,
				})
				if verr != nil || (vres != nil && vres.NeedsBisect) {
					if ctx.Err() != nil {
						return makePackOutcomes(days, "skipped", ctx.Err().Error(), "", packModelCalls)
					}
					if len(days) > 1 && depth < maxPackBisectDepth {
						return bisect()
					}
					if verr != nil {
						return makePackOutcomes(days, "error", "", "verify answer: "+verr.Error(), packModelCalls)
					}
					if len(days) > 1 {
						return makePackOutcomes(days, "error", "", "verify answer: multi-day bisect depth exhausted", packModelCalls)
					}
				}
				if vres != nil {
					totalObs += vres.Observations
					totalFacts += vres.Facts
					totalNonReal += vres.NonRealFiltered
					for dayKey, cnt := range vres.NonRealByDay {
						nonRealByDay[dayKey] += cnt
					}
					verifiedEntries = append(verifiedEntries, vres.Entries...)
				}
			}
		}

		// Produce per-day raw answers (remapping composite N -> day-local origN for
		// multi-day packs, or merging dailyParts chunk answers for single days).
		var perDayRaws []string
		if len(days) == 1 {
			perDayRaws = []string{mergeChunkAnswers(chunkRaws)}
		} else {
			var serr error
			perDayRaws, serr = sliceCompositeAnswerByDay(chunkRaws[0], days, comp.LineDay, comp.LineOrigN)
			if serr != nil {
				if ctx.Err() != nil {
					return makePackOutcomes(days, "skipped", ctx.Err().Error(), "", packModelCalls)
				}
				if depth < maxPackBisectDepth {
					return bisect()
				}
				return makePackOutcomes(days, "error", "", "slice composite answer: "+serr.Error(), packModelCalls)
			}
		}

		// Build per-day projections before archiving.
		dayProjs := make([]*UnitProjection, len(days))
		if cfg.DailyPipeline != nil {
			dayIdxByDay := make(map[string]int, len(days))
			for i, d := range days {
				dayIdxByDay[d.Ranked.Item.Day] = i
				dayProjs[i] = &UnitProjection{
					Item:             d.Ranked.Item,
					AsOf:             asOfDay(nowRFCUnit),
					RawAnswer:        perDayRaws[i],
					AnswerBytes:      len(perDayRaws[i]),
					ViaDailyPipeline: true,
					Entries:          []*entry.Entry{},
				}
				if parsed, perr := parseContractAnswer(perDayRaws[i]); perr == nil {
					dayProjs[i].Observations = parsed.TotalObservations
					dayProjs[i].Facts = parsed.TotalFacts
				}
			}
			if len(days) == 1 {
				dayProjs[0].Observations = totalObs
				dayProjs[0].Facts = totalFacts
				dayProjs[0].NonRealFiltered = totalNonReal
				dayProjs[0].Entries = verifiedEntries
			} else {
				for _, e := range verifiedEntries {
					if e == nil {
						continue
					}
					idx, ok := dayIdxByDay[e.Last]
					if !ok {
						idx = len(days) - 1
					}
					dayProjs[idx].Entries = append(dayProjs[idx].Entries, e)
				}
				// H14: reconcile multi-day NonRealFiltered per day so per-day
				// projections and extract-done records match totalNonReal.
				assignedNonReal := 0
				for dayKey, cnt := range nonRealByDay {
					if idx, ok := dayIdxByDay[dayKey]; ok {
						dayProjs[idx].NonRealFiltered += cnt
						assignedNonReal += cnt
					}
				}
				if rem := totalNonReal - assignedNonReal; rem > 0 {
					dayProjs[len(days)-1].NonRealFiltered += rem
				}
			}
		} else {
			for i, d := range days {
				projOpts := ProjectOptions{
					PromptVersion: schema.DailyPrompt,
					LineWho:       comp.DayLineWho[i],
					LineSpeaker:   comp.DayLineSpeaker[i],
					LineBody:      comp.DayLineBody[i],
				}
				p, perr := ProjectUnitWithOptions(d.Ranked.Item, perDayRaws[i], nowRFCUnit, projOpts)
				if perr != nil {
					if ctx.Err() != nil {
						return makePackOutcomes(days, "skipped", ctx.Err().Error(), "", packModelCalls)
					}
					if len(days) > 1 && depth < maxPackBisectDepth {
						return bisect()
					}
					return makePackOutcomes(days, "error", "", "project answer: "+perr.Error(), packModelCalls)
				}
				dayProjs[i] = p
			}
		}

		arch, aerr := deps.Store.RawArchive()
		if aerr != nil {
			return makePackOutcomes(days, "error", "", "open raw archive: "+aerr.Error(), packModelCalls)
		}

		// Build full-pack day->body, day->who, and extraction-time source-day
		// fingerprint maps so VerifiedQuotes, SourceLineWho, and
		// SourceDayFingerprints cover all contributing days completely (P0-2/H05).
		dayBodiesByDay := make(map[string]map[int]string, len(days))
		dayWhoByDay := make(map[string]map[int]string, len(days))
		packSourceDays := make([]string, 0, len(days))
		packSourceDayFPs := make(map[string]string, len(days))
		for i, d := range days {
			dayKey := d.Ranked.Item.Day
			dayBodiesByDay[dayKey] = comp.DayLineBody[i]
			dayWhoByDay[dayKey] = comp.DayLineWho[i]
			packSourceDays = append(packSourceDays, dayKey)
			fp := d.RawFingerprint
			if fp == "" {
				fp = FingerprintDay(d.Ranked.Item.Chat, dayKey, CanonicalDayLines(d.Day.Messages), time.Time{}).Fingerprint
			}
			packSourceDayFPs[dayKey] = fp
		}
		sort.Strings(packSourceDays)

		pipelineVer := ""
		if cfg.DailyPipeline != nil {
			pipelineVer = schema.DailyPrompt + "@" + schema.Ruleset
		}

		// P1-4, P1-5, R3-P0-2 & R3-P1-3: two-phase durable archival + done-marker
		// barrier before finalizing/Acking ANY day in the pack.
		// Phase A persists ALL per-day raw archives first; Phase A2 (multi-day
		// packs) persists ALL ArchiveDigest-bound ExtractDoneRecords BEFORE any
		// day commits state or Acks its queue item. Thus even if Day A commits
		// and Acks in Phase B and Day B is canceled/yielded/fails before commit,
		// Day B already has its durable archive + bound done marker on disk and
		// recovers its full cross-day facts on the next round with zero loss.
		type preparedArchiveDay struct {
			month         string
			archiveKey    string
			archiveDigest string
			sourceDays    []string
			sourceFPs     map[string]string
		}
		preparedDays := make([]preparedArchiveDay, len(days))
		for i, d := range days {
			if stopped, ok := checkPackStop(days, true); ok {
				if len(stopped) > 0 && packModelCalls > 0 {
					stopped[0].ModelCalls += packModelCalls
				}
				return stopped
			}
			it := d.Ranked.Item
			month := it.Day
			if len(month) >= 7 {
				month = month[:7]
			}
			archiveKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
			verifiedQuotes, sourceLineWho := collectVerifiedQuoteDigests(dayProjs[i], it.Day, dayBodiesByDay, dayWhoByDay)
			var rowSourceDays []string
			var rowSourceFPs map[string]string
			if len(packSourceDays) > 1 {
				rowSourceDays = packSourceDays
				rowSourceFPs = packSourceDayFPs
			} else {
				rowSourceFPs = map[string]string{it.Day: packSourceDayFPs[it.Day]}
			}
			var verifiedEntriesToArchive []*entry.Entry
			if pipelineVer != "" && len(dayProjs[i].Entries) > 0 {
				verifiedEntriesToArchive = make([]*entry.Entry, 0, len(dayProjs[i].Entries))
				for _, ve := range dayProjs[i].Entries {
					if ve != nil {
						verifiedEntriesToArchive = append(verifiedEntriesToArchive, ve.CloneAsHistoryCandidate())
					}
				}
			}
			rawEntry := RawEntry{
				Key: archiveKey, Chat: it.Chat, Day: it.Day, At: nowRFCUnit,
				Step: "daily", Prompt: schema.DailyPrompt, Text: perDayRaws[i], Provenance: dayProvs[i],
				LineWho: comp.DayLineWho[i], LineSpeaker: comp.DayLineSpeaker[i], InputMeta: comp.DayInputMeta[i],
				VerifiedQuotes:        verifiedQuotes,
				PipelineVersion:       pipelineVer,
				VerifiedEntries:       verifiedEntriesToArchive,
				SourceDays:            rowSourceDays,
				SourceDayFingerprints: rowSourceFPs,
				SourceLineWho:         sourceLineWho,
				NonRealFiltered:       dayProjs[i].NonRealFiltered,
			}
			// R4-P1-3: ensure target month archive is verified/healthy before
			// appending so unrepairable mid-archive corruption fails closed.
			if _, merr := arch.EnsureMonthReady(ctx, month); merr != nil {
				return makePackOutcomes(days, "error", "", "archive raw answer: "+merr.Error(), packModelCalls)
			}
			if aerr := arch.Append(month, rawEntry); aerr != nil {
				// P1-4: do NOT finalize/Ack any earlier day when a later day's
				// archive append fails; return error outcomes with packModelCalls
				// reconciled onto outcome 0 so the whole pack retries cleanly.
				return makePackOutcomes(days, "error", "", "archive raw answer: "+aerr.Error(), packModelCalls)
			}
			archived.Add(1)
			preparedDays[i] = preparedArchiveDay{
				month:         month,
				archiveKey:    archiveKey,
				archiveDigest: ArchiveDigest(rawEntry),
				sourceDays:    rowSourceDays,
				sourceFPs:     rowSourceFPs,
			}
		}

		// Phase A2 (R3-P0-2, R4-P0-2, R4-P2-1, R5-P0-1, R5-P1-3): for multi-day
		// packs, check stop ONCE before Phase A2, compute initial preview Slots
		// under commitMu without mutating popIdx, and write ALL days'
		// ArchiveDigest- and ExtractAt-bound ExtractDoneRecords in one contiguous
		// AppendBatch write+fsync (with truncate rollback on failure) BEFORE
		// Phase B commits or Acks any day. In Pilot/Active modes, Phase B still
		// re-settles each day sequentially under commitMu against the live
		// updated popIdx so same-slot commits remain visible to subsequent days!
		preMarked := false
		alreadySettled := false
		var preMarkedSlots []int
		if len(days) > 1 {
			if stopped, ok := checkPackStop(days, true); ok {
				if len(stopped) > 0 && packModelCalls > 0 {
					stopped[0].ModelCalls += packModelCalls
				}
				return stopped
			}
			commitMu.Lock()
			if cfg.Population != nil && !popIdxLoaded {
				pop, perr := cfg.Population.SlotPopulation(ctx)
				if perr != nil {
					addError("slot population pack %s: %v", days[0].Ranked.Item.Chat, perr)
				} else {
					popIdx = indexPopulationBySlot(pop)
					popIdxLoaded = true
				}
			}
			asOf := cfg.Now().Format("2006-01-02")
			preMarkedSlots = make([]int, len(days))
			for i := range days {
				settleUnitProjectionWithIndex(dayProjs[i], popIdx, cfg.Corrections, asOf, cfg.Aliases)
				preMarkedSlots[i] = len(dayProjs[i].SlotResults)
			}
			commitMu.Unlock()
			// Only Shadow mode skips re-settlement in Phase B (Shadow never
			// commits entries into popIdx). Pilot/Active MUST re-settle each day
			// under commitMu in Phase B so earlier days' commits update popIdx!
			alreadySettled = cfg.Mode == ModeShadow

			doneRecs := make([]ExtractDoneRecord, len(days))
			for i, d := range days {
				it := d.Ranked.Item
				pd := preparedDays[i]
				unitMC := 0
				if i == 0 {
					unitMC = packModelCalls
				}
				doneRecs[i] = ExtractDoneRecord{
					Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
					Batch: it.Batch, Mode: string(cfg.Mode), Prompt: schema.DailyPrompt, At: nowRFCUnit, ExtractAt: nowRFCUnit,
					Month: pd.month, ArchiveKey: pd.archiveKey, ArchiveDigest: pd.archiveDigest,
					AnswerBytes: len(perDayRaws[i]), Observations: dayProjs[i].Observations,
					Facts: dayProjs[i].Facts, NonRealFiltered: dayProjs[i].NonRealFiltered,
					Entries: len(dayProjs[i].Entries), Slots: preMarkedSlots[i],
					ModelCalls: unitMC, Replayed: false,
					PrivacyGuard: guardID, InputHasContext: true,
					SourceDays: pd.sourceDays, SourceDayFingerprints: pd.sourceFPs, ViaDailyPipeline: pipelineVer != "",
				}
			}
			if derr := done.AppendBatch(doneRecs); derr != nil {
				return makePackOutcomes(days, "error", "", "write done marker: "+derr.Error(), packModelCalls)
			}
			doneMarked.Add(int64(len(doneRecs)))
			preMarked = true
		}

		// Phase B: finalize each archived day, checking stop / YieldCheck
		// conditions uniformly before EVERY day (including single-day day 0)
		// so foreground daily runs / memory / cancel stops never commit late (P1-5 & R3-P1-3).
		outcomes := make([]UnitOutcome, 0, len(days))
		for i, d := range days {
			if stopped, ok := checkPackStop(days[i:], true); ok {
				if i == 0 && len(stopped) > 0 && packModelCalls > 0 {
					stopped[0].ModelCalls += packModelCalls
				}
				outcomes = append(outcomes, stopped...)
				break
			}
			unitMC := 0
			if i == 0 {
				unitMC = packModelCalls
			}
			pd := preparedDays[i]
			pSlots := -1
			if preMarked && i < len(preMarkedSlots) {
				pSlots = preMarkedSlots[i]
			}
			oc := finalizeDay(d.Ranked, dayProjs[i], perDayRaws[i], schema.DailyPrompt, pd.month, pd.archiveKey, pd.archiveDigest, nowRFCUnit, false, false, preMarked, alreadySettled, pSlots, ExtractDoneRecord{}, unitMC, pd.sourceDays, pd.sourceFPs, pipelineVer != "", nowRFCUnit)
			outcomes = append(outcomes, oc)
		}
		return outcomes
	}

	processWork := func(work execWorkItem) []UnitOutcome {
		if len(work.Items) == 0 {
			return nil
		}
		makeAllStatus := func(status, reason string) []UnitOutcome {
			out := make([]UnitOutcome, 0, len(work.Items))
			for _, r := range work.Items {
				it := r.Item
				out = append(out, UnitOutcome{
					Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
					Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Tier: int(r.Tier),
					Status: status, Reason: reason,
				})
			}
			return out
		}
		if cfg.Mode != ModeShadow && checkpointStop.Load() {
			return makeAllStatus("yielded", historyCheckpointStopReason)
		}
		if yield, miB := guard.ShouldYield(); yield {
			ys.trigger("memory_pressure")
			recordMemPeak(&memPeak, miB)
			memYields.Add(1)
			return makeAllStatus("yielded", "memory_pressure")
		}
		recordMemPeak(&memPeak, guard.Sample())
		if cfg.YieldCheck != nil {
			if y, reason := cfg.YieldCheck(ctx); y {
				ys.trigger(reason)
				return makeAllStatus("yielded", reason)
			}
		}
		if ctx.Err() != nil {
			return makeAllStatus("skipped", ctx.Err().Error())
		}

		nowRFCUnit := cfg.Now().UTC().Format(time.RFC3339Nano)
		var out []UnitOutcome
		var ready []packCandidate
		for _, r := range work.Items {
			cand, resolved := prepareDay(r, nowRFCUnit)
			if resolved != nil {
				out = append(out, *resolved)
				continue
			}
			ready = append(ready, cand)
		}
		if len(ready) == 0 {
			return out
		}

		// Resolve shared chat metadata + speaker context once for the chat pack and
		// enforce structural admission per day before building any model request.
		chatID := ready[0].Ranked.Item.Chat
		meta, metaErr := chatNames.resolveMeta(ctx, chatID)
		var ictx DailyInputContext
		ictxResolved := false
		if metaErr == nil && !isBotKind(meta.Kind) && isGroupKind(meta.Kind) {
			ictx = speakerCtx.resolveUnit(ctx, meta)
			ictxResolved = true
		}

		admitted := make([]packCandidate, 0, len(ready))
		for _, d := range ready {
			it := d.Ranked.Item
			oc := UnitOutcome{
				Chat: it.Chat, Day: it.Day, Fingerprint: it.Fingerprint,
				Key: QueueKey(it.Chat, it.Day, it.Fingerprint), Tier: int(d.Ranked.Tier),
			}
			if reason := checkChatStructuralAdmission(ctx, it, d.Day.Messages, meta, metaErr == nil, ictx.Members, speakerCtx); reason != "" {
				if reason == SkipReasonNoOwnerGroup && d.RemovedLines > 0 {
					recordSkip(it, skipReasonPrivacyNoVisibleLines)
					oc.Status = "skipped"
					oc.Reason = skipReasonPrivacyNoVisibleLines
					privacySkips.Add(1)
					out = append(out, oc)
					continue
				}
				commitMu.Lock()
				ok := recordTerminalSkip(it, reason)
				commitMu.Unlock()
				if !ok {
					oc.Status = "error"
					oc.Error = "skip queue item (" + reason + ") failed"
					out = append(out, oc)
					continue
				}
				oc.Status = "skipped"
				oc.Reason = reason
				if reason == SkipReasonBotChat {
					botChatSkips.Add(1)
				} else if reason == SkipReasonNoOwnerGroup {
					noOwnerGroupSkips.Add(1)
				}
				out = append(out, oc)
				continue
			}
			admitted = append(admitted, d)
		}
		if len(admitted) == 0 {
			return out
		}
		privacy := inputPrivacy
		if len(cfg.PrivacyKeywords) > 0 {
			privacy.DisplayName = meta.Name
		}
		if !ictxResolved {
			ictx = speakerCtx.resolveUnit(ctx, meta)
		}
		// H11: compute each day's own provenance BEFORE re-packing so days with
		// unequal Space/Workspace/SessionClass (e.g. a cron-only day vs a normal
		// human day of the same chat) split into separate packs and archive their
		// true per-day provenance.
		for i := range admitted {
			admitted[i].Provenance = archiveProvenance(ctx, deps, admitted[i].Ranked.Item, admitted[i].Day)
		}
		// H08/H11/H13: re-pack admitted days strictly by freshly read post-filter
		// token counts, provenance equivalence, and distinct calendar dates so
		// content growth or duplicate-day fingerprints can never violate caps.
		subPacks := buildChatDayPacks(admitted, DefaultPackMaxBodyTokens, DefaultPackMaxSpanDays)
		for subIdx, sp := range subPacks {
			if subIdx > 0 {
				if stopped, ok := checkPackStop(sp.Days, true); ok {
					out = append(out, stopped...)
					// Also mark remaining unstarted sub-packs consistently.
					for _, rem := range subPacks[subIdx+1:] {
						out = append(out, makePackOutcomes(rem.Days, stopped[0].Status, stopped[0].Reason, "", 0)...)
					}
					break
				}
			}
			out = append(out, executeFreshPack(sp.Days, meta, ictx, privacy, 0)...)
		}
		return out
	}

	// Worker pool bounded by the concurrency limit.
	workers := cfg.MaxConcurrency
	if workers > len(workItems) {
		workers = len(workItems)
	}
	jobs := make(chan execWorkItem)
	var wg sync.WaitGroup
	var mu sync.Mutex
	outcomes := make([]UnitOutcome, 0, len(ranked))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for work := range jobs {
				ocs := processWork(work)
				mu.Lock()
				outcomes = append(outcomes, ocs...)
				mu.Unlock()
			}
		}()
	}
dispatch:
	for _, work := range workItems {
		if ys.stopped() || checkpointStop.Load() {
			break
		}
		select {
		case jobs <- work:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()

	// Round-end / cancellation / exit checkpoint: one final Save+Publish covers every
	// unit committed during the round, then their queue terminal events are appended.
	commitMu.Lock()
	if len(pendingAcks) > 0 {
		_ = flushCheckpointLocked(true, "round end")
	}
	for i := range outcomes {
		oc := &outcomes[i]
		oc.Acked = ackedKeys[oc.Key]
		if committedKeys[oc.Key] && !oc.Acked && oc.Status != "error" && oc.Status != "yielded" {
			oc.Status = "error"
			if checkpointErr != nil {
				oc.Error = "checkpoint not durable: " + checkpointErr.Error()
			} else {
				oc.Error = "queue acknowledgement not completed"
			}
		}
	}
	commitMu.Unlock()

	rep.Outcomes = outcomes
	for _, oc := range outcomes {
		switch oc.Status {
		case "processed":
			rep.Processed++
		case "replayed":
			rep.Replayed++
			rep.Processed++
		case "shadow":
			rep.Shadow++
		case "yielded":
			if rep.YieldReason == "" {
				rep.YieldReason = oc.Reason
			}
			rep.Yielded = true
		case "error":
			if oc.Reason == pendingInvalidOutput {
				rep.PendingOutput++
			}
			addError("unit %s/%s: %s", oc.Chat, oc.Day, oc.Error)
		}
		if oc.Acked {
			rep.Acked++
		}
		rep.EntriesProduced += oc.Entries
		rep.SlotResults += oc.Slots
		rep.CurrentValues += oc.Current
		rep.HistoricalValues += oc.Historical
	}
	rep.ModelCalls = int(modelCalls.Load())
	rep.Committed = int(committedUnits.Load())
	rep.Archived = int(archived.Load())
	rep.DoneMarked = int(doneMarked.Load())
	rep.SkippedByPrivacy += int(privacySkips.Load())
	rep.SkippedUnsafeArchive += int(unsafeArchiveSkips.Load())
	rep.SkippedByRefusal += int(refusalSkips.Load())
	rep.SkippedMissingDay += int(missingDaySkips.Load())
	rep.SkippedShortFragment += int(shortFragmentSkips.Load())
	rep.SkippedBotChat += int(botChatSkips.Load())
	rep.SkippedNoOwnerGroup += int(noOwnerGroupSkips.Load())
	rep.MemoryPeakMiB = memPeak.Load()
	rep.MemoryYields = int(memYields.Load())
	if ys.stopped() && rep.YieldReason == "" {
		rep.YieldReason = ys.reasonOr("yield_signal")
		rep.Yielded = true
	}
	if ctx.Err() != nil {
		return finish(), ctx.Err()
	}
	return finish(), nil
}

// isNonBisectableModelErr reports whether err is a cancellation, rate-limit,
// hub-pause, or availability failure that must NOT be amplified by bisecting
// a multi-day pack into smaller requests (H09).
func isNonBisectableModelErr(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, model.ErrRateLimited) ||
		errors.Is(err, model.ErrPaused) ||
		errors.Is(err, model.ErrUnavailable)
}

// isCanonicalSHA256Hex reports whether s is a 64-character lowercase hex SHA-256
// fingerprint produced by FingerprintDay (as opposed to a short synthetic test token).
func isCanonicalSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// archiveWithinPilotMonths reports whether an archived extraction's primary day,
// contributing SourceDays, and restored entry evidence days all fall within
// cfg.PilotMonths when running in pilot mode (P0-3).
func archiveWithinPilotMonths(cfg ExecConfig, primaryDay string, sourceDays []string, p *UnitProjection) bool {
	if cfg.Mode != ModePilot || len(cfg.PilotMonths) == 0 {
		return true
	}
	allowed := make(map[string]bool, len(cfg.PilotMonths))
	for _, m := range cfg.PilotMonths {
		if m = strings.TrimSpace(m); m != "" {
			allowed[m] = true
		}
	}
	if len(allowed) == 0 {
		return true
	}
	checkDay := func(d string) bool {
		d = strings.TrimSpace(d)
		if d == "" {
			return true
		}
		return allowed[d[:min(7, len(d))]]
	}
	if !checkDay(primaryDay) {
		return false
	}
	for _, sd := range sourceDays {
		if !checkDay(sd) {
			return false
		}
	}
	if p != nil {
		for _, e := range p.Entries {
			for _, d := range e.EvidenceDays() {
				if !checkDay(d) {
					return false
				}
			}
		}
	}
	return true
}

// projectionMatchesPrivacy reports whether any restored entry's text or evidence
// matches pf.Keywords or pf.BlockSenders (P0-2).
func projectionMatchesPrivacy(p *UnitProjection, pf InputPrivacy) bool {
	if p == nil || !pf.contentActive() {
		return false
	}
	var matchText func(string) bool
	if len(pf.Keywords) > 0 {
		matchText = func(s string) bool { return triage.PrivateLine(s, pf.Keywords) }
	}
	var matchSpeaker func(string) bool
	if len(pf.BlockSenders) > 0 {
		matchSpeaker = func(s string) bool { return triage.BlockedSender(s, pf.BlockSenders) }
	}
	for _, e := range p.Entries {
		if e.MatchesPrivacy(matchText, matchSpeaker) {
			return true
		}
	}
	return false
}

func sameStringSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// errArchivedAnswerNotFound distinguishes a cleanly absent archive key/digest
// from transient I/O or gzip corruption errors so privacy checks never persist
// transient read errors as permanent privacy skips (R5-P1-1).
var errArchivedAnswerNotFound = errors.New("history: archived answer not found")

// archiveSourceDaysUnsafe checks every contributing day of the ACTUALLY
// selected archived RawEntry (not solely ExtractDoneRecord) against pf AND
// verifies its extraction-time canonical SHA-256 content fingerprint so
// edited/drifted source days or newer uncommitted Phase-A raw rows cannot
// bypass privacy rules on replay (P0-2/R3-P0-1). Distinguishes genuine policy /
// drift / missing-day failures (returns true, nil) from transient archive or KB
// read errors (returns false, err) so callers never persist transient I/O errors
// as permanent privacy skips (R5-P1-1).
func archiveSourceDaysUnsafe(ctx context.Context, kb KBReader, store *Store, it QueueItem, rec ExtractDoneRecord, archivedPtr *RawEntry, pf InputPrivacy) (bool, error) {
	if !pf.contentActive() {
		return false, nil
	}
	// R3-P0-1: ALWAYS resolve and validate the ACTUAL selected RawEntry itself
	// rather than trusting ExtractDoneRecord.SourceDays alone.
	var archived RawEntry
	hasArchived := false
	if archivedPtr != nil && archivedPtr.Key != "" {
		archived = *archivedPtr
		hasArchived = true
	} else if store != nil && rec.Month != "" && rec.ArchiveKey != "" {
		loaded, err := loadArchivedAnswerForDone(ctx, store, rec)
		if err != nil {
			if errors.Is(err, errArchivedAnswerNotFound) {
				return true, nil
			}
			return false, err
		}
		archived = loaded
		hasArchived = true
	}
	if hasArchived && rec.ArchiveDigest != "" && ArchiveDigest(archived) != rec.ArchiveDigest {
		return true, nil
	}

	seenDay := map[string]bool{}
	var sourceDays []string
	addDay := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || seenDay[d] {
			return
		}
		seenDay[d] = true
		sourceDays = append(sourceDays, d)
	}
	for _, d := range rec.SourceDays {
		addDay(d)
	}
	if hasArchived {
		for _, d := range archived.SourceDays {
			addDay(d)
		}
	}

	sourceDayFPs := make(map[string]string, len(rec.SourceDayFingerprints)+len(archived.SourceDayFingerprints))
	for k, v := range rec.SourceDayFingerprints {
		sourceDayFPs[k] = v
	}
	if hasArchived {
		for k, v := range archived.SourceDayFingerprints {
			if prev, ok := sourceDayFPs[k]; ok && prev != "" && v != "" && prev != v {
				// Done marker and selected archive disagree on source day fingerprint: fail closed.
				return true, nil
			}
			sourceDayFPs[k] = v
		}
	}

	// Verify primary day fingerprint drift too when a canonical fingerprint is stored.
	if kb != nil {
		wantPrimaryFP := strings.TrimSpace(sourceDayFPs[it.Day])
		if wantPrimaryFP == "" && isCanonicalSHA256Hex(it.Fingerprint) {
			wantPrimaryFP = it.Fingerprint
		}
		if wantPrimaryFP != "" {
			day, err := kb.ReadDay(ctx, it.Chat, it.Day)
			if err != nil {
				if errors.Is(err, ErrDayNotFound) {
					return true, nil
				}
				return false, err
			}
			gotFP := FingerprintDay(it.Chat, it.Day, CanonicalDayLines(day.Messages), time.Time{}).Fingerprint
			if gotFP != wantPrimaryFP {
				return true, nil
			}
		}
	}
	for _, sd := range sourceDays {
		if sd == it.Day {
			continue
		}
		if kb == nil {
			return true, nil
		}
		day, err := kb.ReadDay(ctx, it.Chat, sd)
		if err != nil {
			if errors.Is(err, ErrDayNotFound) {
				return true, nil
			}
			return false, err
		}
		wantFP := strings.TrimSpace(sourceDayFPs[sd])
		gotFP := FingerprintDay(it.Chat, sd, CanonicalDayLines(day.Messages), time.Time{}).Fingerprint
		if wantFP == "" || gotFP != wantFP {
			return true, nil
		}
		if _, removed := pf.filterMessages(day.Messages); removed > 0 {
			return true, nil
		}
	}
	return false, nil
}

// archiveMetadataUnsafe evaluates whether a metadata-bearing archived answer
// (InputHasContext == true) may contain metadata that now matches pf after a
// privacy policy change. It checks BOTH the archived extraction-time metadata
// snapshot (catching renamed or deleted chats/people/projects) and current KB
// metadata strictly, distinguishing genuine policy matches (true, nil) from
// transient I/O or corrupt-archive read errors (false, err) (R5-P1-1).
func archiveMetadataUnsafe(ctx context.Context, store *Store, chatNames *chatNameResolver, speakerCtx *speakerContextCache, it QueueItem, rec ExtractDoneRecord, pf InputPrivacy) (bool, error) {
	if !pf.contentActive() || !rec.InputHasContext {
		return false, nil
	}
	archived, aerr := loadArchivedAnswerForDone(ctx, store, rec)
	if aerr != nil {
		if errors.Is(aerr, errArchivedAnswerNotFound) {
			return true, nil
		}
		return false, aerr
	}
	if archivedMetadataMatchesPrivacy(archived, pf) {
		return true, nil
	}
	meta, merr := chatNames.resolveMeta(ctx, it.Chat)
	if merr != nil {
		if errors.Is(merr, ErrKBChatNotFound) {
			return len(archived.InputMeta) == 0, nil
		}
		return false, merr
	}
	matched, serr := speakerCtx.contextHasPrivacyMatchStrict(ctx, meta, pf)
	if matched {
		return true, nil
	}
	if serr != nil {
		if errors.Is(serr, kbsrc.ErrNotFound) {
			return len(archived.InputMeta) == 0, nil
		}
		return false, serr
	}
	return false, nil
}

// loadArchivedAnswerForDone repairs any proven trailing gzip tear on rec.Month
// BEFORE reading the monthly archive (R5-P1-1), then returns the exact RawEntry
// bound to rec.ArchiveDigest when present (R3-P0-1), or falls back to
// selectLastValidRawEntry for legacy done markers without a digest.
func loadArchivedAnswerForDone(ctx context.Context, store *Store, rec ExtractDoneRecord) (RawEntry, error) {
	arch, err := store.RawArchive()
	if err != nil {
		return RawEntry{}, err
	}
	if _, rerr := arch.EnsureMonthReady(ctx, rec.Month); rerr != nil {
		return RawEntry{}, rerr
	}
	if strings.TrimSpace(rec.ArchiveDigest) == "" {
		return loadArchivedAnswer(store, rec.Month, rec.ArchiveKey)
	}
	var matched []RawEntry
	err = arch.StreamMonth(rec.Month, func(e RawEntry) error {
		if e.Key == rec.ArchiveKey {
			matched = append(matched, e)
		}
		return nil
	})
	if err != nil {
		return RawEntry{}, err
	}
	if chosen, ok := selectRawEntryByDigest(matched, rec.ArchiveDigest); ok {
		return chosen, nil
	}
	return RawEntry{}, fmt.Errorf("%w: key %q digest %q in %s", errArchivedAnswerNotFound, rec.ArchiveKey, rec.ArchiveDigest, rec.Month)
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// findPeerPackArchiveForDay locates a multi-day archived RawEntry for it when
// a peer day from the same pack already has a committed ExtractDoneRecord
// vouching for (EffectiveExtractAt, SourceDays, SourceDayFingerprints,
// ViaDailyPipeline), allowing full cross-day fact recovery even if a crash
// split Phase A2 and a subsequent mode switch updated the peer's At timestamp
// (R4-P0-2 & R5-P0-1).
func findPeerPackArchiveForDay(ctx context.Context, store *Store, done *ExtractDoneStore, it QueueItem) (RawEntry, ExtractDoneRecord, bool) {
	if store == nil || done == nil || len(it.Day) < 7 {
		return RawEntry{}, ExtractDoneRecord{}, false
	}
	peers, err := done.PeerRecordsForDay(it.Chat, it.Day, it.Fingerprint)
	if err != nil || len(peers) == 0 {
		return RawEntry{}, ExtractDoneRecord{}, false
	}
	month := it.Day[:7]
	archiveKey := ArchiveKeyFor(it.Chat, it.Day, it.Fingerprint)
	arch, err := store.RawArchive()
	if err != nil {
		return RawEntry{}, ExtractDoneRecord{}, false
	}
	if _, rerr := arch.EnsureMonthReady(ctx, month); rerr != nil {
		return RawEntry{}, ExtractDoneRecord{}, false
	}
	var cands []RawEntry
	if err := arch.StreamMonth(month, func(e RawEntry) error {
		if e.Key == archiveKey && e.Text != "" {
			cands = append(cands, e)
		}
		return nil
	}); err != nil || len(cands) == 0 {
		return RawEntry{}, ExtractDoneRecord{}, false
	}
	for _, peer := range peers {
		peerExtractAt := peer.EffectiveExtractAt()
		for i := len(cands) - 1; i >= 0; i-- {
			e := cands[i]
			if peerExtractAt != "" && e.At != peerExtractAt {
				continue
			}
			if !sameStringSlice(e.SourceDays, peer.SourceDays) {
				continue
			}
			if !sameStringMap(e.SourceDayFingerprints, peer.SourceDayFingerprints) {
				continue
			}
			if (e.PipelineVersion != "") != peer.ViaDailyPipeline {
				continue
			}
			synth := ExtractDoneRecord{
				Key:                   QueueKey(it.Chat, it.Day, it.Fingerprint),
				Chat:                  it.Chat,
				Day:                   it.Day,
				Fingerprint:           it.Fingerprint,
				Batch:                 it.Batch,
				Mode:                  "", // force finalizeDay to persist this day's own done record
				Prompt:                e.Prompt,
				At:                    e.At,
				ExtractAt:             e.At,
				Month:                 month,
				ArchiveKey:            archiveKey,
				ArchiveDigest:         ArchiveDigest(e),
				PrivacyGuard:          peer.PrivacyGuard,
				InputHasContext:       peer.InputHasContext,
				SourceDays:            append([]string(nil), e.SourceDays...),
				SourceDayFingerprints: cloneStringMap(e.SourceDayFingerprints),
				ViaDailyPipeline:      peer.ViaDailyPipeline,
			}
			return e, synth, true
		}
	}
	return RawEntry{}, ExtractDoneRecord{}, false
}

// loadArchivedAnswer streams one month archive and returns the last parseable
// RawEntry matching archiveKey (matching ReplayArchiveMonth last-wins semantics),
// including its original prompt metadata. A missing or unparseable key returns an
// error so the caller can fall back to a fresh extraction.
func loadArchivedAnswer(store *Store, month, key string) (RawEntry, error) {
	arch, err := store.RawArchive()
	if err != nil {
		return RawEntry{}, err
	}
	var matched []RawEntry
	err = arch.StreamMonth(month, func(e RawEntry) error {
		if e.Key == key {
			matched = append(matched, e)
		}
		return nil
	})
	if err != nil {
		return RawEntry{}, err
	}
	if len(matched) == 0 {
		return RawEntry{}, fmt.Errorf("%w: key %q in %s", errArchivedAnswerNotFound, key, month)
	}
	return selectLastValidRawEntry(matched)
}

// archiveProvenance resolves the birth-context block for one history unit through
// the SAME shared derivation as the live daily lane (internal/provenance): the
// ref-prefix -> system-code table, tag normalization and metadata session-class
// derivation live in that package, so the history channel keeps no second
// mapping. Bare queue chat IDs are normalized to "chats/<id>" solely in SplitRef
// here; the KB metadata is fetched through the injected adapter with the split
// (entityKind, id). For S1 assistant chats, day.Messages runs the exact shared
// CheckS1Lines cron check when lines are present, and leaves SessionClass empty
// when no lines are available (likewise for untagged S3 agent sessions whose
// SeenSessions/line heuristics are live-only). The shared Derive returns nil
// when every dimension is empty, so the archive row and the model input omit the
// block instead of storing {}.
func archiveProvenance(ctx context.Context, deps ExecDeps, it QueueItem, day KBDay) *schema.Provenance {
	entityKind, id, normRef := provenance.SplitRef(it.Chat)
	var m kbsrc.Meta
	if entityKind != "" && id != "" {
		if ad, ok := deps.KB.(*KBSourceAdapter); ok && ad != nil && ad.Src != nil {
			if detail, err := ad.Src.Get(ctx, entityKind, id); err == nil {
				m = kbsrc.DecodeMeta(detail)
			}
		}
	}
	s1Lines := provenance.S1LinesUnknown
	if strings.HasPrefix(normRef, "chats/persona-") && len(day.Messages) > 0 {
		bodies := make([]string, len(day.Messages))
		for i, msg := range day.Messages {
			bodies[i] = norm.Parse(msg.N, msg.Text).Body
		}
		s1Lines = provenance.CheckS1Lines(bodies)
	}
	return provenance.Derive(provenance.Input{
		Ref:       normRef,
		Kind:      m.Kind,
		Name:      m.Name,
		Space:     m.Space,
		Workspace: provenance.TagValue(m.Tags, "workspace:"),
		Tags:      m.Tags,
		S1Lines:   s1Lines,
	})
}

// recordMemPeak atomically raises the shared peak-memory counter to miB.
func recordMemPeak(peak *atomic.Int64, miB int64) {
	for {
		cur := peak.Load()
		if miB <= cur || peak.CompareAndSwap(cur, miB) {
			return
		}
	}
}

// sortedOutcomeKeys is a test/report helper kept for deterministic ordering
// expectations; outcomes already follow ranked dispatch completion order under
// the worker pool, so callers that need a stable view sort by Key.
func SortOutcomes(out []UnitOutcome) {
	sort.SliceStable(out, func(i, j int) bool { return out[i].Key < out[j].Key })
}
