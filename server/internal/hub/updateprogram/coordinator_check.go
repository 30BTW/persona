package updateprogram

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// Loop checks for releases (a minute after starting, then at the configured interval) and installs one when updating
// itself is on and the release is newer and not a build that went back. Each check first brings the Android app the
// phones update from to the release's (SyncAndroid): before, so an install's restart does not cut its download short.
func (u *coordinator) Loop(ctx context.Context) {
	timer := NewCheckTimer()
	for {
		if !timer.Wait(ctx, u.checkScheduleCh, UpdateFirstCheck, u.checkScheduleState) {
			return
		}
		// One scheduler serves both channels. A channel selected after startup is
		// picked up here too; development updates never fetch mobile artifacts.
		if !u.selectedDevelopment() {
			if !u.hub.SelfUpdates() && u.hub.Build().Channel != update.Docker {
				continue
			}
			u.SyncAndroid(ctx)
		}
		if job, start, _ := u.reserveCheck(ctx, updateCheckOptions{autoAfter: true}); start {
			u.finishCheck(ctx, job, ctx)
		}
	}
}

// WantsAuto: on, newer, not a bad build, its code contains this one's (Build.Hold), it leaves no program a service
// runs as it was (unreplaced), not already installing or confirming.
func (u *coordinator) WantsAuto() bool {
	u.Mu.Lock()
	defer u.Mu.Unlock()
	r := u.Release
	if r != nil && r.Development != nil && r.Development.BackupID != "" {
		return false // Applying a backup is always an explicit manual operation.
	}
	hold := ""
	if r != nil && (r.Development == nil || r.Manifest.Ancestors != "") {
		hold = u.hub.Build().Hold(r.Manifest)
	}
	return (u.Loaded || u.hub.Store() == nil) && u.autoLocked() && !u.UpdateActiveLocked() && !u.AdoptionUnresolved() && u.candidateNewer(r) &&
		!slices.Contains(u.Settings.Bad, r.Manifest.Build) && (r.Development == nil || !slices.Contains(u.Settings.DevelopmentBad, r.Development.Commit)) && hold == "" && u.blocked == nil && !u.candidateBlockedLocked(r)
}

// NoteHeld writes into the history, once per release, that a newer release was not installed by itself because its
// code may not contain this hub's (Build.Hold): the app shows it as available, with the reason, and the user can
// still install it. Or because it would leave a program a service runs as it was (unreplaced): installing it by hand
// is refused for the same reason.
func (u *coordinator) NoteHeld(ctx context.Context) {
	if err := u.Load(ctx); err != nil {
		return
	}
	u.Mu.Lock()
	r := u.Release
	if !u.autoLocked() || u.UpdateActiveLocked() || u.AdoptionUnresolved() || !u.candidateNewer(r) || slices.Contains(u.Settings.Bad, r.Manifest.Build) ||
		(r.Development != nil && (r.Manifest.Ancestors == "" || slices.Contains(u.Settings.DevelopmentBad, r.Development.Commit))) {
		u.Mu.Unlock()
		return
	}
	if u.candidateRiskLocked(r) == proto.HubUpgradeRiskClientCompatWarning {
		challenge := u.ClientConfirmation
		notify := challenge != nil && (u.lastClientNotice == nil || !maps.Equal(u.lastClientNotice, challenge.Impact()))
		if notify {
			u.lastClientNotice = challenge.Impact()
		}
		u.Mu.Unlock()
		if notify {
			lang := u.hub.Lang()
			u.Notify(updateText(lang, "push_clients_title"), updateText(lang, "push_clients_body"))
		}
		return
	}
	why := u.hub.Build().Hold(r.Manifest)
	if why == "" && u.blocked != nil {
		why = i18n.Localize(u.blocked, u.hub.Lang())
	}
	for _, h := range u.Settings.History {
		if h.Result == "held" && h.ToBuild == r.Manifest.Build {
			why = ""
		}
	}
	u.Mu.Unlock()
	if why == "" {
		return
	}
	u.hub.Logf("update: %s is newer but not installed by itself: %s", r.Manifest.Version, why)
	now := time.Now()
	record := HistoryRecord{FromVersion: u.hub.Version(), ToVersion: r.Manifest.Version, ToBuild: r.Manifest.Build,
		Started: now, Ended: now, Result: "held", Reason: why, Auto: true}
	if r.Development != nil {
		record.Source, record.Commit = "web-dev", r.Development.Commit
	}
	u.Record(ctx, record)
}

// Check reads the release now (a Docker hub: its image's tags).
func (u *coordinator) Check(ctx context.Context) (*update.Published, error) {
	return u.CheckMode(ctx, false)
}

func (u *coordinator) CheckMode(ctx context.Context, preview bool) (*update.Published, error) {
	job, start, err := u.reserveCheck(ctx, updateCheckOptions{preview: preview})
	if err != nil {
		return nil, err
	}
	if start {
		u.finishCheck(ctx, job, ctx)
	}
	if job == nil {
		u.Mu.Lock()
		defer u.Mu.Unlock()
		return u.Release, nil
	}
	if err := job.wait(ctx); err != nil {
		return nil, err
	}
	return job.candidate, nil
}

func (u *coordinator) performCheck(ctx context.Context, preview, dev bool) (*update.Published, error) {
	if dev {
		if !preview {
			u.setCheckState("checking", "")
		}
		r, err := u.CheckDevelopment(ctx)
		if err != nil {
			u.setCheckState("failed", i18n.Localize(err, u.hub.Lang()))
			return nil, err
		}
		if u.candidateNewer(r) {
			u.setCheckState("available", "")
		} else {
			u.setCheckState("idle", "")
		}
		return r, nil
	}
	if u.hub.Build().Channel == update.Docker {
		return nil, u.checkImage(ctx)
	}
	target, sourceErr := u.releaseTarget()
	src := target.source
	source := src.URL
	if sourceErr != nil {
		u.setCheckState("failed", sourceErr.Error())
		return nil, sourceErr
	}
	if source == "" {
		return nil, ErrNotRelease
	}
	u.setCheckState("checking", "")
	cctx, cancel := context.WithTimeout(ctx, UpdateRequestLimit)
	r, err := update.CheckChannel(cctx, u.Client, source, target.channel, u.hub.Build().Edition)
	cancel()
	if err == nil && target.beta {
		// A pointer only names the newest prerelease; download its immutable
		// tag, never the pointer's own placeholder binaries.
		pinned := update.BetaReleaseBase(source, r.Manifest)
		if pinned == "" {
			err = errInvalidBetaVersion
		} else {
			r.Source = pinned
		}
	}
	var blocked error
	var preflight PreflightResult
	var ranPreflight bool
	if err == nil {
		blocked = u.unreplaced(r.Manifest)
		u.Mu.Lock()
		active := u.UpdateActiveLocked()
		u.Mu.Unlock()
		if !active && u.hub.Build().Newer(r.Manifest.Build) {
			u.setCheckStage(ctx, Preflight(), r.Manifest.Version)
			preflight = u.CandidatePreflight(ctx, r, "")
			ranPreflight = true
		}
		if err := u.AdmitUpdate(); err != nil {
			u.setCheckState("idle", "")
			return nil, err
		}
	}
	u.Mu.Lock()
	u.LastCheck = time.Now()
	preservedPreflight := false
	if err == nil && ranPreflight && preflight.TransientErr() != nil {
		if u.preflightFor != nil && SameCandidate(u.preflightFor, r) {
			preservedPreflight = true
		} else {
			err = i18n.Err("hub-selfupdate.upgrade_check_download_failed")
		}
	}
	if err == nil {
		u.Release, u.ReleaseRead, u.blocked = r, u.LastCheck, blocked
		if !u.UpdateActiveLocked() {
			if preservedPreflight {
				u.CarryPreflightLocked(r)
			} else {
				u.SetPreflightLocked(r, preflight)
			}
		}
	}
	u.Mu.Unlock()
	if preservedPreflight {
		u.hub.Logf("update: candidate %q preflight download failed transiently; keeping previous preflight result", r.Manifest.Version)
	}
	if err != nil {
		u.setCheckState("idle", updateText(u.hub.Lang(), "check_failed", i18n.Args{"error": i18n.Localize(err, u.hub.Lang())}))
		return nil, err
	}
	u.noteBehind(src, r.Manifest)
	if u.hub.Build().Newer(r.Manifest.Build) {
		u.setCheckState("available", "")
	} else {
		u.setCheckState("idle", "")
	}
	return r, nil
}

// noteBehind logs that the update source looks stopped (Build.Behind, #8108): its newest release is older than the one
// this hub's code contains, so every check finds nothing newer and the phones no newer Android app. Once per source and
// release, not at every hourly check; again when either changes. The app shows it too (updateView.SourceBehind).
func (u *coordinator) noteBehind(src Source, m *update.Manifest) {
	note := ""
	if u.hub.Build().Behind(m) {
		note = fmt.Sprintf("%s %d", src.URL, m.Build)
	}
	u.Mu.Lock()
	again := note == u.behindNote
	u.behindNote = note
	u.Mu.Unlock()
	if note == "" || again {
		return
	}
	from := "built in"
	if src.From == UpdateFromConfig {
		from = "hub.json update.url"
	}
	if m.Channel == update.ChannelBeta {
		u.hub.Logf("update: the beta update source %s (%s) has nothing newer than %s (build %d), older than this hub's %s: "+
			"the beta-channel pointer has not been promoted past this build yet; wait for promotion or switch to Release (docs/operations/hub-update.md \"Beta updates (opt-in)\")",
			src.URL, from, m.Version, m.Build, u.hub.Version())
		return
	}
	u.hub.Logf("update: the update source %s (%s) has nothing newer than %s (build %d), older than this hub's %s: it looks stopped, "+
		"so neither this hub nor its phones get updates from it; hub.json update.url sets another (docs/operations/hub-update.md \"Update source\")",
		src.URL, from, m.Version, m.Build, u.hub.Version())
}

// SyncAndroid keeps apps/android, which the phones update from (androidapp.go), at the Android app the release
// carries (docs/operations/hub-update.md "The Android app"): nothing without an update source, or for a release without
// one. It logs an APK it took, and a failure once, until what it finds changes (not every hour).
func (u *coordinator) SyncAndroid(ctx context.Context) {
	target, sourceErr := u.releaseTarget()
	source := target.source.URL
	if sourceErr != nil {
		u.Mu.Lock()
		if u.developmentLocked() || u.betaLocked() != target.beta {
			u.Mu.Unlock()
			return
		}
		note := "update: beta source: " + sourceErr.Error()
		again := note == u.androidNote
		u.androidNote = note
		u.Mu.Unlock()
		if !again {
			u.hub.Logf("%s", note)
		}
		return
	}
	if source == "" || !u.hub.Config().Present {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, androidSyncLimit)
	defer cancel()
	result, r, err := update.SyncAndroid(cctx, u.Client, source, filepath.Join(u.hub.Config().Dir, "apps", "android", target.cacheDir))
	note := ""
	switch {
	case err != nil && r != nil:
		note = fmt.Sprintf("update: the Android app %q (version code %d) in the release is not offered to the phones: %v", r.VersionName, r.VersionCode, err)
	case err != nil:
		note = fmt.Sprintf("update: the release's Android app: %v", err)
	case result == update.AndroidUpdated:
		note = fmt.Sprintf("update: the phones are offered the release's Android app %q (version code %d)", r.VersionName, r.VersionCode)
	}
	u.Mu.Lock()
	if u.developmentLocked() || u.betaLocked() != target.beta {
		u.Mu.Unlock()
		return
	}
	again := note == u.androidNote
	u.androidNote = note
	u.Mu.Unlock()
	if note != "" && !again {
		u.hub.Logf("%s", note)
	}
}

// UpdateActiveLocked includes the new process, where boot clears confirmed before confirm starts and running is false.
// Called with u.Mu held.
func (u *updateState) UpdateActiveLocked() bool {
	return u.Running || !u.Confirmed.Load() || u.State == "confirming"
}

// setCheckState leaves an install's state, progress and error alone, but still broadcasts refreshed metadata.
// Check under the same lock as the write, both before and after the request: an install can start while it is in flight.
func (u *coordinator) setCheckState(state, errText string) {
	u.Mu.Lock()
	if !u.UpdateActiveLocked() {
		u.setLocked(state, "", errText)
	}
	u.Mu.Unlock()
	u.BroadcastStatus()
}

// FreshRelease reads latest.json again for an install script when the release the hub has is older than
// ReleaseFreshFor: the script checks the download (the newest one on the site) against its sha256s, so sums from
// before the last release would fail every install until the next check. Bounded by releaseRefreshLimit and tried at
// most once every ReleaseRefreshEvery across requests; when it fails the release the hub had stays. Nothing for a
// Docker hub or a build with nowhere to look.
func (u *coordinator) FreshRelease(ctx context.Context) {
	if u.hub.Build().Channel == update.Docker {
		return
	}
	if err := u.Load(ctx); err != nil || u.selectedDevelopment() {
		return
	}
	u.refreshing.Lock()
	defer u.refreshing.Unlock()
	now := time.Now()
	u.Mu.Lock()
	if u.developmentLocked() {
		u.Mu.Unlock()
		return
	}
	target, sourceErr := u.releaseTargetLocked()
	if sourceErr != nil || target.source.URL == "" {
		u.Mu.Unlock()
		if sourceErr != nil {
			u.hub.Logf("update: beta source: %v", sourceErr)
		}
		return
	}
	stale := now.Sub(u.ReleaseRead) >= ReleaseFreshFor && now.Sub(u.RefreshTried) >= ReleaseRefreshEvery
	if stale {
		u.RefreshTried = now
	}
	u.Mu.Unlock()
	if !stale {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, releaseRefreshLimit)
	defer cancel()
	r, err := update.CheckChannel(cctx, u.Client, target.source.URL, target.channel, u.hub.Build().Edition)
	if err == nil && target.beta {
		r.Source = update.BetaReleaseBase(target.source.URL, r.Manifest)
		if r.Source == "" {
			err = errInvalidBetaVersion
		}
	}
	if err != nil {
		u.hub.Logf("update: reading the release for an install script: %v (keeping the one read before)", err)
		return
	}
	blocked := u.unreplaced(r.Manifest)
	u.Mu.Lock()
	// An install-script request does not reserve the selected channel. Its
	// release response must not replace a different channel chosen meanwhile.
	if u.developmentLocked() || u.betaLocked() != target.beta {
		u.Mu.Unlock()
		return
	}
	u.LastCheck = time.Now()
	u.CarryPreflightLocked(r)
	u.Release, u.ReleaseRead, u.blocked = r, u.LastCheck, blocked
	available := !u.UpdateActiveLocked() && u.State == "idle" && u.hub.Build().Newer(r.Manifest.Build)
	if available {
		u.setLocked("available", "", "")
	}
	u.Mu.Unlock()
	u.noteBehind(target.source, r.Manifest)
	if available {
		u.BroadcastStatus()
	}
}

// dockerImage is the image this Docker hub runs: the compose file's PERSONA_IMAGE, else the one it was built as.
// checkImage asks the registry for the newest release of the image this Docker hub runs (docs/operations/hub-update.md "Docker").
// A private image needs PERSONA_REGISTRY_TOKEN (a read token) in the container's environment.
func (u *coordinator) checkImage(ctx context.Context) error {
	im, err := DockerImage(u.hub.Build().Image)
	if err != nil {
		u.Set("idle", "", i18n.Localize(err, u.hub.Lang()))
		return err
	}
	u.setState("checking")
	cctx, cancel := context.WithTimeout(ctx, UpdateRequestLimit)
	defer cancel()
	newest, err := update.LatestVersion(cctx, u.Client, im, identity.Getenv("PERSONA_REGISTRY_TOKEN"))
	u.Mu.Lock()
	u.LastCheck = time.Now()
	if err == nil {
		u.newestImage = newest
	}
	u.Mu.Unlock()
	switch {
	case errors.Is(err, update.ErrPrivate):
		u.Set("idle", "", updateText(u.hub.Lang(), "image_private", i18n.Args{"error": err.Error()}))
	case err != nil:
		u.Set("idle", "", updateText(u.hub.Lang(), "image_failed", i18n.Args{"error": err.Error()}))
	case update.NewerVersion(newest, u.hub.Version()):
		u.Set("available", "", "")
	default:
		u.Set("idle", "", "")
	}
	return err
}

func (u *updateState) candidateRiskLocked(r *update.Published) proto.HubUpgradeRisk {
	if r != nil && r == u.upgradeFor && u.UpgradeStatus != nil {
		return u.UpgradeStatus.Risk
	}
	return ""
}

func (u *updateState) candidateBlockedLocked(r *update.Published) bool {
	return u.candidateRiskLocked(r) != ""
}

func (u *updateState) confirmationTokenLocked() string {
	confirmation := u.ClientConfirmation
	if confirmation == nil || u.UpdateActiveLocked() || u.candidateRiskLocked(u.Release) != proto.HubUpgradeRiskClientCompatWarning {
		return ""
	}
	return confirmation.Token(time.Now(), func() string { return randomHex(16) })
}

func (u *updateState) SetPreflightLocked(r *update.Published, result PreflightResult) proto.HubUpgradeRisk {
	old := u.UpgradeStatus
	if old != nil && old.Attempt != nil {
		return proto.HubUpgradeRiskHardBlock
	}
	if result.TransientErr() != nil {
		if u.preflightFor != nil && SameCandidate(u.preflightFor, r) {
			u.preflightFor = r
			if u.upgradeFor != nil && SameCandidate(u.upgradeFor, r) {
				u.upgradeFor = r
			}
			return u.candidateRiskLocked(r)
		}
		return proto.HubUpgradeRiskHardBlock
	}
	if r != nil && result.Complete() {
		u.preflightFor = r
	} else {
		u.preflightFor = nil
	}
	var id proto.HubUpgradeCandidateID
	same := SameCandidate(u.upgradeFor, r)
	if len(result.Checks()) != 0 || len(result.Clients()) != 0 {
		if old != nil && same {
			id = old.CandidateID
		}
		if id == "" {
			id = proto.HubUpgradeCandidateID(installupgrade.NewCandidateID().String())
		}
	} else if old == nil || old.CandidateID == "" {
		return ""
	} else {
		r = nil
	}
	u.upgradeFor, u.upgradeProblem, u.upgradeBridge = r, result.Problem(), result.Bridge()
	u.SetUpgradeStatusLocked(id, result.Checks(), nil)
	if u.UpgradeStatus.Risk == proto.HubUpgradeRiskClientCompatWarning && !u.ClientConfirmation.Covers(r, result.Impact()) {
		u.ClientConfirmation = NewApproval(r, result.Impact())
	}
	u.UpgradeStatus.AffectedClients = slices.Clone(result.Clients())
	for _, app := range result.Clients() {
		if app.PreviouslyIncompatible {
			u.UpgradeStatus.PreviouslyIncompatibleCount++
		} else {
			u.UpgradeStatus.NewlyIncompatibleCount++
		}
	}
	return u.UpgradeStatus.Risk
}

func (u *updateState) CarryPreflightLocked(r *update.Published) {
	if u.preflightFor != nil {
		if SameCandidate(u.preflightFor, r) {
			u.preflightFor = r
		} else {
			u.preflightFor = nil
		}
	}
	if u.upgradeFor == nil {
		return
	}
	if SameCandidate(u.upgradeFor, r) {
		u.upgradeFor = r
	} else {
		u.SetPreflightLocked(r, PreflightResult{})
	}
}

func (u *coordinator) candidatePreflightCache() *preflightCache {
	if u.Dir == "" {
		return nil
	}
	dir := filepath.Join(u.Dir, preflightCacheSubdir)
	u.Mu.Lock()
	defer u.Mu.Unlock()
	if u.preflightCache == nil || u.preflightCache.dir != dir {
		u.preflightCache = newPreflightCache(dir)
	}
	return u.preflightCache
}

func (u *coordinator) CandidatePreflight(ctx context.Context, r *update.Published, bin string) (result PreflightResult) {
	// Fast no-work path for an undeclared release with no live Hub pool or declared floors: the package performs
	// no work and the root must not build the dependency port (the zero-updater allocation test holds this to zero).
	m := r.Manifest
	if u.hub.Clients == nil && len(m.HubPreflight) == 0 && m.MinAppBuild <= 0 && m.MinClientProtocol <= 0 {
		return PreflightResult{}
	}
	deps := PreflightDeps{
		Now:           time.Now,
		Target:        u.Target,
		Self:          u.Self,
		Client:        u.Client,
		SetCheckStage: u.setCheckStage,
		Topology:      u.breakingTopology,
		Requesters:    u.PreflightRequesters,
		cache:         u.candidatePreflightCache(),
	}
	if u.hub.Clients != nil {
		deps.Logf = u.hub.Logf
		if cfg := u.hub.Config(); cfg.Present {
			deps.Config = &cfg.DatabaseConfig
		}
		deps.ActiveHub, _ = u.hub.Store().(*db.DB)
		deps.Inventory = u.hub.Clients
		deps.Running = u.hub.Admission()
		deps.InstallSource = func(m *update.Manifest) (string, error) {
			source, err := u.InstallSource(m)
			return source.URL, err
		}
	}
	return CandidatePreflight(ctx, r, bin, deps)
}

func (u *coordinator) PreflightRequesters(ctx context.Context) []Requester {
	requests := []Requester{u.hub.Requester(ctx)}
	u.Mu.Lock()
	job, _ := ctx.Value(updateCheckKey{}).(*updateCheckRun)
	if job != nil {
		requests = slices.Clone(job.requesters)
	}
	if u.NowBy != (Requester{}) && !slices.Contains(requests, u.NowBy) {
		requests = append(requests, u.NowBy)
	}
	u.Mu.Unlock()
	return requests
}

const (
	checkRecentFor = 15 * time.Second
	checkReadFor   = 2 * time.Minute
	checkReadKeep  = 32
)

type updateCheckID struct{ value string }

func (id updateCheckID) MarshalText() ([]byte, error) { return []byte(id.value), nil }

type updateCheckKey struct{}

type updateCheckRun struct {
	done       chan struct{}
	generation uint64
	preview    bool
	dev        bool
	auto       bool
	requester  Requester
	// Mutated under updater.mu until done closes.
	progress   CheckProgress
	requesters []Requester
	http       bool
	applyAuto  bool
	finishedAt time.Time
	candidate  *update.Published
	err        error
	reusable   bool
	views      map[i18n.Lang]StatusView
}

type updateCheckOptions struct {
	preview, fromHTTP, async, autoAfter bool
}

// Reserve the selected source until its manifest and candidate have been checked.
func (u *coordinator) reserveCheck(ctx context.Context, options updateCheckOptions) (*updateCheckRun, bool, error) {
	if err := u.AdmitUpdate(); err != nil {
		return nil, false, err
	}
	if err := u.Load(ctx); err != nil {
		return nil, false, err
	}
	requester := u.hub.Requester(ctx)
	u.Mu.Lock()
	defer u.Mu.Unlock()
	now := time.Now()
	job := u.checkRun
	if job != nil && job.finishedAt.IsZero() {
		job.http = job.http || options.fromHTTP
		job.applyAuto = job.applyAuto || options.autoAfter
		if requester != (Requester{}) && !slices.Contains(job.requesters, requester) {
			job.requesters = append(job.requesters, requester)
		}
	} else {
		if u.Checking || (u.developmentLocked() && u.UpdateActiveLocked()) {
			return nil, false, nil
		}
		if options.async && job != nil && job.reusable && job.generation == u.OpGen && job.candidate == u.Release &&
			job.preview == options.preview && job.requester == requester && job.auto == u.autoLocked() &&
			!u.UpdateActiveLocked() && now.Sub(job.finishedAt) < checkRecentFor {
			return job, false, nil
		}
		u.Checking = true
		u.OpGen++
		job = &updateCheckRun{
			done: make(chan struct{}), generation: u.OpGen, preview: options.preview, dev: u.developmentLocked(),
			auto: u.autoLocked(), requester: requester, http: options.fromHTTP, applyAuto: options.autoAfter,
			progress:   CheckProgress{ID: randomHex(16), Stage: Resolving()},
			requesters: []Requester{requester},
		}
		u.checkRun = job
		if options.async {
			u.retainCheckLocked(job, now)
		}
		return job, true, nil
	}
	if options.async {
		u.retainCheckLocked(job, now)
	}
	return job, false, nil
}

func (u *updateState) retainCheckLocked(job *updateCheckRun, now time.Time) {
	u.checkReads = slices.DeleteFunc(u.checkReads, func(other *updateCheckRun) bool {
		return !other.finishedAt.IsZero() && now.Sub(other.finishedAt) >= checkReadFor
	})
	if !slices.Contains(u.checkReads, job) {
		u.checkReads = append(u.checkReads, job)
		if len(u.checkReads) > checkReadKeep {
			clear(u.checkReads[:1])
			u.checkReads = u.checkReads[1:]
		}
	}
}

func (u *updateState) findCheckLocked(id updateCheckID, now time.Time) *updateCheckRun {
	for _, job := range u.checkReads {
		if job.progress.ID == id.value && (job.finishedAt.IsZero() || now.Sub(job.finishedAt) < checkReadFor) {
			return job
		}
	}
	return nil
}

func (u *updateState) setCheckStage(ctx context.Context, stage Stage, version string) {
	if job, _ := ctx.Value(updateCheckKey{}).(*updateCheckRun); job != nil {
		u.Mu.Lock()
		job.progress.Stage, job.progress.Version = stage, version
		u.Mu.Unlock()
	}
}

func (u *coordinator) finishHTTPCheck(ctx context.Context, job *updateCheckRun) {
	ctx, cancel := BackgroundCheckContext(ctx, u.hub.Lifetime())
	defer cancel()
	u.finishCheck(ctx, job, u.hub.Lifetime())
}

func (u *coordinator) finishCheck(ctx context.Context, job *updateCheckRun, automationCtx context.Context) {
	if automationCtx == nil {
		automationCtx = context.WithoutCancel(ctx)
	}
	if !job.preview {
		u.RecordRolledBack(ctx)
	}
	unfinished := u.resumeFinishing(automationCtx) // the Edge refresh it starts outlives this check
	r, err := u.performCheck(context.WithValue(ctx, updateCheckKey{}, job), job.preview, job.dev)
	if unfinished != "" {
		u.setCheckState("updated", unfinished) // the check cleared it, and no newer version can be installed before this is done
	}
	managers, nodes := u.hub.Layers()
	u.Mu.Lock()
	job.candidate, job.err = r, err
	job.finishedAt = time.Now()
	job.reusable = job.http && err == nil && r != nil && r == u.Release && !u.candidateBlockedLocked(r) && u.blocked == nil
	if job.http {
		job.views = make(map[i18n.Lang]StatusView, 3)
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			job.views[lang] = u.viewLocked(lang, managers, nodes)
		}
	}
	auto := job.applyAuto && (err == nil || errors.Is(err, ErrNotRelease))
	u.Checking = false
	u.Mu.Unlock()
	if auto {
		if job.preview {
			u.RecordRolledBack(ctx)
		}
		u.afterCheck(automationCtx)
	}
	close(job.done)
}

func (u *coordinator) afterCheck(ctx context.Context) {
	if u.WantsAuto() {
		go u.Install(ctx, true)
	} else {
		u.NoteHeld(ctx)
	}
}

func (job *updateCheckRun) wait(ctx context.Context) error {
	select {
	case <-job.done:
		return job.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// LayersLocked merges the layers now and keeps the hub's epoch and revision: the revision moves only when the status
// changes. u.Mu is held; managers and nodes are what layerInputs gathered before the lock was taken.
func (u *coordinator) LayersLocked(now time.Time, managers []updatelayers.ManagerInput, nodes []updatelayers.NodeInput) assistantwire.UpdateLayers {
	var to assistantwire.SwitchVersion
	if r := u.Release; r != nil && r.Manifest != nil {
		to = assistantwire.SwitchVersion{Version: r.Manifest.Version, Build: r.Manifest.Build}
	}
	hub := updatelayers.NewHubInput(u.State, assistantwire.SwitchVersion{Version: u.hub.Version(), Build: u.hub.Build().Number}, to,
		SwitchBlocks(u.Busy), nil)
	l := updatelayers.Build(now, "", 0, to, hub, managers, nodes)
	u.layerSince.Stamp(l.Items, now)
	first := u.layerEpoch == ""
	if first {
		u.layerEpoch, u.layerRev = randomHex(16), 1
	}
	l.Epoch = u.layerEpoch
	if !first && !updatelayers.Equal(l, u.LastLayers) {
		u.layerRev++
	}
	l.Revision = u.layerRev
	u.LastLayers = l
	return l
}

// layerSummary is the layers' result at this moment, kept with a history record. It takes the update lock itself.
func (u *coordinator) layerSummary(now time.Time) []assistantwire.UpdateLayerSummary {
	managers, nodes := u.hub.Layers()
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return updatelayers.Summarize(u.LayersLocked(now, managers, nodes))
}

// layerDetail is one item of the layers with its titles and refs: the authorized detail. It takes the update lock itself.
func (u *coordinator) layerDetail(id string) (assistantwire.UpdateLayer, bool) {
	managers, nodes := u.hub.Layers()
	u.Mu.Lock()
	defer u.Mu.Unlock()
	return updatelayers.Find(u.LayersLocked(time.Now(), managers, nodes), id)
}

func (u *coordinator) breakingTopology(ctx context.Context, plan installupgrade.CutoverPlan, split bool) string {
	cfg := u.hub.Config()
	deps := TopologyDeps{
		Target:      u.Target,
		Services:    u.Services,
		InstallRoot: u.Dir,
		DatabaseURL: cfg.DatabaseURL,
		ConfigDir:   cfg.Dir,
		Assistant:   cfg.Topology(),
	}
	if u.hub.Slot() != nil {
		deps.EdgeStatus = func() (hubedge.Msg, error) { return hubedge.Status(u.hub.ControlPath()) }
	}
	return BreakingTopology(ctx, plan, split, deps)
}

// RoutesDeps exposes the locked updater state the update API's HTTP layer needs. Route patterns, decoding and
// response envelopes live in updateprogram; nothing here registers a route or writes a response.
func (u *coordinator) RoutesDeps() RoutesDeps {
	return RoutesDeps{
		Load:            u.Load,
		View:            func(r *http.Request) StatusView { return u.ViewIn(u.hub.RequestLang(r)) },
		Admit:           func() { _ = u.AdmitUpdate() },
		Cancel:          u.RequestCancel,
		BroadcastStatus: u.BroadcastStatus,
		CheckObjectKeys: u.hub.CheckObjectKeys,
		Backups:         u.DevelopmentBackups,
		BrowseBackup:    u.browseDevelopmentBackup,
		BeginRestore:    u.BeginDevelopmentRestore,
		BeginTarget:     u.BeginTarget,
		ApplySettings:   u.applyUpdateSettings,
		ReserveCheck: func(ctx context.Context, in CheckOptions) (*CheckJob, bool, error) {
			job, start, err := u.reserveCheck(ctx, updateCheckOptions{
				preview: in.Preview, fromHTTP: in.FromHTTP, async: in.Async, autoAfter: in.AutoAfter,
			})
			if job == nil {
				return nil, start, err
			}
			return u.routeCheckJob(job), start, err
		},
		FindCheck: func(id string) *CheckJob {
			u.Mu.Lock()
			job := u.findCheckLocked(updateCheckID{value: id}, time.Now())
			u.Mu.Unlock()
			if job == nil {
				return nil
			}
			return u.routeCheckJob(job)
		},
		History: func() []HistoryRecord {
			u.Mu.Lock()
			out := slices.Clone(u.Settings.History)
			u.Mu.Unlock()
			return out
		},
		LayerDetail: u.layerDetail,
	}
}

// routeCheckJob binds one check run's done channel, locked view snapshot and background finish to the HTTP handle.
func (u *coordinator) routeCheckJob(job *updateCheckRun) *CheckJob {
	return NewCheckJob(job.done, func(r *http.Request) CheckState {
		lang := u.hub.RequestLang(r)
		u.Mu.Lock()
		progress := CheckProgress{
			ID: job.progress.ID, Stage: job.progress.Stage, Version: job.progress.Version,
		}
		done := !job.finishedAt.IsZero()
		err := job.err
		view, ok := job.views[lang]
		if !ok {
			view, ok = job.views[i18n.Fallback]
		}
		u.Mu.Unlock()
		state := CheckState{Progress: progress, Done: done, Err: err}
		if ok {
			v := view
			state.View = &v
		}
		return state
	}, func(ctx context.Context) { u.finishHTTPCheck(ctx, job) })
}
