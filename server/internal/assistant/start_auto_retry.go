package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

// A task start that fails for a passing reason (the start's wait ran out, a link dropped, the node was busy, an
// upstream answered 404/429/5xx for a moment) is started again by the hub itself, after a growing wait, up to
// len(startAutoRetryBackoff) times, before anyone hears of a failure. Before, only a dropped link got one quick retry,
// and a start whose wait ran out ("context deadline exceeded") failed for good and waited for a conversation to retry
// it. A failure that says something definite (a missing directory, a refused request, a launcher's key or route, an
// unknown launcher) is not retried: it goes to the task's supervisor at once (stuck_watch.go).
//
// A start whose result is unknown (the wait ran out while the node may still be building the session) is retried only
// after the machine's own session list shows no session made for this to-do (its creation id): a session that turned
// up meanwhile is taken as the start, so a retry never opens a second Agent. A list that cannot be read spends the
// attempt without starting anything.

// startAutoRetryBackoff is the wait before each automatic retry; its length is how many there are.
var startAutoRetryBackoff = []time.Duration{15 * time.Second, 45 * time.Second, 120 * time.Second}

// startAutoRetryReasonsKept bounds the failure reasons kept for one to-do.
const startAutoRetryReasonsKept = 5

func (s *Service) autoRetryBackoff() []time.Duration {
	if s.startAutoRetry != nil {
		return s.startAutoRetry
	}
	return startAutoRetryBackoff
}

// transientStartWords are failures that read as passing: timeouts, dropped or refused connections, a busy node or
// upstream, and upstream HTTP answers that mean "not now" (404 included: a gateway that has not picked up its route yet).
var transientStartWords = lazyre.New(`(?i)deadline exceeded|timed? ?out|i/o timeout|connection (?:reset|refused|closed|aborted)|` +
	`broken pipe|unexpected eof|\beof\b|temporar(?:y|ily) (?:unavailable|failure)|try again|\bbusy\b|overloaded|` +
	`too many (?:requests|concurrent|starts|sessions)|concurrency limit|rate[- ]limit|no route to host|network is unreachable|` +
	`bad gateway|service unavailable|gateway time-?out|\b(?:http|status|upstream|code)\W{0,3}(?:404|429|5\d\d)\b|\b(?:502|503|504)\b`)

// permanentStartWords are failures that say something definite about the request: retrying them changes nothing.
var permanentStartWords = lazyre.New(`(?i)does not exist|no such file|not a directory|permission denied|not permitted|` +
	`\binvalid\b|unknown (?:launcher|permission|effort|agent)|unsupported|not installed|unauthori[sz]ed|forbidden|` +
	`authenticat|api key|usage limit|quota`)

// autoRetryableStart: err is a failed start the hub retries by itself (see above). The waits and gates a start can
// stop on (blockers, admission, a busy workspace, a gateway's quota) are not failures and never come here retried.
func autoRetryableStart(err error) bool {
	if err == nil {
		return false
	}
	var (
		blocked    *todoStartBlocked
		quota      *gatewayQuotaWaitError
		quotaState *gatewayQueueStateError
		wsWait     *workspaceBusyQueueError
		reqBlocked *requestBlocked
		problem    *taskworkspace.Problem
	)
	if errors.As(err, &blocked) || errors.As(err, &quota) || errors.As(err, &quotaState) || errors.As(err, &wsWait) ||
		errors.As(err, &reqBlocked) || isAdmissionDenied(err) || errors.Is(err, errGatewayTaskHandled) {
		return false
	}
	if errors.As(err, &problem) {
		if problem.Code != "operation_unknown" {
			return false // the workspace's own failure: a checkout or directory problem, not a passing one
		}
		if strings.TrimSpace(problem.Reason) == "" || workspaceProblemStalledReason(problem.Reason) {
			return false // bare operation_unknown or a node-stalled start cannot heal by blind auto-retry
		}
	}
	if models.StartRefused(err) || models.StartStalled(err) || launcherSpecificFailure(err) {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) && re.Code != "" && re.Code != proto.CodeTerminalNotReady {
		return false // a coded answer from the node says what it found
	}
	var m *i18n.Message
	if errors.As(err, &m) && !errors.Is(err, errMachineOffline) {
		return false // the hub's own refusal, in words
	}
	if transientStartErr(err) || models.StartWaitEnded(err) || errors.Is(err, errMachineOffline) || errors.Is(err, apierr.ErrOffline) {
		return true
	}
	text := err.Error()
	if permanentStartWords.MatchString(text) {
		return false
	}
	return transientStartWords.MatchString(text)
}

func workspaceProblemStalledReason(reason string) bool {
	r := strings.TrimSpace(reason)
	return strings.HasPrefix(r, proto.CodeAgentStartStalled+":") ||
		strings.HasPrefix(r, proto.CodeShellWaiting+":") ||
		strings.HasPrefix(r, proto.CodeStartLineRejected+":")
}

// startAutoRetries is what the hub kept of a to-do's automatic start retries: how many ran, and why each was needed.
type startAutoRetries struct {
	Count   int       `json:"count"`
	Reasons []string  `json:"reasons,omitempty"`
	At      time.Time `json:"at"`
}

// noteStartAutoRetry records attempt n of to-do id's automatic start retries, after err, in the stuck ledger.
func (s *Service) noteStartAutoRetry(ctx context.Context, id string, n int, err error) {
	reason := clip(oneLine(err.Error()), 200)
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		if doc.Retries == nil {
			doc.Retries = map[string]*startAutoRetries{}
		}
		r := doc.Retries[id]
		if r == nil {
			r = &startAutoRetries{}
			doc.Retries[id] = r
		}
		r.Count, r.At = n, time.Now().UTC()
		r.Reasons = append(r.Reasons, reason)
		if len(r.Reasons) > startAutoRetryReasonsKept {
			r.Reasons = r.Reasons[len(r.Reasons)-startAutoRetryReasonsKept:]
		}
		return true
	})
}

// startAutoRetriesOf is to-do id's automatic start retries, nil when there were none.
func (s *Service) startAutoRetriesOf(ctx context.Context, id string) *startAutoRetries {
	var out *startAutoRetries
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		if r := doc.Retries[id]; r != nil {
			cp := *r
			cp.Reasons = append([]string(nil), r.Reasons...)
			out = &cp
		}
	})
	return out
}

// autoRetryStillWanted: to-do id still waits for this start (nobody closed, cancelled or started it meanwhile).
func (s *Service) autoRetryStillWanted(id string) bool {
	t, ok := s.todoNow(id)
	return ok && t.DoneAt == nil && !t.Cancelled() && len(activeTodoAgents(t)) == 0
}

// hasDedicatedTaskWorkspace reports whether t owns an isolated workspace directory
// allocated specifically for this task (new worktree, scratch, or prepared backend
// workspace), as opposed to a shared or existing checkout (#21106).
func (t PlanTask) hasDedicatedTaskWorkspace() bool {
	if t.usesPreparedWorkspace() {
		return true
	}
	if t.Workspace != nil && (t.Workspace.Mode == workspaceNew || t.Workspace.Mode == workspaceScratch) {
		return true
	}
	return t.WorkspaceResolved != nil && (t.WorkspaceResolved.Created || t.WorkspaceResolved.Reused)
}

// liveWorkspaceSession reports whether c is a live non-assistant session that
// should be reconciled or guarded against duplicate concurrent starts in a
// dedicated task workspace (#21106).
func liveWorkspaceSession(c proto.Session) bool {
	return !c.Assistant && !c.Archived && c.StartError == "" &&
		c.Status != proto.StatusOffline && c.Status != proto.StatusInterrupted &&
		!switchStopped(c)
}

// queryStartOpStatus asks the node whether a start carrying opID already created
// a session, is still running (pending), or is unknown (#21106).
func (s *Service) queryStartOpStatus(ctx context.Context, machineID, opID string) (proto.StartStatus, bool) {
	if machineID == "" || strings.TrimSpace(opID) == "" {
		return proto.StartStatus{}, false
	}
	qctx, cancel := context.WithTimeout(ctx, agentStartListTimeout)
	defer cancel()
	var st proto.StartStatus
	if err := s.call(qctx, machineID, proto.MethodStartStatus, proto.StartStatusParams{OpID: proto.StartOpID(opID)}, &st); err != nil {
		return proto.StartStatus{}, false
	}
	return st, st.State != ""
}

// findLateWorkspaceSessions returns live unlinked sessions in t's workspace that
// were not present before t's start attempt began (#21106).
func (s *Service) findLateWorkspaceSessions(ctx context.Context, m Device, t PlanTask, list []proto.Session, linked map[string]bool) []proto.Session {
	if strings.TrimSpace(t.Cwd) == "" {
		return nil
	}
	dirKey := s.taskDirKey(ctx, m.ID)
	launcher := s.models().StartLauncher(ctx, t.Launcher)
	wantAgent := s.models().LauncherAgent(ctx, m.ID, launcher)
	dedicated := t.hasDedicatedTaskWorkspace()
	var matches []proto.Session
	for _, c := range list {
		if !liveWorkspaceSession(c) || sessionLinkedToOpenTodo(linked, c) || !sessionMatchesTaskDir(dirKey, c, t.Cwd) {
			continue
		}
		if t.preStartSessionIDs != nil && t.preStartSessionIDs[c.SessionID] {
			continue
		}
		if dedicated {
			if c.SourceKind != proto.SourceRuntime && !c.StartedByPersona {
				continue
			}
			if t.preStartSessionIDs == nil && !t.startAttemptAt.IsZero() && !c.UpdatedAt.IsZero() && c.UpdatedAt.Before(t.startAttemptAt.Add(-5*time.Second)) {
				continue
			}
			matches = append(matches, c)
			continue
		}
		if t.preStartSessionIDs == nil || !c.StartedByPersona || c.UpdatedAt.IsZero() {
			continue
		}
		if !t.startAttemptAt.IsZero() && c.UpdatedAt.Before(t.startAttemptAt.Add(-5*time.Second)) {
			continue
		}
		launcherMatch := launcher == "" || c.Launcher == launcher || (wantAgent != "" && c.Agent == wantAgent)
		if !launcherMatch {
			continue
		}
		matches = append(matches, c)
	}
	return matches
}

// startedMeanwhile reconciles a start whose result was unknown before any retry
// dispatches a second session.start (#21106). It checks:
//  1. start.status(op_id) on the node (started -> adopt; pending -> wait without retrying),
//  2. creation_id matching t.TodoID,
//  3. a newly-created unlinked live session running in t's workspace.
//
// listed is false when the machine's session list or open-todo book could not be read.
func (s *Service) startedMeanwhile(ctx context.Context, t PlanTask) (mid, sid string, found, pending, listed bool) {
	m, ok := s.machineByName(ctx, t.Machine)
	if !ok {
		return "", "", false, false, false
	}
	if opID := cmp.Or(t.StartOpID, t.HandoffID); opID != "" {
		if st, ok := s.queryStartOpStatus(ctx, m.ID, opID); ok {
			switch st.State {
			case proto.StartStatusStarted:
				if id := strings.TrimSpace(st.SessionID.String()); id != "" {
					if linked, ok := s.openTodoSessionIDs(ctx, m.ID); ok && !linked[id] {
						return m.ID, id, true, false, true
					}
				}
			case proto.StartStatusPending:
				return "", "", false, true, true
			}
		}
	}
	list, err := s.sessions(ctx, m.ID)
	if err != nil {
		return "", "", false, false, false
	}
	linked, ok := s.openTodoSessionIDs(ctx, m.ID)
	if !ok {
		return "", "", false, false, false
	}
	for _, c := range list {
		if c.CreationID() == t.TodoID && !sessionLinkedToOpenTodo(linked, c) {
			return m.ID, c.SessionID, true, false, true
		}
	}
	matches := s.findLateWorkspaceSessions(ctx, m, t, list, linked)
	if len(matches) > 0 {
		best := matches[0]
		for _, c := range matches[1:] {
			if c.UpdatedAt.After(best.UpdatedAt) {
				best = c
			}
		}
		return m.ID, best.SessionID, true, false, true
	}
	return "", "", false, false, true
}

// autoRetryStart runs the automatic retries of task t's start that failed with err (see above) and returns the last
// result. Each attempt has a whole start's time of its own; ctx is replaced by the last attempt's, whose cancel the
// caller defers through cancels.
func (s *Service) autoRetryStart(ctx context.Context, t *PlanTask, retry bool, mid, sid string, err error, cancels *[]context.CancelFunc) (context.Context, string, string, error) {
	backoff := s.autoRetryBackoff()
	if t.startWithoutReplay() {
		return ctx, mid, sid, err
	}
	n := 0
	for ; err != nil && n < len(backoff) && autoRetryableStart(err); n++ {
		s.noteStartAutoRetry(context.WithoutCancel(ctx), t.TodoID, n+1, err)
		s.logf("task %s: start failed for a passing reason (%v); automatic retry %d of %d in %s", t.TodoID, err, n+1, len(backoff), backoff[n])
		time.Sleep(backoff[n])
		if !s.autoRetryStillWanted(t.TodoID) {
			s.logf("task %s: no longer waits for its start; automatic retries stopped", t.TodoID)
			break
		}
		rctx, rcancel := context.WithTimeout(context.WithoutCancel(ctx), t.planStartTimeout())
		*cancels = append(*cancels, rcancel)
		if t.startAttempt == nil && (startResultUnknown(err) || taskStartUnconfirmed(err) || t.StartOpID != "") {
			m, session, found, pending, listed := s.startedMeanwhile(rctx, *t)
			if found {
				s.logf("task %s: the unknown start made session %s/%s; taken as its start", t.TodoID, m, session)
				if t.Placement == nil {
					t.Placement = newPlacement(m, "enforce")
					t.Placement.TaskID = t.TodoID
				}
				t.Placement.markChosen(m, session)
				s.savePlacement(context.WithoutCancel(ctx), t.Placement)
				ctx, mid, sid, err = rctx, m, session, nil
				n++
				break
			}
			if pending {
				s.logf("task %s: previous start op %s is still pending on %s; waiting instead of starting a duplicate", t.TodoID, t.StartOpID, t.Machine)
				continue
			}
			if !listed {
				continue // without the machine's list a retry could open a second Agent: this attempt waits instead
			}
		}
		ctx = rctx
		t.autoRetrying = true
		mid, sid, err = s.startTaskAgent(ctx, t, retry)
		t.autoRetrying = false
	}
	if n > 0 {
		if r := s.startAutoRetriesOf(context.WithoutCancel(ctx), t.TodoID); r != nil {
			last := ""
			if len(r.Reasons) > 0 {
				last = r.Reasons[len(r.Reasons)-1]
			}
			t.noteWhy(i18n.T(s.lang(ctx), "assistant-tasks.start_auto_retried", i18n.Args{"count": fmt.Sprint(n), "reason": last}))
		}
		if err == nil {
			s.logf("task %s: started after %d automatic retries", t.TodoID, n)
		} else if autoRetryableStart(err) {
			s.logf("task %s: automatic retries used up (%d): %v", t.TodoID, n, err)
		}
	}
	return ctx, mid, sid, err
}

// autoRetrySummary is how a failed start's automatic retries read in its supervisor's wake: "" when none ran.
func autoRetrySummary(r *startAutoRetries) string {
	if r == nil || r.Count == 0 {
		return ""
	}
	return fmt.Sprintf("the hub retried the start automatically %d time(s) first (reasons: %s)", r.Count, strings.Join(r.Reasons, " | "))
}
