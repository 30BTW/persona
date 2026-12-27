package updateprogram

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// Begin starts an update the user asked for; now skips waiting for idle ("Update now" in the second confirmation).
func (u *coordinator) Begin(ctx context.Context, now bool) error {
	return u.BeginTarget(ctx, now, "", "")
}

func (u *coordinator) BeginTarget(ctx context.Context, now bool, target, token string) error {
	if err := u.AdmitUpdate(); err != nil {
		return err
	}
	if !u.hub.SelfUpdates() && !(u.selectedDevelopment() && u.DevelopmentAvailable()) {
		return u.WhyNot()
	}
	u.Mu.Lock()
	if u.Checking {
		u.Mu.Unlock()
		return ErrUpdateBusy
	}
	if u.UpdateActiveLocked() {
		if token != "" {
			u.Mu.Unlock()
			return ErrUpdateBusy
		}
		if now {
			u.Now = true
			u.NowBy = u.hub.Requester(ctx)
		}
		u.Mu.Unlock()
		return nil
	}
	if u.AdoptionUnresolved() {
		u.Mu.Unlock()
		return i18n.Err("hub-selfupdate.err_development_recovery")
	}
	var approval *Approval
	if token != "" || u.candidateBlockedLocked(u.Release) {
		if token == "" || token != u.confirmationTokenLocked() {
			u.Mu.Unlock()
			return ErrUpgradePreflight
		}
		approval = u.ClientConfirmation
	}
	if target == "latest" && u.developmentLocked() && approval == nil {
		u.Running, u.Now = true, now
		u.NowBy = Requester{}
		u.OpGen++
		u.ReserveDevelopmentLocked(ctx)
		resolveCtx := u.attempt.ctx
		u.setLocked("resolving", "", "")
		u.Mu.Unlock()
		u.BroadcastStatus()
		go u.installLatestDevelopment(ctx, resolveCtx)
		return nil
	}
	r := u.Release
	if !u.candidateNewer(r) && !(approval != nil && r.Development != nil && r.Development.BackupID != "") {
		u.Mu.Unlock()
		return ErrNoUpdate
	}
	if r.Development == nil {
		// Service discovery can wait for systemctl/plutil. Keep status/settings
		// responsive, then verify the selection before reserving this object.
		u.Mu.Unlock()
		err := u.unreplaced(r.Manifest)
		u.Mu.Lock()
		if u.Checking || u.Release != r || u.AdoptionUnresolved() {
			u.Mu.Unlock()
			return ErrUpdateBusy
		}
		if u.UpdateActiveLocked() {
			u.Mu.Unlock()
			// Discovery began before this attempt existed. Its interruption
			// consent cannot be transferred to the newly accepted operation.
			return ErrUpdateBusy
		}
		if err != nil {
			u.Mu.Unlock()
			return err
		}
	}
	// Reserve the selected object before returning, so a settings write or second
	// trigger cannot change the candidate between acceptance and goroutine start.
	if approval != nil {
		if approval != u.ClientConfirmation || u.confirmationTokenLocked() != token {
			u.Mu.Unlock()
			return ErrUpgradePreflight
		}
		approval.Spend()
	}
	u.Running = true
	u.NowBy = Requester{}
	u.OpGen++
	state := "downloading"
	if r.Development != nil {
		u.ReserveDevelopmentLocked(ctx)
		if r.Source == "" {
			state = "building"
		}
	}
	u.setLocked(state, "", "")
	u.Now = now
	u.Mu.Unlock()
	go Install(ctx, u.InstallDeps(), r, false, approval)
	return nil
}

// The reservation spans resolution and the build, so later checks cannot change its input.
func (u *coordinator) installLatestDevelopment(ctx, resolveCtx context.Context) {
	started := time.Now()
	r, err := u.resolveDevelopment(resolveCtx)
	u.Mu.Lock()
	if u.attempt.cancelling {
		u.recordCancelledLocked(ctx, HistoryRecord{FromVersion: u.hub.Version(), Source: "web-dev", Started: started})
	} else if err == nil {
		u.discardDevelopmentStageLocked(r)
		u.CarryPreflightLocked(r)
		u.Release, u.blocked, u.LastCheck = r, nil, time.Now()
		if u.candidateNewer(r) {
			u.Mu.Unlock()
			Install(ctx, u.InstallDeps(), r, false, nil)
			return
		}
		u.setLocked("idle", "", "")
	} else {
		u.setLocked("failed", "", i18n.Localize(err, u.hub.Lang()))
	}
	u.finishDevelopmentLocked()
	u.Running, u.Now = false, false
	u.Mu.Unlock()
	u.BroadcastStatus()
}

// Install is one update: download, verify, wait for idle, swap, restart. It returns only when it did not restart.
func (u *coordinator) Install(ctx context.Context, auto bool) {
	if u.AdmitUpdate() != nil {
		return
	}
	u.Mu.Lock()
	if u.UpdateActiveLocked() || u.AdoptionUnresolved() || u.Checking || u.Release == nil || u.candidateBlockedLocked(u.Release) {
		u.Mu.Unlock()
		return
	}
	u.Running = true
	u.NowBy = Requester{}
	u.OpGen++
	r := u.Release
	if r.Development != nil {
		u.ReserveDevelopmentLocked(ctx)
	}
	u.Mu.Unlock()
	Install(ctx, u.InstallDeps(), r, auto, nil)
}

// InstallDeps is what one update needs from the updater and the running hub.
func (u *coordinator) InstallDeps() InstallDeps {
	return InstallDeps{
		Prepare: u.PrepareDeps(), Switch: u.switchDeps, Version: u.hub.Version(), Lang: u.hub.Lang,
		SigningConfig: u.nodeSigningConfigPath(), IdleEvery: u.IdleEvery, MaxWait: u.ManualIdle,
		Cancellable: func(parent context.Context) context.Context {
			u.Mu.Lock()
			defer u.Mu.Unlock()
			if u.attempt != nil {
				return u.attempt.ctx
			}
			return parent
		},
		Built: func(r *update.Published) { u.Mu.Lock(); u.Release = r; u.Mu.Unlock() },
		Judge: u.judgePreflight,
		ShowBusy: func(shown []BusyItem) (now, autoOn bool) {
			u.Mu.Lock()
			defer u.Mu.Unlock()
			u.Busy = shown
			return u.Now, u.autoLocked()
		},
		AutoOn: func() bool { u.Mu.Lock(); defer u.Mu.Unlock(); return u.autoLocked() },
		Status: u.setState, Failed: u.installFailed,
		Admit: u.AdmitUpdate, Check: u.CandidatePreflight, Busy: u.hub.Activity.Busy, RefusalBusy: u.hub.Activity.RefusalBusy, Backup: u.backupDevelopment,
		CheckIdle: func() error {
			if u.ForceRequested() {
				return nil
			}
			return u.hub.Activity.CheckIdle(false)
		},
	}
}

// judgePreflight records what the check before a switch found. When approval does not allow that, the update ends in
// the same hold of the lock and its release is offered again.
func (u *coordinator) judgePreflight(ctx context.Context, r *update.Published, found PreflightResult, approval *Approval, auto bool) (proto.HubUpgradeRisk, bool) {
	u.Mu.Lock()
	selection := r
	if SameCandidate(u.Release, r) {
		selection = u.Release
	}
	risk := u.SetPreflightLocked(selection, found)
	if approval.Allows(risk, u.ClientConfirmation, auto) {
		u.Mu.Unlock()
		return risk, false
	}
	if r.Development == nil {
		u.RemoveDownloads(u.StagedDir(r.Manifest.Build))
	}
	u.Release = selection
	u.finishDevelopmentLocked()
	u.Running, u.Now, u.Busy, u.NowBy = false, false, nil, Requester{}
	u.setLocked("available", "", "")
	u.Mu.Unlock()
	u.BroadcastStatus()
	if auto {
		u.NoteHeld(ctx)
	}
	return risk, true
}

func (u *coordinator) installFailed(ctx context.Context, r *update.Published, record HistoryRecord, err error, retained bool) {
	u.Mu.Lock()
	// Finish this attempt's history before a phone sees the failure or starts another install.
	// A failed snapshot still needs its real error and recovery instructions.
	if u.attempt != nil && u.attempt.cancelling && !retained && (u.State != "backing_up" || errors.Is(err, context.Canceled)) {
		u.recordCancelledLocked(ctx, record)
	} else {
		u.recordLocked(ctx, record)
		u.setLocked("failed", "", record.Reason)
	}
	u.finishDevelopmentLocked()
	u.Running, u.Now = false, false
	u.Busy = nil
	if r.Development != nil && (r.Development.BackupID != "" || u.Release != nil && u.Release.Source != "") {
		u.Release = nil
		if u.ClientConfirmation != nil {
			u.SetPreflightLocked(nil, PreflightResult{})
		}
	}
	u.Mu.Unlock()
	u.BroadcastStatus()
}

// switchDeps is what a switch needs from the updater and the running hub.
func (u *coordinator) switchDeps(started time.Time, auto bool) SwitchDeps {
	d := SwitchDeps{
		Rollback: u.RollbackDeps(), Self: u.Self,
		From: update.Pending{FromVersion: u.hub.Version(), FromBuild: u.hub.Build().Number, Started: started, Online: u.hub.Activity.OnlineNodes(), Auto: auto,
			HealthURL: HealthURL(u.hub.Config().Listen)},
		Claim: u.claimDevelopmentAdoption, Recorded: u.BroadcastStatus,
		PrepareControlled: u.PrepareControlled, ClearProgress: u.clearControlledProgress,
		QuiesceWait: DevelopmentQuiesceWait, PauseWriters: u.hub.Writers.PauseForSwitch, PauseAll: u.hub.Writers.PauseAll,
		AskAssistant: u.askBeforeAssistantStops, Resume: u.hub.Writers.Resume, DetachWeb: u.DetachDevelopmentWeb,
		SwitchControlled: u.switchControlled, Restarting: func() { u.Set("restarting", "", "") }, StartWatch: u.StartWatch,
		ConfirmIdle: func() error {
			if !u.ForceRequested() && u.hub.Activity.CheckIdle(true) != nil {
				return ErrUpdateBusy
			}
			return nil
		},
	}
	if u.Handover != nil {
		d.Handover = func(ctx context.Context, run string, build int64) (refusal, err error) {
			return u.FrontWait.Handover(func() error { return u.Handover(ctx, run, build) })
		}
	}
	return d
}

// PrepareDeps is what staging the selected release needs from the updater.
func (u *coordinator) PrepareDeps() PrepareDeps {
	return PrepareDeps{
		Dir: u.Dir, ConfigDir: u.hub.Config().Dir, Client: u.Client, Logf: u.hub.Logf, Target: u.Target, Self: u.Self,
		Unreplaced: u.unreplacedCandidate, InstallSource: u.InstallSource, SourceMoved: u.offerMoved, UpdatesNodes: u.NodesEnabled,
		Downloading: func(name string) { u.Set("downloading", name, "") },
		CheckBackup: u.preflightDevelopment, StartPhase: u.StartDevelopmentPhase,
		RunHelper: func(ctx context.Context, operation string, input map[string]any, result any) error {
			return u.RunDevelopment(ctx, operation, input, result, nil)
		},
		Platforms: u.hub.ComputerPlatforms, ManagerPlatforms: u.hub.ManagerPlatforms,
		ReleaseURL: u.developmentReleaseURL, Hold: u.developmentHold,
	}
}

// offerMoved offers now, the release src serves since the check, as a check would.
func (u *coordinator) offerMoved(src Source, now *update.Published) {
	blocked := u.unreplaced(now.Manifest)
	u.Mu.Lock()
	u.LastCheck = time.Now()
	u.CarryPreflightLocked(now)
	u.Release, u.ReleaseRead, u.blocked = now, u.LastCheck, blocked
	u.Mu.Unlock()
	u.noteBehind(src, now.Manifest)
}

// StagedDir is where the update to build downloads its files: the hub's binary, the node binaries in nodes/ and the
// programs in programs/ (docs/operations/hub-update.md "Updating").
func (u *coordinator) StagedDir(build int64) string { return StagedDir(u.Dir, build) }

// RemoveDownloads removes an update's downloads once nothing reads them any more: after the update failed, was
// confirmed (its node binaries are in NodeBinaryDir by then) or went back. Each one is tens to hundreds of MB.
func (u *coordinator) RemoveDownloads(staged string) {
	RemoveDownloads(staged, u.hub.Logf)
}

// PruneDownloads removes the downloads of every update but the one to build keep (0: none) when the hub starts: one
// that went back through the watchdog or the edge (both start the old build, which never knew of it), one a stop
// cut short, and those an older build left. Only <build>/ directories go; the markers and logs beside them stay.
func (u *coordinator) PruneDownloads(keep int64) {
	PruneDownloads(u.Dir, keep, u.RemoveDownloads, u.hub.Logf)
}

func (u *coordinator) nodeSigningConfigPath() string {
	if dir := u.hub.Config().Dir; dir != "" {
		return filepath.Join(dir, update.MacSignFile)
	}
	return update.MacSignPath()
}

// askBeforeAssistantStops is the last question to the built-in assistant's own computers, before the update stops it.
func (u *coordinator) askBeforeAssistantStops() error {
	if u.ForceRequested() {
		return nil
	}
	return u.hub.Activity.CheckAssistantIdle()
}

func (u *coordinator) NodesEnabled() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	if !u.Loaded {
		ctx, cancel := context.WithTimeout(context.Background(), UpdateRequestLimit)
		defer cancel()
		if err := u.loadLocked(ctx); err != nil {
			return false // An unread persisted choice must never enable deployment.
		}
	}
	return u.nodesEnabledLocked()
}

// nodesEnabledLocked is also used by the view while holding the updater lock.
func (u *coordinator) nodesEnabledLocked() bool {
	if u.Settings.AutoUpdateNodes != nil {
		return *u.Settings.AutoUpdateNodes
	}
	return u.hub.Config().AutoUpdateNodes
}

func (u *coordinator) developmentBackupReadErr() error {
	if !u.selectedDevelopment() {
		return i18n.Err("hub-selfupdate.err_development_config")
	}
	return u.developmentUnavailableErr()
}

func (u *coordinator) DevelopmentBackups(ctx context.Context) ([]update.DevelopmentVersion, error) {
	if err := u.developmentBackupReadErr(); err != nil {
		return nil, err
	}
	var out struct {
		Backups []update.DevelopmentVersion `json:"backups"`
	}
	if err := u.RunDevelopment(ctx, "backups", map[string]any{"runtime": u.hub.Config().Dir}, &out, nil); err != nil {
		return nil, err
	}
	if out.Backups == nil {
		out.Backups = []update.DevelopmentVersion{}
	}
	return out.Backups, nil
}

func (u *coordinator) browseDevelopmentBackup(ctx context.Context, operation, path, id string, out any) error {
	if err := u.developmentBackupReadErr(); err != nil {
		return err
	}
	input := map[string]any{"runtime": u.hub.Config().Dir, "path": path}
	if operation == "backup_scope" {
		input["hub_database"] = u.hub.Config().DatabaseURL
		if path == "" {
			target, err := u.Target()
			if err != nil {
				return i18n.Err("http-status.conflict")
			}
			programs, err := RecoveryPrograms(target)
			if err != nil {
				return i18n.Err("http-status.conflict")
			}
			input["executables"], input["node_directory"], input["from_version"] = programs, identity.NodeBinaryDir(), u.hub.Version()
		}
	} else {
		input["backup_id"] = id
	}
	cfg := u.developmentRequestConfig()
	if err := u.DevRun(ctx, cfg, filepath.Join(u.Dir, "development"), operation, input, out, nil, nil); err != nil {
		return i18n.Err("http-status.conflict")
	}
	return nil
}

// Explicit program rollback uses the same installer, idle wait and confirmation.
// Database dumps and history archives are never inputs to installation.
func (u *coordinator) BeginDevelopmentRestore(ctx context.Context, id string) error {
	if err := u.AdmitUpdate(); err != nil {
		return err
	}
	u.Mu.Lock()
	if !u.developmentLocked() {
		u.Mu.Unlock()
		return i18n.Err("hub-selfupdate.err_development_config")
	}
	if err := u.developmentUnavailableErr(); err != nil {
		u.Mu.Unlock()
		return err
	}
	if u.Checking || u.UpdateActiveLocked() {
		u.Mu.Unlock()
		return ErrUpdateBusy
	}
	if u.AdoptionUnresolved() {
		u.Mu.Unlock()
		return i18n.Err("hub-selfupdate.err_development_recovery")
	}
	u.Checking = true // reserves source and candidate while reading snapshot metadata
	u.OpGen++
	u.Mu.Unlock()
	versions, err := u.DevelopmentBackups(ctx)
	u.Mu.Lock()
	defer u.Mu.Unlock()
	u.Checking = false
	if err != nil {
		return err
	}
	var chosen *update.DevelopmentVersion
	for i := range versions {
		if versions[i].ID == id {
			chosen = &versions[i]
			break
		}
	}
	if chosen == nil {
		return i18n.Err("hub-selfupdate.err_development_backup")
	}
	prev := u.Settings.DevelopmentAuto
	u.Settings.DevelopmentAuto = false
	if err := u.saveLocked(ctx); err != nil {
		u.Settings.DevelopmentAuto = prev
		return err
	}
	r := &update.Published{
		Manifest:    &update.Manifest{Version: chosen.Version, Build: chosen.Build, Commit: chosen.Commit, Edition: u.hub.Build().Edition.Marker()},
		Development: &update.DevelopmentCandidate{Branch: "main", Commit: chosen.Commit, BackupID: chosen.ID, UpdatedAt: chosen.UpdatedAt},
	}
	u.discardDevelopmentStageLocked(r)
	u.CarryPreflightLocked(r)
	u.Release = r
	u.Running, u.Now = true, false
	u.NowBy = Requester{}
	u.OpGen++
	u.ReserveDevelopmentLocked(ctx)
	u.setLocked("applying_backup", "", "")
	go Install(ctx, u.InstallDeps(), r, false, nil)
	return nil
}

// Stable and beta are two GitHub feeds, not different names for web-dev.
// The latter is an operator-configured private source and remains unchanged.
func (u *updateState) betaLocked() bool { return u.Settings.Source == update.ChannelBeta }

func (u *updateState) channelLocked() string {
	if u.betaLocked() {
		return update.ChannelBeta
	}
	return update.ChannelStable
}

func (u *updateState) SelectedBeta() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.betaLocked()
}

type releaseTarget struct {
	channel  string
	beta     bool
	cacheDir string
	source   Source
}

// releaseSourceLocked chooses the feed for one release operation with u.Mu held.
// For beta it returns the pointer feed whose manifest identifies the immutable
// prerelease tag, so later prereleases cannot change files after a check.
func (u *coordinator) releaseSourceLocked() (Source, error) {
	s := u.hub.Source()
	if !u.betaLocked() || s.URL == "" {
		return s, nil
	}
	feed, err := update.BetaFeed(s.URL)
	if err != nil {
		return Source{}, err
	}
	s.URL = feed
	return s, nil
}

// releaseTargetLocked snapshots the selected release channel, feed source, and
// Android cache subdirectory atomically under u.Mu.
func (u *coordinator) releaseTargetLocked() (releaseTarget, error) {
	t := releaseTarget{
		channel: u.channelLocked(),
		beta:    u.betaLocked(),
	}
	if t.beta {
		t.cacheDir = "beta"
	}
	s, err := u.releaseSourceLocked()
	if err != nil {
		return t, err
	}
	t.source = s
	return t, nil
}

func (u *coordinator) releaseTarget() (releaseTarget, error) {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return u.releaseTargetLocked()
}

// InstallSource keeps both the hub and the optional node packages on the same
// immutable beta tag after a candidate was selected.
func (u *coordinator) InstallSource(m *update.Manifest) (Source, error) {
	u.Mu.Lock()
	beta := u.betaLocked()
	s, err := u.releaseSourceLocked()
	u.Mu.Unlock()
	if err != nil || !beta || s.URL == "" {
		return s, err
	}
	pinned := update.BetaReleaseBase(s.URL, m)
	if pinned == "" {
		return Source{}, errInvalidBetaVersion
	}
	s.URL = pinned
	return s, nil
}

var errInvalidBetaVersion = i18n.Err("hub-selfupdate.err_beta_channel")
