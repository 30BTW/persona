package node

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// clearStopBefore retires the Stop, Exit or restart from before an accepted input.
// An interrupt can be recorded before it takes the typing lock, so keep any newer mark.
func (st *sessionState) clearStopBefore(previousStopAt int64) bool {
	if st.StopCauseAt != previousStopAt || (!st.StopCause.UserStopped() && st.StopCause != proto.StopRestart) {
		return false
	}
	st.StopCause = proto.StopUnknown
	st.StopCauseAt = max(time.Now().UnixNano(), st.StopCauseAt+1)
	return true
}

// inputAccepted records in one write what the message ctx sends settles by going in: the stop before it, the rewind it went on
// from (rewound) and, when it is a held one, its place among them. Two writes would let a restart between them send it twice.
func (n *Node) inputAccepted(ctx context.Context, id string, previousStopAt int64, rewound bool) {
	n.state.update(id, func(st *sessionState) bool {
		stop := st.clearStopBefore(previousStopAt)
		if rewound {
			st.clearRewind()
		}
		held := runtimeextras.PopHeld(ctx, &st.RewindHeld)
		return stop || rewound || held
	})
}

// A new running observation invalidates the previous stopped-session capability.
func (n *Node) observedRunning(id string) {
	release, ok := n.execution().Recovery().TryTake(id)
	if !ok {
		return // Never clear a user stop while its close/quit is still in progress.
	}
	defer release()
	n.recordRunning(id)
}

func (n *Node) recordRunning(id string) {
	now := time.Now()
	n.uncertainResumes.Seen(id)
	n.mu.Lock()
	delete(n.freshForks, id) // a branch seen running has run, whichever way it started (a Resume as well as a message)
	n.mu.Unlock()
	n.state.observeRunning(id, now)
}

// ranAtEvery: how often a running Agent's RanAt is written; restartWindow: how long before this node started an Agent
// may last have been seen running for its end to count as the restart's (markInterruptedIn). A quick restart or upgrade
// falls inside it; a machine that was off for longer leaves the cause unknown.
const (
	ranAtEvery    = 5 * time.Minute
	restartWindow = 2 * ranAtEvery
)

// Verify the exact revision sent by state.put before changing the terminal or consuming a resume. wrote gets it before that check.
func (n *Node) saveStopCause(ctx context.Context, id string, cause proto.StopCause, wrote ...func(at int64, was proto.StopCause)) error {
	if cause == proto.StopUser {
		n.noteAgyStopped(id) // an agy pane's conversation is listed as stopped next (agystopped.go)
	}
	at, was := n.state.stopped(id, cause)
	for _, f := range wrote {
		f(at, was)
	}
	if _, _, known := n.state.stopStamp(id); (at == 0 && !known) || n.peer == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, stateLoadTimeout)
	defer cancel()
	saved := stopReadback{id: id}
	err := n.peer.Call(cctx, "state.load", map[string]string{"stop_session_id": id}, &saved)
	localCause, localAt, localFound := n.state.stopStamp(id)
	if err != nil || !saved.found || at == 0 || saved.cause != cause || saved.at != at ||
		!localFound || localCause != cause || localAt != at {
		n.logf("session %s: stop_not_saved err=%v found=%t saved=%s@%d want=%s@%d local=%s@%d",
			short(id), err, saved.found, saved.cause, saved.at, cause, at, localCause, localAt)
		return refusal("stop_not_saved", "The stop state could not be saved. Nothing was started, stopped or closed; try again.", nil)
	}
	return nil
}

func (n *Node) stopCause(id string) proto.StopCause {
	st, _ := n.state.get(id)
	return st.StopCause
}

// codexHistoryStopCause reports the stop provenance for a resumable Codex history row. Any saved state (including an
// explicit user stop or a previously consumed resume) is authoritative; only an idle, unowned Codex App thread Persona
// never owned before whose rollout ended its turn cleanly is eligible for supervised resume (#13772).
func (n *Node) codexHistoryStopCause(id string, src codexSource, m quickMeta, resumable bool) proto.StopCause {
	if st, ok := n.state.get(id); ok {
		return st.StopCause
	}
	if resumable && codexAppOriginIn(src, nil) && src.path != "" && m.turnClosed && !m.turnOpen {
		return proto.StopTaskCompleted
	}
	return proto.StopUnknown
}

// effectiveStopCause returns stopCause, or StopTaskCompleted for an idle, unowned Codex App thread that Persona has
// never owned before and that is eligible for terminal recovery right now.
func (n *Node) effectiveStopCause(id string) proto.StopCause {
	if st, ok := n.state.get(id); ok {
		return st.StopCause
	}
	src, ok := n.codexSource(id)
	if !ok || src.path == "" || !codexAppOriginIn(src, nil) {
		return proto.StopUnknown
	}
	st, err := os.Stat(src.path)
	if err != nil {
		return proto.StopUnknown
	}
	m := n.meta(src.path, st)
	return n.codexHistoryStopCause(id, src, m, n.codexResumableIn(context.Background(), id, nil))
}

// noteGatewayRunning keeps a live observation after a gateway error even inside recordRunning's five-minute
// write interval. A transcript found only after its terminal disappeared is not evidence of a non-user stop.
func (n *Node) noteGatewayRunning(s *proto.Session) {
	kind, _ := transcript.GatewayErrorKind(s.TurnError, s.UpdatedAt)
	if kind == "" || (s.TurnErrorKind != "" && s.TurnErrorKind != kind) || s.UpdatedAt.IsZero() || s.UpdatedAt.After(time.Now()) {
		return
	}
	release, ok := n.execution().Recovery().TryTake(s.SessionID)
	if !ok {
		return
	}
	defer release()
	n.state.observeGatewayRun(s.SessionID, s.PaneID, s.UpdatedAt)
}

// noteGatewayStop requires both a live observation after the recognized error and the original, retained Persona
// terminal. An explicit stop, a closed pane, unobserved history or a consumed resume cannot grant recovery.
func (n *Node) noteGatewayStop(s *proto.Session) {
	kind, _ := transcript.GatewayErrorKind(s.TurnError, s.UpdatedAt)
	if s.TurnErrorKind != "" && s.TurnErrorKind != kind {
		return // Structured authentication/model failures are never gateway recovery permission.
	}
	var cause proto.StopCause
	switch kind {
	case proto.TurnErrorUsageLimit:
		cause = proto.StopUsageLimit
	case proto.TurnErrorTransient:
		cause = proto.StopTransientError
	default:
		return
	}
	release, ok := n.execution().Recovery().TryTake(s.SessionID)
	if !ok {
		return
	}
	defer release()
	if _, live := n.agent(s.SessionID); live {
		return
	}
	pane, kept := n.keptPane(s.SessionID)
	if !kept {
		return
	}
	n.state.stopAfterGateway(s.SessionID, pane.PaneID, s.UpdatedAt, cause)
}

// Called again under the session's recovery lock: a cached assistant row must not
// undo a user close that happened after that row was listed.
func (n *Node) supervisorResumeAllowed(id, mode, launcher string) error {
	cause := n.effectiveStopCause(id)
	if !validID(id) || !cause.SupervisorMayResume() {
		return refusal("resume_not_allowed", fmt.Sprintf("Supervisor resume is refused: stop cause is %s. Use the owner's Resume.", cause), nil)
	}
	if mode != "" || launcher != "" {
		return refusal("resume_not_allowed", "Supervisor resume must keep the session's original launcher and permission mode.", nil)
	}
	if _, live := n.agent(id); live {
		return refusal("resume_not_allowed", "The session is running again; refresh it before sending.", map[string]any{"retryable": true})
	}
	if cause == proto.StopUnknown {
		// A Codex thread archived in Codex itself was put away there, likely by the user: as an Agent archived in
		// Persona (the hub's resumeAllowed), only a recorded non-user stop lets the assistant restore and resume it.
		if home, _, ok := n.codexThread(id); ok && codexArchived(home, n.codexPath(id)) {
			return refusal("resume_not_allowed", "Supervisor resume of an archived Codex session needs a recorded "+
				"non-user stop; stop cause is unknown. Use the owner's Resume.", nil)
		}
	}
	if cause == proto.StopUnknown && n.uncertainResumes.Settling(id, time.Now()) {
		// An earlier start of it ended uncertain (a line typed into a shell, a stalled Agent, an unanswered call): it may
		// still come up, and a second resume must not start it twice (#8214).
		return refusal("resume_not_allowed", fmt.Sprintf("An earlier resume of the session may still be starting; "+
			"look again in %s, or check its terminal.", sessionexec.ResumeSettle), map[string]any{"retryable": true})
	}
	if cause == proto.StopUsageLimit || cause == proto.StopTransientError {
		st, _ := n.state.get(id)
		pane, kept := n.keptPane(id)
		if !kept || st.Pane != pane.PaneID {
			return refusal("resume_not_allowed", "The original terminal was closed or changed; use the owner's Resume.", nil)
		}
	}
	return nil
}

// noteResumeFailed records the assistant's resume of session id that ended in err with the Agent not running as
// resume_failed: stopped by Persona's own step, which the assistant may try again, never unknown (#11441). Nothing
// when the resume went (err nil) or the Agent runs after all.
func (n *Node) noteResumeFailed(id string, err error) {
	if err == nil || !sessionexec.StartFailedForSure(err) {
		return // an uncertain start may still bring it up: a second resume must not start it twice (unknown, #8214)
	}
	if _, live := n.agent(id); live {
		return
	}
	n.state.stopped(id, proto.StopResumeFailed)
	n.logf("session %s: the assistant's resume failed: %v", short(id), err)
}
