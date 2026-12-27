package hub

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// developmentView is an alias of the updateprogram wire shape (same JSON tags/contract).
type developmentView = updateprogram.DevelopmentView

// Installation time is recorded by confirmation, never inferred from a build or Git date.
// Caller holds u.mu.
func (u *coordinator) currentUpdatedAtLocked() string {
	return updateprogram.CurrentUpdatedAt(u.settings.History, u.hub.Version(), u.hub.Build().Number)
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
	return updateprogram.DevelopmentQuiesceError(bc, u.hub.Config().Present, u.hub.Config().Dir)
}

func (u *coordinator) developmentUnavailableErr() error {
	return updateprogram.DevelopmentAvailabilityError(u.hub.Config().Present, u.hub.Build().Channel, runtime.GOOS,
		func() error {
			var bc update.DevelopmentBackupConfig
			if c := u.developmentConfig(); c != nil {
				bc = c.Backup
			}
			return u.developmentQuiesceError(bc)
		}, u.developmentTopology)
}

// developmentAvailable: the hub can prepare Web development updates. The hub
// pauses its own writers for the snapshot by default (quiesceDevelopmentWriters)
// when only the hub and built-in manager are snapshotted; hub.json's
// quiesce/resume hooks are an optional override and are required as a pair
// whenever extra databases, extra roots or another local manager are present.
// The topology check is part of availability so the Web UI does not offer a
// channel that its first check would refuse.
func (u *coordinator) developmentAvailable() bool {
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

// developmentBackupConfigLocked is the snapshot configuration in effect: the
// folder chosen in the Web UI (which may be the recommended one an operator
// chose over hub.json's), else hub.json's, else the recommended one under the
// runtime's update/ directory; the chosen retention, else three. Builtin says
// the hub itself pauses the writers. Caller holds u.mu.
func (u *coordinator) developmentBackupConfigLocked() update.DevelopmentBackupConfig {
	var c update.DevelopmentBackupConfig
	if u.hub.Config().Present && u.hub.Config().Development != nil {
		c = u.hub.Config().Development.Backup
	}
	return updateprogram.ResolveDevelopmentBackupConfig(c, u.hub.Config().Dir, u.hub.Config().Present, u.settings.DevelopmentBackupDirectory, u.settings.DevelopmentBackupRetain)
}

// developmentRequestConfig is what one helper phase receives, with the snapshot
// settings resolved.
func (u *coordinator) developmentRequestConfig() *update.DevelopmentConfig {
	u.mu.Lock()
	defer u.mu.Unlock()
	return &update.DevelopmentConfig{Backup: u.developmentBackupConfigLocked()}
}

func (u *updateState) developmentLocked() bool { return u.settings.Source == "web-dev" }

func (u *coordinator) adoptionUnresolved() bool {
	return update.AdoptionUnresolved(u.dir)
}

func (u *updateState) autoLocked() bool {
	if u.developmentLocked() {
		return u.settings.DevelopmentAuto
	}
	return u.settings.AutoEnabled()
}

func (u *updateState) selectedDevelopment() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.developmentLocked()
}

func (u *coordinator) candidateNewer(r *update.Published) bool {
	return updateprogram.CandidateNewer(r, u.hub.Build())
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
	target, err := u.target()
	if err != nil {
		return err
	}
	self, _ := u.self()
	return updateprogram.Unreplaced(r.Manifest, target, self, u.services)
}

func (u *coordinator) runDevelopment(ctx context.Context, operation string, input map[string]any, result any, resume func()) error {
	cfg := u.developmentRequestConfig()
	u.mu.Lock()
	gen := u.opGen
	u.mu.Unlock()
	report := func(p update.DevelopmentProgress) {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.opGen == gen && u.state == p.Phase {
			u.developmentProgress = &p
		}
	}
	if err := u.devRun(ctx, cfg, filepath.Join(u.dir, "development"), operation, input, result, resume, report); err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		u.mu.Lock()
		step := ""
		if p := u.developmentProgress; p != nil && u.opGen == gen && update.DevelopmentStep(operation, p.Step).Phase == p.Phase {
			step = p.Step
		}
		u.mu.Unlock()
		return updateprogram.DevelopmentRunError(operation, step, err)
	}
	return nil
}

func (u *coordinator) startDevelopmentPhase(p update.DevelopmentProgress, legacyProgress string) {
	u.mu.Lock()
	u.startDevelopmentPhaseLocked(p, legacyProgress)
	u.mu.Unlock()
	u.broadcastStatus()
}

func (u *updateState) startDevelopmentPhaseLocked(p update.DevelopmentProgress, legacyProgress string) {
	u.setLocked(p.Phase, legacyProgress, "")
	u.developmentProgress, u.developmentStarted = &p, time.Now()
}

// quiesceDevelopmentWriters pauses the writers a snapshot must not see moving.
// With hub.json's quiesce/resume hooks the helper runs them itself; otherwise
// the hub pauses itself: request writes, the built-in child manager and the
// background writers, then checks both databases with backup.Quiesced rules.
// The returned resume always runs, including after a partial pause.
func (u *coordinator) quiesceDevelopmentWriters(ctx context.Context, cfg update.DevelopmentBackupConfig) (func(), error) {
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
	return updateprogram.WaitDevelopmentQuiesced(ctx, u.hub.Config().Dir, u.hub.Config().DatabaseURL, pids.BackendPIDs)
}

func (u *coordinator) checkDevelopment(ctx context.Context) (*update.Published, error) {
	r, err := u.resolveDevelopment(ctx)
	if err != nil {
		return nil, err
	}
	var preflight preflightResult
	// Resolve-time floors give a read-only client preview before the binary exists; the built export rechecks.
	if u.candidateNewer(r) && update.DevelopmentPreflightEligible(r) {
		preflight = u.candidatePreflight(ctx, r, "")
	}
	if err := u.admitUpdate(); err != nil {
		return nil, err
	}
	u.mu.Lock()
	if !u.updateActiveLocked() {
		u.discardDevelopmentStageLocked(r)
		u.release, u.blocked, u.lastCheck = r, nil, time.Now()
		u.setPreflightLocked(r, preflight)
	}
	u.mu.Unlock()
	return r, nil
}

func (u *coordinator) resolveDevelopment(ctx context.Context) (*update.Published, error) {
	if err := u.developmentUnavailableErr(); err != nil {
		return nil, err
	}
	var candidate update.DevelopmentCandidate
	err := u.runDevelopment(ctx, "resolve", nil, &candidate, nil)
	if err != nil || !devicewire.ValidDevelopmentCommit(candidate.Commit) {
		return nil, i18n.Err("hub-selfupdate.err_resolve_latest")
	}
	number := update.DevelopmentNumber(u.hub.Build().Number)
	m := update.DevelopmentManifest(&candidate, number, u.hub.Build().Edition.Marker())
	r := &update.Published{Manifest: m, Development: &candidate}
	u.mu.Lock()
	r = updateprogram.RetainDevelopmentAttempt(r, u.release, u.settings.History)
	u.mu.Unlock()
	return r, nil
}

func (h *Hub) developmentManagerPlatforms(ctx context.Context) ([]string, error) {
	byManager := make(map[string]string)
	record := func(id, role, goos, arch string) {
		if role == bus.RoleManager && !h.builtinManager(id) && goos != "" && arch != "" {
			byManager[id] = goos + "-" + arch
		}
	}
	if store := h.busStore(); store != nil {
		identities, err := h.busIdentities(ctx, store)
		if err != nil {
			return nil, err
		}
		for _, identity := range identities {
			record(identity.ID, identity.Role, identity.OS, identity.Arch)
		}
	}
	for _, peer := range h.busRoster() {
		record(peer.ID, peer.Role, peer.OS, peer.Arch)
	}
	platforms := slices.AppendSeq([]string{}, maps.Values(byManager))
	slices.Sort(platforms)
	return slices.Compact(platforms), nil
}

// Build only this Hub and the platforms its registered computers last reported.
// Offline computers keep their platform; never-seen computers supply none yet.
func (h *Hub) developmentComputerPlatforms(allOwners bool) []string {
	platforms := []string{runtime.GOOS + "-" + runtime.GOARCH}
	for _, mc := range h.knownEntries() {
		if !allOwners && h.entryOwner(mc.ID) != h.devicesOwner() {
			continue
		}
		if m := h.machineByID(mc.ID); m != nil {
			s := m.snapshot()
			if s.OS != "" && s.Arch != "" {
				platforms = append(platforms, s.OS+"-"+s.Arch)
			}
		}
	}
	slices.Sort(platforms)
	return slices.Compact(platforms)
}

// developmentReleaseURL is the release source a development build goes on with.
func (u *coordinator) developmentReleaseURL() string {
	source := u.hub.Source()
	if source.URL == "" && source.URLErr == nil && !u.hub.Config().PrivateOnly {
		// The first Web development build can also start from a hub with no release source.
		return officialReleaseUpdateURL
	}
	return source.URL
}

func (u *coordinator) preflightDevelopment(ctx context.Context) error {
	cfg := u.developmentRequestConfig()
	u.startDevelopmentPhase(update.DevelopmentStep("preflight", "preflight"), "")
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
	return u.runDevelopment(ctx, "preflight", map[string]any{
		"runtime": u.hub.Config().Dir, "hub_database": u.hub.Config().DatabaseURL,
	}, &struct{}{}, nil)
}

func (u *coordinator) backupDevelopment(ctx context.Context, r *update.Published, target string) (*update.DevelopmentBackup, error) {
	policy, err := installupgrade.PublishedHubPolicy()
	if err != nil {
		return nil, err
	}
	u.mu.Lock()
	updatedAt := u.currentUpdatedAtLocked()
	cfg := u.developmentBackupConfigLocked()
	if u.attempt != nil && u.attempt.cancelling {
		u.mu.Unlock()
		return nil, context.Canceled
	}
	u.startDevelopmentPhaseLocked(update.DevelopmentStep("backup", "preflight"), "")
	u.mu.Unlock()
	u.broadcastStatus()
	programs, err := updateprogram.RecoveryPrograms(target)
	if err != nil {
		return nil, updateprogram.DevelopmentPhaseError("backup", "preflight")
	}
	var saved update.DevelopmentBackup
	// The hub's own writers pause around every dump and the file archive; with
	// hub.json's hooks the helper does it instead.
	if cfg.Builtin {
		// Idle waiting and the build may have outlived the first check.
		if err := u.checkBackupBeforePause(ctx, cfg); err != nil {
			return nil, err
		}
		u.startDevelopmentPhase(update.DevelopmentStep("backup", "quiesce"), "")
	}
	resume, err := u.quiesceDevelopmentWriters(ctx, cfg)
	if err != nil {
		return nil, updateprogram.DevelopmentPhaseError("backup", "quiesce")
	}
	defer resume()
	updateprogram.PrepareRuntimeReusedToolsForBackup(u.hub.Config().Dir, cfg.Builtin)
	input := map[string]any{
		"runtime": u.hub.Config().Dir, "candidate": r.Development, "hub_database": u.hub.Config().DatabaseURL,
		"from_version": u.hub.Version(), "from_commit": u.hub.Build().Commit, "from_build": u.hub.Build().Number,
		"from_updated_at": updatedAt, "platform": runtime.GOOS + "-" + runtime.GOARCH,
		"executables": programs, "node_directory": identity.NodeBinaryDir()}
	if len(policy) != 0 {
		input["from_hub_preflight"] = policy
	}
	err = u.runDevelopment(updateprogram.BackupContext(ctx, u.hub.Config().Dir, cfg.Builtin), "backup", input, &saved, resume)
	if err != nil {
		return nil, err
	}
	resume()
	u.mu.Lock()
	u.settings.DevelopmentBackup = &saved
	err = u.saveLocked(ctx)
	u.mu.Unlock()
	if err != nil {
		return nil, updateprogram.DevelopmentPhaseError("backup", "")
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

// detachDevelopmentWeb makes the newly embedded Web authoritative. Keep a local
// override with the same transaction so rollback restores the old UI too.
func (u *coordinator) detachDevelopmentWeb(p *update.Pending) error {
	return update.DetachDevelopmentWeb(u.dir, filepath.Join(u.hub.Config().Dir, "web"), p)
}

func (u *coordinator) discardDevelopmentStageLocked(next *update.Published) {
	previous := u.release
	if previous != nil && previous.Development != nil && previous.Source != "" && !updateprogram.SameCandidate(previous, next) &&
		!u.adoptionUnresolved() && !update.HasPendingRecovery(u.dir) {
		u.removeDownloads(u.stagedDir(previous.Manifest.Build))
	}
}
