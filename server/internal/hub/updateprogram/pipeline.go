package updateprogram

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

var (
	// ErrUpdateBusy refuses an update, or ends its wait, because something is under way.
	ErrUpdateBusy = i18n.Err("hub-selfupdate.err_busy")
	errAutoOff    = i18n.Err("hub-selfupdate.err_auto_off")
)

// installDeps are the updater's state and the running hub's effects that Install needs.
type installDeps struct {
	Prepare PrepareDeps
	Switch  func(started time.Time, auto bool) SwitchDeps // for one try
	Version string                                        // of the running hub
	Lang    func() i18n.Lang
	// SigningConfig is where macOS signing is set up.
	SigningConfig      string
	IdleEvery, MaxWait time.Duration

	// The updater's state. Each call takes its lock once; none is made while it is held.

	// Cancellable is the context that the user can cancel, until the switch claims the update.
	Cancellable func(parent context.Context) context.Context
	Built       func(*update.Published) // the files of a release made on this computer are ready: offer it as it is now
	// Judge records what a check found about r. When approval does not allow that, it offers r again and ends the
	// update in the same hold of the lock (asks).
	Judge    func(ctx context.Context, r *update.Published, found PreflightResult, approval *Approval, auto bool) (risk proto.HubUpgradeRisk, asks bool)
	ShowBusy func([]BusyItem) (now, autoOn bool) // now: the user does not want to wait
	AutoOn   func() bool
	Status   func(state string)
	// Failed ends the update: record goes into the history before anybody sees the failure. retained: files stay for
	// recovery, so a cancelled update is a failure too.
	Failed func(ctx context.Context, r *update.Published, record HistoryRecord, err error, retained bool)

	Admit       func() error // no other installation is unfinished
	Check       func(ctx context.Context, r *update.Published, program string) PreflightResult
	Busy        func() []BusyItem // what a restart would interrupt
	RefusalBusy func(refusal error, busy []BusyItem) []BusyItem
	CheckIdle   func() error // asks every computer, reserving none
	Backup      func(ctx context.Context, r *update.Published, target string) (*update.DevelopmentBackup, error)
}

// InstallDeps configures Install.
type InstallDeps = installDeps

// ending is how a step ended an update, or this try of it. A step that returns none (nil) is followed by the next one.
type ending struct {
	how string
	err error // why it failed, or what the status shows while it waits again
}

const (
	handedOver = "handed over" // the new version, the Edge or the watchdog goes on from here
	asksOwner  = "asks the owner"
	waitsAgain = "waits again"
	failed     = "failed"
)

func failure(err error) *ending { return &ending{failed, err} }

// pipeline is one update on its way from the chosen release to the handover:
// prepare -> (waitForIdle -> recheck -> switchOver), the last three again whenever the hub becomes busy.
type pipeline struct {
	deps     InstallDeps
	parent   context.Context
	ctx      context.Context // ends when the user cancels; parent once the switch claimed the update
	selected Selection
	policy   SourcePolicy
	auto     bool
	approval *Approval // the owner's answer this update was started with
	started  time.Time

	artifacts Artifacts
	waitSince time.Time
	waited    bool                       // the first wait is over, or has begun
	refusal   error                      // why the last try found the hub busy, until every computer is idle
	retry     bool                       // look again only after a pause, even when nothing seems busy
	signed    bool                       // macOS: once per update
	cutover   installupgrade.CutoverPlan // of the last check
	backup    *update.DevelopmentBackup

	earlier, unrestored bool // what an earlier or this update leaves to recovery
}

// Install is one update: get the files, check, wait for idle, look again and switch. The updater has reserved it. It
// returns when the update is out of this process's hands, waits for the owner or failed.
func Install(parent context.Context, d InstallDeps, candidate *update.Published, auto bool, approval *Approval) {
	selected := NewSelection(candidate) // checks and views can retain the original immutable candidate
	p := &pipeline{deps: d, parent: parent, ctx: d.Cancellable(parent), selected: selected, policy: PolicyFor(selected),
		auto: auto, approval: approval, started: time.Now()}
	if end := p.run(); end.how == failed {
		p.fail(end.err)
	}
}

func (p *pipeline) run() *ending {
	if end := p.prepare(); end != nil {
		return end
	}
	p.waitSince = time.Now()
	for {
		end := p.waitForIdle()
		if end == nil {
			end = p.try()
		}
		if end.how != waitsAgain {
			return end
		}
		p.refusal, p.retry = end.err, true
	}
}

func (p *pipeline) try() *ending {
	plan, end := p.recheck()
	if end != nil {
		return end
	}
	return p.switchOver(plan)
}

func (p *pipeline) release() *update.Published { return p.selected.release }

func (p *pipeline) dir() string { return p.deps.Prepare.Dir }

// prepare gets the files, unless an earlier update still has to be recovered.
func (p *pipeline) prepare() *ending {
	if p.earlier = update.HasPendingRecovery(p.dir()); p.earlier {
		return failure(ErrUpgradeRecovery)
	}
	var err error
	if p.artifacts, err = Prepare(p.ctx, p.selected, p.policy, p.auto, p.deps.Prepare); err != nil {
		return failure(err)
	}
	if p.policy.development {
		p.deps.Built(p.release())
	}
	return nil
}

// check asks the new version whether this installation can take it. Only the last check can authorize the switch, so
// it is made again after every wait and after the snapshot.
func (p *pipeline) check() *ending {
	found := p.deps.Check(p.ctx, p.release(), p.artifacts.preflightProgram)
	if err := p.ctx.Err(); err != nil {
		return failure(err)
	}
	risk, asks := p.deps.Judge(p.parent, p.release(), found, p.approval, p.auto)
	if asks {
		return &ending{how: asksOwner}
	}
	if risk == proto.HubUpgradeRiskHardBlock {
		switch {
		case found.Bridge() != nil:
			return failure(installupgrade.BridgeMessage(*found.Bridge()))
		case found.Problem() != "":
			return failure(i18n.Err("hub-selfupdate." + found.Problem()))
		}
		return failure(ErrUpgradePreflight)
	}
	p.cutover = found.Plan()
	return nil
}

// waitForIdle waits until nothing the restart would interrupt is going on, or the user said "Update now". A try that
// found the hub busy comes back here, under the same limits.
func (p *pipeline) waitForIdle() *ending {
	for {
		if err := p.ctx.Err(); err != nil {
			return failure(err)
		}
		busy := p.deps.Busy()
		shown := busy
		if p.refusal != nil {
			shown = MergeBusyItems(shown, p.deps.RefusalBusy(p.refusal, busy))
		}
		now, autoOn := p.deps.ShowBusy(shown)
		first := !p.waited
		p.waited = true
		// Only restart interruptions decide whether the wait can end. A planned-switch refusal remains on
		// display while the next native check runs, without preventing that check.
		if now || (len(busy) == 0 && !p.retry) {
			return nil
		}
		p.retry = false
		if first && p.policy.checksBeforeWaiting() {
			if end := p.check(); end != nil {
				return end
			}
		}
		if p.auto && !autoOn {
			return failure(errAutoOff)
		}
		// One ceiling for automatic and manual updates: past it, give up this round with the busy notice instead of
		// waiting forever. The next check tries again.
		if time.Since(p.waitSince) > p.deps.MaxWait {
			return failure(WaitEnded(shown, ErrUpdateBusy))
		}
		p.deps.Status("waiting_idle")
		select {
		case <-p.ctx.Done():
			return failure(p.ctx.Err())
		case <-time.After(p.deps.IdleEvery):
		}
	}
}

// recheck looks at everything that can have changed during the wait, and plans the switch from what it finds now.
func (p *pipeline) recheck() (SwitchPlan, *ending) {
	none, r := SwitchPlan{}, p.release()
	target, err := p.deps.Prepare.Target()
	if err != nil {
		return none, failure(err)
	}
	if err := p.deps.Prepare.Unreplaced(r); err != nil { // a service pointed at a program meanwhile
		return none, failure(err)
	}
	if err := p.deps.Admit(); err != nil {
		return none, failure(err)
	}
	if p.policy.signsRelease() && !p.signed {
		hub, programs, nodes, _ := p.artifacts.Files()
		if err := SignReleaseDarwin(p.ctx, p.deps.SigningConfig, target, hub, programs, nodes, r.Manifest); err != nil {
			return none, failure(err)
		}
		p.signed = true
	}
	if end := p.check(); end != nil {
		return none, end
	}
	if p.policy.takesSnapshot() && p.cutover.Empty() && p.backup == nil {
		if p.auto && !p.deps.AutoOn() {
			return none, failure(errAutoOff)
		}
		if p.backup, err = p.deps.Backup(p.parent, r, target); err != nil {
			return none, failure(err)
		}
		if end := p.check(); end != nil {
			return none, end
		}
	}
	m := r.Manifest
	if p.policy.development || len(m.HubPreflight) != 0 || m.MinAppBuild > proto.MinAppBuild || m.MinClientProtocol > 0 {
		if err := p.deps.Admit(); err != nil {
			return none, failure(err)
		}
	}
	// Don't replace files or close writer admission on display-only
	// evidence. This first pass never reserves the nodes.
	if err := p.deps.CheckIdle(); err != nil {
		return none, &ending{waitsAgain, err}
	}
	if p.refusal != nil {
		// The fleet is quiet again: drop the projected refusal before the switch proceeds.
		p.refusal = nil
		p.deps.ShowBusy(nil)
	}
	return PlanSwitch(p.artifacts, target, p.cutover, p.backup), nil
}

func (p *pipeline) switchOver(plan SwitchPlan) *ending {
	txn := NewSwitch(p.deps.Switch(p.started, p.auto), plan)
	again, err := txn.Run(p.parent)
	switch {
	case again:
		// Cancelling ended with the switch: from here on only the wait's own limits stop this update.
		p.ctx = p.parent
		return &ending{waitsAgain, err}
	case err != nil:
		p.earlier, p.unrestored = txn.Retained()
		return failure(err)
	}
	return &ending{how: handedOver}
}

// fail is the only place that ends a failed update. What it downloaded goes before another install can start, because
// another try downloads afresh; it stays when recovery may need it.
func (p *pipeline) fail(err error) {
	r, logf := p.release(), p.deps.Prepare.Logf
	RemoveDevelopmentBuild(p.dir(), r)
	retained := p.earlier || p.unrestored || update.AdoptionUnresolved(p.dir())
	if !retained {
		RemoveDownloads(StagedDir(p.dir(), r.Manifest.Build), logf)
	}
	why := i18n.Localize(err, p.deps.Lang())
	if retained && !p.earlier {
		why += "; " + updateText(p.deps.Lang(), "err_development_recovery")
	}
	p.deps.Failed(p.parent, r, HistoryRecord{FromVersion: p.deps.Version, ToVersion: r.Manifest.Version, ToBuild: r.Manifest.Build,
		Started: p.started, Ended: time.Now(), Result: "failed", Reason: why, Auto: p.auto, Source: update.Pending{Development: r.Development}.HistorySource(),
		Commit: r.Manifest.Commit, Backup: p.backup}, err, retained)
	logf("update to %s: %v", r.Manifest.Version, err)
}
