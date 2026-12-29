package checkpointrewind

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// IgnoreFileName is the optional per-repository gitignore-syntax file excluding paths from turn checkpoints (#49284).
	IgnoreFileName = ".personaignore"
	// MaxSnapshotBytesConfigKey is the per-repository (or global) Git config key overriding maxSnapshotBytes.
	MaxSnapshotBytesConfigKey = "persona.checkpointMaxSnapshotBytes"
	// MaxSnapshotBytesEnvVar is the node-wide environment variable overriding maxSnapshotBytes.
	MaxSnapshotBytesEnvVar = "PERSONA_CHECKPOINT_MAX_SNAPSHOT_BYTES"
	// MaxConfigurableSnapshotBytes bounds user-configured maxSnapshotBytes to prevent OOM or runaway scans.
	MaxConfigurableSnapshotBytes int64 = 2 << 30
	// maxIgnoreFileBytes caps the size of .personaignore read from a repository.
	maxIgnoreFileBytes int64 = 1 << 20
	// defaultSkipTrackerCap bounds retained per-session skip diagnostics in memory.
	defaultSkipTrackerCap = 512
)

// CapturePlan holds the verified file sets for staging a turn checkpoint into a private index.
// All fields stay unexported so checkpointrewind adds no exported-field record type.
type CapturePlan struct {
	ignoreFile     string
	excludedCached []string
	excludedStaged []string
	excluded       map[string]bool
	includedOthers []string
}

// ParseByteSize parses a positive byte count such as "536870912", "512M", "512MiB", "1G", or "500MB".
func ParseByteSize(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("empty byte size")
	}
	split := 0
	for split < len(s) && s[split] >= '0' && s[split] <= '9' {
		split++
	}
	if split == 0 {
		return 0, fmt.Errorf("invalid byte size %q", raw)
	}
	n, err := strconv.ParseInt(s[:split], 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("byte size %q must be a positive integer", raw)
	}
	unit := strings.ToLower(strings.TrimSpace(s[split:]))
	var mult int64
	switch unit {
	case "", "b":
		mult = 1
	case "k", "kib":
		mult = 1 << 10
	case "kb":
		mult = 1000
	case "m", "mib":
		mult = 1 << 20
	case "mb":
		mult = 1000 * 1000
	case "g", "gib":
		mult = 1 << 30
	case "gb":
		mult = 1000 * 1000 * 1000
	default:
		return 0, fmt.Errorf("unsupported byte size unit in %q", raw)
	}
	if n > math.MaxInt64/mult {
		return 0, fmt.Errorf("byte size %q overflows int64", raw)
	}
	return n * mult, nil
}

// ResolveMaxSnapshotBytes determines the snapshot byte limit for root.
// Precedence: explicit (>0) > git config persona.checkpointMaxSnapshotBytes > PERSONA_CHECKPOINT_MAX_SNAPSHOT_BYTES > fallback.
// User-configured values are validated as positive and capped at MaxConfigurableSnapshotBytes (2 GiB).
func ResolveMaxSnapshotBytes(ctx context.Context, git gitFunc, root string, explicit, fallback int64) (int64, string) {
	if explicit > 0 {
		return explicit, ""
	}
	var warnings []string
	if root != "" && git != nil {
		if out, err := git(ctx, root, nil, "config", "--get", MaxSnapshotBytesConfigKey); err == nil {
			if raw := strings.TrimSpace(out); raw != "" {
				if val, warn, ok := parseBoundedSnapshotLimit(MaxSnapshotBytesConfigKey, raw); ok {
					return val, warn
				} else if warn != "" {
					warnings = append(warnings, warn)
				}
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv(MaxSnapshotBytesEnvVar)); raw != "" {
		if val, warn, ok := parseBoundedSnapshotLimit(MaxSnapshotBytesEnvVar, raw); ok {
			if len(warnings) > 0 && warn != "" {
				return val, strings.Join(append(warnings, warn), "; ")
			}
			if warn != "" {
				return val, warn
			}
			return val, strings.Join(warnings, "; ")
		} else if warn != "" {
			warnings = append(warnings, warn)
		}
	}
	return fallback, strings.Join(warnings, "; ")
}

func parseBoundedSnapshotLimit(source, raw string) (int64, string, bool) {
	val, err := ParseByteSize(raw)
	if err != nil {
		return 0, fmt.Sprintf("ignoring invalid %s=%q (%v)", source, raw, err), false
	}
	if val > MaxConfigurableSnapshotBytes {
		return MaxConfigurableSnapshotBytes, fmt.Sprintf("clamping %s=%q to maximum %d bytes", source, raw, MaxConfigurableSnapshotBytes), true
	}
	return val, "", true
}

// MeasurePathBytes sums os.Lstat sizes for paths under root, stopping early once limit > 0 and total > limit.
// truncated is true when scanning stopped before inspecting all non-empty paths.
func MeasurePathBytes(ctx context.Context, root string, paths []string, limit int64) (total int64, scanned, totalFiles int, truncated bool, err error) {
	for _, p := range paths {
		if p != "" {
			totalFiles++
		}
	}
	for i, p := range paths {
		if i%64 == 0 {
			if err := ctx.Err(); err != nil {
				return total, scanned, totalFiles, false, err
			}
		}
		if p == "" {
			continue
		}
		scanned++
		st, statErr := os.Lstat(filepath.Join(root, filepath.FromSlash(p)))
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return total, scanned, totalFiles, false, statErr
		}
		if st.IsDir() {
			continue
		}
		total += st.Size()
		if limit > 0 && total > limit {
			return total, scanned, totalFiles, scanned < totalFiles, nil
		}
	}
	return total, scanned, totalFiles, false, nil
}

// FormatSizeLimitReason builds a non-misleading diagnostic when a checkpoint exceeds a byte limit (#49284).
// When truncated is true it explicitly marks the byte count as a lower bound stopped early.
func FormatSizeLimitReason(kind string, total, limit int64, scanned, totalFiles int, truncated bool) string {
	prefix := "snapshot is too large"
	hint := fmt.Sprintf("; exclude large paths in %s or raise %s", IgnoreFileName, MaxSnapshotBytesConfigKey)
	if kind == "changed" {
		prefix = "changed content is too large"
		hint = ""
	}
	if truncated {
		return fmt.Sprintf("%s (>= %d > %d bytes, stopped scanning early after %d/%d files%s)", prefix, total, limit, scanned, totalFiles, hint)
	}
	return fmt.Sprintf("%s (%d > %d bytes%s)", prefix, total, limit, hint)
}

// RepoIgnoreFile returns <root>/.personaignore when it is a regular non-symlink file within maxIgnoreFileBytes
// containing at least one active pattern (not blank or comment-only). Otherwise it returns "".
func RepoIgnoreFile(root string) string {
	if root == "" {
		return ""
	}
	path := filepath.Join(root, IgnoreFileName)
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > maxIgnoreFileBytes {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil || !hasIgnoreRules(data) {
		return ""
	}
	return path
}

func hasIgnoreRules(data []byte) bool {
	for _, line := range strings.Split(string(data), "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") {
			return true
		}
	}
	return false
}

// PlanCapture evaluates repository checkpoint limits (tracked count, snapshot bytes, changed bytes) while
// applying .personaignore exclusions when present. A non-empty skipReason means capture should be skipped.
func PlanCapture(
	ctx context.Context,
	git gitFunc,
	gitIn gitInFunc,
	root, gitDir, head string,
	maxTracked, disableAbove int,
	maxSnapshotBytes, maxChangedBytes int64,
) (CapturePlan, string, error) {
	var plan CapturePlan
	ignoreFile := RepoIgnoreFile(root)
	plan.ignoreFile = ignoreFile

	trackedOut, err := git(ctx, root, nil, "ls-files", "-z", "--cached")
	if err != nil {
		return plan, "", err
	}
	tracked := unique(splitNul(trackedOut))

	var excluded map[string]bool
	var includedTracked []string
	var includedOthers []string

	if ignoreFile == "" {
		includedTracked = tracked
	} else {
		exOut, err := git(ctx, root, nil, "ls-files", "-z", "--cached", "--ignored", "--exclude-from="+ignoreFile)
		if err != nil {
			return plan, "", err
		}
		plan.excludedCached = unique(splitNul(exOut))
		excluded = make(map[string]bool, len(plan.excludedCached))
		for _, p := range plan.excludedCached {
			excluded[p] = true
		}
		trackedSet := make(map[string]bool, len(tracked))
		for _, p := range tracked {
			trackedSet[p] = true
		}
		if head != "" {
			stagedOut, err := git(ctx, root, nil, "diff", "--cached", "--name-only", "-z", head, "--")
			if err != nil {
				return plan, "", err
			}
			staged := unique(splitNul(stagedOut))
			var stagedDeleted []string
			for _, p := range staged {
				if !trackedSet[p] {
					stagedDeleted = append(stagedDeleted, p)
				}
			}
			if len(stagedDeleted) > 0 {
				matched, err := matchHeadPathsExcluded(ctx, git, gitIn, root, gitDir, head, ignoreFile, stagedDeleted)
				if err != nil {
					return plan, "", err
				}
				for _, p := range matched {
					excluded[p] = true
				}
			}
			for _, p := range staged {
				if excluded[p] {
					plan.excludedStaged = append(plan.excludedStaged, p)
				}
			}
		}
		plan.excluded = excluded
		includedTracked = make([]string, 0, len(tracked))
		for _, p := range tracked {
			if !excluded[p] {
				includedTracked = append(includedTracked, p)
			}
		}
	}

	if len(includedTracked) > disableAbove {
		return plan, fmt.Sprintf("repository too large (%d tracked files)", len(includedTracked)), nil
	}
	if len(includedTracked) > maxTracked {
		return plan, fmt.Sprintf("too many tracked files (%d > %d)", len(includedTracked), maxTracked), nil
	}

	othersArgs := []string{"ls-files", "-z", "--others", "--exclude-standard"}
	if ignoreFile != "" {
		othersArgs = append(othersArgs, "--exclude-from="+ignoreFile)
	}
	othersOut, err := git(ctx, root, nil, othersArgs...)
	if err != nil {
		return plan, "", err
	}
	includedOthers = unique(splitNul(othersOut))
	plan.includedOthers = includedOthers

	snapshotPaths := make([]string, 0, len(includedTracked)+len(includedOthers))
	snapshotPaths = append(snapshotPaths, includedTracked...)
	snapshotPaths = append(snapshotPaths, includedOthers...)

	snapshotBytes, scanned, totalFiles, truncated, err := MeasurePathBytes(ctx, root, snapshotPaths, maxSnapshotBytes)
	if err != nil {
		return plan, "", err
	}
	if snapshotBytes > maxSnapshotBytes {
		return plan, FormatSizeLimitReason("snapshot", snapshotBytes, maxSnapshotBytes, scanned, totalFiles, truncated), nil
	}

	var changed []string
	if head == "" {
		changed = snapshotPaths
	} else {
		diffOut, err := git(ctx, root, nil, "diff", "--name-only", "-z", head, "--")
		if err != nil {
			return plan, "", err
		}
		for _, p := range splitNul(diffOut) {
			if !excluded[p] {
				changed = append(changed, p)
			}
		}
		changed = append(changed, includedOthers...)
	}
	changedBytes, cScanned, cTotal, cTruncated, err := MeasurePathBytes(ctx, root, unique(changed), maxChangedBytes)
	if err != nil {
		return plan, "", err
	}
	if changedBytes > maxChangedBytes {
		return plan, FormatSizeLimitReason("changed", changedBytes, maxChangedBytes, cScanned, cTotal, cTruncated), nil
	}
	return plan, "", nil
}

// StageCapture updates the private seeded index in captureEnv according to plan.
// Without .personaignore it runs `git add -A`. With .personaignore it never reads or hashes excluded working-tree
// files: tracked excluded paths keep their HEAD entry (zero new objects, zero diff noise against HEAD), staged-only
// excluded paths are removed from the private index, and only non-excluded modifications and untracked files are added.
func StageCapture(ctx context.Context, git gitFunc, gitIn gitInFunc, root string, captureEnv []string, head string, plan CapturePlan) error {
	if plan.ignoreFile == "" {
		_, err := git(ctx, root, captureEnv, "add", "-A")
		return err
	}
	if head == "" {
		if len(plan.excludedCached) > 0 {
			if _, err := gitIn(ctx, root, captureEnv, nulStream(plan.excludedCached), "update-index", "--force-remove", "-z", "--stdin"); err != nil {
				return err
			}
		}
	} else if len(plan.excludedStaged) > 0 {
		// Remove first to clear any staged-new paths, unmerged stages, or file/directory conflicts,
		// then restore HEAD entries for paths that existed in HEAD (zero disk read, zero new blobs).
		if _, err := gitIn(ctx, root, captureEnv, nulStream(plan.excludedStaged), "update-index", "--force-remove", "-z", "--stdin"); err != nil {
			return err
		}
		if err := restoreHeadIndexEntries(ctx, git, gitIn, root, captureEnv, head, plan.excludedStaged); err != nil {
			return err
		}
	}

	diffOut, err := git(ctx, root, nil, "diff", "--name-only", "-z", "--")
	if err != nil {
		return err
	}
	var updateTracked []string
	for _, p := range unique(splitNul(diffOut)) {
		if !plan.excluded[p] {
			updateTracked = append(updateTracked, p)
		}
	}
	if len(updateTracked) > 0 {
		if _, err := gitIn(ctx, root, captureEnv, nulStream(updateTracked), "--literal-pathspecs", "add", "-u", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return err
		}
	}
	if len(plan.includedOthers) > 0 {
		if _, err := gitIn(ctx, root, captureEnv, nulStream(plan.includedOthers), "--literal-pathspecs", "add", "--pathspec-from-file=-", "--pathspec-file-nul"); err != nil {
			return err
		}
	}
	return nil
}

func restoreHeadIndexEntries(ctx context.Context, git gitFunc, gitIn gitInFunc, root string, env []string, head string, paths []string) error {
	var info bytes.Buffer
	for start := 0; start < len(paths); start += 64 {
		end := min(start+64, len(paths))
		args := append([]string{"--literal-pathspecs", "ls-tree", "-r", "-z", head, "--"}, paths[start:end]...)
		out, err := git(ctx, root, nil, args...)
		if err != nil {
			return err
		}
		info.WriteString(out)
	}
	if info.Len() == 0 {
		return nil
	}
	_, err := gitIn(ctx, root, env, &info, "update-index", "-z", "--index-info")
	return err
}

func matchHeadPathsExcluded(ctx context.Context, git gitFunc, gitIn gitInFunc, root, gitDir, head, ignoreFile string, paths []string) ([]string, error) {
	f, err := os.CreateTemp(gitDir, TempPrefix("index"))
	if err != nil {
		return nil, err
	}
	idxPath := f.Name()
	_ = f.Close()
	_ = os.Remove(idxPath)
	defer func() {
		_ = os.Remove(idxPath)
		_ = os.Remove(idxPath + ".lock")
	}()
	env := []string{"GIT_INDEX_FILE=" + idxPath}
	if err := restoreHeadIndexEntries(ctx, git, gitIn, root, env, head, paths); err != nil {
		return nil, err
	}
	out, err := git(ctx, root, env, "ls-files", "-z", "--cached", "--ignored", "--exclude-from="+ignoreFile)
	if err != nil {
		return nil, err
	}
	return unique(splitNul(out)), nil
}

func nulStream(paths []string) *bytes.Reader {
	var b bytes.Buffer
	for _, p := range paths {
		if p == "" {
			continue
		}
		b.WriteString(p)
		b.WriteByte(0)
	}
	return bytes.NewReader(b.Bytes())
}

// excludeFilesForTree collects active .personaignore files from both the working tree (and optional sourceRoot for
// fork worktrees) and the snapshot commit hash so restore, preview, and fork never delete or overwrite excluded files
// even if .personaignore was added, edited, or deleted between the checkpoint and the current working tree.
func excludeFilesForTree(
	ctx context.Context,
	git gitFunc,
	root, gitDir, hash string,
	inTree map[string]bool,
	extraIgnoreFile string,
) (files []string, cleanup func()) {
	var tempFiles []string
	cleanup = func() {
		for _, p := range tempFiles {
			_ = os.Remove(p)
		}
	}
	seenBytes := make([][]byte, 0, 3)
	addExisting := func(path string) {
		if path == "" {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil || !hasIgnoreRules(data) {
			return
		}
		for _, prev := range seenBytes {
			if bytes.Equal(prev, data) {
				return
			}
		}
		seenBytes = append(seenBytes, data)
		files = append(files, path)
	}
	addExisting(extraIgnoreFile)
	if rootIgnore := RepoIgnoreFile(root); rootIgnore != extraIgnoreFile {
		addExisting(rootIgnore)
	}
	if inTree[IgnoreFileName] && hash != "" {
		if meta, err := git(ctx, root, nil, "ls-tree", hash, "--", IgnoreFileName); err == nil && strings.HasPrefix(strings.TrimSpace(meta), "100") {
			if out, err := git(ctx, root, nil, "show", hash+":"+IgnoreFileName); err == nil {
				data := []byte(out)
				if int64(len(data)) > 0 && int64(len(data)) <= maxIgnoreFileBytes && hasIgnoreRules(data) {
					dup := false
					for _, prev := range seenBytes {
						if bytes.Equal(prev, data) {
							dup = true
							break
						}
					}
					if !dup {
						if f, err := os.CreateTemp(gitDir, TempPrefix("ignore")); err == nil {
							name := f.Name()
							_, werr := f.Write(data)
							cerr := f.Close()
							if werr == nil && cerr == nil {
								tempFiles = append(tempFiles, name)
								files = append(files, name)
							} else {
								_ = os.Remove(name)
							}
						}
					}
				}
			}
		}
	}
	return files, cleanup
}

func excludedCachedPaths(ctx context.Context, git gitFunc, root string, env []string, excludeFiles []string) (map[string]bool, error) {
	if len(excludeFiles) == 0 {
		return nil, nil
	}
	out := map[string]bool{}
	for _, f := range excludeFiles {
		raw, err := git(ctx, root, env, "ls-files", "-z", "--cached", "--ignored", "--exclude-from="+f)
		if err != nil {
			return nil, err
		}
		for _, p := range splitNul(raw) {
			out[p] = true
		}
	}
	return out, nil
}

func unexcludedOtherPaths(ctx context.Context, git gitFunc, root string, env []string, excludeFiles []string) ([]string, error) {
	if len(excludeFiles) == 0 {
		raw, err := git(ctx, root, env, "ls-files", "-z", "--others", "--exclude-standard")
		if err != nil {
			return nil, err
		}
		return splitNul(raw), nil
	}
	firstRaw, err := git(ctx, root, env, "ls-files", "-z", "--others", "--exclude-standard", "--exclude-from="+excludeFiles[0])
	if err != nil {
		return nil, err
	}
	paths := splitNul(firstRaw)
	for _, f := range excludeFiles[1:] {
		if len(paths) == 0 {
			break
		}
		nextRaw, err := git(ctx, root, env, "ls-files", "-z", "--others", "--exclude-standard", "--exclude-from="+f)
		if err != nil {
			return nil, err
		}
		keep := make(map[string]bool)
		for _, p := range splitNul(nextRaw) {
			keep[p] = true
		}
		filtered := paths[:0]
		for _, p := range paths {
			if keep[p] {
				filtered = append(filtered, p)
			}
		}
		paths = filtered
	}
	return paths, nil
}

type skipEntry struct {
	reason string
	at     time.Time
	count  int
}

// SkipTracker records the most recent consecutive skipped checkpoint capture per session so checkpoint.list can
// expose why checkpoints are not being captured and repetitive identical skip logs are throttled (#49284).
type SkipTracker struct {
	mu      sync.Mutex
	byID    map[string]skipEntry
	maxKeep int
}

// RecordSkip stores a skipped capture for session and returns the consecutive skip count and whether this event
// should be logged (first skip, changed reason, or periodic milestone: 10, 50, 100, every 100 thereafter).
func (t *SkipTracker) RecordSkip(session, reason string, at time.Time) (count int, shouldLog bool) {
	if session == "" || reason == "" {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.byID == nil {
		t.byID = map[string]skipEntry{}
	}
	prev, had := t.byID[session]
	sameReason := had && prev.reason == reason
	count = prev.count + 1
	if !had {
		capLimit := t.maxKeep
		if capLimit <= 0 {
			capLimit = defaultSkipTrackerCap
		}
		if len(t.byID) >= capLimit {
			evictOldestSkip(t.byID)
		}
	}
	t.byID[session] = skipEntry{reason: reason, at: at.UTC(), count: count}
	shouldLog = !sameReason || count == 1 || count == 10 || count == 50 || count%100 == 0
	return count, shouldLog
}

// Clear removes any skip record for session once a capture succeeds.
func (t *SkipTracker) Clear(session string) {
	if session == "" {
		return
	}
	t.mu.Lock()
	delete(t.byID, session)
	t.mu.Unlock()
}

// Last returns the latest un-cleared skip diagnostic for session, if any.
func (t *SkipTracker) Last(session string) (assistantwire.CheckpointSkip, bool) {
	if session == "" {
		return assistantwire.CheckpointSkip{}, false
	}
	t.mu.Lock()
	e, ok := t.byID[session]
	t.mu.Unlock()
	if !ok {
		return assistantwire.CheckpointSkip{}, false
	}
	return assistantwire.CheckpointSkip{Reason: e.reason, At: e.at, Count: e.count}, true
}

func evictOldestSkip(m map[string]skipEntry) {
	var oldestKey string
	var oldestAt time.Time
	first := true
	for k, v := range m {
		if first || v.at.Before(oldestAt) {
			oldestKey, oldestAt, first = k, v.at, false
		}
	}
	if !first {
		delete(m, oldestKey)
	}
}
