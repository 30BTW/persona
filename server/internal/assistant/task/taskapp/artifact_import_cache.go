package taskapp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// DefaultArtifactImportRetryCooldown bounds retries after transient node/network failures
	// on the same (todo, machine, session, turn, urls) artifact set.
	DefaultArtifactImportRetryCooldown = 2 * time.Minute
	// DefaultArtifactImportUnavailableCooldown bounds retries when a node reports gh missing
	// or not signed in, avoiding repeated RPCs on every Inbox pass.
	DefaultArtifactImportUnavailableCooldown = 15 * time.Minute
	artifactImportMaxEntries                 = 2048
)

type artifactImportKey struct {
	todoID, machine, session string
}

type artifactImportRecord struct {
	turnAt  time.Time
	urlsSig string
	done    bool
	nextAt  time.Time
	seenAt  time.Time
}

// ArtifactImportTracker deduplicates repeated repository artifact imports for the same
// (todo, machine, session, turn, urls) and applies cooldown backoff after transient or
// node-unavailable ownership lookup failures. Its zero value is ready to use.
type ArtifactImportTracker struct {
	mu                 sync.Mutex
	entries            map[artifactImportKey]artifactImportRecord
	machineUnavailable map[string]time.Time
	nowFn              func() time.Time
	retryCooldown      time.Duration
	unavailableWait    time.Duration
}

// SetClock overrides the clock and cooldown durations (for tests).
func (t *ArtifactImportTracker) SetClock(nowFn func() time.Time, retryCooldown, unavailableCooldown time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nowFn = nowFn
	if retryCooldown > 0 {
		t.retryCooldown = retryCooldown
	}
	if unavailableCooldown > 0 {
		t.unavailableWait = unavailableCooldown
	}
}

func (t *ArtifactImportTracker) now() time.Time {
	if t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
}

func (t *ArtifactImportTracker) retryWait() time.Duration {
	if t.retryCooldown > 0 {
		return t.retryCooldown
	}
	return DefaultArtifactImportRetryCooldown
}

func (t *ArtifactImportTracker) unavailableCooldown() time.Duration {
	if t.unavailableWait > 0 {
		return t.unavailableWait
	}
	return DefaultArtifactImportUnavailableCooldown
}

func canonicalArtifactURLKey(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if canon, _, ok := NormalizeTaskLinkURL(trimmed); ok {
		return strings.ToLower(repository.CanonicalPR(canon))
	}
	return strings.ToLower(repository.CanonicalPR(trimmed))
}

// CanonicalArtifactURLSignature returns a stable canonical signature for urls.
func CanonicalArtifactURLSignature(urls []string) string {
	if len(urls) == 0 {
		return ""
	}
	keys := make([]string, 0, len(urls))
	for _, raw := range urls {
		keys = append(keys, canonicalArtifactURLKey(raw))
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	return strings.Join(keys, "\x00")
}

// IsArtifactNodeUnavailableErr reports whether err indicates gh is missing or unsigned on the node.
func IsArtifactNodeUnavailableErr(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && (re.Code == proto.CodeNoGh || re.Code == proto.CodeNotSignedIn) {
		return true
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "gh is not signed in") || strings.Contains(low, "gh auth login")
}

// isMachineAuthError reports whether err is a machine-level gh absence or auth failure.
// Other failures (timeouts, checkout not ready, network) stay scoped to the single task+turn entry.
func isMachineAuthError(err error) bool {
	return IsArtifactNodeUnavailableErr(err)
}

// ShouldSkip reports whether the artifact import for (todoID, machine, session, turnAt, urls)
// already settled or is currently within its failure cooldown window.
func (t *ArtifactImportTracker) ShouldSkip(todoID, machine, session string, turnAt time.Time, urls []string) bool {
	if len(urls) == 0 {
		return true
	}
	turn := turnAt.UTC().Truncate(time.Microsecond)
	sig := CanonicalArtifactURLSignature(urls)
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if rec, ok := t.entries[artifactImportKey{todoID: todoID, machine: machine, session: session}]; ok &&
		rec.turnAt.Equal(turn) && rec.urlsSig == sig {
		if rec.done || now.Before(rec.nextAt) {
			return true
		}
	}
	if until := t.machineUnavailable[machine]; !until.IsZero() && now.Before(until) {
		// Only short-circuit machines when all remaining candidates need GitHub gh ownership lookup.
		if allGitHubPRCandidates(urls) {
			return true
		}
	}
	return false
}

// Record stores the outcome of an artifact import attempt for (todoID, machine, session, turnAt, urls).
// A nil error marks the turn+urls signature settled (whether proven/imported or definitively unowned);
// a non-nil error applies either the unavailable or transient cooldown.
func (t *ArtifactImportTracker) Record(todoID, machine, session string, turnAt time.Time, urls []string, err error) {
	if len(urls) == 0 {
		return
	}
	turn := turnAt.UTC().Truncate(time.Microsecond)
	sig := CanonicalArtifactURLSignature(urls)
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.entries == nil {
		t.entries = map[artifactImportKey]artifactImportRecord{}
	}
	if t.machineUnavailable == nil {
		t.machineUnavailable = map[string]time.Time{}
	}
	key := artifactImportKey{todoID: todoID, machine: machine, session: session}
	rec := artifactImportRecord{turnAt: turn, urlsSig: sig, seenAt: now}
	if err == nil {
		rec.done = true
		delete(t.machineUnavailable, machine)
	} else if isMachineAuthError(err) {
		until := now.Add(t.unavailableCooldown())
		rec.nextAt = until
		t.machineUnavailable[machine] = until
	} else {
		rec.nextAt = now.Add(t.retryWait())
	}
	t.entries[key] = rec
	t.pruneLocked(now)
}

func (t *ArtifactImportTracker) pruneLocked(now time.Time) {
	for machine, until := range t.machineUnavailable {
		if !now.Before(until) {
			delete(t.machineUnavailable, machine)
		}
	}
	if len(t.entries) <= artifactImportMaxEntries {
		return
	}
	cutoff := now.Add(-24 * time.Hour)
	for k, rec := range t.entries {
		if rec.seenAt.Before(cutoff) {
			delete(t.entries, k)
		}
	}
	for len(t.entries) > artifactImportMaxEntries {
		var oldestKey artifactImportKey
		var oldestAt time.Time
		for k, rec := range t.entries {
			if oldestAt.IsZero() || rec.seenAt.Before(oldestAt) {
				oldestKey, oldestAt = k, rec.seenAt
			}
		}
		delete(t.entries, oldestKey)
	}
}

func allGitHubPRCandidates(urls []string) bool {
	for _, raw := range urls {
		id, link, err := repository.ParseTaskLink(raw)
		if err != nil || id.Provider != repository.GitHub || link.Kind != "pull_request" {
			return false
		}
	}
	return len(urls) > 0
}

type todoRepoReader interface {
	TodoRepositories(context.Context, string) (repository.TaskSet, error)
}

type todoReceiptReader interface {
	TodoRepositoryLinkReceipts(context.Context, string) ([]string, error)
}

// PendingArtifactURLs removes URLs already recorded in the task's repository links,
// repository link receipts, or active task_links rows so repeated passes never re-run
// remote git.pr ownership RPCs for already-known links. Store read errors fail open
// (keeping candidate URLs so ownership verification still runs).
func PendingArtifactURLs(ctx context.Context, store platform.Store, todoID string, urls []string) []string {
	if len(urls) == 0 || store == nil || todoID == "" {
		return urls
	}
	known := map[string]bool{}
	addKnown := func(raw string) {
		if raw == "" {
			return
		}
		known[canonicalArtifactURLKey(raw)] = true
	}
	if st, ok := store.(todoRepoReader); ok {
		if set, err := st.TodoRepositories(ctx, todoID); err == nil {
			for _, row := range set.Repositories {
				for _, link := range row.Links {
					addKnown(link.CanonicalURL)
				}
			}
		}
	}
	if st, ok := store.(todoReceiptReader); ok {
		if seen, err := st.TodoRepositoryLinkReceipts(ctx, todoID); err == nil {
			for _, raw := range seen {
				addKnown(raw)
			}
		}
	}
	if st, ok := TaskLinkStore(store); ok {
		if rows, err := st.ListForTask(ctx, todoID, nil); err == nil {
			for _, row := range rows {
				// Skip URLs already confirmed in task_links as non-context links (delivery/reference),
				// while keeping inbox-context or suggested rows eligible for PR ownership verification.
				if row.State != db.TaskLinkStateRejected &&
					row.State != db.TaskLinkStateSuggested &&
					row.Role != db.TaskLinkContext() {
					addKnown(row.URL)
				}
			}
		}
	}
	if len(known) == 0 {
		return urls
	}
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		if !known[canonicalArtifactURLKey(raw)] {
			out = append(out, raw)
		}
	}
	return out
}

// ImportArtifactURLs coordinates deduplication, persisted-link filtering, and cooldown
// tracking around the caller's ownership verification and import function.
func (t *ArtifactImportTracker) ImportArtifactURLs(
	ctx context.Context,
	store platform.Store,
	todoID, machine, session string,
	turnAt time.Time,
	urls []string,
	run func(context.Context, []string) error,
) error {
	if len(urls) == 0 {
		return nil
	}
	if t.ShouldSkip(todoID, machine, session, turnAt, urls) {
		return nil
	}
	pending := PendingArtifactURLs(ctx, store, todoID, urls)
	if len(pending) == 0 {
		t.Record(todoID, machine, session, turnAt, urls, nil)
		return nil
	}
	if t.ShouldSkip(todoID, machine, session, turnAt, pending) {
		return nil
	}
	err := run(ctx, pending)
	if err == nil {
		// Record both the full artifact URL set and pending subset so future passes short-circuit before store reads.
		t.Record(todoID, machine, session, turnAt, urls, nil)
	} else {
		t.Record(todoID, machine, session, turnAt, urls, err)
	}
	return err
}
