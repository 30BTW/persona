package local

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// CodexThreadBusy reports whether a Codex app-server thread record is actively
// starting, working, blocked, holding a turn/plan, or waiting on an approval.
// An idle, finished thread cached on a shared daemon returns false.
func CodexThreadBusy(provisional bool, turn string, startingTurn, hasPlan bool, status string, hasAsk bool) bool {
	return provisional || turn != "" || startingTurn || hasPlan ||
		status == proto.StatusWorking || status == proto.StatusBlocked || hasAsk
}

// FreshOpenTurn reports whether a rollout's unfinished turn was written
// recently enough to indicate an active writer between process scans.
func FreshOpenTurn(turnOpen, turnClosed bool, activityAt, now time.Time, window time.Duration) bool {
	if !turnOpen || turnClosed || activityAt.IsZero() {
		return false
	}
	age := now.Sub(activityAt)
	return age < window && age >= -5*time.Minute
}

// AnyPathInside reports whether any non-empty path in paths lies inside root.
func AnyPathInside(paths []string, root string) bool {
	for _, p := range paths {
		if p != "" && MatchesWorkspace(p, root) {
			return true
		}
	}
	return false
}

// RuntimeConfirmMatchesStale reports whether an explicit close reply from the
// same runtime owner matches the unchanged idle/done row snapshot.
func RuntimeConfirmMatchesStale(err error, closed, sameOwner, listed bool, row, stale proto.Session, locallyHeld bool) bool {
	return err == nil && closed && sameOwner && listed && !row.Starting &&
		row.Status == stale.Status && row.Cwd == stale.Cwd && row.Rev == stale.Rev &&
		row.UpdatedAt.Equal(stale.UpdatedAt) && !locallyHeld
}

// LaunchStateStamp captures immutable launch metadata verified across an
// idle-observed stop proof.
type LaunchStateStamp struct {
	saved       bool
	cwd         string
	startedAt   time.Time
	stopCause   proto.StopCause
	stopCauseAt int64
}

// NewLaunchStateStamp builds a LaunchStateStamp from saved session state fields.
func NewLaunchStateStamp(saved bool, cwd string, startedAt time.Time, cause proto.StopCause, stopCauseAt int64) LaunchStateStamp {
	return LaunchStateStamp{saved: saved, cwd: cwd, startedAt: startedAt, stopCause: cause, stopCauseAt: stopCauseAt}
}

// Equal reports whether two stamps carry identical saved/start/stop metadata.
func (s LaunchStateStamp) Equal(other LaunchStateStamp) bool {
	return s.saved == other.saved && s.startedAt.Equal(other.startedAt) &&
		s.stopCause == other.stopCause && s.stopCauseAt == other.stopCauseAt
}

// EvaluateRuntimeLaunchStopped decides whether a runtime-owned launch session
// is positively stopped and safe to clear.
func EvaluateRuntimeLaunchStopped(
	ctx context.Context,
	root string,
	confirmedStarted bool,
	stoppedReason string,
	row func() (proto.Session, bool),
	listedSessions func() bool,
	isClosed func() bool,
	runtimeStopCause func() (proto.StopCause, bool),
	nodeStopCause func() proto.StopCause,
	confirmStopped func(context.Context, *proto.Session) bool,
	locallyHeld func() bool,
) bool {
	if r, ok := row(); ok {
		if r.Starting || !MatchesWorkspace(r.Cwd, root) {
			return false
		}
		if r.Status == proto.StatusInterrupted {
			return true
		}
		if r.Archived && r.Status != proto.StatusWorking && r.Status != proto.StatusBlocked {
			return true
		}
		if r.Status == proto.StatusIdle || r.Status == proto.StatusDone {
			return isClosed() || confirmStopped(ctx, &r)
		}
		if r.Status != proto.StatusOffline {
			return false
		}
		if r.Archived || r.StartError != "" || r.ReadOnlyReason == stoppedReason || nodeStopCause() != proto.StopUnknown {
			return true
		}
		cause, hasCause := runtimeStopCause()
		return hasCause && cause != proto.StopUnknown || confirmStopped(ctx, &r)
	}
	if !listedSessions() && !isClosed() {
		return false
	}
	if cause, hasCause := runtimeStopCause(); hasCause && cause != proto.StopUnknown {
		return true
	}
	if nodeStopCause() != proto.StopUnknown {
		return true
	}
	if !confirmedStarted || !confirmStopped(ctx, nil) {
		return false
	}
	return !locallyHeld()
}

// EvaluateUnregisteredRuntimeLaunchStopped decides whether an unregistered
// runtime-shaped session ID is positively stopped across all matching runtimes.
func EvaluateUnregisteredRuntimeLaunchStopped(
	ctx context.Context,
	confirmedStarted bool,
	companionStarting, pendingByPrefix bool,
	nodeStopCause proto.StopCause,
	listedCount int,
	hasRowAt func(int) bool,
	evaluateAt func(context.Context, int) bool,
	confirmUnlistedAt func(context.Context, int) bool,
	locallyHeld func() bool,
) bool {
	if companionStarting || pendingByPrefix {
		return false
	}
	if nodeStopCause != proto.StopUnknown {
		return true
	}
	if !confirmedStarted || listedCount == 0 {
		return false
	}
	for i := range listedCount {
		if hasRowAt(i) {
			return evaluateAt(ctx, i)
		}
		if !confirmUnlistedAt(ctx, i) {
			return false
		}
	}
	return !locallyHeld()
}

// TerminalStopProbe carries the callbacks EvaluateTerminalLaunchStopped uses
// without exporting record fields from this application package.
type TerminalStopProbe struct {
	root                 string
	sessionID            string
	confirmedStarted     bool
	explicitRelease      bool
	stoppedReason        string
	refreshHosts         func(context.Context) error
	restarting           func() bool
	stateStamp           func() LaunchStateStamp
	startingHoldAfter    func(int64) bool
	withinStartWindow    func(int64) bool
	codexLoaded          func() bool
	codexAppServerActive func() bool
	codexIdleDaemonOK    func(context.Context, int64) bool
	sessions             func(context.Context) []proto.Session
	codexStoppedProof    func(context.Context, bool) bool
	unlistedEligible     func() bool
	claudeFileCwd        func() (string, error)
	unlistedCodex        func() (bool, string, bool)
	notFoundReason       func(error) string
}

// NewTerminalStopProbe constructs a TerminalStopProbe for EvaluateTerminalLaunchStopped.
func NewTerminalStopProbe(
	root, sessionID string,
	confirmedStarted, explicitRelease bool,
	stoppedReason string,
	refreshHosts func(context.Context) error,
	restarting func() bool,
	stateStamp func() LaunchStateStamp,
	startingHoldAfter func(int64) bool,
	withinStartWindow func(int64) bool,
	codexLoaded func() bool,
	codexAppServerActive func() bool,
	codexIdleDaemonOK func(context.Context, int64) bool,
	sessions func(context.Context) []proto.Session,
	codexStoppedProof func(context.Context, bool) bool,
	unlistedEligible func() bool,
	claudeFileCwd func() (string, error),
	unlistedCodex func() (bool, string, bool),
	notFoundReason func(error) string,
) TerminalStopProbe {
	return TerminalStopProbe{
		root: root, sessionID: sessionID, confirmedStarted: confirmedStarted,
		explicitRelease: explicitRelease, stoppedReason: stoppedReason,
		refreshHosts: refreshHosts, restarting: restarting, stateStamp: stateStamp,
		startingHoldAfter: startingHoldAfter, withinStartWindow: withinStartWindow,
		codexLoaded: codexLoaded, codexAppServerActive: codexAppServerActive,
		codexIdleDaemonOK: codexIdleDaemonOK, sessions: sessions,
		codexStoppedProof: codexStoppedProof, unlistedEligible: unlistedEligible,
		claudeFileCwd: claudeFileCwd, unlistedCodex: unlistedCodex, notFoundReason: notFoundReason,
	}
}

// EvaluateTerminalLaunchStopped decides whether a terminal-backed workspace
// launch is positively stopped and safe to clear. Live holds, active app-server
// turns, ambiguous ownership, and unconfirmed starts always fail closed.
func EvaluateTerminalLaunchStopped(ctx context.Context, p TerminalStopProbe) bool {
	if p.refreshHosts(ctx) != nil || p.restarting() {
		return false
	}
	if st := p.stateStamp(); st.saved && st.stopCause != proto.StopUnknown {
		if p.startingHoldAfter(st.stopCauseAt) || p.withinStartWindow(st.stopCauseAt) || p.codexAppServerActive() {
			return false
		}
		if p.codexLoaded() {
			return p.explicitRelease && p.confirmedStarted && p.codexIdleDaemonOK(ctx, st.stopCauseAt)
		}
		return true
	}
	if p.startingHoldAfter(0) || p.codexLoaded() {
		return false
	}
	inStartWindow := p.withinStartWindow(0)
	if inStartWindow && !(p.explicitRelease && p.confirmedStarted) {
		return false
	}
	for _, s := range p.sessions(ctx) {
		if s.SessionID != p.sessionID {
			continue
		}
		if s.Starting || !MatchesWorkspace(s.Cwd, p.root) {
			return false
		}
		if s.Status == proto.StatusInterrupted {
			return !inStartWindow
		}
		if s.Status == proto.StatusOffline {
			if !inStartWindow && (s.ReadOnlyReason == p.stoppedReason || s.Archived || s.StartError != "") {
				return true
			}
			if s.SourceKind == "codex_history" || s.SourceKind == "codex_app_server" {
				return p.codexStoppedProof(ctx, inStartWindow)
			}
		}
		return false
	}
	if inStartWindow || !p.unlistedEligible() {
		return false
	}
	cwd, err := p.claudeFileCwd()
	if err == nil {
		if cwd == "" {
			cwd = p.stateStamp().cwd
		}
		return MatchesWorkspace(cwd, p.root)
	}
	if exists, codexCwd, freshOpen := p.unlistedCodex(); exists {
		if codexCwd == "" {
			codexCwd = p.stateStamp().cwd
		}
		if !p.explicitRelease || freshOpen || !MatchesWorkspace(codexCwd, p.root) {
			return false
		}
		return p.codexStoppedProof(ctx, false)
	}
	switch p.notFoundReason(err) {
	case proto.NotFoundUnknownSession:
		return true
	case proto.NotFoundNoTranscript:
		if st := p.stateStamp(); st.saved && !st.startedAt.IsZero() && (st.cwd == "" || MatchesWorkspace(st.cwd, p.root)) {
			return true
		}
	}
	return false
}

// RunStableStopProof runs probe inside observeIdle, verifying that clear holds
// both before and after refresh+probe and that the session state stamp did not
// mutate while the slow host/process/app-server checks ran.
func RunStableStopProof(
	ctx context.Context,
	observeIdle func(context.Context, func(context.Context) bool) bool,
	stamp func() LaunchStateStamp,
	clear func(context.Context) bool,
	refresh func(context.Context) error,
	probe func(context.Context) bool,
) bool {
	return observeIdle(ctx, func(ctx context.Context) bool {
		before := stamp()
		if !clear(ctx) || refresh(ctx) != nil || !probe(ctx) {
			return false
		}
		return before.Equal(stamp()) && clear(ctx)
	})
}
