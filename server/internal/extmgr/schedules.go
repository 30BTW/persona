// The extension scheduler's arm/pause loop (#13402, design sections 7.1, 7.2 and 12).
//
// One scheduler lives on the extension Manager. It keeps the rows of the `extension_schedules` table in step with
// the registry: a declared job is armed when its extension is installed and on, compatible (no Problem), fully set up
// (Registry.Missing empty), its manifest speaks the protocol and the job's own contribution switch is on; it is
// paused (row and run history kept) when the extension is disabled, needs setup or cannot run on this hub, is dormant
// because its module is off, the job's contribution is switched off, or an upgrade drops the job. A job that comes
// back, or whose timing changed, is armed again from the current instant with no catch-up; a reinstall with a new
// installed_at resets the history; an uninstall or a rename deletes the rows.
//
// This slice adds only the loop skeleton and the reconcile transitions. It never claims a row and never calls
// `schedule.run`: claiming under the database lease and dispatching runs are the next slice (schedules_run.go). The
// loop wakes immediately on a registry change (schedulesChanged) and otherwise reconciles every scheduleTick (30 s);
// its sleep is the earliest due time capped to that tick. A mesh member reconciles the same way and only skips
// claims later (design 7.8).
package extmgr

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/cronrule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
)

// scheduleStore is the subset of *db.DB the scheduler uses. The signatures are exactly those of the package db
// methods (server/internal/db/extension_schedules.go); tests supply memScheduleStore.
type scheduleStore interface {
	ExtensionSchedules(ctx context.Context, extension string) ([]db.ExtensionScheduleRow, error)
	ArmExtensionSchedule(ctx context.Context, row db.ExtensionScheduleRow) error
	PauseExtensionSchedule(ctx context.Context, key db.ExtensionScheduleKey, at time.Time) error
	DeleteExtensionSchedules(ctx context.Context, extension string) error
	ClaimExtensionSchedule(ctx context.Context, key db.ExtensionScheduleKey, token string, lease time.Duration,
		decide func(now time.Time, row db.ExtensionScheduleRow) (db.ExtensionScheduleClaim, bool)) (db.ExtensionScheduleRow, bool, error)
	StartExtensionScheduleRun(ctx context.Context, key db.ExtensionScheduleKey, token string, at time.Time) (bool, error)
	FinishExtensionScheduleRun(ctx context.Context, key db.ExtensionScheduleKey, token string,
		record json.RawMessage, retryAt time.Time) (bool, error)
}

var _ scheduleStore = (*db.DB)(nil)

// scheduler reconciles declared extension jobs with their stored rows. It owns no process and dispatches nothing in
// this slice; the runner added by T9 uses jobs and the same store.
type scheduler struct {
	h *Manager
	// store is the scheduleStore the loop and the registry-change deletes use. It is published through
	// storeFor/setStore under storeMu: the loop resolves the Manager's database store once after the started gate,
	// while a registry change (uninstall/rename) can call deleteExtensionSchedules concurrently with that first
	// resolution. A bare interface field written by one goroutine and read by another is a data race (#22929 review).
	storeMu sync.RWMutex
	store   scheduleStore
	// wake is a one-slot kick delivered by every registry change; a non-blocking send coalesces bursts.
	wake chan struct{}
	// now is the clock for arming and pause stamps (time.Now in production; tests inject a fixed clock).
	now func() time.Time

	// opMu serializes one reconcile's row decision/arm/pause phase with the uninstall/rename delete in
	// Manager.deleteExtensionSchedules. The registry walk snapshots before this phase, so without the lock
	// (and the revalidation before each arm) an in-flight reconcile could arm a stale snapshot after the
	// change hook deleted the rows and resurrect a row the uninstall/rename transition removed (#22929).
	// It is never held while calling back into the registry change machinery, so the OnChange hook that
	// takes it cannot deadlock against a reconcile.
	opMu sync.Mutex

	mu   sync.Mutex
	jobs map[db.ExtensionScheduleKey]scheduleJob
}

// scheduleJob is one runnable declared job as of the last reconcile, kept for the runner.
type scheduleJob struct {
	trigger     scheduleTrigger
	installedAt time.Time
	ext         string
	item        wire.ScheduleItem
}

// newScheduler builds the Manager's scheduler with its wake channel and clock. The store is resolved on first use
// through storeFor (the Manager's store is the database in production; tests inject an in-memory store with setStore).
func newScheduler(h *Manager) *scheduler {
	return &scheduler{
		h:    h,
		wake: make(chan struct{}, 1),
		now:  time.Now,
		jobs: map[db.ExtensionScheduleKey]scheduleJob{},
	}
}

// setStore publishes the scheduler's store. Tests inject the in-memory double before starting the loop; production
// resolves the Manager's store lazily through storeFor.
func (s *scheduler) setStore(ss scheduleStore) {
	s.storeMu.Lock()
	s.store = ss
	s.storeMu.Unlock()
}

// storeFor returns the published store, resolving the Manager's database store once when none was injected. The
// double-checked resolution is synchronized so the loop's startup publish and a concurrent registry-change delete
// cannot race on the interface. It returns nil when the Manager store does not keep extension_schedules.
func (s *scheduler) storeFor(h *Manager) scheduleStore {
	s.storeMu.RLock()
	ss := s.store
	s.storeMu.RUnlock()
	if ss != nil {
		return ss
	}
	s.storeMu.Lock()
	defer s.storeMu.Unlock()
	if s.store == nil {
		if candidate, ok := h.store.(scheduleStore); ok {
			s.store = candidate
		}
	}
	return s.store
}

// scheduleLoop is the scheduler's background loop. It starts only after Run has loaded the extensions and closed
// h.started, so the first reconcile sees the full registry. A Manager whose store has no schedule table (a test
// store, or a build without the migration) logs once and idles; nothing else in the manager depends on it.
func (h *Manager) scheduleLoop(ctx context.Context) {
	select {
	case <-h.started:
	case <-ctx.Done():
		return
	}
	// The loop is the manager's own work, not a request: every store call borrows the background pool so a stuck
	// reconcile cannot consume the connections request work needs (db.Background; the same helper the assistant
	// scheduler and the other manager loops mark their contexts with).
	ctx = db.Background(ctx)
	s := h.schedules
	if s == nil {
		return
	}
	ss := s.storeFor(h)
	if ss == nil {
		h.logf("extension schedules: the manager store does not keep extension_schedules; the scheduler is idle")
		return
	}
	for {
		s.reconcile(ctx)
		wait := scheduleTick
		if rows, err := ss.ExtensionSchedules(ctx, ""); err != nil {
			h.logf("extension schedules: list rows for the next wait: %v", err)
		} else {
			wait = scheduleWait(s.now(), rows)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-s.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// scheduleWait is the sleep until the next reconcile: the earliest wake of a non-paused row — its next_due, or its
// lease_until while an occurrence is leased (so a crashed run is claimed at lease expiry) — minus now, capped to
// scheduleTick so the loop still reconciles on the 30 s beat, and floored at one second. Rows with neither a due
// nor a lease wait the full tick.
func scheduleWait(now time.Time, rows []db.ExtensionScheduleRow) time.Duration {
	var earliest time.Time
	for _, row := range rows {
		if !row.PausedAt.IsZero() {
			continue
		}
		var wake time.Time
		switch {
		case row.LeaseToken != "" && !row.LeaseUntil.IsZero():
			wake = row.LeaseUntil
		case !row.NextDue.IsZero():
			wake = row.NextDue
		}
		if wake.IsZero() {
			continue
		}
		if earliest.IsZero() || wake.Before(earliest) {
			earliest = wake
		}
	}
	if earliest.IsZero() {
		return scheduleTick
	}
	d := earliest.Sub(now)
	if d > scheduleTick {
		return scheduleTick
	}
	if d < time.Second {
		return time.Second
	}
	return d
}

// schedulesChanged kicks the scheduler after a registry change (install, upgrade, remove, enable/disable or
// contribution switch). The send is non-blocking: a pending kick already wakes the loop and the next reconcile reads
// the whole registry, so coalescing loses no transition.
func (h *Manager) schedulesChanged() {
	s := h.schedules
	if s == nil || s.wake == nil {
		return
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// deleteExtensionSchedules removes every schedule row of one extension (uninstall or a rename's old id). It uses the
// scheduler's injected store in tests and otherwise the Manager's database store; a store without the table is a
// no-op. The delete is manager-owned bookkeeping from a registry change, so its context carries the background pool
// role rather than a request role. A failure is logged with ids only, never the row contents.
//
// The delete takes the scheduler's opMu, the same lock reconcile holds across its arm/pause decision phase, so an
// in-flight reconcile cannot write a stale snapshot after this delete. The registry entry is already gone when the
// Change hook runs (OnChange fires after the registry lock and the mutation), and reconcile revalidates the live
// registry before arming, so the two orderings both end with the rows deleted.
func (h *Manager) deleteExtensionSchedules(ctx context.Context, id string) {
	s := h.schedules
	if s == nil {
		return
	}
	ss := s.storeFor(h)
	if ss == nil {
		return
	}
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if err := ss.DeleteExtensionSchedules(db.Background(ctx), id); err != nil {
		h.logf("extension schedules: delete rows for extension %q: %v", id, err)
	}
}

// reconcile brings every stored row in line with the registry once. It builds the wanted jobs from the effective
// manifests (the manifest with switched-off contributions removed), arms missing/changed/paused rows from now, and
// pauses rows whose job is no longer wanted. Registry or store errors are logged and leave the next tick to retry.
func (s *scheduler) reconcile(ctx context.Context) {
	ps := s.h.extensions
	store := s.storeFor(s.h)
	if ps == nil || ps.reg == nil || store == nil {
		return
	}
	now := s.now()
	loc := s.h.userLocation()

	jobs := make(map[db.ExtensionScheduleKey]scheduleJob)
	wanted := make(map[db.ExtensionScheduleKey]struct{})
	// Snapshots, not List: List returns the live *Extension pointers after releasing the registry lock, and the
	// loop reads Record.Enabled/Record.InstalledAt and the Manifest while SetEnabled/SetContribution mutate them
	// under that lock (the same reason the assistant-tools walk uses Snapshots). A snapshot is a private copy of
	// the mutable record with the immutable shared manifest, so this walk is race-free (#22929).
	for _, p := range ps.reg.Snapshots() {
		// Runnable per design 7.1: listed by the registry, enabled, without a compatibility/package problem, fully
		// set up, and speaking the process protocol. Setup readiness is Registry.Missing — the same answer the
		// extension list shows as extensionNeedsSetup: a required secret or setting without a value, an upgrade
		// that left config the schema rejects, or an unready dependency. It is independent of p.Problem (which
		// marks incompatibility such as a missing package), so both gates are needed. p.Manifest is the effective
		// manifest (switched-off items removed).
		if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || !p.Manifest.Runtime.SpeaksRPC() {
			continue
		}
		if missing := ps.reg.Missing(ctx, p); len(missing) > 0 {
			s.h.logf("extension schedules: %s job(s) held until setup completes: %v", p.Record.ID, missing)
			continue
		}
		extID := p.Record.ID
		for _, item := range p.Manifest.Schedules() {
			trigger, err := scheduleTriggerFromItem(item)
			if err != nil {
				// Validation rejects unparsable rules at install/upgrade; a rule that still fails here is skipped
				// and logged rather than arming a row the planner could not evaluate.
				s.h.logf("extension schedules: %s job %q skipped: %v", extID, item.ID, err)
				continue
			}
			key := db.ExtensionScheduleKey{Extension: extID, Contribution: item.ID.String()}
			// Normalize InstalledAt to PostgreSQL timestamptz precision (microseconds) before storing and
			// comparing: a fresh install stamps time.Now at nanosecond precision (extension plan builds the Record
			// with r.now()), while pgx's binary codec truncates the fractional part to microseconds and the column
			// keeps microsecond precision. Without this the row read back never Equal the raw registry value, so
			// every reconcile looked like a reinstall and re-armed next_due forward forever (#22929). Truncate is
			// exactly pgx's encoding (Nanosecond()/1000), so the normalized value equals the scanned row.
			installedAt := p.Record.InstalledAt.Truncate(time.Microsecond)
			jobs[key] = scheduleJob{trigger: trigger, installedAt: installedAt, ext: extID, item: item}
			wanted[key] = struct{}{}
		}
	}

	rows, err := store.ExtensionSchedules(ctx, "")
	if err != nil {
		s.h.logf("extension schedules: list rows: %v", err)
		return
	}
	byKey := make(map[db.ExtensionScheduleKey]db.ExtensionScheduleRow, len(rows))
	for _, row := range rows {
		byKey[row.ExtensionScheduleKey] = row
	}

	// The arm/pause decision phase is serialized with uninstall/rename deletion on opMu. The job set above
	// comes from a snapshot taken before the row list, so it can be stale: an uninstall or rename can remove the
	// id and run its delete in the gap. Each arm therefore revalidates the live registry under the same gates as
	// the walk; the lock closes the TOCTOU between that recheck and the write because the delete takes opMu too.
	s.opMu.Lock()
	defer s.opMu.Unlock()

	for key, job := range jobs {
		row, exists := byKey[key]
		needsArm := false
		switch {
		case !exists:
			// No row: arm with the first occurrence after now.
			needsArm = true
		case !row.InstalledAt.Equal(job.installedAt):
			// A reinstall under the same id: Arm resets the run history because installed_at changed.
			needsArm = true
		case row.Trigger != job.trigger.canonical():
			// The timing rule changed: re-arm from now; Arm keeps the history (installed_at unchanged).
			needsArm = true
		case !row.PausedAt.IsZero():
			// The job was paused and is runnable again: re-arm from now with no catch-up.
			needsArm = true
		}
		if !needsArm {
			continue
		}
		if !s.scheduleExtensionRunnable(ctx, key.Extension) {
			// The registry moved on after the snapshot (uninstall/rename, disable, a new Problem or setup
			// state). Arming the stale job would recreate rows the delete transition owns; the change hook's
			// delete or the next reconcile's pause is the authoritative transition.
			s.h.logf("extension schedules: %s job %q not re-armed: the extension is no longer runnable",
				key.Extension, key.Contribution)
			continue
		}
		s.arm(ctx, store, key, job, now, loc)
	}

	for _, row := range rows {
		key := row.ExtensionScheduleKey
		if _, ok := wanted[key]; ok || !row.PausedAt.IsZero() {
			continue
		}
		// The job is gone from the effective registry (extension disabled or has a problem or needs setup, the
		// contribution switched off, the module dormant, or the upgrade dropped it): pause once, keeping the row
		// and history.
		if err := store.PauseExtensionSchedule(ctx, key, now); err != nil {
			s.h.logf("extension schedules: pause %s/%s: %v", key.Extension, key.Contribution, err)
		}
	}

	s.mu.Lock()
	s.jobs = jobs
	s.mu.Unlock()
}

// scheduleExtensionRunnable re-checks the live registry for one extension id at the arm decision point. It
// applies the same runnable gates as reconcile's snapshot walk (enabled, no compatibility/package Problem, a
// manifest that speaks the process protocol and setup complete) and returns false when the exact id slot is gone —
// the uninstall case where the Change hook has deleted the rows.
//
// It reads the EXACT slot with SnapshotExact, never Registry.Snapshot: a committed rename keeps the old public id
// as an alias on the new record (Record.Aliases; extension/identity.go canonicalizes aliases), so Snapshot(oldID)
// would return the renamed successor and pass the gates even though the stale job's key is the retired old id.
// Arming that key would recreate the old-id rows the rename hook just deleted (the round-4 #22929 finding). The
// explicit Record.ID check makes the identity mismatch explicit for any map key that is not the record's canonical
// id. It reads a stable snapshot under the registry lock, so it is safe against concurrent Record/Manifest mutations.
func (s *scheduler) scheduleExtensionRunnable(ctx context.Context, extID string) bool {
	ps := s.h.extensions
	if ps == nil || ps.reg == nil {
		return false
	}
	p := ps.reg.SnapshotExact(extID)
	if p == nil || p.Record.ID != extID {
		return false
	}
	if !p.Record.Enabled || p.Problem != "" || p.Manifest == nil || !p.Manifest.Runtime.SpeaksRPC() {
		return false
	}
	if missing := ps.reg.Missing(ctx, p); len(missing) > 0 {
		return false
	}
	return true
}

// arm writes the row for a wanted job with its trigger identity and first due time. The store's Arm is an upsert
// that clears the pause mark and applies the reinstall/lease history rules.
func (s *scheduler) arm(ctx context.Context, store scheduleStore, key db.ExtensionScheduleKey, job scheduleJob, now time.Time, loc *time.Location) {
	row := db.ExtensionScheduleRow{
		ExtensionScheduleKey: key,
		InstalledAt:          job.installedAt,
		Trigger:              job.trigger.canonical(),
		NextDue:              job.trigger.first(now, loc),
	}
	if err := store.ArmExtensionSchedule(ctx, row); err != nil {
		s.h.logf("extension schedules: arm %s/%s: %v", key.Extension, key.Contribution, err)
	}
}

// scheduleTriggerFromItem builds the parsed trigger for one manifest item. Exactly one timing is present by
// validation; an interval keeps its minutes, a cron expression is parsed with the same minimum gap as the manifest
// validation and the assistant's Scheduled tasks.
func scheduleTriggerFromItem(item wire.ScheduleItem) (scheduleTrigger, error) {
	trig := scheduleTrigger{durable: item.Durable}
	if item.EveryMinutes > 0 {
		trig.every = item.EveryMinutes
		return trig, nil
	}
	rule, err := cronrule.Parse(item.Cron, extension.ScheduleMinMinutes)
	if err != nil {
		return scheduleTrigger{}, err
	}
	trig.cron = rule
	trig.isCron = true
	return trig, nil
}
