package updateprogram

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Installation time is recorded by confirmation, never inferred from a build or Git date.
// Caller holds u.Mu.
func (u *coordinator) currentUpdatedAtLocked() string {
	return CurrentUpdatedAt(u.Settings.History, u.hub.Version(), u.hub.Build().Number)
}

func (u *coordinator) developmentConfig() *update.DevelopmentConfig {
	if !u.hub.Config().Present {
		return nil
	}
	return u.hub.Config().Development
}

// hasOtherLocalManagers reports whether the runtime has any local manager
// besides the built-in assistant (managers/<id>/manager.json), which webdev.py
// inventories alongside the hub and built-in manager.
func (u *coordinator) developmentQuiesceError(bc update.DevelopmentBackupConfig) error {
	return DevelopmentQuiesceError(bc, u.hub.Config().Present, u.hub.Config().Dir)
}

func (u *coordinator) developmentUnavailableErr() error {
	return DevelopmentAvailabilityError(u.hub.Config().Present, u.hub.Build().Channel, runtime.GOOS,
		func() error {
			var bc update.DevelopmentBackupConfig
			if c := u.developmentConfig(); c != nil {
				bc = c.Backup
			}
			return u.developmentQuiesceError(bc)
		}, u.developmentTopology)
}

// DevelopmentAvailable: the hub can prepare Web development updates. The hub
// pauses its own writers for the snapshot by default (QuiesceDevelopmentWriters)
// when only the hub and built-in manager are snapshotted; hub.json's
// quiesce/resume hooks are an optional override and are required as a pair
// whenever extra databases, extra roots or another local manager are present.
// The topology check is part of availability so the Web UI does not offer a
// channel that its first check would refuse.
func (u *coordinator) DevelopmentAvailable() bool {
	return u.hub.Config().Present && u.developmentUnavailableErr() == nil
}

// developmentUnavailableWhy is what the Web UI says when development updates
// cannot be selected, localized; "" when available or without config.
func (u *coordinator) developmentUnavailableWhy(l i18n.Lang) string {
	if !u.hub.Config().Present {
		return ""
	}
	err := u.developmentUnavailableErr()
	if err == nil {
		return ""
	}
	return i18n.Localize(err, l)
}

// DevelopmentBackupConfigLocked is the snapshot configuration in effect: the
// folder chosen in the Web UI (which may be the recommended one an operator
// chose over hub.json's), else hub.json's, else the recommended one under the
// runtime's update/ directory; the chosen retention, else three. Builtin says
// the hub itself pauses the writers. Caller holds u.Mu.
func (u *coordinator) DevelopmentBackupConfigLocked() update.DevelopmentBackupConfig {
	var c update.DevelopmentBackupConfig
	if u.hub.Config().Present && u.hub.Config().Development != nil {
		c = u.hub.Config().Development.Backup
	}
	return ResolveDevelopmentBackupConfig(c, u.hub.Config().Dir, u.hub.Config().Present, u.Settings.DevelopmentBackupDirectory, u.Settings.DevelopmentBackupRetain)
}

// developmentRequestConfig is what one helper phase receives, with the snapshot
// settings resolved.
func (u *coordinator) developmentRequestConfig() *update.DevelopmentConfig {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return &update.DevelopmentConfig{Backup: u.DevelopmentBackupConfigLocked()}
}

func (u *updateState) developmentLocked() bool { return u.Settings.Source == "web-dev" }

func (u *coordinator) AdoptionUnresolved() bool {
	return update.AdoptionUnresolved(u.Dir)
}

func (u *updateState) autoLocked() bool {
	if u.developmentLocked() {
		return u.Settings.DevelopmentAuto
	}
	return u.Settings.AutoEnabled()
}

func (u *updateState) selectedDevelopment() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.developmentLocked()
}

func (u *coordinator) candidateNewer(r *update.Published) bool {
	return CandidateNewer(r, u.hub.Build())
}

func (u *coordinator) developmentHold(m *update.Manifest) string {
	// A known clean installed commit must be an ancestor for automatic adoption.
	// Unknown/dirty builds can still be updated manually, like release updates.
	return u.hub.Build().Hold(m)
}

func (u *coordinator) unreplacedCandidate(r *update.Published) error {
	if r.Development == nil {
		return u.unreplaced(r.Manifest)
	}
	// A rollback can have a lower build number, but must still replace every active split service.
	target, err := u.Target()
	if err != nil {
		return err
	}
	self, _ := u.Self()
	return Unreplaced(r.Manifest, target, self, u.Services)
}

func (u *coordinator) RunDevelopment(ctx context.Context, operation string, input map[string]any, result any, resume func()) error {
	cfg := u.developmentRequestConfig()
	u.Mu.Lock()
	gen := u.OpGen
	u.Mu.Unlock()
	report := func(p update.DevelopmentProgress) {
		u.Mu.Lock()
		defer u.Mu.Unlock()
		if u.OpGen == gen && u.State == p.Phase {
			u.developmentProgress = &p
		}
	}
	if err := u.DevRun(ctx, cfg, filepath.Join(u.Dir, "development"), operation, input, result, resume, report); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		u.Mu.Lock()
		step := ""
		if p := u.developmentProgress; p != nil && u.OpGen == gen && update.DevelopmentStep(operation, p.Step).Phase == p.Phase {
			step = p.Step
		}
		u.Mu.Unlock()
		return DevelopmentRunError(operation, step, err)
	}
	return nil
}

func (u *coordinator) StartDevelopmentPhase(p update.DevelopmentProgress, legacyProgress string) {
	u.Mu.Lock()
	u.startDevelopmentPhaseLocked(p, legacyProgress)
	u.Mu.Unlock()
	u.BroadcastStatus()
}

func (u *updateState) startDevelopmentPhaseLocked(p update.DevelopmentProgress, legacyProgress string) {
	u.setLocked(p.Phase, legacyProgress, "")
	u.developmentProgress, u.developmentStarted = &p, time.Now()
}

// QuiesceDevelopmentWriters pauses the writers a snapshot must not see moving.
// With hub.json's quiesce/resume hooks the helper runs them itself; otherwise
// the hub pauses itself: request writes, the built-in child manager and the
// background writers, then checks both databases with backup.Quiesced rules.
// The returned resume always runs, including after a partial pause.
func (u *coordinator) QuiesceDevelopmentWriters(ctx context.Context, cfg update.DevelopmentBackupConfig) (func(), error) {
	if err := u.developmentQuiesceError(cfg); err != nil {
		return nil, err
	}
	if cfg.ExternalQuiesce() {
		return func() {}, nil
	}
	if !u.hub.Config().AssistantStartsBuiltin {
		return nil, i18n.Err("hub-selfupdate.err_development_topology")
	}
	if err := u.hub.Writers.PauseAll(ctx); err != nil {
		return nil, i18n.Err("hub-selfupdate.err_development_quiesce", i18n.Args{"error": i18n.Localize(err, u.hub.Lang())})
	}
	resumed := false
	resume := func() {
		if resumed {
			return
		}
		resumed = true
		u.hub.Writers.Resume()
	}
	if err := u.waitDevelopmentQuiesced(ctx); err != nil {
		resume()
		return nil, i18n.Err("hub-selfupdate.err_development_quiesce", i18n.Args{"error": i18n.Localize(err, u.hub.Lang())})
	}
	return resume, nil
}

// waitDevelopmentQuiesced checks the databases the snapshot dumps with the
// backup command's own Quiesced rules, after giving the manager's connections a
// moment to close. Only this hub's pool sessions count as its own.
func (u *coordinator) waitDevelopmentQuiesced(ctx context.Context) error {
	pids, ok := u.hub.Store().(interface{ BackendPIDs() []int32 })
	if !ok {
		return nil // no real database in this hub (tests): nothing to verify
	}
	if !u.hub.Config().Present {
		return errors.New("the hub has no database connection to verify")
	}
	return WaitDevelopmentQuiesced(ctx, u.hub.Config().Dir, u.hub.Config().DatabaseURL, pids.BackendPIDs)
}

func (u *coordinator) CheckDevelopment(ctx context.Context) (*update.Published, error) {
	r, err := u.resolveDevelopment(ctx)
	if err != nil {
		return nil, err
	}
	var preflight PreflightResult
	// Resolve-time floors give a read-only client preview before the binary exists; the built export rechecks.
	if u.candidateNewer(r) && update.DevelopmentPreflightEligible(r) {
		preflight = u.CandidatePreflight(ctx, r, "")
	}
	if err := u.AdmitUpdate(); err != nil {
		return nil, err
	}
	u.Mu.Lock()
	if !u.UpdateActiveLocked() {
		u.discardDevelopmentStageLocked(r)
		u.Release, u.blocked, u.LastCheck = r, nil, time.Now()
		u.SetPreflightLocked(r, preflight)
	}
	u.Mu.Unlock()
	return r, nil
}

func (u *coordinator) resolveDevelopment(ctx context.Context) (*update.Published, error) {
	if err := u.developmentUnavailableErr(); err != nil {
		return nil, err
	}
	var candidate update.DevelopmentCandidate
	err := u.RunDevelopment(ctx, "resolve", nil, &candidate, nil)
	if err != nil || !devicewire.ValidDevelopmentCommit(candidate.Commit) {
		return nil, i18n.Err("hub-selfupdate.err_resolve_latest")
	}
	number := update.DevelopmentNumber(u.hub.Build().Number)
	m := update.DevelopmentManifest(&candidate, number, u.hub.Build().Edition.Marker())
	r := &update.Published{Manifest: m, Development: &candidate}
	u.Mu.Lock()
	r = RetainDevelopmentAttempt(r, u.Release, u.Settings.History)
	u.Mu.Unlock()
	return r, nil
}

// developmentReleaseURL is the release source a development build goes on with.
func (u *coordinator) developmentReleaseURL() string {
	source := u.hub.Source()
	if source.URL == "" && source.URLErr == nil && !u.hub.Config().PrivateOnly {
		// The first Web development build can also start from a hub with no release source.
		return OfficialReleaseUpdateURL
	}
	return source.URL
}

func (u *coordinator) preflightDevelopment(ctx context.Context) error {
	cfg := u.developmentRequestConfig()
	u.StartDevelopmentPhase(update.DevelopmentStep("preflight", "preflight"), "")
	return u.checkBackupBeforePause(ctx, cfg.Backup)
}

func (u *coordinator) checkBackupBeforePause(ctx context.Context, cfg update.DevelopmentBackupConfig) error {
	if err := u.developmentTopology(); err != nil {
		return err
	}
	// Immutable package pointers belong to the release publisher. Do not alter it
	// or silently leave development nodes on the previous release.
	if info, err := os.Lstat(identity.NodeBinaryDir()); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("node package directory is publisher-managed; configure a dedicated development installation")
	}
	if err := u.developmentQuiesceError(cfg); err != nil {
		return err
	}
	return u.RunDevelopment(ctx, "preflight", map[string]any{
		"runtime": u.hub.Config().Dir, "hub_database": u.hub.Config().DatabaseURL,
	}, &struct{}{}, nil)
}

func (u *coordinator) backupDevelopment(ctx context.Context, r *update.Published, target string) (*update.DevelopmentBackup, error) {
	policy, err := installupgrade.PublishedHubPolicy()
	if err != nil {
		return nil, err
	}
	u.Mu.Lock()
	updatedAt := u.currentUpdatedAtLocked()
	cfg := u.DevelopmentBackupConfigLocked()
	if u.attempt != nil && u.attempt.cancelling {
		u.Mu.Unlock()
		return nil, context.Canceled
	}
	u.startDevelopmentPhaseLocked(update.DevelopmentStep("backup", "preflight"), "")
	u.Mu.Unlock()
	u.BroadcastStatus()
	programs, err := RecoveryPrograms(target)
	if err != nil {
		return nil, DevelopmentPhaseError("backup", "preflight")
	}
	var saved update.DevelopmentBackup
	// The hub's own writers pause around every dump and the file archive; with
	// hub.json's hooks the helper does it instead.
	if cfg.Builtin {
		// Idle waiting and the build may have outlived the first check.
		if err := u.checkBackupBeforePause(ctx, cfg); err != nil {
			return nil, err
		}
		u.StartDevelopmentPhase(update.DevelopmentStep("backup", "quiesce"), "")
	}
	resume, err := u.QuiesceDevelopmentWriters(ctx, cfg)
	if err != nil {
		return nil, DevelopmentPhaseError("backup", "quiesce")
	}
	defer resume()
	PrepareRuntimeReusedToolsForBackup(u.hub.Config().Dir, cfg.Builtin)
	input := map[string]any{
		"runtime": u.hub.Config().Dir, "candidate": r.Development, "hub_database": u.hub.Config().DatabaseURL,
		"from_version": u.hub.Version(), "from_commit": u.hub.Build().Commit, "from_build": u.hub.Build().Number,
		"from_updated_at": updatedAt, "platform": runtime.GOOS + "-" + runtime.GOARCH,
		"executables": programs, "node_directory": identity.NodeBinaryDir()}
	if len(policy) != 0 {
		input["from_hub_preflight"] = policy
	}
	err = u.RunDevelopment(BackupContext(ctx, u.hub.Config().Dir, cfg.Builtin), "backup", input, &saved, resume)
	if err != nil {
		return nil, err
	}
	resume()
	u.Mu.Lock()
	u.Settings.DevelopmentBackup = &saved
	err = u.saveLocked(ctx)
	u.Mu.Unlock()
	if err != nil {
		return nil, DevelopmentPhaseError("backup", "")
	}
	return &saved, nil
}

// The Hub owns its child and can pause its writers. Independent assistants have their own update path.
func (u *coordinator) developmentTopology() error {
	if !u.hub.Config().AssistantStartsBuiltin {
		return i18n.Err("hub-selfupdate.err_development_topology")
	}
	return nil
}

// DetachDevelopmentWeb makes the newly embedded Web authoritative. Keep a local
// override with the same transaction so rollback restores the old UI too.
func (u *coordinator) DetachDevelopmentWeb(p *update.Pending) error {
	return update.DetachDevelopmentWeb(u.Dir, filepath.Join(u.hub.Config().Dir, "web"), p)
}

func (u *coordinator) discardDevelopmentStageLocked(next *update.Published) {
	previous := u.Release
	if previous != nil && previous.Development != nil && previous.Source != "" && !SameCandidate(previous, next) &&
		!u.AdoptionUnresolved() && !update.HasPendingRecovery(u.Dir) {
		u.RemoveDownloads(u.StagedDir(previous.Manifest.Build))
	}
}

// Both the handover and every download consult the installed identity. A check,
// a staged build, or an unresolved adoption can never authorize distribution.
func (u *coordinator) ConfirmedDevelopment() (*devicewire.DevelopmentTarget, bool) {
	return u.confirmedTarget(u.Dir, u.hub.Version(), u.hub.Build())
}

func (u *updateState) confirmedTarget(dir, version string, build update.Build) (*devicewire.DevelopmentTarget, bool) {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	if update.AdoptionUnresolved(dir) {
		return nil, true
	}
	if !strings.HasPrefix(version, "web-dev-") {
		return nil, false
	}
	installed := devicewire.DevelopmentBuild(build.Commit, version, build.Number)
	if !u.Confirmed.Load() || !u.Loaded || !installed.Valid() || slices.Contains(u.Settings.DevelopmentBad, installed.Commit) {
		return nil, true
	}
	if receipt := u.Settings.ConfirmedDevelopment; receipt != nil && *receipt == installed {
		return &installed, false
	}
	// An earlier Hub wrote history without a separate receipt. A rollback
	// can also restore the previous binary after its successor wrote history.
	for i := len(u.Settings.History) - 1; i >= 0; i-- {
		r := u.Settings.History[i]
		if r.Source == "web-dev" && r.Commit == installed.Commit && r.ToVersion == installed.Version && r.ToBuild == installed.Build {
			if r.Result == "updated" && r.Reason == "" {
				return &installed, false
			}
			break
		}
	}
	return nil, true
}

func (u *coordinator) PackageStore() string { return DevelopmentPackageStore(u.Dir) }

func (u *coordinator) PublishedBuild() *devicewire.DevelopmentTarget {
	if u.hub.Build().Channel != update.Release || !u.IsConfirmed() || u.AdoptionUnresolved() {
		return nil
	}
	t := devicewire.PublishedBuild(u.hub.Build().Commit, u.hub.Version(), u.hub.Build().Number)
	if !t.ValidPublished() {
		return nil
	}
	return &t
}
