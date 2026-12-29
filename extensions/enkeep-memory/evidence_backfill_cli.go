package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type EvidenceBackfillCLIOptions struct {
	StateDir     string
	InputPath    string
	BackupRoot   string
	RestorePath  string
	DryRun, JSON bool
	Out          io.Writer
}

type EvidenceBackfillCLIReport struct {
	DryRun        bool                                `json:"dry_run"`
	InputSHA256   string                              `json:"input_sha256,omitempty"`
	InputRows     int                                 `json:"input_rows,omitempty"`
	Matched       int                                 `json:"matched_evidence,omitempty"`
	Owner         int                                 `json:"owner_evidence,omitempty"`
	Unverified    int                                 `json:"unverified_evidence,omitempty"`
	NonOwner      int                                 `json:"non_owner_evidence,omitempty"`
	S1Evidence    int                                 `json:"s1_evidence,omitempty"`
	S1Covered     int                                 `json:"s1_covered,omitempty"`
	Changed       int                                 `json:"changed,omitempty"`
	AlreadyTarget bool                                `json:"already_target,omitempty"`
	BackupRoot    string                              `json:"backup_root,omitempty"`
	ManifestPath  string                              `json:"pre_write_manifest,omitempty"`
	Updated       int                                 `json:"updated,omitempty"`
	StoreCache    *store.ProvenanceCacheReport        `json:"store_cache,omitempty"`
	LedgerCache   *ledger.ProvenanceCacheReport       `json:"ledger_cache,omitempty"`
	Timing        *EvidenceBackfillTiming             `json:"timing_ms,omitempty"`
	Preservation  *EvidenceBackfillPreservationReport `json:"preservation,omitempty"`
}

type EvidenceBackfillTiming struct {
	StageCopyMS             int64 `json:"stage_copy_ms,omitempty"`
	PlanMS                  int64 `json:"plan_ms,omitempty"`
	ApplySaveMS             int64 `json:"apply_save_ms,omitempty"`
	ReopenVerifyMS          int64 `json:"reopen_verify_ms,omitempty"`
	PreserveCheckMS         int64 `json:"preserve_check_ms,omitempty"`
	PreserveBeforeCaptureMS int64 `json:"preserve_before_capture_ms,omitempty"`
	PreserveAfterCaptureMS  int64 `json:"preserve_after_capture_ms,omitempty"`
	ManifestMS              int64 `json:"manifest_ms,omitempty"`
	SwapMS                  int64 `json:"swap_ms,omitempty"`
	TotalMS                 int64 `json:"total_ms,omitempty"`
}

func evidenceBackfillCmd(args []string) error {
	fs := flag.NewFlagSet("evidence-backfill", flag.ContinueOnError)
	stateDir := fs.String("state", "", "state directory holding state.json")
	inputPath := fs.String("input", "", "JSONL rows keyed by entry_id, qr, ref, day and n")
	backupRoot := fs.String("backup-root", "", "backup directory (default: extensions/backups/enkeep-memory-evidence-<timestamp>)")
	restorePath := fs.String("restore", "", "restore the exact state/ subdirectory from this backup root")
	apply := fs.Bool("apply", false, "write state (default is dry-run); with -restore, replace the live directory")
	asJSON := fs.Bool("json", false, "emit content-free JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *stateDir == "" {
		return errors.New("-state is required")
	}
	_, err := RunEvidenceBackfillCLI(EvidenceBackfillCLIOptions{
		StateDir: *stateDir, InputPath: *inputPath, BackupRoot: *backupRoot,
		RestorePath: *restorePath,
		DryRun:      !*apply, JSON: *asJSON, Out: os.Stdout,
	})
	return err
}

func RunEvidenceBackfillCLI(opts EvidenceBackfillCLIOptions) (EvidenceBackfillCLIReport, error) {
	var rep EvidenceBackfillCLIReport
	rep.DryRun = opts.DryRun
	if opts.StateDir == "" {
		return rep, errors.New("state directory is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.RestorePath != "" {
		if err := restoreEvidenceBackup(opts.StateDir, opts.RestorePath, opts.DryRun); err != nil {
			return rep, err
		}
		if opts.JSON {
			return rep, json.NewEncoder(opts.Out).Encode(rep)
		}
		fmt.Fprintf(opts.Out, "evidence-backfill restore (%s): %s\n", modeName(opts.DryRun), opts.RestorePath)
		return rep, nil
	}
	if opts.InputPath == "" {
		return rep, errors.New("-input is required unless -restore is used")
	}
	raw, err := os.ReadFile(opts.InputPath)
	if err != nil {
		return rep, fmt.Errorf("read input: %w", err)
	}
	rows, inputSHA, err := store.ParseEvidenceBackfillInput(raw)
	if err != nil {
		return rep, err
	}
	rep.InputSHA256, rep.InputRows = inputSHA, len(rows)

	if !opts.DryRun {
		return runEvidenceBackfillStaged(opts, raw, rows, rep)
	}

	st, err := store.LoadHotReadOnlyForEvidenceBackfill(filepath.Join(opts.StateDir, "state.json"))
	if err != nil {
		return rep, fmt.Errorf("open read-only state: %w", err)
	}

	plan, err := store.PlanEvidenceBackfill(st, rows)
	if err != nil {
		return rep, err
	}
	rep.Matched, rep.Owner, rep.Unverified, rep.NonOwner = plan.MatchedEvidence, plan.OwnerEvidence, plan.Unverified, plan.NonOwner
	rep.S1Evidence, rep.S1Covered = plan.S1Evidence, plan.S1Covered
	rep.AlreadyTarget = plan.AllTarget && !plan.AllExpected
	rep.Changed = len(plan.Changes)
	if opts.JSON {
		return rep, json.NewEncoder(opts.Out).Encode(rep)
	}
	writeEvidenceBackfillSummary(opts.Out, rep)
	return rep, nil
}

func runEvidenceBackfillStaged(opts EvidenceBackfillCLIOptions, raw []byte, rows []store.EvidenceBackfillRow, rep EvidenceBackfillCLIReport) (retRep EvidenceBackfillCLIReport, retErr error) {
	started := time.Now()
	timing := &EvidenceBackfillTiming{}
	rep.Timing = timing
	defer func() { timing.TotalMS = time.Since(started).Milliseconds() }()
	lockFile, err := acquireServeExclusiveLock(opts.StateDir)
	if err != nil {
		return rep, err
	}
	defer releaseServeLock(lockFile)

	backupRoot := opts.BackupRoot
	if backupRoot == "" {
		backupRoot = defaultEvidenceBackupRoot(opts.StateDir)
	}
	if err := ensureOutsideState(opts.StateDir, backupRoot); err != nil {
		return rep, err
	}
	backupState := filepath.Join(backupRoot, "state")
	_, backupStatErr := os.Stat(backupRoot)
	backupRootExisted := backupStatErr == nil
	if err := os.MkdirAll(backupRoot, 0o700); err != nil {
		return rep, fmt.Errorf("create backup root: %w", err)
	}

	staging := uniquePath(filepath.Join(backupRoot, "stage-"+time.Now().UTC().Format("20060102T150405Z")))
	keepStaging := false
	defer func() {
		if !keepStaging {
			_ = os.RemoveAll(staging)
		}
	}()
	copyStarted := time.Now()
	if err := copyDirectory(opts.StateDir, staging); err != nil {
		return rep, fmt.Errorf("stage whole-directory copy: %w", err)
	}
	timing.StageCopyMS = time.Since(copyStarted).Milliseconds()

	stStore, err := store.OpenWithOptions(staging, store.OpenOptions{LazyLedgers: true})
	if err != nil {
		return rep, fmt.Errorf("open staged state: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = stStore.Close()
		}
	}()
	stStore.SetColdKeep(tierColdKeep(staging))
	if pending, _ := stStore.LiveDelta().PendingUpTo(); len(pending) > 0 {
		return rep, fmt.Errorf("live delta has %d pending event(s); drain before backfill", len(pending))
	}
	releaseCold, err := stStore.AcquireCold()
	if err != nil {
		return rep, fmt.Errorf("acquire cold tier: %w", err)
	}
	coldReleased := false
	defer func() {
		if !coldReleased {
			releaseCold()
			if cerr := stStore.ColdErr(); cerr != nil && retErr == nil {
				retErr = fmt.Errorf("release cold tier: %w", cerr)
			}
		}
	}()
	st := stStore.S

	var ls *ledger.State
	if _, statErr := os.Stat(filepath.Join(staging, ledger.File)); statErr == nil {
		if ls, err = ledger.LoadState(staging); err != nil {
			return rep, fmt.Errorf("load ledger: %w", err)
		}
	}
	planStarted := time.Now()
	plan, err := store.PlanEvidenceBackfill(st, rows)
	if err != nil {
		return rep, err
	}
	timing.PlanMS = time.Since(planStarted).Milliseconds()
	rep.Matched, rep.Owner, rep.Unverified, rep.NonOwner = plan.MatchedEvidence, plan.OwnerEvidence, plan.Unverified, plan.NonOwner
	rep.S1Evidence, rep.S1Covered = plan.S1Evidence, plan.S1Covered
	rep.AlreadyTarget = plan.AllTarget && !plan.AllExpected
	rep.Changed = len(plan.Changes)
	if len(plan.Changes) == 0 {
		releaseCold()
		coldReleased = true
		if cerr := stStore.ColdErr(); cerr != nil {
			return rep, fmt.Errorf("release cold tier: %w", cerr)
		}
		closed = true
		if err := stStore.Close(); err != nil {
			return rep, fmt.Errorf("close staged state: %w", err)
		}
		if err := os.RemoveAll(staging); err != nil {
			return rep, fmt.Errorf("remove completed staging copy: %w", err)
		}
		keepStaging = true
		if !backupRootExisted {
			if err := os.Remove(backupRoot); err != nil && !errors.Is(err, os.ErrNotExist) {
				return rep, fmt.Errorf("remove empty backup root: %w", err)
			}
		}
		timing.TotalMS = time.Since(started).Milliseconds()
		if opts.JSON {
			return rep, json.NewEncoder(opts.Out).Encode(rep)
		}
		writeEvidenceBackfillSummary(opts.Out, rep)
		return rep, nil
	}

	if _, err := os.Stat(backupState); err == nil {
		return rep, fmt.Errorf("backup state already exists: %s", backupState)
	} else if !errors.Is(err, os.ErrNotExist) {
		return rep, err
	}
	if err := probeStateDirectoryRename(opts.StateDir, backupRoot); err != nil {
		return rep, err
	}

	applyStarted := time.Now()
	beforeCaptureStarted := time.Now()
	beforePreservation := captureStorePreservation(st)
	timing.PreserveBeforeCaptureMS = time.Since(beforeCaptureStarted).Milliseconds()
	updated, err := store.ApplyEvidenceBackfill(stStore, plan)
	if err != nil {
		return rep, err
	}
	rep.Updated = updated
	sc, _, _ := store.RecomputeProvenanceCacheForEntries(st, plan.AffectedEntries)
	rep.StoreCache = &sc
	var lr ledger.ProvenanceCacheReport
	if ls != nil {
		lr, _ = ledger.RecomputeProvenanceCacheForSessions(ls, st, nil, plan.AffectedEntries)
		rep.LedgerCache = &lr
	}
	if err := stStore.Save(); err != nil {
		return rep, fmt.Errorf("save staged state: %w", err)
	}
	if ls != nil {
		if err := saveLedgerForEvidenceBackfill(staging, ls); err != nil {
			return rep, fmt.Errorf("save staged ledger: %w", err)
		}
	}
	timing.ApplySaveMS = time.Since(applyStarted).Milliseconds()
	releaseCold()
	coldReleased = true
	if cerr := stStore.ColdErr(); cerr != nil {
		return rep, fmt.Errorf("release cold tier: %w", cerr)
	}
	if err := stStore.Close(); err != nil {
		return rep, fmt.Errorf("close staged state: %w", err)
	}
	closed = true

	if err := beforeEvidenceBackfillPreservationCheck(staging); err != nil {
		return rep, err
	}
	reopenStarted := time.Now()
	reopenedS, err := store.LoadForEvidenceBackfill(filepath.Join(staging, "state.json"))
	if err != nil {
		return rep, fmt.Errorf("read staged state for verification: %w", err)
	}
	afterCaptureStarted := time.Now()
	afterPreservation := captureStorePreservation(reopenedS)
	timing.PreserveAfterCaptureMS = time.Since(afterCaptureStarted).Milliseconds()
	if ls != nil {
		if _, err := ledger.LoadState(staging); err != nil {
			return rep, fmt.Errorf("reopen staged ledger: %w", err)
		}
	}
	timing.ReopenVerifyMS = time.Since(reopenStarted).Milliseconds()

	preserveStarted := time.Now()
	preservation, err := validateEvidenceBackfillPreservation(opts.StateDir, staging, beforePreservation, afterPreservation)
	rep.Preservation = &preservation
	if err != nil {
		return rep, err
	}
	timing.PreserveCheckMS = time.Since(preserveStarted).Milliseconds()

	manifestStarted := time.Now()
	if err := os.WriteFile(filepath.Join(backupRoot, "input.jsonl"), raw, 0o600); err != nil {
		return rep, fmt.Errorf("preserve input: %w", err)
	}
	manifestPath := filepath.Join(backupRoot, "pre-write.jsonl")
	if err := writeChangesManifest(manifestPath, plan.Changes); err != nil {
		return rep, err
	}
	if err := writeTreeSHA256(opts.StateDir, filepath.Join(backupRoot, "files.sha256")); err != nil {
		return rep, fmt.Errorf("hash original state: %w", err)
	}
	if err := writeTreeSHA256(staging, filepath.Join(backupRoot, "applied-files.sha256")); err != nil {
		return rep, fmt.Errorf("hash applied state: %w", err)
	}
	timing.ManifestMS = time.Since(manifestStarted).Milliseconds()
	rep.BackupRoot, rep.ManifestPath = backupRoot, manifestPath

	stagingLock, err := acquireServeExclusiveLock(staging)
	if err != nil {
		return rep, err
	}
	defer releaseServeLock(stagingLock)
	swapStarted := time.Now()
	if err := swapStateDirectories(opts.StateDir, staging, backupState); err != nil {
		return rep, err
	}
	timing.SwapMS = time.Since(swapStarted).Milliseconds()
	keepStaging = true
	timing.TotalMS = time.Since(started).Milliseconds()
	if opts.JSON {
		return rep, json.NewEncoder(opts.Out).Encode(rep)
	}
	writeEvidenceBackfillSummary(opts.Out, rep)
	return rep, nil
}

func modeName(dry bool) string {
	if dry {
		return "dry-run"
	}
	return "apply"
}

func writeEvidenceBackfillSummary(w io.Writer, rep EvidenceBackfillCLIReport) {
	fmt.Fprintf(w, "evidence-backfill (%s): input=%d matched=%d owner=%d unverified=%d non_owner=%d s1=%d/%d changed=%d updated=%d already_target=%t\n",
		modeName(rep.DryRun), rep.InputRows, rep.Matched, rep.Owner, rep.Unverified, rep.NonOwner,
		rep.S1Covered, rep.S1Evidence, rep.Changed, rep.Updated, rep.AlreadyTarget)
	if rep.BackupRoot != "" {
		fmt.Fprintf(w, "  backup=%s\n  pre_write_manifest=%s\n", rep.BackupRoot, rep.ManifestPath)
	}
	if sc := rep.StoreCache; sc != nil {
		fmt.Fprintf(w, "  store_cache: entries_updated=%d weeks_removed=%d scenes_removed=%d summaries_rebuilt=%d\n",
			sc.EntriesUpdated, sc.WeeksRemoved, sc.ScenesRemoved, sc.SummariesRebuilt)
	}
	if lr := rep.LedgerCache; lr != nil {
		fmt.Fprintf(w, "  ledger_cache: rules_updated=%d weeks_removed=%d scenes_removed=%d promotion_bases_updated=%d\n",
			lr.RulesUpdated, lr.HydratedWeeksRemoved, lr.HydratedScenesRemoved, lr.PromotionBasesUpdated)
	}
}

func writeChangesManifest(path string, changes []store.EvidenceChange) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create pre-write manifest: %w", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, ch := range changes {
		if err := enc.Encode(ch); err != nil {
			return fmt.Errorf("write pre-write manifest: %w", err)
		}
	}
	return f.Close()
}

func defaultEvidenceBackupRoot(stateDir string) string {
	abs, err := filepath.Abs(stateDir)
	if err != nil {
		abs = filepath.Clean(stateDir)
	}
	dataDir := filepath.Dir(abs)
	extensionsDir := filepath.Dir(dataDir)
	backupsDir := filepath.Join(dataDir, filepath.Base(abs)+".backups")
	if filepath.Base(dataDir) == "data" && filepath.Base(extensionsDir) == "extensions" {
		backupsDir = filepath.Join(extensionsDir, "backups")
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	return uniquePath(filepath.Join(backupsDir, "enkeep-memory-evidence-"+stamp))
}

func uniquePath(path string) string {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return path
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", path, i)
		if _, err := os.Stat(cand); os.IsNotExist(err) {
			return cand
		}
	}
}

func ensureOutsideState(stateDir, path string) error {
	absState, err := filepath.Abs(stateDir)
	if err != nil {
		return err
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	rel, err := filepath.Rel(absState, absPath)
	if err != nil {
		return err
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return fmt.Errorf("backup path must be outside the state directory: %s", path)
	}
	return nil
}

func copyDirectory(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("unsupported non-regular file in state: %s", rel)
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, info.Mode().Perm())
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, in)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

type evidenceBackfillColdManifest struct {
	Generation uint64 `json:"generation"`
	Segments   []struct {
		Kind string `json:"kind"`
		File string `json:"file"`
	} `json:"segments"`
	Counts struct {
		DigestBodies int `json:"digest_bodies"`
		PersonKeys   int `json:"person_keys"`
	} `json:"counts"`
}

type preservationRecord struct {
	count     int
	deleted   bool
	tokens    map[string]int
	canonical any
}

type preservationSegment struct {
	name             string
	before           map[string]preservationRecord
	after            map[string]preservationRecord
	equalRowCount    bool
	exactContent     bool
	allowCountGrowth bool
}

type EvidenceBackfillPreservationReport struct {
	EntriesBefore      int `json:"entries_before"`
	EntriesAfter       int `json:"entries_after"`
	EvidenceRowsBefore int `json:"evidence_rows_before"`
	EvidenceRowsAfter  int `json:"evidence_rows_after"`
}

func checkPreservationSegment(seg preservationSegment) error {
	for key, want := range seg.before {
		got, ok := seg.after[key]
		if !ok {
			return fmt.Errorf("%s key %q disappeared; refusing swap", seg.name, key)
		}
		if seg.equalRowCount && want.count != got.count {
			return fmt.Errorf("%s row count for %q changed %d -> %d; refusing swap", seg.name, key, want.count, got.count)
		}
		if want.deleted != got.deleted {
			return fmt.Errorf("%s deletion state for %q changed; refusing swap", seg.name, key)
		}
		if seg.allowCountGrowth && got.count < want.count {
			return fmt.Errorf("%s count decreased %d -> %d; refusing swap", seg.name, want.count, got.count)
		}
		for token, n := range want.tokens {
			if got.tokens[token] != n {
				return fmt.Errorf("%s evidence rows for entry %q differ from the pre-apply snapshot; refusing swap", seg.name, key)
			}
		}
		if seg.exactContent && !reflect.DeepEqual(want.canonical, got.canonical) {
			return fmt.Errorf("%s content for %q changed outside evidence attribution; refusing swap", seg.name, key)
		}
	}
	return nil
}

func readEvidenceBackfillJSON(path string, out any) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}
	return nil
}

func readEvidenceBackfillColdManifest(dir string) (*evidenceBackfillColdManifest, error) {
	man := &evidenceBackfillColdManifest{}
	if err := readEvidenceBackfillJSON(filepath.Join(dir, "cold", "manifest.json"), man); err != nil {
		return nil, err
	}
	return man, nil
}

func evidenceBackfillSegmentPath(dir string, man *evidenceBackfillColdManifest, kind string) string {
	for _, seg := range man.Segments {
		if seg.Kind == kind {
			return filepath.Join(dir, "cold", seg.File)
		}
	}
	return ""
}

func preservationEvidenceRowIdentity(ev entry.Evidence, quote string) string {
	day := strings.TrimSpace(ev.Day)
	if len(day) >= 10 {
		day = day[:10]
	}
	return strings.Join([]string{
		strings.TrimSpace(ev.Source), strings.TrimSpace(ev.Ref), day,
		strconv.Itoa(ev.N), quote,
	}, "\x1f")
}

// captureStorePreservation uses the store's own hot/cold and evidence-sidecar
// readers. Callers must have acquired the full cold tier first.
func captureStorePreservation(st *store.State) map[string]preservationRecord {
	out := make(map[string]preservationRecord, len(st.Entries))
	for id, e := range st.Entries {
		evs := st.EntryEvidence(e)
		rec := preservationRecord{count: len(evs), deleted: e.Deleted, tokens: map[string]int{}}
		for _, ev := range evs {
			rec.tokens[preservationEvidenceRowIdentity(ev, st.QuoteOf(ev))]++
		}
		out[id] = rec
	}
	return out
}

func summarizePreservationRecords(records map[string]preservationRecord) (entries, rows int) {
	entries = len(records)
	for _, rec := range records {
		rows += rec.count
	}
	return entries, rows
}

func validateEvidenceBackfillPreservation(beforeDir, afterDir string, beforeRecords, afterRecords map[string]preservationRecord) (EvidenceBackfillPreservationReport, error) {
	report := EvidenceBackfillPreservationReport{}
	report.EntriesBefore, report.EvidenceRowsBefore = summarizePreservationRecords(beforeRecords)
	report.EntriesAfter, report.EvidenceRowsAfter = summarizePreservationRecords(afterRecords)
	beforeCold, err := readEvidenceBackfillColdManifest(beforeDir)
	if err != nil {
		return report, err
	}
	afterCold, err := readEvidenceBackfillColdManifest(afterDir)
	if err != nil {
		return report, err
	}
	beforeQuotes, err := readKeyedJSONRecords(filepath.Join(beforeDir, "quotes-v3.jsonl"), "k")
	if err != nil {
		return report, err
	}
	afterQuotes, err := readKeyedJSONRecords(filepath.Join(afterDir, "quotes-v3.jsonl"), "k")
	if err != nil {
		return report, err
	}

	// template_refs is the sole allowed-decrease segment: its keys are derived
	// from self-line evidence and change when agent attribution is corrected.
	segments := []preservationSegment{
		{name: "entry/evidence", before: beforeRecords, after: afterRecords, equalRowCount: true},
		{name: "quote", before: beforeQuotes, after: afterQuotes, exactContent: true},
		{name: "person_index", before: countPreservationRecord(beforeCold.Counts.PersonKeys), after: countPreservationRecord(afterCold.Counts.PersonKeys), allowCountGrowth: true},
	}
	if beforeCold.Counts.DigestBodies > 0 {
		beforePath := evidenceBackfillSegmentPath(beforeDir, beforeCold, "digest_bodies")
		afterPath := evidenceBackfillSegmentPath(afterDir, afterCold, "digest_bodies")
		if beforePath == "" || afterPath == "" {
			return report, errors.New("cold digest-body segment missing from manifest; refusing swap")
		}
		beforeDigest, err := readKeyedJSONRecords(beforePath, "k")
		if err != nil {
			return report, err
		}
		afterDigest, err := readKeyedJSONRecords(afterPath, "k")
		if err != nil {
			return report, err
		}
		segments = append(segments, preservationSegment{name: "digest_body", before: beforeDigest, after: afterDigest, exactContent: true})
	}
	for _, seg := range segments {
		if err := checkPreservationSegment(seg); err != nil {
			return report, err
		}
	}
	return report, nil
}

func countPreservationRecord(n int) map[string]preservationRecord {
	return map[string]preservationRecord{"__total__": {count: n}}
}

func readKeyedJSONRecords(path, keyField string) (map[string]preservationRecord, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]preservationRecord{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]preservationRecord{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, fmt.Errorf("parse %s: %w", filepath.Base(path), err)
		}
		key, _ := rec[keyField].(string)
		if key == "" {
			return nil, fmt.Errorf("%s record without %s", filepath.Base(path), keyField)
		}
		out[key] = preservationRecord{count: 1, canonical: rec}
	}
	return out, sc.Err()
}

func writeTreeSHA256(root, manifest string) error {
	var lines []string
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if filepath.ToSlash(rel) == serveLockFile {
			return nil
		}
		sum, err := evidenceFileSHA256(path)
		if err != nil {
			return err
		}
		lines = append(lines, sum+"  "+filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return err
	}
	sort.Strings(lines)
	return os.WriteFile(manifest, []byte(strings.Join(lines, "\n")+"\n"), 0o600)
}

func verifyTreeSHA256(root, manifest string) error {
	raw, err := os.ReadFile(manifest)
	if err != nil {
		return err
	}
	expected := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		sum, rel, ok := strings.Cut(line, "  ")
		if !ok || sum == "" || rel == "" {
			return errors.New("invalid hash manifest")
		}
		rel = filepath.FromSlash(rel)
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe path in hash manifest: %s", rel)
		}
		if _, duplicate := expected[rel]; duplicate {
			return fmt.Errorf("duplicate path in hash manifest: %s", rel)
		}
		expected[rel] = sum
	}
	seen := map[string]bool{}
	err = filepath.Walk(root, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == serveLockFile {
			return nil
		}
		want, listed := expected[rel]
		if !listed {
			return fmt.Errorf("unlisted file in state: %s", rel)
		}
		seen[rel] = true
		got, err := evidenceFileSHA256(path)
		if err != nil {
			return err
		}
		if got != want {
			return fmt.Errorf("checksum mismatch: %s", rel)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for rel := range expected {
		if !seen[rel] {
			return fmt.Errorf("missing file from state: %s", rel)
		}
	}
	return nil
}

func evidenceFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

var copyDirectoryForEvidenceRestore = copyDirectory
var saveLedgerForEvidenceBackfill = ledger.SaveState
var renameStateDirectories = os.Rename
var beforeEvidenceBackfillPreservationCheck = func(string) error { return nil }

func probeStateDirectoryRename(stateDir, backupRoot string) error {
	probe, err := os.MkdirTemp(filepath.Dir(stateDir), ".backfill-rename-probe-")
	if err != nil {
		return fmt.Errorf("state parent is not writable for directory swap: %w", err)
	}
	target := filepath.Join(backupRoot, ".rename-probe")
	if err := os.Rename(probe, target); err != nil {
		_ = os.RemoveAll(probe)
		return fmt.Errorf("state directory and backup root do not support same-filesystem rename: %w", err)
	}
	if err := os.Remove(target); err != nil {
		return fmt.Errorf("remove rename probe: %w", err)
	}
	return nil
}

func swapStateDirectories(stateDir, incoming, preserved string) error {
	if err := renameStateDirectories(stateDir, preserved); err != nil {
		return fmt.Errorf("move current state aside: %w", err)
	}
	if err := renameStateDirectories(incoming, stateDir); err != nil {
		if rollbackErr := renameStateDirectories(preserved, stateDir); rollbackErr != nil {
			return fmt.Errorf("directory swap: %w (rollback also failed: %v; preserved at %s)", err, rollbackErr, preserved)
		}
		return fmt.Errorf("directory swap failed; original state restored: %w", err)
	}
	return nil
}

func restoreEvidenceBackup(stateDir, backupRoot string, dryRun bool) error {
	if err := ensureOutsideState(stateDir, backupRoot); err != nil {
		return err
	}
	backupState := filepath.Join(backupRoot, "state")
	if _, err := os.Stat(filepath.Join(backupState, "state.json")); err != nil {
		return fmt.Errorf("invalid backup state: %w", err)
	}
	backupManifest := filepath.Join(backupRoot, "files.sha256")
	if err := verifyTreeSHA256(backupState, backupManifest); err != nil {
		return fmt.Errorf("verify backup: %w", err)
	}
	if dryRun {
		return nil
	}
	appliedManifest := filepath.Join(backupRoot, "applied-files.sha256")
	if _, err := os.Stat(appliedManifest); err != nil {
		return fmt.Errorf("applied-files manifest is required before restore: %w", err)
	}
	lock, err := acquireServeExclusiveLock(stateDir)
	if err != nil {
		return err
	}
	defer releaseServeLock(lock)
	if err := verifyTreeSHA256(stateDir, appliedManifest); err != nil {
		return fmt.Errorf("refusing restore: live state differs from applied content: %w", err)
	}
	if err := probeStateDirectoryRename(stateDir, backupRoot); err != nil {
		return err
	}

	staging := uniquePath(filepath.Join(backupRoot, "restore-stage-"+time.Now().UTC().Format("20060102T150405Z")))
	if err := copyDirectoryForEvidenceRestore(backupState, staging); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("stage backup copy: %w", err)
	}
	if err := verifyTreeSHA256(staging, backupManifest); err != nil {
		_ = os.RemoveAll(staging)
		return fmt.Errorf("verify staged backup: %w", err)
	}
	stagingLock, err := acquireServeExclusiveLock(staging)
	if err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	defer releaseServeLock(stagingLock)
	preserved := uniquePath(filepath.Join(backupRoot, "before-restore-"+time.Now().UTC().Format("20060102T150405Z")))
	if err := swapStateDirectories(stateDir, staging, preserved); err != nil {
		_ = os.RemoveAll(staging)
		return err
	}
	return nil
}
