package main

// Controlled History Lane operations for initial shadow / pilot acceptance and
// one-click rollback for the history lane. Every command prints structured JSON to stdout
// and never prints rule bodies, chat text or any raw answer: status reports only
// counts and the non-sensitive configuration summary; purge reports deterministic
// entry/evidence counts and the preserved artifacts; replay reports settlement
// counts for one month with zero model calls.
//
// Operational safety: history-purge rewrites state.json, so like migrate/clean-sources
// it is intended to run with the extension stopped (the hub restarts the program after
// the operator's rollback). history-status and history-replay are read-only.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/history"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

var historyCLIMonthRe = regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)

// printHistoryJSON emits the structured command report with stable indentation.
func printHistoryJSON(v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}

// loadHistoryCLIConfig resolves the effective lane config for a CLI run. Without
// -config it reports the shipped defaults (the CLI process has no hub settings);
// with -config it parses either a full extension config document or a partial
// {"history_lane": {...}} overlay through the same ParseConfig validation and
// normalization the daemon uses.
func loadHistoryCLIConfig(configPath string) (curate.HistoryLaneConfig, string, error) {
	cfg, source, err := loadHistoryCLIFullConfig(configPath)
	if err != nil {
		return curate.HistoryLaneConfig{}, "", err
	}
	return cfg.HistoryLane, source, nil
}

func loadHistoryCLIFullConfig(configPath string) (curate.Config, string, error) {
	p := strings.TrimSpace(configPath)
	if p == "" {
		return curate.Config{HistoryLane: curate.DefaultHistoryLane()}, "shipped_defaults", nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return curate.Config{}, "", fmt.Errorf("read config: %w", err)
	}
	// R4-P0-05-config: reject zero-byte/whitespace-only files and non-object
	// JSON (e.g. null, arrays, primitives) so an empty/null config can never
	// silently degrade to an empty privacy policy.
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return curate.Config{}, "", fmt.Errorf("parse config: file is empty")
	}
	var topObj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &topObj); err != nil || topObj == nil {
		return curate.Config{}, "", fmt.Errorf("parse config: top-level JSON must be an object")
	}
	cfg, err := curate.ParseConfig(raw)
	if err != nil {
		return curate.Config{}, "", fmt.Errorf("parse config: %w", err)
	}
	return cfg, "config_file", nil
}

// historyConfigSummary is the privacy-safe configuration projection for
// history-status: routing flags and numeric limits only (no windows content beyond
// the configured ranges, no source identifiers beyond the configured list).
type historyConfigSummary struct {
	ConfigSource            string   `json:"config_source"`
	Enabled                 bool     `json:"enabled"`
	Mode                    string   `json:"mode"`
	ShadowLegacy            bool     `json:"shadow_legacy"`
	ModelSet                bool     `json:"model_set"`
	Model                   string   `json:"model,omitempty"`
	Effort                  string   `json:"effort"`
	MaxTokens               int      `json:"max_tokens"`
	MaxConcurrency          int      `json:"max_concurrency"`
	MaxRPM                  int      `json:"max_rpm"`
	MemoryYieldMiB          int      `json:"memory_yield_mib"`
	EffectiveMemoryYieldMiB int      `json:"effective_memory_yield_mib"`
	MaxCallsPerNight        int      `json:"max_calls_per_night"`
	MaxBytesPerNight        int      `json:"max_bytes_per_night"`
	MaxDaysPerNight         int      `json:"max_days_per_night"`
	Windows                 []string `json:"windows"`
	Sources                 []string `json:"sources"`
	HistoryHorizon          string   `json:"history_horizon,omitempty"`
	PilotMonths             []string `json:"pilot_months"`
	PilotChatsCount         int      `json:"pilot_chats_count"`
}

func newHistoryConfigSummary(hl curate.HistoryLaneConfig, source string) historyConfigSummary {
	return historyConfigSummary{
		ConfigSource:            source,
		Enabled:                 hl.Enabled,
		Mode:                    curate.NormalizeHistoryMode(hl.Mode),
		ShadowLegacy:            hl.Shadow,
		ModelSet:                strings.TrimSpace(hl.Model) != "",
		Model:                   strings.TrimSpace(hl.Model),
		Effort:                  hl.Effort,
		MaxTokens:               hl.MaxTokens,
		MaxConcurrency:          hl.MaxConcurrency,
		MaxRPM:                  hl.MaxRPM,
		MemoryYieldMiB:          hl.MemoryYieldMiB,
		EffectiveMemoryYieldMiB: int(hl.EffectiveMemoryYieldMiB()),
		MaxCallsPerNight:        hl.MaxCallsPerNight,
		MaxBytesPerNight:        hl.MaxBytesPerNight,
		MaxDaysPerNight:         hl.MaxDaysPerNight,
		Windows:                 hl.Windows,
		Sources:                 hl.Sources,
		HistoryHorizon:          hl.HistoryHorizon,
		PilotMonths:             hl.PilotMonths,
		PilotChatsCount:         len(hl.PilotChats),
	}
}

// historyScopePreview is the read-only pending-work preflight under the
// current source allow-list and (in pilot mode) month/chat scope. All values
// are counts; no chat ids or source names are added beyond the existing
// configured-source summary.
type historyScopePreview struct {
	PendingHistoryTotal        int `json:"pending_history_total"`
	ExcludedBySource           int `json:"excluded_by_source"`
	PendingInScope             int `json:"pending_in_scope"`
	AlreadyExtractedReplayable int `json:"already_extracted_replayable"`
	NeedsModelCall             int `json:"needs_model_call"`
}

// historyStatusReport is the history-status JSON document.
type historyStatusReport struct {
	Command        string                    `json:"command"`
	GeneratedAt    string                    `json:"generated_at"`
	SidecarPresent bool                      `json:"sidecar_present"`
	Queue          history.QueueEventCounts  `json:"queue"`
	ExtractDone    int                       `json:"extract_done"`
	RawArchive     historyRawArchiveSummary  `json:"raw_archive"`
	Config         historyConfigSummary      `json:"config"`
	ScopePreview   *historyScopePreview      `json:"scope_preview,omitempty"`
	LastRound      *history.LastRoundSummary `json:"last_round,omitempty"`
	Notes          []string                  `json:"notes,omitempty"`
}

type historyRawArchiveSummary struct {
	Months         []string       `json:"months"`
	EntriesByMonth map[string]int `json:"entries_by_month"`
	TotalEntries   int            `json:"total_entries"`
}

// historyStatusCmd: enkeep-memory history-status -state <data dir> [-config <config.json>]
//
// Prints queue pending/acked/skipped event counts, extract-done markers, monthly
// raw-archive statistics and the effective lane configuration summary. Read-only;
// it never prints message or answer content.
func historyStatusCmd(args []string) error {
	fs := flag.NewFlagSet("history-status", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and the history/ sidecar")
	configPath := fs.String("config", "", "optional extension config JSON (full config or {\"history_lane\":{...}}); default: shipped defaults")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if strings.TrimSpace(*stateDir) == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryStatus(*stateDir, *configPath)
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

func runHistoryStatus(stateDir, configPath string) (*historyStatusReport, error) {
	dir := strings.TrimSpace(stateDir)
	hl, source, err := loadHistoryCLIConfig(configPath)
	if err != nil {
		return nil, err
	}
	rep := &historyStatusReport{
		Command:     "history-status",
		GeneratedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Config:      newHistoryConfigSummary(hl, source),
		RawArchive:  historyRawArchiveSummary{Months: []string{}, EntriesByMonth: map[string]int{}},
	}
	histDir := filepath.Join(dir, history.DirName)
	if fi, statErr := os.Stat(histDir); statErr != nil || !fi.IsDir() {
		rep.Notes = append(rep.Notes, "history sidecar directory does not exist yet; the lane has never run in this data directory")
		return rep, nil
	}
	hs, err := history.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open history sidecar: %w", err)
	}
	rep.SidecarPresent = true
	// Older sidecars have no last-round file; an unreadable or malformed file
	// is likewise ignored rather than breaking the read-only status report.
	if lastRound, lerr := history.ReadLastRound(dir); lerr == nil {
		rep.LastRound = lastRound
	}
	queue := hs.TypedQueue()
	qCounts, err := queue.EventCounts()
	if err != nil {
		return nil, fmt.Errorf("queue counts: %w", err)
	}
	rep.Queue = qCounts
	doneStore := hs.ExtractDone()
	doneCount, err := doneStore.Count()
	if err != nil {
		return nil, fmt.Errorf("extract-done count: %w", err)
	}
	rep.ExtractDone = doneCount
	pending, err := queue.Pending()
	if err != nil {
		return nil, fmt.Errorf("pending queue: %w", err)
	}
	preview, perr := buildHistoryScopePreview(pending, hl, doneStore)
	if perr != nil {
		return nil, fmt.Errorf("scope preview: %w", perr)
	}
	rep.ScopePreview = preview
	arch, err := hs.RawArchive()
	if err != nil {
		return nil, fmt.Errorf("open raw archive: %w", err)
	}
	months, err := arch.Months()
	if err != nil {
		return nil, fmt.Errorf("archive months: %w", err)
	}
	rep.RawArchive.Months = months
	for _, m := range months {
		n, cerr := arch.CountMonth(m)
		if cerr != nil {
			return nil, fmt.Errorf("count archive month %s: %w", m, cerr)
		}
		rep.RawArchive.EntriesByMonth[m] = n
		rep.RawArchive.TotalEntries += n
	}
	return rep, nil
}

// buildHistoryScopePreview folds the pending queue through the exact source
// and pilot filters used by RunExecute, then counts done markers by the same
// QueueKey identity as the executor's replay lookup. It performs no writes,
// KB reads, archive reads or model calls.
func buildHistoryScopePreview(pending []history.QueueItem, hl curate.HistoryLaneConfig, done *history.ExtractDoneStore) (*historyScopePreview, error) {
	historyItems := make([]history.QueueItem, 0, len(pending))
	for _, it := range pending {
		if it.Era == history.EraHistory {
			historyItems = append(historyItems, it)
		}
	}
	cfg := history.ExecConfig{
		Mode:        history.NormalizeRunMode(hl.Mode),
		Sources:     hl.Sources,
		PilotMonths: hl.PilotMonths,
		PilotChats:  hl.PilotChats,
	}
	scoped, excluded := history.FilterExecutionScope(historyItems, cfg)
	preview := &historyScopePreview{
		PendingHistoryTotal: len(historyItems),
		ExcludedBySource:    excluded,
		PendingInScope:      len(scoped),
	}
	for _, it := range scoped {
		has, herr := done.Has(history.QueueKey(it.Chat, it.Day, it.Fingerprint))
		if herr != nil {
			return nil, herr
		}
		if has {
			preview.AlreadyExtractedReplayable++
		}
	}
	preview.NeedsModelCall = preview.PendingInScope - preview.AlreadyExtractedReplayable
	return preview, nil
}

// historyEraStoreAdapter adapts *store.Store to history.EraEntryStore for purge.
type historyEraStoreAdapter struct {
	st *store.Store
}

func (a historyEraStoreAdapter) Entries() map[string]*entry.Entry { return a.st.S.Entries }
func (a historyEraStoreAdapter) BeforePersist(pr history.PurgeReport) {
	a.st.MarkColdDirty(pr.PurgedIDs...)
	a.st.MarkColdDirty(pr.TrimmedMixedIDs...)
}
func (a historyEraStoreAdapter) Persist() error { return a.st.Save() }

// historyPurgeReport is the history-purge JSON document.
type historyPurgeReport struct {
	Command  string               `json:"command"`
	DryRun   bool                 `json:"dry_run"`
	StateDir string               `json:"state_dir"`
	Report   *history.PurgeReport `json:"report"`
	Note     string               `json:"note,omitempty"`
}

// historyPurgeCmd: enkeep-memory history-purge -state <data dir> [-dry-run]
//
// Removes the entries the history executor pilot/active lane wrote under era=history (every
// evidence row stamped history) via PurgeHistoryEra. The monthly raw archives and
// extract-done markers are preserved by design so a pilot month can be re-settled
// at zero model cost with history-replay. With -dry-run the same deterministic
// classification runs against the loaded state but nothing is saved. Run with the
// extension stopped so the daemon cannot rewrite state.json concurrently.
func historyPurgeCmd(args []string) error {
	fs := flag.NewFlagSet("history-purge", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json")
	dryRun := fs.Bool("dry-run", false, "classify and report without writing state.json")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if strings.TrimSpace(*stateDir) == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryPurge(*stateDir, *dryRun)
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

func checkHistoryWriteGuards(stateDir string, st *store.Store, cmd string) error {
	pendingCount, ldErr := store.StrictCheckLiveDeltaFile(stateDir)
	if ldErr != nil {
		return fmt.Errorf("refusing %s: %w (fail-closed)", cmd, ldErr)
	}
	if pendingCount > 0 {
		return fmt.Errorf("refusing %s: %d pending event(s) in live-delta.jsonl; drain pending live-delta events before running", cmd, pendingCount)
	}
	if len(st.S.ClaimsReread) > 0 || len(st.S.ClaimsRereadBackups) > 0 {
		return fmt.Errorf("refusing %s: authoritative claims re-read state is non-empty (claims_reread=%d, claims_reread_backups=%d); complete or resume the daily pass before running", cmd, len(st.S.ClaimsReread), len(st.S.ClaimsRereadBackups))
	}
	return nil
}

func runHistoryPurge(stateDir string, dryRun bool) (*historyPurgeReport, error) {
	dir := strings.TrimSpace(stateDir)
	if pendingCount, ldErr := store.StrictCheckLiveDeltaFile(dir); ldErr != nil {
		return nil, fmt.Errorf("refusing history-purge: %w (fail-closed)", ldErr)
	} else if pendingCount > 0 {
		return nil, fmt.Errorf("refusing history-purge: %d pending event(s) in live-delta.jsonl; drain pending live-delta events before running", pendingCount)
	}
	st, err := store.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("open state: %w", err)
	}
	if err := checkHistoryWriteGuards(dir, st, "history-purge"); err != nil {
		return nil, err
	}
	rep := &historyPurgeReport{Command: "history-purge", DryRun: dryRun, StateDir: dir}
	if dryRun {
		pr := history.PurgeHistoryEraEntries(st.S.Entries)
		rep.Report = &pr
		rep.Note = "dry run: state.json was not modified; raw archives and done markers are always preserved"
		return rep, nil
	}
	hs, herr := history.Open(dir)
	if herr != nil {
		return nil, fmt.Errorf("open history sidecar: %w", herr)
	}
	pr, perr := history.PurgeHistoryEra(historyEraStoreAdapter{st: st}, hs)
	if perr != nil {
		return nil, fmt.Errorf("purge history era: %w", perr)
	}
	// Record claims patches for trimmed mixed entries so event replay matches
	// post-purge state.json: freshly frozen legacy entries emit cl_set, while
	// entries that already carried Claims emit cl_forget(era=history).
	if len(pr.TrimmedMixedIDs) > 0 {
		frozenSet := make(map[string]bool, len(pr.FrozenMixedIDs))
		for _, id := range pr.FrozenMixedIDs {
			frozenSet[id] = true
		}
		now := time.Now().UTC().Format(time.RFC3339)
		var evs []entry.Event
		for _, id := range pr.TrimmedMixedIDs {
			e := st.S.Entries[id]
			if e == nil {
				continue
			}
			p := &entry.EventPatch{
				KeepUpdated: true,
			}
			if frozenSet[id] && e.Claims != nil {
				p.ClSet = e.Claims.Clone()
			} else if e.Claims != nil {
				p.ClForget = []entry.ClaimForget{{Era: entry.EraHistory}}
			}
			if len(e.Evidence) == 0 {
				p.EvClear = true
			} else {
				p.EvSet = slices.Clone(e.Evidence)
			}
			evs = append(evs, entry.Event{
				V:      entry.EventVersionV2,
				At:     now,
				Run:    "history-purge",
				Kind:   entry.EvObserve,
				Entry:  id,
				Detail: "history era purge",
				Patch:  entry.MarshalPatch(p),
			})
		}
		if len(evs) > 0 {
			if aerr := st.AppendEvents(evs...); aerr != nil {
				return nil, fmt.Errorf("append history purge events: %w", aerr)
			}
		}
	}
	droppedIDs := make(map[string]bool, len(pr.PurgedIDs))
	for _, id := range pr.PurgedIDs {
		droppedIDs[id] = true
	}
	if serr := curate.ScrubPeriodicSidecarsForHistoryPurge(dir, droppedIDs); serr != nil {
		return nil, fmt.Errorf("scrub periodic sidecars: %w", serr)
	}
	rep.Report = pr
	rep.Note = "purged all-history pilot entries, trimmed mixed-era history evidence/claims, and scrubbed periodic sidecars; raw monthly archives and extract-done markers preserved; run with the extension stopped"
	return rep, nil
}

// historyReplayOptions configures one zero-model replay run.
type historyReplayOptions struct {
	AsOf        string
	ConfigPath  string
	KBDir       string
	Apply       bool
	UndoJournal string
	KB          history.KBReader
}

// historyReplayReport is the history-replay JSON document. It never includes
// absolute filesystem paths, rule bodies, chat text, quotes, or raw answers.
type historyReplayReport struct {
	Command                        string                     `json:"command"`
	DryRun                         bool                       `json:"dry_run"`
	Apply                          bool                       `json:"apply"`
	Month                          string                     `json:"month"`
	AsOf                           string                     `json:"as_of,omitempty"`
	Report                         *history.ReplayMonthReport `json:"report"`
	Added                          int                        `json:"added"`
	Merged                         int                        `json:"merged"`
	Skipped                        int                        `json:"skipped"`
	SkippedUnchanged               int                        `json:"skipped_unchanged"`
	SkippedProtected               int                        `json:"skipped_protected"`
	SkippedPrivacy                 int                        `json:"skipped_privacy"`
	SkippedNoEvidence              int                        `json:"skipped_no_evidence"`
	SkippedUnverifiedIdentityUnits int                        `json:"skipped_unverified_identity_units"`
	SkippedUnverifiedCitation      int                        `json:"skipped_unverified_citation"`
	EntryIDsAdded                  []string                   `json:"entry_ids_added"`
	EntryIDsMerged                 []string                   `json:"entry_ids_merged"`
	OpID                           string                     `json:"op_id,omitempty"`
	JournalID                      string                     `json:"journal_id,omitempty"`
	Note                           string                     `json:"note,omitempty"`
}

// historyReplayCmd: enkeep-memory history-replay -state <data dir> -month YYYY-MM [-config <config.json>] [-dry-run] [-apply] [-as-of YYYY-MM-DD] [-undo-journal <name>]
//
// Re-projects and re-settles every archived raw answer of one month with ZERO model
// calls (reusing the archived extraction answers as input). Default mode is dry-run
// (read-only); with -apply it enforces live-delta and ClaimsReread guards, honors
// current privacy/block/forget policies, writes a sealed pre-write undo journal
// under <state>/history/undo/, persists changes through the shared history commit
// planner, saves state.json, appends audit events, and commits the journal.
func historyReplayCmd(args []string) error {
	fs := flag.NewFlagSet("history-replay", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing the history/ sidecar")
	configPath := fs.String("config", "", "optional extension config JSON for current privacy/block policies")
	kbDir := fs.String("kb", "", "optional read-only KB directory for zero-model citation and privacy re-verification")
	month := fs.String("month", "", "archive month to replay, YYYY-MM")
	asOf := fs.String("as-of", "", "deterministic settlement day YYYY-MM-DD (default: the engine epoch default)")
	dryRun := fs.Bool("dry-run", false, "preview add/merge/skip counts without writing state.json (default)")
	apply := fs.Bool("apply", false, "write replayed changes to state.json with a pre-write undo journal")
	undoJournal := fs.String("undo-journal", "", "optional journal filename inside history/undo/ when -apply is set")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if err := rejectExplicitEmptyFlags(fs, "config", "kb", "as-of", "undo-journal"); err != nil {
		return err
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	m := strings.TrimSpace(*month)
	if !historyCLIMonthRe.MatchString(m) {
		return fmt.Errorf("-month must be YYYY-MM, got %q", *month)
	}
	asOfDay := strings.TrimSpace(*asOf)
	if asOfDay != "" {
		if _, err := time.Parse("2006-01-02", asOfDay); err != nil {
			return fmt.Errorf("-as-of must be YYYY-MM-DD: %w", err)
		}
	}
	rep, err := runHistoryReplayWithOptions(dir, m, historyReplayOptions{
		AsOf:        asOfDay,
		ConfigPath:  strings.TrimSpace(*configPath),
		KBDir:       strings.TrimSpace(*kbDir),
		Apply:       *apply,
		UndoJournal: strings.TrimSpace(*undoJournal),
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

func runHistoryReplay(stateDir, month, asOf string, dryRun bool) (*historyReplayReport, error) {
	_ = dryRun
	return runHistoryReplayWithOptions(stateDir, month, historyReplayOptions{
		AsOf:  asOf,
		Apply: false,
	})
}

func kbMetaMatchesChat(meta *history.KBMeta, chatID string) bool {
	if meta == nil {
		return false
	}
	if mid := strings.TrimSpace(meta.ID); mid != "" {
		want := strings.TrimPrefix(strings.TrimSpace(chatID), "chats/")
		got := strings.TrimPrefix(mid, "chats/")
		if got != want {
			return false
		}
	}
	return true
}

func blockChatsMatchesUnit(blockChats []string, chatID string, kbMeta *history.KBMeta, raw *history.RawEntry) (blocked bool, unverifiable bool) {
	if len(blockChats) == 0 {
		return false, false
	}
	if triage.BlockedChat(blockChats, chatID, "") {
		return true, false
	}
	// R5 P0-1: require identity-matching KB metadata AND non-empty display name
	// so blank/whitespace or mismatched chat metadata can never pass unchecked.
	if kbMeta != nil {
		if !kbMetaMatchesChat(kbMeta, chatID) || strings.TrimSpace(kbMeta.Name) == "" {
			return false, true
		}
		if triage.BlockedChat(blockChats, chatID, kbMeta.Name) {
			return true, false
		}
		return false, false
	}
	if raw != nil {
		for _, tok := range raw.InputMeta {
			if triage.BlockedChat(blockChats, chatID, tok) {
				return true, false
			}
		}
	}
	return false, true
}

func filterReplayProjectionForPrivacyAndForget(_ context.Context, _ history.KBReader, p *history.UnitProjection, cfg curate.Config, hasEffectivePolicy bool, forgotten map[string]uint64) (*history.UnitProjection, int) {
	if p == nil {
		return nil, 0
	}
	pf := history.InputPrivacy{
		Keywords:     cfg.PrivateKeywords,
		BlockSenders: cfg.BlockSenders,
	}
	activeGuard := history.PrivacyGuardID(cfg.PrivateKeywords, cfg.BlockSenders)
	// P0-05: if the archive was produced under an active privacy guard (or we
	// have no effective policy at all), fail closed.
	if p.DoneRecord != nil && p.DoneRecord.PrivacyGuard != "" && !hasEffectivePolicy {
		return nil, len(p.Entries)
	}
	// R4-P0-05-source: check block_chats against chat ID + single-read current
	// KB display name, failing closed when current display name cannot be verified.
	if blocked, unverifiable := blockChatsMatchesUnit(cfg.BlockChats, p.Item.Chat, p.KBMeta, p.ArchivedRaw); blocked || unverifiable {
		return nil, len(p.Entries)
	}
	if len(cfg.PrivateKeywords) > 0 && triage.PrivateLine(p.Item.Chat, cfg.PrivateKeywords) {
		return nil, len(p.Entries)
	}
	// R5 P0-1: when private_keywords is active and KB metadata is present,
	// require identity match and non-empty display name, and match against it.
	if len(cfg.PrivateKeywords) > 0 && p.KBMeta != nil {
		if !kbMetaMatchesChat(p.KBMeta, p.Item.Chat) || strings.TrimSpace(p.KBMeta.Name) == "" {
			return nil, len(p.Entries)
		}
		if triage.PrivateLine(p.KBMeta.Name, cfg.PrivateKeywords) {
			return nil, len(p.Entries)
		}
	}
	// P0-05: reuse runtime extraction-time metadata privacy check.
	if p.ArchivedRaw != nil && history.ArchivedMetadataMatchesPrivacy(*p.ArchivedRaw, pf) {
		return nil, len(p.Entries)
	}
	// R4-P0-05-source, R5 P0-1, & H03: when the active privacy policy differs from
	// the archive's policy, re-verify against the single-read fingerprint-verified
	// KB day AND every contributing day recorded in SourceDays (for multi-day
	// composite packs) plus identity-matching non-empty chat metadata; fail closed
	// if any contributing day is missing or matches the active privacy policy.
	policyChanged := p.DoneRecord == nil || p.DoneRecord.PrivacyGuard != activeGuard
	if activeGuard != "" && policyChanged {
		if !p.KBVerified || p.KBDay == nil || !kbMetaMatchesChat(p.KBMeta, p.Item.Chat) || strings.TrimSpace(p.KBMeta.Name) == "" {
			return nil, len(p.Entries)
		}
		checkKBDay := func(day *history.KBDay) bool {
			if day == nil {
				return false
			}
			for _, m := range day.Messages {
				parsed := norm.Parse(m.N, m.Text)
				if len(cfg.PrivateKeywords) > 0 && (triage.PrivateLine(parsed.Body, cfg.PrivateKeywords) || triage.PrivateLine(parsed.Speaker, cfg.PrivateKeywords)) {
					return false
				}
				if len(cfg.BlockSenders) > 0 && triage.BlockedSender(parsed.Speaker, cfg.BlockSenders) {
					return false
				}
			}
			return true
		}
		if !checkKBDay(p.KBDay) {
			return nil, len(p.Entries)
		}
		var sourceDays []string
		if p.ArchivedRaw != nil && len(p.ArchivedRaw.SourceDays) > 0 {
			sourceDays = append(sourceDays, p.ArchivedRaw.SourceDays...)
		}
		if p.DoneRecord != nil && len(p.DoneRecord.SourceDays) > 0 {
			sourceDays = append(sourceDays, p.DoneRecord.SourceDays...)
		}
		for _, sd := range sourceDays {
			sd = strings.TrimSpace(sd)
			if sd == "" || sd == p.Item.Day {
				continue
			}
			sday := p.SourceKBDays[sd]
			if !checkKBDay(sday) {
				return nil, len(p.Entries)
			}
		}
	}

	skipped := 0
	keptEntries := make([]*entry.Entry, 0, len(p.Entries))
	for _, e := range p.Entries {
		if e == nil {
			continue
		}
		evs := e.Evidence
		if len(forgotten) > 0 {
			evs = store.FilterEvidenceForForgotten(evs, forgotten, 0)
			if len(evs) == 0 {
				skipped++
				continue
			}
		}
		blocked := false
		if len(cfg.PrivateKeywords) > 0 && triage.PrivateLine(e.Text, cfg.PrivateKeywords) {
			blocked = true
		}
		if !blocked && (len(cfg.PrivateKeywords) > 0 || len(cfg.BlockSenders) > 0 || len(cfg.BlockChats) > 0) {
			for _, ev := range evs {
				if len(cfg.BlockChats) > 0 && triage.BlockedChat(cfg.BlockChats, ev.Ref, "") {
					blocked = true
					break
				}
				if len(cfg.PrivateKeywords) > 0 && (triage.PrivateLine(ev.Quote, cfg.PrivateKeywords) || triage.PrivateLine(ev.Speaker, cfg.PrivateKeywords) || triage.PrivateLine(ev.Ref, cfg.PrivateKeywords)) {
					blocked = true
					break
				}
				if len(cfg.BlockSenders) > 0 && triage.BlockedSender(ev.Speaker, cfg.BlockSenders) {
					blocked = true
					break
				}
			}
		}
		if blocked {
			skipped++
			continue
		}
		cp := e.Clone()
		cp.Evidence = slices.Clone(evs)
		keptEntries = append(keptEntries, cp)
	}
	if len(keptEntries) == 0 {
		return nil, skipped
	}
	cpProj := *p
	cpProj.Entries = keptEntries
	return &cpProj, skipped
}

func resolveReplayPrivacyConfig(dir, explicitConfigPath string) (curate.Config, bool, error) {
	cfgPath := strings.TrimSpace(explicitConfigPath)
	if cfgPath != "" {
		cfg, _, err := loadHistoryCLIFullConfig(cfgPath)
		return cfg, err == nil, err
	}
	defaultCfg := filepath.Join(dir, "config.json")
	if fi, err := os.Stat(defaultCfg); err == nil && !fi.IsDir() {
		cfg, _, err := loadHistoryCLIFullConfig(defaultCfg)
		return cfg, err == nil, err
	}
	cfg, _, err := loadHistoryCLIFullConfig("")
	return cfg, false, err
}

func runHistoryReplayWithOptions(stateDir, month string, opts historyReplayOptions) (*historyReplayReport, error) {
	dir, derr := canonicalStateDir(stateDir)
	if derr != nil {
		return nil, derr
	}
	fullCfg, hasEffectivePolicy, err := resolveReplayPrivacyConfig(dir, opts.ConfigPath)
	if err != nil {
		return nil, err
	}
	// P0-05: destructive -apply requires an explicit valid privacy policy
	// (-config <path> or <state>/config.json) rather than silent defaults.
	if opts.Apply && !hasEffectivePolicy {
		return nil, fmt.Errorf("refusing history-replay -apply: effective privacy policy is required (pass -config <config.json> or provide %s/config.json)", filepath.Base(dir))
	}
	// P1-29: wire read-only KBReader from -kb when supplied.
	kb := opts.KB
	if kb == nil && strings.TrimSpace(opts.KBDir) != "" {
		kbPath, kerr := filepath.Abs(filepath.Clean(strings.TrimSpace(opts.KBDir)))
		if kerr != nil {
			return nil, fmt.Errorf("resolve -kb path: %w", kerr)
		}
		fi, serr := os.Stat(kbPath)
		if serr != nil || !fi.IsDir() {
			return nil, fmt.Errorf("-kb must be an existing directory: %w", serr)
		}
		fx, ferr := kbsrc.LoadFixture(kbPath)
		if ferr != nil {
			return nil, fmt.Errorf("load read-only KB directory: %w", ferr)
		}
		kb = history.NewKBSourceAdapter(fx)
	}
	var (
		hs *history.Store
		st *store.Store
	)
	if opts.Apply {
		lock, lerr := acquireServeExclusiveLock(dir)
		if lerr != nil {
			return nil, fmt.Errorf("refusing history-replay -apply: %w", lerr)
		}
		defer releaseServeLock(lock)
		if pendingCount, ldErr := store.StrictCheckLiveDeltaFile(dir); ldErr != nil {
			return nil, fmt.Errorf("refusing history-replay: %w (fail-closed)", ldErr)
		} else if pendingCount > 0 {
			return nil, fmt.Errorf("refusing history-replay: %d pending event(s) in live-delta.jsonl; drain pending live-delta events before running", pendingCount)
		}
		hs, err = history.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open history sidecar: %w", err)
		}
		// R4-P1-30: clean any orphaned unpublished .sealed files under exclusive lock.
		_ = history.CleanupOrphanSealedPayloads(hs)
		st, err = store.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open state for slot population: %w", err)
		}
		if err := checkHistoryWriteGuards(dir, st, "history-replay"); err != nil {
			return nil, err
		}
	} else {
		hs = history.OpenReadOnly(dir)
		st, err = store.OpenReadOnly(dir)
		if err != nil {
			return nil, fmt.Errorf("open state read-only: %w", err)
		}
	}
	// Validate any caller-supplied journal filename upfront before reading/planning.
	customJournal := strings.TrimSpace(opts.UndoJournal) != ""
	var resolvedJournalPath string
	if opts.Apply && customJournal {
		resolvedJournalPath, err = history.ResolveUndoJournalPath(hs, opts.UndoJournal)
		if err != nil {
			return nil, err
		}
	}
	// Fail closed on corrupt extract-done.jsonl before reading archive projections.
	if doneErr := hs.ExtractDoneLog().Stream(func(line []byte) error {
		var rec history.ExtractDoneRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return errors.New("history: corrupt record in extract-done.jsonl")
		}
		return nil
	}); doneErr != nil {
		return nil, fmt.Errorf("read extract-done log: %w", doneErr)
	}

	// Preserve full zero-model settlement counts in rep.Report while enforcing
	// identical verified-identity & verified-citation admission in BOTH dry-run
	// and -apply below (P1-18, P1-19, P1-26).
	rep, err := history.ReplayArchiveMonth(context.Background(), hs, month, history.ReplayOptions{
		AsOf:       opts.AsOf,
		Population: historySlotPopulation{st: st},
		KB:         kb,
	})
	if err != nil {
		return nil, fmt.Errorf("replay month %s: %w", month, err)
	}

	out := &historyReplayReport{
		Command:                        "history-replay",
		DryRun:                         !opts.Apply,
		Apply:                          opts.Apply,
		Month:                          month,
		AsOf:                           opts.AsOf,
		Report:                         rep,
		SkippedUnverifiedIdentityUnits: rep.SkippedUnverifiedIdentityUnits,
		EntryIDsAdded:                  []string{},
		EntryIDsMerged:                 []string{},
	}

	st.Lock()
	var pendingTombstones []entry.LineageTombstone
	if opts.Apply {
		if snap := st.LiveDelta().Snapshot(); snap != nil {
			pendingTombstones = snap.ActiveTombstones
		}
	}

	overlay := make(map[string]*entry.Entry)
	origAdded := make(map[string]bool)
	origMerged := make(map[string]bool)
	finalWrites := make(map[string]*entry.Entry)
	preSnapshots := make(map[string]history.EntrySnapshot)
	captureSnapshot := func(id string) error {
		if _, ok := preSnapshots[id]; ok {
			return nil
		}
		ex, ev, exists, err := lookupEntryHotOrCold(st, id)
		if err != nil {
			return fmt.Errorf("read entry %s for undo snapshot: %w", id, err)
		}
		if !exists || ex == nil {
			preSnapshots[id] = history.EntrySnapshot{ID: id, Existed: false}
			return nil
		}
		cp := ex.Clone()
		cp.Evidence = slices.Clone(ev)
		preSnapshots[id] = history.EntrySnapshot{ID: id, Existed: true, Entry: cp}
		return nil
	}

	for _, p := range rep.ProjectionsOut {
		if p == nil {
			continue
		}
		// P1-18 & P1-26: identical verified-identity gate for dry-run and apply.
		if !p.IdentityVerified {
			out.SkippedUnverifiedIdentityUnits++
			continue
		}
		// P1-19, P1-26, P2-22: identical verified-citation & no-evidence gate for dry-run and apply.
		verifiedEntries, noEvCount, unverifiedCitCount := history.FilterVerifiedReplayEntries(p)
		out.SkippedNoEvidence += noEvCount
		out.SkippedUnverifiedCitation += unverifiedCitCount
		if len(verifiedEntries) == 0 {
			continue
		}
		pVerified := *p
		pVerified.Entries = verifiedEntries

		filteredProj, privSkipped := filterReplayProjectionForPrivacyAndForget(context.Background(), kb, &pVerified, fullCfg, hasEffectivePolicy, st.S.ForgottenSources)
		out.SkippedPrivacy += privSkipped
		if filteredProj == nil {
			continue
		}
		plan, perr := planHistoryUnitCommit(st, filteredProj, pendingTombstones, overlay)
		if perr != nil {
			st.Unlock()
			return nil, fmt.Errorf("plan replay unit: %w", perr)
		}
		out.SkippedProtected += plan.SkippedProtected
		out.SkippedUnchanged += plan.SkippedUnchanged
		out.SkippedNoEvidence += plan.SkippedNoEvidence
		addedSet := make(map[string]bool, len(plan.AddedIDs))
		for _, id := range plan.AddedIDs {
			addedSet[id] = true
		}
		for _, e := range plan.ToWrite {
			if addedSet[e.ID] {
				// Enforce #43170 invariants on newly added history entries.
				e.Status = entry.Candidate
				e.Count = 0
				for i := range e.Evidence {
					e.Evidence[i].Era = entry.EraHistory
				}
			}
			_, _, existedInStore, lerr := lookupEntryHotOrCold(st, e.ID)
			if lerr != nil {
				st.Unlock()
				return nil, fmt.Errorf("lookup entry %s: %w", e.ID, lerr)
			}
			if !existedInStore {
				origAdded[e.ID] = true
			} else if !origAdded[e.ID] {
				origMerged[e.ID] = true
			}
			if opts.Apply {
				if serr := captureSnapshot(e.ID); serr != nil {
					st.Unlock()
					return nil, serr
				}
			}
			overlay[e.ID] = e
			finalWrites[e.ID] = e
		}
	}

	for id := range origAdded {
		out.EntryIDsAdded = append(out.EntryIDsAdded, id)
	}
	for id := range origMerged {
		out.EntryIDsMerged = append(out.EntryIDsMerged, id)
	}
	sort.Strings(out.EntryIDsAdded)
	sort.Strings(out.EntryIDsMerged)
	out.Added = len(out.EntryIDsAdded)
	out.Merged = len(out.EntryIDsMerged)
	// Entry-level skipped sum (archive-unit skips tracked separately in SkippedUnverifiedIdentityUnits).
	out.Skipped = out.SkippedProtected + out.SkippedUnchanged + out.SkippedPrivacy +
		out.SkippedNoEvidence + out.SkippedUnverifiedCitation

	if !opts.Apply {
		st.Unlock()
		out.Note = "dry run: zero-model replay; no state was written"
		return out, nil
	}

	appliedIDs := make([]string, 0, len(finalWrites))
	for id := range finalWrites {
		appliedIDs = append(appliedIDs, id)
	}
	sort.Strings(appliedIDs)

	if len(appliedIDs) == 0 {
		st.Unlock()
		out.Note = "apply mode: zero-model replay produced no state changes"
		return out, nil
	}

	now := time.Now().UTC()
	if resolvedJournalPath == "" {
		resolvedJournalPath = history.DefaultUndoJournalName("replay", month, now)
	}
	snaps := make([]history.EntrySnapshot, 0, len(appliedIDs))
	expectedPostDigests := make([]history.EntryDigest, 0, len(appliedIDs))
	var replayAddedCitations []history.PeriodicCitationRef
	seenAddedCit := make(map[string]bool)
	for _, id := range appliedIDs {
		snap := preSnapshots[id]
		snaps = append(snaps, snap)
		fw := finalWrites[id]
		// R4-P0-08: simulate Save()'s quotes-v3.jsonl externalization so
		// ExpectedPostDigests matches the actual post-save persisted digest.
		previewEv := st.PreviewExternalizedEvidence(fw.Evidence)
		_, expDig, derr := history.ComputeEntryDigestWithEvidence(fw, previewEv)
		if derr != nil {
			st.Unlock()
			return nil, fmt.Errorf("compute expected post digest for %s: %w", id, derr)
		}
		expectedPostDigests = append(expectedPostDigests, history.EntryDigest{
			ID:      id,
			Existed: true,
			Digest:  expDig,
		})
		// P1-03: persist the exact history citation diff introduced by replay
		// BEFORE mutating state.json so replay-undo can clean periodic sidecars
		// even after a crash following state.json save.
		preHist := make(map[string]bool)
		if snap.Existed && snap.Entry != nil {
			for _, ev := range st.S.EntryEvidence(snap.Entry) {
				if ev.Era == entry.EraHistory {
					preHist[withdrawCitationKey(id, ev.Ref, ev.Day)] = true
				}
			}
		}
		for _, ev := range fw.Evidence {
			if ev.Era != entry.EraHistory {
				continue
			}
			k := withdrawCitationKey(id, ev.Ref, ev.Day)
			if !preHist[k] && !seenAddedCit[k] {
				seenAddedCit[k] = true
				replayAddedCitations = append(replayAddedCitations, history.PeriodicCitationRef{
					EntryID: id,
					Ref:     ev.Ref,
					Day:     ev.Day,
					Era:     ev.Era,
				})
			}
		}
	}
	opID := history.NewUndoOpID("replay", now)
	journal := &history.UndoJournal{
		OpID:                opID,
		Op:                  history.UndoOpReplay,
		StoreID:             history.ComputeStoreID(st.S.Installed, dir),
		Month:               month,
		CustomName:          customJournal,
		CreatedAt:           now.Format(time.RFC3339Nano),
		AppliedIDs:          appliedIDs,
		ExpectedPostDigests: expectedPostDigests,
	}
	payload := &history.UndoPayload{
		OpID:                 opID,
		Snapshots:            snaps,
		ReplayAddedCitations: replayAddedCitations,
	}
	if evSz, serr := st.EventsFileSize(); serr == nil {
		evMonth, _ := st.EventsFileMonth()
		evDig, _ := st.EventsBoundaryDigest(evSz)
		journal.EventsBaseRecorded = true
		journal.EventsBaseOffset = evSz
		journal.EventsBaseDigest = evDig
		journal.EventsFileMonth = evMonth
	}
	journalPath, jerr := history.CreatePreparedUndoJournal(hs, resolvedJournalPath, journal, payload)
	if jerr != nil {
		st.Unlock()
		return nil, fmt.Errorf("create prepared undo journal: %w", jerr)
	}

	var relCold func()
	if st.HasColdTier() && !st.ColdLoaded() {
		var cerr error
		relCold, cerr = st.AcquireCold()
		if cerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("acquire cold tier for history replay: %w", cerr)
		}
	}

	for _, id := range appliedIDs {
		st.PutNewEntry(finalWrites[id])
	}
	st.MarkColdDirty(appliedIDs...)
	// P1-08, P1-11, P1-24: save/retier FIRST (externalizing quotes if enabled)
	// before computing post-save digests and appending events.
	if serr := persistStateWithColdRetierLocked(st, relCold); serr != nil {
		st.Unlock()
		return nil, fmt.Errorf("save state after history replay: %w", serr)
	}

	atStr := now.Format(time.RFC3339)
	postDigests := make([]history.EntryDigest, 0, len(appliedIDs))
	evs := make([]entry.Event, 0, len(appliedIDs))
	for _, id := range appliedIDs {
		persisted, persistedEv, exists, lerr := lookupEntryHotOrCold(st, id)
		if lerr != nil || !exists || persisted == nil {
			st.Unlock()
			return nil, fmt.Errorf("read persisted entry %s after save: %v", id, lerr)
		}
		cp := persisted.Clone()
		cp.Evidence = slices.Clone(persistedEv)
		dig, derr := history.ComputeEntryDigest(cp)
		if derr != nil {
			st.Unlock()
			return nil, fmt.Errorf("digest persisted entry %s: %w", id, derr)
		}
		postDigests = append(postDigests, history.EntryDigest{
			ID:      id,
			Existed: true,
			Digest:  dig,
		})
		kind := entry.EvObserve
		detail := "history replay merge"
		if origAdded[id] {
			kind = entry.EvCreate
			detail = "history replay add"
		}
		evs = append(evs, entry.Event{
			V:      entry.EventVersionV2,
			At:     atStr,
			Run:    "history-replay",
			Kind:   kind,
			Entry:  id,
			Detail: detail,
			Patch:  entry.MarshalPatch(&entry.EventPatch{Entry: cp}),
		})
	}
	if aerr := st.AppendEvents(evs...); aerr != nil {
		st.Unlock()
		return nil, fmt.Errorf("append history replay events: %w", aerr)
	}
	st.Unlock()

	if cerr := history.CommitUndoJournal(hs, journalPath, journal, time.Now().UTC(), postDigests, nil); cerr != nil {
		return nil, fmt.Errorf("commit undo journal: %w", cerr)
	}

	out.OpID = opID
	if !customJournal {
		out.JournalID = filepath.Base(journalPath)
	}
	out.Note = "applied zero-model replay with sealed pre-write undo journal; run with the extension stopped"
	return out, nil
}
