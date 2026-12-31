package main

// Repeatable, privacy-safe operational CLI commands for the History Lane:
//   - history-replay-undo: one-step undo of a replay-apply undo journal
//   - history-queue-clean: dry-run/apply filtered skip and terminal compaction
//   - history-watermark-reset: dry-run/apply per-chat or full watermark reset
//   - history-audit / history-audit-undo: read-only audit of era=history entries
//     with optional reversible -withdraw -apply and one-step undo.
//
// Every command prints structured JSON to stdout and NEVER prints rule bodies,
// chat text, evidence quotes, raw model answers, free-form caller reasons, or
// absolute filesystem paths.

import (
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
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

const maxReportedResetChats = 100

var safeQueueReasonRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

// afterUndoStateSaveHook is nil in production and used by crash-recovery tests
// to simulate an interruption after state.json is saved and before undo events
// are appended to the event log (P1-27).
var afterUndoStateSaveHook func(dir string) error

// stringListFlag accepts repeatable or comma-separated non-empty flag values.
type stringListFlag []string

func (f *stringListFlag) String() string {
	return strings.Join(*f, ",")
}

func (f *stringListFlag) Set(val string) error {
	parts := strings.Split(val, ",")
	if len(parts) == 0 {
		return fmt.Errorf("chat id must not be empty")
	}
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if p == "" {
			return fmt.Errorf("chat id must not be empty")
		}
		*f = append(*f, p)
	}
	return nil
}

func normalizeChatFilter(chats []string) map[string]bool {
	if len(chats) == 0 {
		return nil
	}
	out := make(map[string]bool, len(chats))
	for _, c := range chats {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		out[c] = true
		out[strings.TrimPrefix(c, "chats/")] = true
		if !strings.HasPrefix(c, "chats/") && !strings.HasPrefix(c, "recordings/") {
			out["chats/"+c] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func chatMatchesFilter(ref string, filter map[string]bool) bool {
	if len(filter) == 0 {
		return true
	}
	r := strings.TrimSpace(ref)
	return filter[r] || filter[strings.TrimPrefix(r, "chats/")]
}

func checkDryRunApplyConflict(fs *flag.FlagSet, dryRun, apply bool) error {
	dryRunExplicit := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "dry-run" {
			dryRunExplicit = true
		}
	})
	if dryRunExplicit && dryRun && apply {
		return fmt.Errorf("conflicting flags: -dry-run=true and -apply=true cannot both be set")
	}
	return nil
}

// rejectExplicitEmptyFlags fails closed when any of the named flags was
// explicitly provided on the command line with an empty/whitespace value
// (e.g. -journal "" or -before ""), preventing silent scope widening (P1-17).
func rejectExplicitEmptyFlags(fs *flag.FlagSet, names ...string) error {
	watch := make(map[string]bool, len(names))
	for _, n := range names {
		watch[n] = true
	}
	var bad string
	fs.Visit(func(f *flag.Flag) {
		if bad == "" && watch[f.Name] && strings.TrimSpace(f.Value.String()) == "" {
			bad = f.Name
		}
	})
	if bad != "" {
		return fmt.Errorf("-%s must not be empty when explicitly specified", bad)
	}
	return nil
}

// canonicalStateDir normalizes relative -state paths to an absolute clean path
// so StoreID, undo confinement, and journal path resolution behave identically
// under relative and absolute -state invocations (P1-25).
func canonicalStateDir(stateDir string) (string, error) {
	trimmed := strings.TrimSpace(stateDir)
	if trimmed == "" {
		return "", fmt.Errorf("-state is required (the extension data directory)")
	}
	abs, err := filepath.Abs(filepath.Clean(trimmed))
	if err != nil {
		return "", fmt.Errorf("resolve -state path: %w", err)
	}
	return abs, nil
}

// persistStateWithColdRetierLocked persists mutations to state.json AND
// re-tiers cold segments when relCold was acquired (so cold-tier physical
// deletions and updates actually write a new cold generation and survive reopen).
// Caller must hold st.Lock().
func persistStateWithColdRetierLocked(st *store.Store, relCold func()) error {
	if relCold != nil {
		relCold()
		if cerr := st.ColdErr(); cerr != nil {
			return cerr
		}
		if st.ColdLoaded() {
			// retierLocked was a no-op (e.g. below threshold or ColdOff without drop);
			// persist the hot state directly.
			return st.Save()
		}
		return nil
	}
	return st.Save()
}

func validateQueueReason(reason string) (string, error) {
	r := strings.TrimSpace(reason)
	if r == "" {
		return "operator_clean", nil
	}
	if !safeQueueReasonRe.MatchString(r) {
		return "", fmt.Errorf("invalid -reason: must match %s (no free-form text)", safeQueueReasonRe.String())
	}
	return r, nil
}

func validateQueueEra(era string) (string, error) {
	e := strings.TrimSpace(era)
	switch e {
	case "", history.EraHistory, history.EraCurrent:
		return e, nil
	default:
		return "", fmt.Errorf("invalid -era %q: want %q or %q", e, history.EraHistory, history.EraCurrent)
	}
}

func entryHasDailyOwnership(e *entry.Entry, evs []entry.Evidence) bool {
	if e == nil {
		return false
	}
	histCount := 0
	for _, ev := range evs {
		if ev.Era != entry.EraHistory {
			return true
		}
		histCount++
	}
	// Mirror internal/entry/claims.go:1991: all-history entry with Count > len(evs)
	// carries truncated live sightings that must never be physically deleted.
	if e.Count > histCount {
		return true
	}
	if e.Claims != nil {
		for _, g := range e.Claims.G {
			if g.Tr > 0 {
				return true
			}
			for _, p := range g.P {
				if p.Era != entry.EraHistory {
					return true
				}
			}
		}
	}
	return false
}

func isAuditProtectedEntry(st *store.Store, e *entry.Entry, pendingTombstones []entry.LineageTombstone) bool {
	if e == nil {
		return false
	}
	return entry.IsTrueUserOwned(e) ||
		history.IsProtectedHistoryEntry(e) ||
		store.IsEntrySuppressedByTombstones(e, e.ID, st.S.WrongLineages) ||
		store.IsEntrySuppressedByTombstones(e, e.ID, pendingTombstones)
}

// snapshotRestoreConflict checks whether restoring snap would resurrect a
// tombstoned, cross-ID protected, or forgotten-source entry (P0-02).
// Caller must hold st.Lock().
func snapshotRestoreConflict(st *store.Store, snap history.EntrySnapshot, pendingTombstones []entry.LineageTombstone) error {
	if !snap.Existed || snap.Entry == nil {
		return nil
	}
	e := snap.Entry
	if key := norm.Q(e.Person + e.Text); key != "" {
		if slices.ContainsFunc(st.S.Tombstones, func(t entry.Tombstone) bool {
			return t.Facet == e.Facet && t.Key == key
		}) {
			return fmt.Errorf("entry %s has an active tombstone (refusing to resurrect)", e.ID)
		}
	}
	if store.IsEntrySuppressedByTombstones(e, e.ID, st.S.WrongLineages) ||
		store.IsEntrySuppressedByTombstones(e, e.ID, pendingTombstones) {
		return fmt.Errorf("entry %s matches an active lineage tombstone (refusing to resurrect)", e.ID)
	}
	// P0-02: reject restore if ANY to-be-restored evidence row or claim unit
	// belongs to a currently forgotten source (never restore a partial snapshot).
	if len(st.S.ForgottenSources) > 0 {
		for _, ev := range e.Evidence {
			if len(store.FilterEvidenceForForgotten([]entry.Evidence{ev}, st.S.ForgottenSources, 0)) == 0 ||
				store.RefFromForgottenSource(ev.Ref, st.S.ForgottenSources) {
				return fmt.Errorf("entry %s contains evidence from a forgotten source (refusing to resurrect)", e.ID)
			}
		}
		if e.Claims != nil {
			for _, g := range e.Claims.G {
				for _, u := range g.U {
					if store.RefFromForgottenSource(u.R, st.S.ForgottenSources) {
						return fmt.Errorf("entry %s contains claims from a forgotten source (refusing to resurrect)", e.ID)
					}
				}
			}
		}
	}
	// Cross-ID conflict against currently protected hot entries.
	for _, hot := range st.S.Entries {
		if hot == nil || hot.ID == e.ID || hot.Facet != e.Facet {
			continue
		}
		if !isAuditProtectedEntry(st, hot, pendingTombstones) {
			continue
		}
		hotEv, evErr := st.S.EntryEvidenceStrict(hot)
		if evErr != nil {
			return fmt.Errorf("read evidence for protected entry %s: %w", hot.ID, evErr)
		}
		if history.MatchesHistoryConflict(e, hot, e.Evidence, hotEv) {
			return fmt.Errorf("entry %s conflicts with currently protected entry %s", e.ID, hot.ID)
		}
	}
	// Cross-ID conflict against currently protected cold entries.
	if st.HasColdTier() && !st.ColdLoaded() {
		var conflictErr error
		if serr := st.S.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, true, func(batch []*entry.Entry) error {
			for _, cold := range batch {
				if cold == nil || cold.ID == e.ID || cold.Facet != e.Facet {
					continue
				}
				if !isAuditProtectedEntry(st, cold, pendingTombstones) {
					continue
				}
				coldEv := st.S.EntryEvidence(cold)
				if history.MatchesHistoryConflict(e, cold, e.Evidence, coldEv) {
					conflictErr = fmt.Errorf("entry %s conflicts with currently protected cold entry %s", e.ID, cold.ID)
					return conflictErr
				}
			}
			return nil
		}); serr != nil {
			return serr
		}
	}
	return nil
}

func sidecarFileDigest(dir, name string) (existed bool, digest string, err error) {
	if name != curate.PeriodicEvidenceFile && name != curate.PeriodicSuggestionsFile {
		return false, "", fmt.Errorf("unexpected periodic sidecar %q", name)
	}
	raw, rerr := os.ReadFile(filepath.Join(dir, name))
	if rerr != nil {
		if os.IsNotExist(rerr) {
			return false, "", nil
		}
		return false, "", rerr
	}
	return true, history.ComputeBytesDigest(raw), nil
}

// lookupEntryHotOrCold resolves an entry across both hot st.S.Entries and cold
// tier (strict-hydrating hot entries). Caller must hold st.Lock().
func lookupEntryHotOrCold(st *store.Store, id string) (*entry.Entry, []entry.Evidence, bool, error) {
	if ex := st.S.Entries[id]; ex != nil {
		fullEx, herr := st.HydrateEntryFullStrictLocked(id)
		if herr != nil {
			return nil, nil, false, herr
		}
		ev, evErr := st.S.EntryEvidenceStrict(fullEx)
		if evErr != nil {
			return nil, nil, false, evErr
		}
		return fullEx, ev, true, nil
	}
	if st.HasColdTier() && !st.ColdLoaded() {
		coldEx, ok, cerr := st.LookupColdOnly(id)
		if cerr != nil {
			return nil, nil, false, cerr
		}
		if ok && coldEx != nil {
			return coldEx, st.S.EntryEvidence(coldEx), true, nil
		}
	}
	return nil, nil, false, nil
}

// --- history-replay-undo / history-audit-undo shared restore helper ---

type historyUndoReport struct {
	Command     string   `json:"command"`
	DryRun      bool     `json:"dry_run"`
	OpID        string   `json:"op_id"`
	JournalID   string   `json:"journal_id"`
	Op          string   `json:"op"`
	Month       string   `json:"month,omitempty"`
	Restored    int      `json:"restored"`
	Deleted     int      `json:"deleted"`
	RestoredIDs []string `json:"restored_ids"`
	DeletedIDs  []string `json:"deleted_ids"`
	Note        string   `json:"note,omitempty"`
}

func runHistoryUndo(cmdName, expectedOp, stateDir, journalRef string, dryRun bool) (*historyUndoReport, error) {
	dir, derr := canonicalStateDir(stateDir)
	if derr != nil {
		return nil, derr
	}
	var (
		hs *history.Store
		st *store.Store
	)
	if !dryRun {
		lock, lerr := acquireServeExclusiveLock(dir)
		if lerr != nil {
			return nil, fmt.Errorf("refusing %s: %w", cmdName, lerr)
		}
		defer releaseServeLock(lock)
		var err error
		hs, err = history.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open history sidecar: %w", err)
		}
		// R4-P1-30: clean any orphaned unpublished .sealed files under exclusive lock.
		_ = history.CleanupOrphanSealedPayloads(hs)
	} else {
		hs = history.OpenReadOnly(dir)
	}

	customJournal := strings.TrimSpace(journalRef) != ""
	jp := strings.TrimSpace(journalRef)
	var (
		j   *history.UndoJournal
		err error
	)
	if jp == "" {
		jp, j, err = history.LatestPendingUndoJournal(hs, expectedOp)
		if err != nil {
			return nil, fmt.Errorf("find pending undo journal: %w", err)
		}
	} else {
		if dryRun {
			jp, err = history.ResolveUndoJournalPathReadOnly(hs, jp)
		} else {
			jp, err = history.ResolveUndoJournalPath(hs, jp)
		}
		if err != nil {
			return nil, err
		}
		j, err = history.ReadUndoJournal(jp)
		if err != nil {
			return nil, fmt.Errorf("read undo journal: %w", err)
		}
	}
	if j.Op != expectedOp {
		return nil, fmt.Errorf("%w: got %q, want %q", history.ErrUndoJournalOpMismatch, j.Op, expectedOp)
	}
	if j.Phase == history.UndoPhaseConsumed || strings.TrimSpace(j.UndoneAt) != "" {
		// R4-P0-31-auto & R4-P1-31: verify MetadataMAC, StoreID, and
		// CleanupSealedFile == OpID+".sealed" before allowing idempotent
		// payload cleanup retry on a consumed journal (never re-running undo).
		if j.Phase == history.UndoPhaseConsumed && j.CleanupPending {
			if dryRun {
				return nil, fmt.Errorf("%w: consumed at %s (sealed payload cleanup pending)", history.ErrUndoJournalConsumed, j.UndoneAt)
			}
			if merr := history.VerifyUndoJournalMAC(hs, j); merr != nil {
				return nil, fmt.Errorf("refusing %s cleanup: %w", cmdName, merr)
			}
			roSt, rerr := store.OpenReadOnly(dir)
			if rerr != nil {
				return nil, fmt.Errorf("refusing %s cleanup: open state read-only: %w", cmdName, rerr)
			}
			wantStoreID := history.ComputeStoreID(roSt.S.Installed, dir)
			if j.StoreID == "" || j.StoreID != wantStoreID {
				return nil, fmt.Errorf("refusing %s cleanup: undo journal store_id does not match target state store", cmdName)
			}
			if j.CleanupSealedFile != j.OpID+".sealed" {
				return nil, fmt.Errorf("refusing %s cleanup: cleanup_sealed_file does not match op_id", cmdName)
			}
			if cerr := history.RetryUndoPayloadCleanup(hs, jp, j); cerr != nil {
				return nil, fmt.Errorf("retry consumed undo payload cleanup: %w", cerr)
			}
			rep := &historyUndoReport{
				Command:     cmdName,
				DryRun:      false,
				OpID:        j.OpID,
				Op:          j.Op,
				Month:       j.Month,
				RestoredIDs: []string{},
				DeletedIDs:  []string{},
				Note:        "undo journal was already consumed; completed pending sealed payload cleanup without re-running undo",
			}
			if !customJournal && !j.CustomName {
				rep.JournalID = filepath.Base(jp)
			}
			return rep, nil
		}
		return nil, fmt.Errorf("%w: consumed at %s", history.ErrUndoJournalConsumed, j.UndoneAt)
	}
	// P1-08: support normal UndoPhaseCommitted AND deterministic crash recovery
	// for interrupted UndoPhasePrepared (apply crashed before commit) and
	// UndoPhaseUndoing (undo crashed mid-way).
	recoveringPrepared := j.Phase == history.UndoPhasePrepared
	recoveringUndoing := j.Phase == history.UndoPhaseUndoing
	if j.Phase != history.UndoPhaseCommitted && !recoveringPrepared && !recoveringUndoing {
		return nil, fmt.Errorf("%w: current phase is %q", history.ErrUndoJournalNotCommitted, j.Phase)
	}

	payload, err := history.ReadUndoPayload(hs, j)
	if err != nil {
		return nil, fmt.Errorf("read sealed undo payload: %w", err)
	}

	if !dryRun {
		if pendingCount, ldErr := store.StrictCheckLiveDeltaFile(dir); ldErr != nil {
			return nil, fmt.Errorf("refusing %s: %w (fail-closed)", cmdName, ldErr)
		} else if pendingCount > 0 {
			return nil, fmt.Errorf("refusing %s: %d pending event(s) in live-delta.jsonl; drain pending live-delta events before running", cmdName, pendingCount)
		}
		st, err = store.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open state: %w", err)
		}
		if err := checkHistoryWriteGuards(dir, st, cmdName); err != nil {
			return nil, err
		}
	} else {
		st, err = store.OpenReadOnly(dir)
		if err != nil {
			return nil, fmt.Errorf("open state read-only: %w", err)
		}
	}
	wantStoreID := history.ComputeStoreID(st.S.Installed, dir)
	if j.StoreID == "" || j.StoreID != wantStoreID {
		return nil, fmt.Errorf("refusing %s: undo journal store_id does not match target state store", cmdName)
	}

	// Whole-batch drift, recovery, and conflict verification across hot + cold BEFORE mutating anything.
	st.Lock()
	var pendingTombstones []entry.LineageTombstone
	if !dryRun {
		if snap := st.LiveDelta().Snapshot(); snap != nil {
			pendingTombstones = snap.ActiveTombstones
		}
	}
	digestSource := j.PostDigests
	if recoveringPrepared && len(digestSource) == 0 {
		digestSource = j.ExpectedPostDigests
	}
	digestByID := make(map[string]history.EntryDigest, len(digestSource))
	for _, pd := range digestSource {
		digestByID[pd.ID] = pd
	}
	if len(digestByID) != len(payload.Snapshots) {
		st.Unlock()
		return nil, fmt.Errorf("refusing %s: missing post-apply digests in undo journal", cmdName)
	}

	// Track history citations from the sealed pre-write plan (P1-03) so
	// replay-undo can clean periodic sidecars even after a crash following
	// state.json save.
	removedReplayCitations := make(map[string]bool)
	for _, cit := range payload.ReplayAddedCitations {
		if cit.Era == "" || cit.Era == entry.EraHistory {
			removedReplayCitations[withdrawCitationKey(cit.EntryID, cit.Ref, cit.Day)] = true
		}
	}
	alreadyMatchesPre := make(map[string]bool, len(payload.Snapshots))
	changedSincePre := make(map[string]bool, len(payload.Snapshots))
	appendedEventSet := make(map[string]bool, len(j.EventsAppendedIDs))
	for _, id := range j.EventsAppendedIDs {
		appendedEventSet[id] = true
	}

	for _, snap := range payload.Snapshots {
		cur, curEv, exists, lerr := lookupEntryHotOrCold(st, snap.ID)
		if lerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: read entry %s failed: %w", cmdName, snap.ID, lerr)
		}
		var curCopy *entry.Entry
		var curDig string
		if exists && cur != nil {
			var derr error
			curCopy, curDig, derr = history.ComputeEntryDigestWithEvidence(cur, curEv)
			if derr != nil {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s: compute digest for %s failed: %w", cmdName, snap.ID, derr)
			}
		}
		var preDig string
		if snap.Existed && snap.Entry != nil {
			var derr error
			preDig, derr = history.ComputeEntryDigest(snap.Entry)
			if derr != nil {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s: compute pre-snapshot digest for %s failed: %w", cmdName, snap.ID, derr)
			}
		}
		matchesPre := (exists == snap.Existed) && (!snap.Existed || curDig == preDig)
		alreadyMatchesPre[snap.ID] = matchesPre

		pd, ok := digestByID[snap.ID]
		if !ok {
			st.Unlock()
			return nil, fmt.Errorf("refusing %s: missing post-apply digest for %s", cmdName, snap.ID)
		}
		matchesPost := (exists == pd.Existed) && (!pd.Existed || curDig == pd.Digest)
		changedSincePre[snap.ID] = (snap.Existed != pd.Existed) || (snap.Existed && preDig != pd.Digest)

		if recoveringPrepared || recoveringUndoing {
			if !matchesPost && !matchesPre {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s recovery: entry %s drifted to unknown state", cmdName, snap.ID)
			}
		} else {
			if !matchesPost {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s: entry %s drifted after apply (refusing to overwrite subsequent changes)", cmdName, snap.ID)
			}
		}
		if !matchesPre {
			if exists && curCopy != nil && snap.Existed && isAuditProtectedEntry(st, curCopy, pendingTombstones) {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s: entry %s is currently protected (edited/pinned/retired/tombstoned)", cmdName, snap.ID)
			}
			// P0-02: check tombstones, cross-ID protection, and forgotten sources on the snapshot being restored!
			if cerr := snapshotRestoreConflict(st, snap, pendingTombstones); cerr != nil {
				st.Unlock()
				return nil, fmt.Errorf("refusing %s: %w", cmdName, cerr)
			}
		}
	}
	// P0-02: reject restore if ANY periodic sidecar snapshot being restored
	// references a currently forgotten source.
	if len(st.S.ForgottenSources) > 0 && len(payload.SidecarSnapshots) > 0 {
		for _, ss := range payload.SidecarSnapshots {
			if !ss.Existed || len(ss.Content) == 0 {
				continue
			}
			for _, ref := range curate.PeriodicSidecarCitationRefs(ss.File, ss.Content) {
				if store.RefFromForgottenSource(ref, st.S.ForgottenSources) {
					st.Unlock()
					return nil, fmt.Errorf("refusing %s: periodic sidecar %s contains citation from a forgotten source", cmdName, ss.File)
				}
			}
		}
	}
	st.Unlock()

	// Verify sidecar digests (for prepared recovery, use ExpectedSidecarDigests).
	sidecarDigestList := j.SidecarDigests
	if recoveringPrepared && len(sidecarDigestList) == 0 {
		sidecarDigestList = j.ExpectedSidecarDigests
	}
	sidecarSnapByFile := make(map[string]history.SidecarSnapshot, len(payload.SidecarSnapshots))
	for _, ss := range payload.SidecarSnapshots {
		sidecarSnapByFile[ss.File] = ss
	}
	for _, sd := range sidecarDigestList {
		existed, dig, serr := sidecarFileDigest(dir, sd.File)
		if serr != nil {
			return nil, fmt.Errorf("refusing %s: check sidecar %s failed: %w", cmdName, sd.File, serr)
		}
		matchesPost := existed == sd.Existed && dig == sd.Digest
		if recoveringUndoing || recoveringPrepared {
			ss := sidecarSnapByFile[sd.File]
			preDig := ""
			if ss.Existed {
				preDig = history.ComputeBytesDigest(ss.Content)
			}
			matchesPre := existed == ss.Existed && dig == preDig
			if !matchesPost && !matchesPre {
				return nil, fmt.Errorf("refusing %s recovery: periodic sidecar %s drifted to unknown state", cmdName, sd.File)
			}
		} else {
			if !matchesPost {
				return nil, fmt.Errorf("refusing %s: periodic sidecar %s drifted after apply", cmdName, sd.File)
			}
		}
	}

	rep := &historyUndoReport{
		Command:     cmdName,
		DryRun:      dryRun,
		OpID:        j.OpID,
		Op:          j.Op,
		Month:       j.Month,
		RestoredIDs: []string{},
		DeletedIDs:  []string{},
	}
	if !customJournal && !j.CustomName {
		rep.JournalID = filepath.Base(jp)
	}
	for _, snap := range payload.Snapshots {
		if snap.Existed {
			rep.RestoredIDs = append(rep.RestoredIDs, snap.ID)
		} else {
			rep.DeletedIDs = append(rep.DeletedIDs, snap.ID)
		}
	}
	sort.Strings(rep.RestoredIDs)
	sort.Strings(rep.DeletedIDs)
	rep.Restored = len(rep.RestoredIDs)
	rep.Deleted = len(rep.DeletedIDs)

	if dryRun {
		rep.Note = "dry run: drift checks passed; no state was written and undo journal was not consumed"
		return rep, nil
	}

	// R6 R4-P0-27-tail: capture an INDEPENDENT Undo-phase boundary when
	// transitioning committed -> undoing (never reuse Apply's offset), and bind
	// it to (offset, month, boundary digest). If the file rotated (including
	// same-month 16 MiB size rotation), fall back to offset 0 for dedup scan
	// and never truncate at a stale offset.
	wasUndoing := j.Phase == history.UndoPhaseUndoing
	if !wasUndoing {
		if uerr := history.MarkUndoJournalUndoing(hs, jp, j); uerr != nil {
			return nil, fmt.Errorf("mark undo journal undoing: %w", uerr)
		}
	}
	runTag := cmdName + ":" + j.OpID
	st.Lock()
	curMonth, merr := st.EventsFileMonth()
	if merr != nil && !os.IsNotExist(merr) {
		st.Unlock()
		return nil, fmt.Errorf("read events.jsonl month before undo: %w", merr)
	}
	curSize, serr := st.EventsFileSize()
	if serr != nil && !os.IsNotExist(serr) {
		st.Unlock()
		return nil, fmt.Errorf("stat events.jsonl before undo: %w", serr)
	}
	var (
		effectiveOffset int64
		effectiveMonth  string
		effectiveDigest string
	)
	if j.UndoEventsBaseRecorded {
		effectiveOffset = j.UndoEventsBaseOffset
		effectiveMonth = j.UndoEventsFileMonth
		effectiveDigest = j.UndoEventsBaseDigest
	} else if !recoveringPrepared && !wasUndoing {
		// Fresh committed -> undoing transition: ensure trailing newline on a
		// valid EOF event missing '\n' before capturing the boundary digest.
		if curSize > 0 {
			if repaired, terr := st.RepairEventTailFrom(0); terr != nil {
				st.Unlock()
				return nil, fmt.Errorf("repair events.jsonl tail before capturing undo boundary: %w", terr)
			} else if repaired {
				if sz2, serr2 := st.EventsFileSize(); serr2 == nil {
					curSize = sz2
				}
			}
		}
		dig, derr := st.EventsBoundaryDigest(curSize)
		if derr != nil && !os.IsNotExist(derr) {
			st.Unlock()
			return nil, fmt.Errorf("digest events.jsonl boundary before undo: %w", derr)
		}
		if rerr := history.RecordUndoPhaseEventsBase(hs, jp, j, curSize, curMonth, dig); rerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("record undo events base offset: %w", rerr)
		}
		effectiveOffset = curSize
		effectiveMonth = curMonth
		effectiveDigest = dig
	} else if j.EventsBaseRecorded {
		// Prepared recovery or legacy undoing journal without UndoEventsBaseRecorded.
		effectiveOffset = j.EventsBaseOffset
		effectiveMonth = j.EventsFileMonth
		effectiveDigest = j.EventsBaseDigest
	} else {
		dig, derr := st.EventsBoundaryDigest(curSize)
		if derr != nil && !os.IsNotExist(derr) {
			st.Unlock()
			return nil, fmt.Errorf("digest events.jsonl boundary before undo: %w", derr)
		}
		if rerr := history.RecordUndoPhaseEventsBase(hs, jp, j, curSize, curMonth, dig); rerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("record undo events base offset: %w", rerr)
		}
		effectiveOffset = curSize
		effectiveMonth = curMonth
		effectiveDigest = dig
	}
	rotated := false
	if (effectiveMonth != "" && curMonth != effectiveMonth) || curSize < effectiveOffset {
		rotated = true
	} else if effectiveOffset > 0 {
		ok, berr := st.MatchesEventsBoundary(effectiveOffset, effectiveDigest)
		if berr != nil && !os.IsNotExist(berr) {
			st.Unlock()
			return nil, fmt.Errorf("verify events.jsonl boundary before undo: %w", berr)
		}
		if !ok {
			rotated = true
		}
	}
	if rotated {
		effectiveOffset = 0
		effectiveDigest = ""
	}
	if _, terr := st.RepairEventTailFrom(effectiveOffset, effectiveDigest); terr != nil {
		st.Unlock()
		return nil, fmt.Errorf("repair events.jsonl tail before undo: %w", terr)
	}
	if alreadyWritten, serr := st.ScanEventRunEntries(effectiveOffset, runTag); serr != nil {
		st.Unlock()
		return nil, fmt.Errorf("scan events.jsonl for prior undo events: %w", serr)
	} else {
		for id := range alreadyWritten {
			appendedEventSet[id] = true
		}
	}
	st.Unlock()

	now := time.Now().UTC()
	atStr := now.Format(time.RFC3339)
	touched := make([]string, 0, len(payload.Snapshots))
	deletedSet := make(map[string]bool)
	var evs []entry.Event

	st.Lock()
	var relCold func()
	if st.HasColdTier() && !st.ColdLoaded() {
		var cerr error
		relCold, cerr = st.AcquireCold()
		if cerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("acquire cold tier for undo: %w", cerr)
		}
	}

	needSave := false
	for _, snap := range payload.Snapshots {
		if !snap.Existed {
			deletedSet[snap.ID] = true
		}
		if alreadyMatchesPre[snap.ID] {
			continue
		}
		needSave = true
		touched = append(touched, snap.ID)
		if snap.Existed {
			cp := snap.Entry.Clone()
			if preEv := st.S.EntryEvidence(snap.Entry); preEv != nil {
				cp.Evidence = slices.Clone(preEv)
			}
			st.PutNewEntry(cp)
		} else {
			delete(st.S.Entries, snap.ID)
		}
	}
	if len(touched) > 0 {
		st.MarkColdDirty(touched...)
	}
	if needSave {
		if serr := persistStateWithColdRetierLocked(st, relCold); serr != nil {
			st.Unlock()
			return nil, fmt.Errorf("save state after undo: %w", serr)
		}
		if afterUndoStateSaveHook != nil {
			if herr := afterUndoStateSaveHook(dir); herr != nil {
				st.Unlock()
				return nil, fmt.Errorf("interrupted after undo state save: %w", herr)
			}
		}
	} else if relCold != nil {
		relCold()
		if cerr := st.ColdErr(); cerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("release cold tier after undo recovery: %w", cerr)
		}
	}
	// P1-27: build and append undo events based on journal state diff
	// (changedSincePre) and EventsAppendedIDs, NOT alreadyMatchesPre, so a
	// retry after state-saved-before-event-append always backfills missing events.
	var newEventIDs []string
	for _, snap := range payload.Snapshots {
		if !changedSincePre[snap.ID] || appendedEventSet[snap.ID] {
			continue
		}
		if snap.Existed {
			persisted, persistedEv, exists, lerr := lookupEntryHotOrCold(st, snap.ID)
			if lerr != nil || !exists || persisted == nil {
				st.Unlock()
				return nil, fmt.Errorf("read restored entry %s after save: %v", snap.ID, lerr)
			}
			cp := persisted.Clone()
			cp.Evidence = slices.Clone(persistedEv)
			evs = append(evs, entry.Event{
				V:      entry.EventVersionV2,
				At:     atStr,
				Run:    runTag,
				Kind:   entry.EvObserve,
				Entry:  snap.ID,
				Detail: cmdName + " restore",
				Patch:  entry.MarshalPatch(&entry.EventPatch{Entry: cp}),
			})
		} else {
			evs = append(evs, entry.Event{
				V:      entry.EventVersionV2,
				At:     atStr,
				Run:    runTag,
				Kind:   entry.EvObserve,
				Entry:  snap.ID,
				Detail: cmdName + " delete",
				Patch:  entry.MarshalPatch(&entry.EventPatch{DeleteEntry: true}),
			})
		}
		newEventIDs = append(newEventIDs, snap.ID)
	}
	if len(evs) > 0 {
		if aerr := st.AppendEvents(evs...); aerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("append undo events: %w", aerr)
		}
		st.Unlock()
		if rerr := history.RecordUndoEventsAppended(hs, jp, j, newEventIDs); rerr != nil {
			return nil, fmt.Errorf("record undo events appended: %w", rerr)
		}
	} else {
		st.Unlock()
	}

	if len(payload.SidecarSnapshots) > 0 {
		curateSnaps := make([]curate.PeriodicSidecarSnapshot, 0, len(payload.SidecarSnapshots))
		for _, ss := range payload.SidecarSnapshots {
			curateSnaps = append(curateSnaps, curate.PeriodicSidecarSnapshot{
				File:      ss.File,
				Existed:   ss.Existed,
				BeforeRaw: ss.Content,
			})
		}
		if rerr := curate.RestorePeriodicSidecars(dir, curateSnaps); rerr != nil {
			return nil, fmt.Errorf("restore periodic sidecars: %w", rerr)
		}
	} else if expectedOp == history.UndoOpReplay && (len(deletedSet) > 0 || len(removedReplayCitations) > 0) {
		dropCit := func(c curate.PeriodicCitation) bool {
			if deletedSet[c.EntryID] {
				return true
			}
			return c.Era == entry.EraHistory && removedReplayCitations[withdrawCitationKey(c.EntryID, c.Ref, c.Day)]
		}
		if _, serr := curate.ScrubPeriodicSidecarsTargeted(dir, dropCit, deletedSet); serr != nil {
			return nil, fmt.Errorf("clean periodic sidecars for undone replay entries: %w", serr)
		}
	}

	if cerr := history.ConsumeUndoJournal(hs, jp, j, now); cerr != nil {
		return nil, fmt.Errorf("consume undo journal: %w", cerr)
	}
	rep.Note = "restored pre-change snapshots, marked undo journal consumed, and removed sealed payload; run with the extension stopped"
	return rep, nil
}

// historyReplayUndoCmd: enkeep-memory history-replay-undo -state <dir> [-journal <name>] [-dry-run]
func historyReplayUndoCmd(args []string) error {
	fs := flag.NewFlagSet("history-replay-undo", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and history/undo/")
	journal := fs.String("journal", "", "optional journal filename inside history/undo/ (default: latest pending)")
	dryRun := fs.Bool("dry-run", false, "preview undo without writing state.json or consuming the journal")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if err := rejectExplicitEmptyFlags(fs, "journal"); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryUndo("history-replay-undo", history.UndoOpReplay, dir, *journal, *dryRun)
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// --- history-queue-clean ---

type historyQueueCleanOptions struct {
	Apply   bool
	Compact bool
	Reason  string
	Chats   []string
	Era     string
	Before  string
}

type historyQueueCleanReport struct {
	Command        string `json:"command"`
	DryRun         bool   `json:"dry_run"`
	Apply          bool   `json:"apply"`
	Compact        bool   `json:"compact"`
	Reason         string `json:"reason,omitempty"`
	Era            string `json:"era,omitempty"`
	Before         string `json:"before,omitempty"`
	ChatsFilterCnt int    `json:"chats_filter_count,omitempty"`
	PendingBefore  int    `json:"pending_before"`
	PendingAfter   int    `json:"pending_after"`
	LinesBefore    int    `json:"lines_before"`
	SkippedCount   int    `json:"skipped_count"`
	CompactedLines int    `json:"compacted_lines"`
	Note           string `json:"note,omitempty"`
}

func runHistoryQueueClean(stateDir string, opts historyQueueCleanOptions) (*historyQueueCleanReport, error) {
	dir := strings.TrimSpace(stateDir)
	era, err := validateQueueEra(opts.Era)
	if err != nil {
		return nil, err
	}
	before := strings.TrimSpace(opts.Before)
	if before != "" {
		if _, err := time.Parse("2006-01-02", before); err != nil {
			return nil, fmt.Errorf("-before must be YYYY-MM-DD: %w", err)
		}
	}
	chatFilter := normalizeChatFilter(opts.Chats)
	hasFilter := len(chatFilter) > 0 || era != "" || before != ""
	if !hasFilter && !opts.Compact {
		return nil, fmt.Errorf("specify at least one filter (-chat, -era, -before) or -compact")
	}
	reason, err := validateQueueReason(opts.Reason)
	if err != nil {
		return nil, err
	}

	var hs *history.Store
	if opts.Apply {
		lock, lerr := acquireServeExclusiveLock(dir)
		if lerr != nil {
			return nil, fmt.Errorf("refusing history-queue-clean -apply: %w", lerr)
		}
		defer releaseServeLock(lock)
		hs, err = history.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open history sidecar: %w", err)
		}
		// R4-P1-30: clean any orphaned unpublished .sealed files under exclusive lock.
		_ = history.CleanupOrphanSealedPayloads(hs)
	} else {
		hs = history.OpenReadOnly(dir)
	}

	var match func(history.QueueItem) bool
	if hasFilter {
		match = func(it history.QueueItem) bool {
			if len(chatFilter) > 0 && !chatMatchesFilter(it.Chat, chatFilter) {
				return false
			}
			if era != "" && it.Era != era {
				return false
			}
			if before != "" && (it.Day == "" || it.Day >= before) {
				return false
			}
			return true
		}
	}
	qrep, err := hs.TypedQueue().Clean(history.CleanQueueOptions{
		Apply:   opts.Apply,
		Compact: opts.Compact,
		Reason:  reason,
		Match:   match,
	})
	if err != nil {
		return nil, fmt.Errorf("clean queue: %w", err)
	}
	note := "dry run: queue.jsonl was not modified"
	if opts.Apply {
		note = "updated queue.jsonl durably"
	}
	return &historyQueueCleanReport{
		Command:        "history-queue-clean",
		DryRun:         !opts.Apply,
		Apply:          opts.Apply,
		Compact:        opts.Compact,
		Reason:         reason,
		Era:            era,
		Before:         before,
		ChatsFilterCnt: len(opts.Chats),
		PendingBefore:  qrep.PendingBefore,
		PendingAfter:   qrep.PendingAfter,
		LinesBefore:    qrep.LinesBefore,
		SkippedCount:   qrep.SkippedCount,
		CompactedLines: qrep.CompactedLines,
		Note:           note,
	}, nil
}

// historyQueueCleanCmd: enkeep-memory history-queue-clean -state <dir> [-apply] [-dry-run] [-reason <reason>] [-chat <chat_id>] [-era <era>] [-before YYYY-MM-DD] [-compact]
func historyQueueCleanCmd(args []string) error {
	fs := flag.NewFlagSet("history-queue-clean", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing the history/ sidecar")
	apply := fs.Bool("apply", false, "write skip/compaction changes to history/queue.jsonl")
	dryRun := fs.Bool("dry-run", false, "preview counts without modifying history/queue.jsonl (default)")
	reason := fs.String("reason", "operator_clean", "skip reason identifier (lowercase alnum, _ or -)")
	era := fs.String("era", "", "optional era filter (history|current) for skipping pending items")
	before := fs.String("before", "", "optional exclusive day filter (YYYY-MM-DD) for skipping pending items")
	compact := fs.Bool("compact", false, "compact terminal (acked/skipped) lines without dropping pending items")
	var chats stringListFlag
	fs.Var(&chats, "chat", "optional chat ID filter (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if err := rejectExplicitEmptyFlags(fs, "reason", "era", "before"); err != nil {
		return err
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryQueueClean(dir, historyQueueCleanOptions{
		Apply:   *apply,
		Compact: *compact,
		Reason:  *reason,
		Chats:   chats,
		Era:     *era,
		Before:  *before,
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// --- history-watermark-reset ---

type historyWatermarkResetOptions struct {
	Chats []string
	All   bool
	Apply bool
}

type historyWatermarkResetReport struct {
	Command        string   `json:"command"`
	DryRun         bool     `json:"dry_run"`
	Apply          bool     `json:"apply"`
	All            bool     `json:"all"`
	ChatsBefore    int      `json:"chats_before"`
	ChatsAfter     int      `json:"chats_after"`
	ResetCount     int      `json:"reset_count"`
	ResetChats     []string `json:"reset_chats,omitempty"`
	ResetTruncated bool     `json:"reset_truncated,omitempty"`
	MissingCount   int      `json:"missing_count,omitempty"`
	Note           string   `json:"note,omitempty"`
}

func runHistoryWatermarkReset(stateDir string, opts historyWatermarkResetOptions) (*historyWatermarkResetReport, error) {
	dir := strings.TrimSpace(stateDir)
	var cleanChats []string
	seen := make(map[string]bool)
	for _, c := range opts.Chats {
		c = strings.TrimSpace(c)
		if c == "" {
			return nil, fmt.Errorf("chat id must not be empty")
		}
		if !seen[c] {
			seen[c] = true
			cleanChats = append(cleanChats, c)
		}
	}
	if !opts.All && len(cleanChats) == 0 {
		return nil, fmt.Errorf("require either -chat <chat_id> or -all (refusing ambiguous watermark reset)")
	}
	if opts.All && len(cleanChats) > 0 {
		return nil, fmt.Errorf("conflicting flags: -all and -chat cannot both be set")
	}

	var hs *history.Store
	var err error
	if opts.Apply {
		lock, lerr := acquireServeExclusiveLock(dir)
		if lerr != nil {
			return nil, fmt.Errorf("refusing history-watermark-reset -apply: %w", lerr)
		}
		defer releaseServeLock(lock)
		hs, err = history.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open history sidecar: %w", err)
		}
		// R4-P1-30: clean any orphaned unpublished .sealed files under exclusive lock.
		_ = history.CleanupOrphanSealedPayloads(hs)
	} else {
		hs = history.OpenReadOnly(dir)
	}

	wmStore := hs.Watermarks()
	cur, err := wmStore.Load()
	if err != nil {
		return nil, fmt.Errorf("load watermarks: %w", err)
	}
	rep := &historyWatermarkResetReport{
		Command:     "history-watermark-reset",
		DryRun:      !opts.Apply,
		Apply:       opts.Apply,
		All:         opts.All,
		ChatsBefore: len(cur),
	}

	var resetIDs []string
	var missingIDs []string
	next := make(map[string]history.ChatWatermark, len(cur))
	if opts.All {
		for k := range cur {
			resetIDs = append(resetIDs, k)
		}
	} else {
		for k, v := range cur {
			next[k] = v
		}
		for _, c := range cleanChats {
			if _, ok := cur[c]; ok {
				delete(next, c)
				resetIDs = append(resetIDs, c)
			} else {
				missingIDs = append(missingIDs, c)
			}
		}
	}
	sort.Strings(resetIDs)
	sort.Strings(missingIDs)
	rep.ResetCount = len(resetIDs)
	rep.ChatsAfter = len(next)
	if len(resetIDs) > maxReportedResetChats {
		rep.ResetChats = resetIDs[:maxReportedResetChats]
		rep.ResetTruncated = true
	} else if len(resetIDs) > 0 {
		rep.ResetChats = resetIDs
	}
	if len(missingIDs) > 0 {
		rep.MissingCount = len(missingIDs)
	}

	if !opts.Apply {
		rep.Note = "dry run: watermark.json was not modified"
		return rep, nil
	}
	if err := wmStore.Save(next); err != nil {
		return nil, fmt.Errorf("save watermarks: %w", err)
	}
	rep.Note = "reset selected watermark(s) atomically; discovery will re-scan them on the next run"
	return rep, nil
}

// historyWatermarkResetCmd: enkeep-memory history-watermark-reset -state <dir> [-chat <chat_id>] [-all] [-apply] [-dry-run]
func historyWatermarkResetCmd(args []string) error {
	fs := flag.NewFlagSet("history-watermark-reset", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing the history/ sidecar")
	all := fs.Bool("all", false, "reset all chat watermarks in history/watermark.json")
	apply := fs.Bool("apply", false, "persist watermark removal atomically")
	dryRun := fs.Bool("dry-run", false, "preview reset counts without modifying history/watermark.json (default)")
	var chats stringListFlag
	fs.Var(&chats, "chat", "chat ID to reset (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryWatermarkReset(dir, historyWatermarkResetOptions{
		Chats: chats,
		All:   *all,
		Apply: *apply,
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// --- history-audit / history-audit-undo ---

type historyAuditOptions struct {
	Withdraw bool
	Apply    bool
	Journal  string
	Chats    []string
	Before   string
}

type historyAuditReport struct {
	Command             string         `json:"command"`
	Mode                string         `json:"mode"` // audit | withdraw
	DryRun              bool           `json:"dry_run"`
	ScannedEntries      int            `json:"scanned_entries"`
	HistoryEntries      int            `json:"history_entries"`
	MatchedEntries      int            `json:"matched_entries"`
	SkippedProtected    int            `json:"skipped_protected,omitempty"`
	ByCategory          map[string]int `json:"by_category"`
	ByFacet             map[string]int `json:"by_facet"`
	ByStatus            map[string]int `json:"by_status"`
	MatchedIDs          []string       `json:"matched_ids"`
	PureHistoryIDs      []string       `json:"pure_history_ids"`
	MixedEraIDs         []string       `json:"mixed_era_ids"`
	WithdrawnEntries    int            `json:"withdrawn_entries,omitempty"`
	WithdrawnIDs        []string       `json:"withdrawn_ids,omitempty"`
	TrimmedMixedEntries int            `json:"trimmed_mixed_entries,omitempty"`
	TrimmedMixedIDs     []string       `json:"trimmed_mixed_ids,omitempty"`
	TrimmedEvidence     int            `json:"trimmed_evidence,omitempty"`
	OpID                string         `json:"op_id,omitempty"`
	JournalID           string         `json:"journal_id,omitempty"`
	Note                string         `json:"note,omitempty"`
}

// classifyHistoryEvidenceRisks classifies a matched set of era=history evidence
// rows strictly after filtering (P1-20): verified_self requires explicit verified
// self proof on EVERY row; assistant, unknown, other_speaker, and multi_speaker
// are categorized explicitly.
func classifyHistoryEvidenceRisks(matchedHistEvs []entry.Evidence) (risks []string, allVerifiedSelf bool) {
	cats := make(map[string]bool)
	speakers := make(map[string]bool)
	whos := make(map[string]bool)
	sawSelf := false
	sawOther := false
	allVerifiedSelf = len(matchedHistEvs) > 0

	for _, ev := range matchedHistEvs {
		if sp := strings.TrimSpace(ev.Speaker); sp != "" {
			speakers[strings.ToLower(sp)] = true
		}
		w := strings.TrimSpace(ev.Who)
		if w != "" {
			whos[w] = true
		}
		switch {
		case ev.Role == "assistant":
			allVerifiedSelf = false
			cats["assistant"] = true
		case strings.HasPrefix(w, "person:") || ev.Role == "other" || ev.Reported || ev.Authority == entry.AuthReportedByOther:
			allVerifiedSelf = false
			sawOther = true
			cats["other_speaker"] = true
		case w == entry.WhoSelf:
			sawSelf = true
		default:
			allVerifiedSelf = false
			cats["unknown"] = true
			cats["legacy_unverified_who"] = true
		}
	}
	if len(speakers) > 1 || len(whos) > 1 || (sawSelf && sawOther) {
		allVerifiedSelf = false
		cats["multi_speaker"] = true
	}
	out := make([]string, 0, len(cats))
	for k := range cats {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, allVerifiedSelf
}

func withdrawCitationKey(entryID, ref, day string) string {
	return entryID + "\x00" + strings.TrimSpace(ref) + "\x00" + strings.TrimSpace(day)
}

func runHistoryAudit(stateDir string, opts historyAuditOptions) (*historyAuditReport, error) {
	dir, derr := canonicalStateDir(stateDir)
	if derr != nil {
		return nil, derr
	}
	before := strings.TrimSpace(opts.Before)
	if before != "" {
		if _, err := time.Parse("2006-01-02", before); err != nil {
			return nil, fmt.Errorf("-before must be YYYY-MM-DD: %w", err)
		}
	}
	chatFilter := normalizeChatFilter(opts.Chats)
	hasFilter := len(chatFilter) > 0 || before != ""

	isWrite := opts.Withdraw && opts.Apply
	customJournal := strings.TrimSpace(opts.Journal) != ""
	var (
		st                  *store.Store
		hs                  *history.Store
		resolvedJournalPath string
		err                 error
	)
	if isWrite {
		lock, lerr := acquireServeExclusiveLock(dir)
		if lerr != nil {
			return nil, fmt.Errorf("refusing history-audit -withdraw -apply: %w", lerr)
		}
		defer releaseServeLock(lock)
		if pendingCount, ldErr := store.StrictCheckLiveDeltaFile(dir); ldErr != nil {
			return nil, fmt.Errorf("refusing history-audit: %w (fail-closed)", ldErr)
		} else if pendingCount > 0 {
			return nil, fmt.Errorf("refusing history-audit: %d pending event(s) in live-delta.jsonl; drain pending live-delta events before running", pendingCount)
		}
		st, err = store.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open state: %w", err)
		}
		if err := checkHistoryWriteGuards(dir, st, "history-audit"); err != nil {
			return nil, err
		}
		hs, err = history.Open(dir)
		if err != nil {
			return nil, fmt.Errorf("open history sidecar: %w", err)
		}
		// R4-P1-30: clean any orphaned unpublished .sealed files under exclusive lock.
		_ = history.CleanupOrphanSealedPayloads(hs)
		if customJournal {
			resolvedJournalPath, err = history.ResolveUndoJournalPath(hs, opts.Journal)
			if err != nil {
				return nil, err
			}
		}
	} else {
		st, err = store.OpenReadOnly(dir)
		if err != nil {
			return nil, fmt.Errorf("open state read-only: %w", err)
		}
	}

	mode := "audit"
	dryRun := true
	if opts.Withdraw {
		mode = "withdraw"
		dryRun = !opts.Apply
	}

	rep := &historyAuditReport{
		Command:        "history-audit",
		Mode:           mode,
		DryRun:         dryRun,
		ByCategory:     map[string]int{},
		ByFacet:        map[string]int{},
		ByStatus:       map[string]int{},
		MatchedIDs:     []string{},
		PureHistoryIDs: []string{},
		MixedEraIDs:    []string{},
	}

	type withdrawAction struct {
		id         string
		pureDrop   bool
		origSnap   history.EntrySnapshot
		updatedEnt *entry.Entry
	}
	var actions []withdrawAction
	targetedCitations := make(map[string]bool)
	remainingHistCitations := make(map[string]bool)
	droppedIDs := make(map[string]bool)

	st.Lock()
	var pendingTombstones []entry.LineageTombstone
	if isWrite {
		if snap := st.LiveDelta().Snapshot(); snap != nil {
			pendingTombstones = snap.ActiveTombstones
		}
	}

	processEntry := func(e *entry.Entry, evs []entry.Evidence) error {
		id := e.ID
		rep.ScannedEntries++
		var histIdx []int
		var histEvs []entry.Evidence
		var nonHistCount int
		for idx, ev := range evs {
			if ev.Era == entry.EraHistory {
				histIdx = append(histIdx, idx)
				histEvs = append(histEvs, ev)
			} else {
				nonHistCount++
			}
		}
		if len(histEvs) == 0 {
			return nil
		}
		rep.HistoryEntries++

		hasDaily := entryHasDailyOwnership(e, evs)
		isProtected := isAuditProtectedEntry(st, e, pendingTombstones)
		// P0-04: physical deletion requires affirmative proof that the entry is
		// not user-owned, not protected, and has no daily ownership.
		isPure := nonHistCount == 0 && !hasDaily && !isProtected && !entry.IsTrueUserOwned(e)

		// Filter history evidence rows FIRST (P1-20), then compute risk strictly
		// on the post-filter matched rows.
		matchedIdx := make(map[int]bool)
		var matchedHistEvs []entry.Evidence
		for j, idx := range histIdx {
			ev := histEvs[j]
			if hasFilter {
				if len(chatFilter) > 0 && !chatMatchesFilter(ev.Ref, chatFilter) {
					continue
				}
				if before != "" && (ev.Day == "" || ev.Day >= before) {
					continue
				}
				matchedIdx[idx] = true
				matchedHistEvs = append(matchedHistEvs, ev)
			} else {
				if !opts.Withdraw {
					matchedIdx[idx] = true
					matchedHistEvs = append(matchedHistEvs, ev)
					continue
				}
				rowRisks, rowSelf := classifyHistoryEvidenceRisks([]entry.Evidence{ev})
				if !rowSelf && len(rowRisks) > 0 {
					matchedIdx[idx] = true
					matchedHistEvs = append(matchedHistEvs, ev)
				}
			}
		}
		if len(matchedHistEvs) == 0 {
			return nil
		}

		risks, allVerifiedSelf := classifyHistoryEvidenceRisks(matchedHistEvs)

		rep.MatchedIDs = append(rep.MatchedIDs, id)
		if nonHistCount == 0 && !hasDaily {
			rep.PureHistoryIDs = append(rep.PureHistoryIDs, id)
			rep.ByCategory["pure_history"]++
		} else {
			rep.MixedEraIDs = append(rep.MixedEraIDs, id)
			rep.ByCategory["mixed_era"]++
		}
		if isProtected {
			rep.ByCategory["protected"]++
		}
		rep.ByFacet[string(e.Facet)]++
		rep.ByStatus[string(e.Status)]++
		if allVerifiedSelf {
			rep.ByCategory["verified_self"]++
		} else {
			for _, cat := range risks {
				rep.ByCategory[cat]++
			}
		}

		if !opts.Withdraw {
			return nil
		}
		if isProtected {
			rep.SkippedProtected++
			return nil
		}

		for _, ev := range matchedHistEvs {
			targetedCitations[withdrawCitationKey(id, ev.Ref, ev.Day)] = true
		}

		snap := e.Clone()
		snap.Evidence = slices.Clone(evs)

		pureDrop := isPure && len(matchedIdx) == len(evs)
		if pureDrop {
			actions = append(actions, withdrawAction{
				id:       id,
				pureDrop: true,
				origSnap: history.EntrySnapshot{ID: id, Existed: true, Entry: snap},
			})
			droppedIDs[id] = true
			rep.WithdrawnIDs = append(rep.WithdrawnIDs, id)
			rep.TrimmedEvidence += len(evs)
			return nil
		}

		updated := e.Clone()
		updated.Evidence = slices.Clone(evs)
		claimsWereReadable := false
		if updated.Claims != nil {
			claimsWereReadable, _ = updated.Claims.ReadableFor(evs)
		}
		if updated.Claims == nil {
			// P1-13: abort on freeze error rather than trimming without frozen claims.
			lc, lerr := entry.LegacyClaimsWithEvidence(updated, evs, entry.ClaimBirthChannel(updated))
			if lerr != nil {
				return fmt.Errorf("freeze legacy claims for %s before withdrawal: %w", id, lerr)
			}
			updated.Claims = lc
			if lc != nil {
				claimsWereReadable, _ = lc.ReadableFor(evs)
			}
		}

		keptEv := make([]entry.Evidence, 0, len(evs)-len(matchedIdx))
		removedHistCount := 0
		remainingHistCount := 0
		for idx, ev := range evs {
			if matchedIdx[idx] {
				removedHistCount++
				continue
			}
			if ev.Era == entry.EraHistory {
				remainingHistCount++
				// P1-03: record retained history citations so shared (entry, ref, day)
				// periodic references backed by remaining evidence are NOT scrubbed.
				remainingHistCitations[withdrawCitationKey(id, ev.Ref, ev.Day)] = true
			}
			keptEv = append(keptEv, ev)
		}
		updated.Evidence = keptEv
		if updated.Claims != nil && updated.Claims.V >= 1 && updated.Claims.V <= entry.ClaimsVersion {
			if remainingHistCount == 0 {
				if _, ferr := updated.Claims.ForgetEra(entry.EraHistory); ferr != nil {
					return fmt.Errorf("forget history era claims for %s: %w", id, ferr)
				}
			} else {
				// P0-13 & P1-28: partial withdrawal prunes EraHistory coordinates
				// on withdrawn (ref, day) pairs. When another speaker's history
				// evidence remains on the same (ref, day), prune only the
				// ClaimCoords not backed by the kept evidence rows.
				pruned := make(map[string]bool)
				for _, ev := range matchedHistEvs {
					k := ev.Ref + "\x00" + ev.Day
					if ev.Ref == "" || ev.Day == "" || pruned[k] {
						continue
					}
					pruned[k] = true
					if remainingHistCitations[withdrawCitationKey(id, ev.Ref, ev.Day)] {
						if _, ferr := updated.Claims.PruneEraDayCoords(entry.EraHistory, ev.Ref, ev.Day, keptEv); ferr != nil {
							return fmt.Errorf("prune history day claim coords for %s (%s %s): %w", id, ev.Ref, ev.Day, ferr)
						}
						continue
					}
					if _, ferr := updated.Claims.ForgetEraDay(entry.EraHistory, ev.Ref, ev.Day); ferr != nil {
						return fmt.Errorf("forget history day claims for %s (%s %s): %w", id, ev.Ref, ev.Day, ferr)
					}
				}
			}
			if claimsWereReadable && !updated.Claims.Rejected() {
				updated.Claims.SetSeen(updated.Evidence)
			}
		}
		actions = append(actions, withdrawAction{
			id:         id,
			pureDrop:   false,
			origSnap:   history.EntrySnapshot{ID: id, Existed: true, Entry: snap},
			updatedEnt: updated,
		})
		rep.TrimmedMixedIDs = append(rep.TrimmedMixedIDs, id)
		rep.TrimmedEvidence += removedHistCount
		return nil
	}

	// Scan hot entries sorted by ID.
	seenIDs := make(map[string]bool, len(st.S.Entries))
	ids := make([]string, 0, len(st.S.Entries))
	for id, e := range st.S.Entries {
		if e != nil {
			ids = append(ids, id)
			seenIDs[id] = true
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		fullEx, evs, exists, lerr := lookupEntryHotOrCold(st, id)
		if lerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("read entry %s: %w", id, lerr)
		}
		if !exists || fullEx == nil {
			continue
		}
		if perr := processEntry(fullEx, evs); perr != nil {
			st.Unlock()
			return nil, perr
		}
	}
	// P1-11: also scan cold-only entries when the cold tier is not loaded into hot map.
	if st.HasColdTier() && !st.ColdLoaded() {
		if serr := st.S.StreamColdEntryBatches(store.DefaultColdStreamBatchSize, true, func(batch []*entry.Entry) error {
			for _, cold := range batch {
				if cold == nil || seenIDs[cold.ID] {
					continue
				}
				seenIDs[cold.ID] = true
				evs := st.S.EntryEvidence(cold)
				if perr := processEntry(cold, evs); perr != nil {
					return perr
				}
			}
			return nil
		}); serr != nil {
			st.Unlock()
			return nil, fmt.Errorf("scan cold tier entries: %w", serr)
		}
	}

	sort.Strings(rep.MatchedIDs)
	sort.Strings(rep.PureHistoryIDs)
	sort.Strings(rep.MixedEraIDs)
	sort.Strings(rep.WithdrawnIDs)
	sort.Strings(rep.TrimmedMixedIDs)
	rep.MatchedEntries = len(rep.MatchedIDs)
	rep.WithdrawnEntries = len(rep.WithdrawnIDs)
	rep.TrimmedMixedEntries = len(rep.TrimmedMixedIDs)

	if !isWrite {
		st.Unlock()
		if opts.Withdraw {
			rep.Note = "dry run: withdrawal preview only; state.json was not modified"
		} else {
			rep.Note = "read-only audit: counts and entry IDs only; no entry text or quotes emitted"
		}
		return rep, nil
	}

	if len(actions) == 0 {
		st.Unlock()
		rep.Note = "apply mode: no matching era=history entries to withdraw"
		return rep, nil
	}

	now := time.Now().UTC()
	if resolvedJournalPath == "" {
		resolvedJournalPath = history.DefaultUndoJournalName("audit-withdraw", "era-history", now)
	}
	appliedIDs := make([]string, 0, len(actions))
	snaps := make([]history.EntrySnapshot, 0, len(actions))
	for _, a := range actions {
		appliedIDs = append(appliedIDs, a.id)
		snaps = append(snaps, a.origSnap)
	}

	// P0-23 & P1-03: Phase 1 — PURE IN-MEMORY periodic sidecar plan (ZERO disk writes!).
	dropCit := func(c curate.PeriodicCitation) bool {
		if droppedIDs[c.EntryID] {
			return true
		}
		if c.Era != entry.EraHistory {
			return false
		}
		k := withdrawCitationKey(c.EntryID, c.Ref, c.Day)
		return targetedCitations[k] && !remainingHistCitations[k]
	}
	sidecarSnaps, scErr := curate.PlanPeriodicSidecarsTargeted(dir, dropCit, droppedIDs)
	if scErr != nil {
		st.Unlock()
		return nil, fmt.Errorf("plan periodic sidecar scrub: %w", scErr)
	}
	var sealedSidecars []history.SidecarSnapshot
	var sidecarDigests []history.SidecarDigest
	for _, ss := range sidecarSnaps {
		sealedSidecars = append(sealedSidecars, history.SidecarSnapshot{
			File:    ss.File,
			Existed: ss.Existed,
			Content: ss.BeforeRaw,
		})
		dig := ""
		if ss.AfterExist {
			dig = history.ComputeBytesDigest(ss.AfterRaw)
		}
		sidecarDigests = append(sidecarDigests, history.SidecarDigest{
			File:    ss.File,
			Existed: ss.AfterExist,
			Digest:  dig,
		})
	}

	// P0-08 & P0-23: Persist the sealed pre-write undo journal (including
	// ExpectedPostDigests and ExpectedSidecarDigests) BEFORE mutating ANY state or sidecar file!
	expectedPostDigests := make([]history.EntryDigest, 0, len(actions))
	for _, a := range actions {
		if a.pureDrop {
			expectedPostDigests = append(expectedPostDigests, history.EntryDigest{ID: a.id, Existed: false})
			continue
		}
		// R4-P0-08: simulate Save()'s quotes-v3.jsonl externalization so
		// ExpectedPostDigests matches the actual post-save persisted digest.
		previewEv := st.PreviewExternalizedEvidence(a.updatedEnt.Evidence)
		_, expDig, derr := history.ComputeEntryDigestWithEvidence(a.updatedEnt, previewEv)
		if derr != nil {
			st.Unlock()
			return nil, fmt.Errorf("compute expected post digest for %s: %w", a.id, derr)
		}
		expectedPostDigests = append(expectedPostDigests, history.EntryDigest{ID: a.id, Existed: true, Digest: expDig})
	}
	opID := history.NewUndoOpID("withdraw", now)
	journal := &history.UndoJournal{
		OpID:                   opID,
		Op:                     history.UndoOpWithdraw,
		StoreID:                history.ComputeStoreID(st.S.Installed, dir),
		CustomName:             customJournal,
		CreatedAt:              now.Format(time.RFC3339Nano),
		AppliedIDs:             appliedIDs,
		ExpectedPostDigests:    expectedPostDigests,
		ExpectedSidecarDigests: sidecarDigests,
		SidecarDigests:         sidecarDigests,
	}
	payload := &history.UndoPayload{
		OpID:             opID,
		Snapshots:        snaps,
		SidecarSnapshots: sealedSidecars,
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

	// P1-11: acquire cold tier before mutating/deleting so cold-segment deletions actually persist.
	var relCold func()
	if st.HasColdTier() && !st.ColdLoaded() {
		var cerr error
		relCold, cerr = st.AcquireCold()
		if cerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("acquire cold tier for audit withdraw: %w", cerr)
		}
	}

	for _, a := range actions {
		if a.pureDrop {
			delete(st.S.Entries, a.id)
			continue
		}
		st.PutNewEntry(a.updatedEnt)
	}
	st.MarkColdDirty(appliedIDs...)
	// P1-08, P1-11, P1-24: save/retier FIRST before computing post-save digests and appending events.
	if serr := persistStateWithColdRetierLocked(st, relCold); serr != nil {
		st.Unlock()
		return nil, fmt.Errorf("save state after audit withdraw: %w", serr)
	}

	// P0-23: Phase 2 — apply planned periodic sidecars after journal & state are durable.
	if aerr := curate.ApplyPeriodicSidecarPlan(dir, sidecarSnaps); aerr != nil {
		st.Unlock()
		return nil, fmt.Errorf("apply periodic sidecar scrub: %w", aerr)
	}

	atStr := now.Format(time.RFC3339)
	postDigests := make([]history.EntryDigest, 0, len(actions))
	var evs []entry.Event
	for _, a := range actions {
		if a.pureDrop {
			postDigests = append(postDigests, history.EntryDigest{ID: a.id, Existed: false})
			evs = append(evs, entry.Event{
				V:      entry.EventVersionV2,
				At:     atStr,
				Run:    "history-audit-withdraw",
				Kind:   entry.EvObserve,
				Entry:  a.id,
				Detail: "history audit withdraw delete",
				Patch:  entry.MarshalPatch(&entry.EventPatch{DeleteEntry: true}),
			})
			continue
		}
		persisted, persistedEv, exists, lerr := lookupEntryHotOrCold(st, a.id)
		if lerr != nil || !exists || persisted == nil {
			st.Unlock()
			return nil, fmt.Errorf("read persisted entry %s after withdraw: %v", a.id, lerr)
		}
		cp := persisted.Clone()
		cp.Evidence = slices.Clone(persistedEv)
		dig, derr := history.ComputeEntryDigest(cp)
		if derr != nil {
			st.Unlock()
			return nil, fmt.Errorf("digest persisted entry %s: %w", a.id, derr)
		}
		postDigests = append(postDigests, history.EntryDigest{ID: a.id, Existed: true, Digest: dig})
		evs = append(evs, entry.Event{
			V:      entry.EventVersionV2,
			At:     atStr,
			Run:    "history-audit-withdraw",
			Kind:   entry.EvObserve,
			Entry:  a.id,
			Detail: "history audit withdraw",
			Patch:  entry.MarshalPatch(&entry.EventPatch{Entry: cp}),
		})
	}
	if len(evs) > 0 {
		if aerr := st.AppendEvents(evs...); aerr != nil {
			st.Unlock()
			return nil, fmt.Errorf("append audit withdraw events: %w", aerr)
		}
	}
	st.Unlock()

	if cerr := history.CommitUndoJournal(hs, journalPath, journal, time.Now().UTC(), postDigests, sidecarDigests); cerr != nil {
		return nil, fmt.Errorf("commit undo journal: %w", cerr)
	}

	rep.OpID = opID
	if !customJournal {
		rep.JournalID = filepath.Base(journalPath)
	}
	rep.Note = "withdrew matched era=history entries/evidence with sealed pre-write undo journal; run with the extension stopped"
	return rep, nil
}

// historyAuditCmd: enkeep-memory history-audit -state <dir> [-withdraw] [-apply] [-dry-run] [-undo] [-journal <name>] [-chat <chat_id>] [-before YYYY-MM-DD]
func historyAuditCmd(args []string) error {
	fs := flag.NewFlagSet("history-audit", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json")
	withdraw := fs.Bool("withdraw", false, "reversibly withdraw matched era=history entries/evidence (dry-run unless -apply)")
	apply := fs.Bool("apply", false, "write withdrawal changes to state.json with a pre-write undo journal (requires -withdraw)")
	dryRun := fs.Bool("dry-run", false, "preview without writing state.json")
	undo := fs.Bool("undo", false, "undo a previous history-audit -withdraw operation from its undo journal")
	journal := fs.String("journal", "", "optional journal filename inside history/undo/")
	before := fs.String("before", "", "optional exclusive day filter (YYYY-MM-DD) on era=history evidence")
	var chats stringListFlag
	fs.Var(&chats, "chat", "optional chat ID filter on era=history evidence (repeatable or comma-separated)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if err := rejectExplicitEmptyFlags(fs, "journal", "before"); err != nil {
		return err
	}
	if err := checkDryRunApplyConflict(fs, *dryRun, *apply); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	if *undo {
		if *withdraw || *apply || len(chats) > 0 || strings.TrimSpace(*before) != "" {
			return fmt.Errorf("conflicting flags: -undo cannot be combined with -withdraw, -apply, -chat, or -before")
		}
		rep, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, *journal, *dryRun)
		if err != nil {
			return err
		}
		return printHistoryJSON(rep)
	}
	if *apply && !*withdraw {
		return fmt.Errorf("-apply requires -withdraw")
	}
	rep, err := runHistoryAudit(dir, historyAuditOptions{
		Withdraw: *withdraw,
		Apply:    *apply,
		Journal:  *journal,
		Chats:    chats,
		Before:   *before,
	})
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}

// historyAuditUndoCmd: enkeep-memory history-audit-undo -state <dir> [-journal <name>] [-dry-run]
func historyAuditUndoCmd(args []string) error {
	fs := flag.NewFlagSet("history-audit-undo", flag.ContinueOnError)
	stateDir := fs.String("state", "", "extension data directory containing state.json and history/undo/")
	journal := fs.String("journal", "", "optional journal filename inside history/undo/ (default: latest pending)")
	dryRun := fs.Bool("dry-run", false, "preview undo without writing state.json or consuming the journal")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional argument(s): %v", fs.Args())
	}
	if err := rejectExplicitEmptyFlags(fs, "journal"); err != nil {
		return err
	}
	dir := strings.TrimSpace(*stateDir)
	if dir == "" {
		return fmt.Errorf("-state is required (the extension data directory)")
	}
	rep, err := runHistoryUndo("history-audit-undo", history.UndoOpWithdraw, dir, *journal, *dryRun)
	if err != nil {
		return err
	}
	return printHistoryJSON(rep)
}
