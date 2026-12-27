package updateprogram

import (
	"context"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

func (u *coordinator) PrepareControlled(p *update.Pending, plan installupgrade.CutoverPlan) error {
	return PrepareControlled(PrepareControlledDeps{
		Dir:           u.Dir,
		Logf:          u.hub.Logf,
		ClearProgress: u.clearControlledProgress,
		Progress:      u.controlledProgress,
	}, p, plan)
}

func (u *coordinator) switchControlled(p update.Pending) error {
	var slotSwitch func(context.Context, string, int64, bool) error
	if u.hub.Slot() != nil {
		slotSwitch = u.hub.Slot().SwitchControlled
	}
	return SwitchControlled(SwitchControlledDeps{
		Dir:              u.Dir,
		StorePending:     u.hub.Stopping,
		HasSlot:          u.hub.Slot() != nil,
		SlotSwitch:       slotSwitch,
		ForceRequested:   u.ForceRequested,
		RequestStop:      u.hub.Stop(),
		StartWatch:       u.StartWatch,
		VerifyIdleRoster: func() error { return u.hub.Activity.CheckIdle(true) },
		BusyErr:          ErrUpdateBusy,
	}, p)
}

// FinishControlledShutdown runs after the previous Hub's last DB writes and pool close. The standby can
// read its configuration beforehand, but the durable writer acknowledgement is required before any dump.
func (u *coordinator) FinishControlledShutdown(p update.Pending, stopped error) error {
	return FinishControlledShutdown(ControlledShutdownDeps{
		Rollback: u.RollbackDeps(),
		Lang:     u.hub.Lang,
		HasSlot:  u.hub.Slot() != nil,
	}, p, stopped)
}

func (u *coordinator) ExecuteControlled(ctx context.Context, p update.Pending) (func(), error) {
	cfg := u.hub.Config()
	return ExecuteControlled(ctx, ExecuteControlledDeps{
		Dir:           u.Dir,
		ConfigDir:     cfg.Dir,
		DatabaseURL:   cfg.DatabaseURL,
		Topology:      cfg.Topology(),
		Lang:          u.hub.Lang(),
		QuiesceWait:   DevelopmentQuiesceWait,
		Registry:      u.hub.CutoverRegistry,
		Policy:        u.hub.CutoverPolicy,
		Compatibility: u.hub.CutoverCompatibility,
		Logf:          u.hub.Logf,
		Progress:      u.controlledProgress,
	}, p)
}

func (u *coordinator) controlledProgress(candidate installupgrade.CandidateID, id installupgrade.AttemptID, phase proto.HubUpgradePhase, percent *int) {
	u.Mu.Lock()
	var checks []proto.HubUpgradeCheck
	if u.UpgradeStatus != nil {
		checks = u.UpgradeStatus.Checks
	}
	u.SetUpgradeStatusLocked(proto.HubUpgradeCandidateID(candidate.String()), checks,
		&proto.HubUpgradeAttempt{ID: proto.HubUpgradeAttemptID(id.String()), Phase: phase, Percent: percent})
	u.Mu.Unlock()
	u.BroadcastStatus()
}

func (u *updateState) clearControlledProgress() {
	u.Mu.Lock()
	u.SetUpgradeStatusLocked("", nil, nil)
	u.Mu.Unlock()
}
