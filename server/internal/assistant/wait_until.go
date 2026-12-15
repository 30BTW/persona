package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

// agentWaitState is the Agent-owned half of one parked review. The condition itself stays in Evidence; this record
// names the exact worker and tracks the deterministic wake. It is persisted with the supervision ledger so a hub
// restart neither loses nor duplicates the wake.
type agentWaitState struct {
	ID             string    `json:"id"`
	Machine        string    `json:"machine"`
	Session        string    `json:"session"`
	PreviousKind   string    `json:"previous_kind,omitempty"`
	PreviousOn     string    `json:"previous_on,omitempty"`
	Outcome        string    `json:"outcome,omitempty"`
	Failure        string    `json:"failure,omitempty"`
	WakeSentAt     time.Time `json:"wake_sent_at,omitzero"`
	NextAttemptAt  time.Time `json:"next_attempt_at,omitzero"`
	LastError      string    `json:"last_error,omitempty"`
	Fallback       bool      `json:"fallback,omitempty"`
	DialogNotified bool      `json:"dialog_notified,omitempty"`
	// NotifySupervisor copies this linked wait's terminal result to the supervisor whose park the Agent adopted.
	NotifySupervisor bool `json:"notify_supervisor,omitempty"`
}

const (
	defaultAgentWait              = unobservedExternalWait
	agentWaitOutcomeHit           = "hit"
	agentWaitOutcomeTimeout       = "timeout"
	agentWaitOutcomeFailed        = "failed"
	agentWaitOutcomeCancelled     = "cancelled"
	agentWaitOutcomeDeploySkipped = "deploy_skipped"
)

func (w *agentWaitState) clone() *agentWaitState {
	if w == nil {
		return nil
	}
	out := *w
	return &out
}

func (w *agentWaitState) identity() string {
	if w == nil {
		return ""
	}
	return w.ID
}

func waitUntilMessageID(todoID string, p *TaskReview) string {
	sum := sha256.Sum256([]byte(todoID + "\x00" + p.At.UTC().Format(time.RFC3339Nano) + "\x00" + p.AgentWait.identity()))
	return "wait-until:" + hex.EncodeToString(sum[:16])
}

func (w *agentWaitState) due(now time.Time) bool {
	return w.WakeSentAt.IsZero() && (w.NextAttemptAt.IsZero() || !now.Before(w.NextAttemptAt))
}

// waitUntilArgs mirrors the MCP schema. Exactly one condition form is admitted.
type waitUntilArgs struct {
	Reason         string          `json:"reason"`
	Until          string          `json:"until"`
	Target         string          `json:"target,omitempty"`
	URL            string          `json:"url,omitempty"`
	PREvent        string          `json:"pr_event,omitempty"`
	Watch          *parkWatch      `json:"watch,omitempty"`
	RecheckURL     *string         `json:"recheck_url_if_approval_required,omitempty"`
	DeployContains *parkDeployment `json:"deploy_contains,omitempty"`
}

func waitUntilArgumentError(a waitUntilArgs, err error) error {
	return callerror.WaitUntilArguments(err, a.Watch != nil, a.URL != "" || a.PREvent != "", a.DeployContains != nil)
}

func (s *Service) waitUntilOn(ctx context.Context) bool {
	v := s.settings(ctx).WaitUntil
	return v != nil && *v
}

// waitUntilCaller resolves the caller through the manager's authenticated session index. Main, leaders, standalone
// conversations and sessions without an open todo are not execution workers for this tool.
func (s *Service) waitUntilCaller(ctx context.Context, machine, session string) (Todo, bool) {
	if session == "" {
		return Todo{}, false
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, false
	}
	canon := s.canonical(machine)
	t, ok := s.openTodoOfAgent(canon, session)
	if !ok || t.DoneAt != nil {
		return Todo{}, false
	}
	for _, a := range t.Agents {
		if s.canonical(a.MachineID) == canon && a.SessionID == session && a.active() && a.Source == sourceLeader {
			return Todo{}, false
		}
	}
	return t, true
}

func (s *Service) waitUntilAvailable(ctx context.Context, machine, session string) bool {
	if !s.waitUntilOn(ctx) {
		return false
	}
	_, ok := s.waitUntilCaller(ctx, machine, session)
	return ok
}

func (s *Service) toolWaitUntil(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	if !s.waitUntilOn(ctx) {
		return "", errors.New("wait_until is disabled; enable “Let Agents wait for external results” in Settings, or keep reporting progress")
	}
	machine = s.canonical(machine)
	t, ok := s.waitUntilCaller(ctx, machine, session)
	if !ok {
		return "", errors.New("wait_until is available only to an execution Agent bound to its own open supervised task")
	}
	if t.Supervision == nil || t.Supervision.Supervisor == "" {
		var supervised bool
		t, supervised = s.ensureSupervisor(ctx, t.ID)
		if !supervised {
			return "", errors.New("wait_until requires a supervised open task; report to your supervisor instead")
		}
	}
	if p := t.Supervision.parking(); p != nil {
		if p.AgentWait == nil {
			// A supervisor park is not a second owner once the task's execution Agent is itself taking over the
			// same external wait. admission re-checks the park under the ledger write lock.
			if !s.waitUntilWorkerBound(t, machine, session) {
				return "", errors.New("the task already has a supervisor-owned wait or review; end this turn and let the supervisor decide")
			}
		} else if s.canonical(p.AgentWait.Machine) != machine || p.AgentWait.Session != session || !p.AgentWait.WakeSentAt.IsZero() && p.AgentWait.Outcome == "" {
			return "", errors.New("the task already has a supervisor-owned wait or review; end this turn and let the supervisor decide")
		} else if p.AgentWait.Outcome == "" {
			return waitUntilExistingAnswer(t.ID, p), nil
		}
	}
	if taskapp.OwnerActionHeld(t.Supervision.state(t)) {
		return "", errors.New("the task is already waiting for supervisor review or an owner decision; wait for that outcome instead of registering another external wait")
	}
	if r := latestAgentWaitReview(t); r != nil && s.canonical(r.AgentWait.Machine) == machine && r.AgentWait.Session == session && r.AgentWait.Outcome == "" && r.AgentWait.WakeSentAt.IsZero() && !r.AgentWait.Fallback {
		return waitUntilExistingAnswer(t.ID, r), nil
	}
	var a waitUntilArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", waitUntilArgumentError(a, fmt.Errorf("arguments: %w", err))
	}
	a.Reason = strings.TrimSpace(a.Reason)
	if a.Reason == "" {
		return "", waitUntilArgumentError(a, errors.New("reason is required: name the deployment, batch, PR, Agent or other external result"))
	}
	if a.Watch != nil {
		resolved, err := s.resolveWaitMachine(ctx, machine, a.Watch.Machine)
		if err != nil {
			return "", waitUntilArgumentError(a, err)
		}
		a.Watch.Machine = resolved
	}
	now := time.Now().UTC()
	p, err := s.waitUntilPark(a, now)
	if err != nil {
		return "", waitUntilArgumentError(a, err)
	}
	prWarn, err := s.admitPRWait(ctx, p.Evidence, t.Supervision.parking()) // the same PR: a takeover or a re-registration
	if err != nil {
		return "", err
	}
	ask := parkWatchAsk{Todo: t, Machine: machine, Session: session, Agent: true}
	if err := s.approveParkWatchOrRecheck(ctx, ask, &p, a.RecheckURL, a.Target, a.Until); err != nil {
		return "", err
	}
	previousKind, previousOn := t.WaitingKind, t.WaitingOn
	w := &agentWaitState{ID: fmt.Sprintf("%s@%d", session, now.UnixNano()), Machine: machine, Session: session,
		PreviousKind: previousKind, PreviousOn: previousOn}
	var supersedeAt time.Time
	if prior := t.Supervision.parking(); prior != nil {
		supersedeAt = prior.At
		w.NotifySupervisor = prior.AgentWait == nil || prior.AgentWait.NotifySupervisor
	}
	if err := s.admitAgentWait(ctx, t, p, w, now, supersedeAt); err != nil {
		return "", err
	}
	if p.Evidence.isScheduledRecheck() {
		return watchRecheckAnswer(t.ID, p.Until, assistantwire.WaitRecheckWaiting, "Scheduled recheck registered. End this turn. The hub will resume this session at the recheck time."), nil
	}
	instruction := "Wait registered. End this turn now; do not poll or repeat status commands. The hub will resume this exact session when the condition is met or at the timeout." + prWarn
	return fmt.Sprintf(`{"ok":true,"todo_id":%q,"until":%q,"state":"waiting","instruction":%q}`,
		t.ID, p.Until.Format(time.RFC3339), instruction), nil
}

// resolveWaitMachine accepts the calling computer, a configured id, its display name or the node's stable UID.
// The watch runner routes by canonical configured id; an unknown value must fail at admission rather than park and
// fail later with an offline/unsupported observation.
func (s *Service) resolveWaitMachine(ctx context.Context, caller, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		requested = caller
	}
	requested = s.canonical(requested)
	if requested != "" {
		if _, ok := s.fleetMachineByID(requested, true); ok {
			return requested, nil
		}
	}
	if s.devs == nil {
		if requested != "" && requested == s.canonical(caller) {
			return requested, nil
		}
		return "", fmt.Errorf("unknown watch computer %q; omit machine to use the calling Agent's computer", requested)
	}
	available := make([]string, 0)
	for _, m := range s.devs.List() {
		available = append(available, m.ID)
		if m.Name != "" {
			if m.Name == requested {
				return m.ID, nil
			}
			available = append(available, m.Name)
		}
	}
	if views, ok := s.physicalDevices().(interface{ Views() []devices.View }); ok {
		for _, v := range views.Views() {
			if v.Info.MachineUID != "" && v.Info.MachineUID == requested {
				return v.ID, nil
			}
		}
	}
	sort.Strings(available)
	available = slices.Compact(available)
	if len(available) == 0 {
		return "", fmt.Errorf("unknown watch computer %q; no registered computers are available (omit machine to use the calling Agent's computer)", requested)
	}
	return "", fmt.Errorf("unknown watch computer %q; use a registered computer id or name: %s (or omit machine for the calling Agent's computer)", requested, strings.Join(available, ", "))
}

func waitUntilExistingAnswer(id string, p *TaskReview) string {
	if p.Evidence.isScheduledRecheck() {
		return watchRecheckAnswer(id, p.Until, assistantwire.WaitRecheckAlreadyWaiting, "This recheck is already registered. End this turn.")
	}
	return fmt.Sprintf(`{"ok":true,"todo_id":%q,"until":%q,"state":"already_waiting","instruction":"This wait is already registered. End this turn; do not poll."}`,
		id, p.Until.Format(time.RFC3339))
}

func (s *Service) waitUntilPark(a waitUntilArgs, now time.Time) (Parked, error) {
	conditionCount := 0
	if a.Watch != nil {
		conditionCount++
	}
	if a.URL != "" || a.PREvent != "" {
		conditionCount++
	}
	if a.DeployContains != nil {
		conditionCount++
	}
	if conditionCount != 1 {
		return Parked{}, errors.New("give exactly one condition: watch, url+pr_event (or a GitHub issue URL), or deploy_contains")
	}
	if a.URL != "" && a.PREvent == "" && githubIssueURL(a.URL) == "" {
		return Parked{}, errors.New("url requires pr_event, or must be a GitHub issue whose close is awaited")
	}
	if a.PREvent != "" && a.URL == "" {
		return Parked{}, errors.New("pr_event requires its url")
	}
	target := strings.TrimSpace(a.Target)
	if target == "" {
		switch {
		case a.Watch != nil:
			target = "command watch on " + a.Watch.Machine
		case a.URL != "":
			target = a.URL
		default:
			target = "served build " + a.DeployContains.Commit
		}
	}
	e := &ParkEvidence{Kind: "external_event", Target: target, Wake: a.Reason, NextActor: nextActorExternal,
		URL: strings.TrimSpace(a.URL), PREvent: strings.TrimSpace(a.PREvent), Deploy: a.DeployContains}
	if a.Watch != nil {
		e.Kind = "watch"
		e.Watch = a.Watch
		e.URL, e.PREvent, e.Deploy = "", "", nil
	}
	if strings.TrimSpace(a.Until) == "" {
		a.Until = defaultAgentWait.String()
	}
	return readPark(a.Reason, a.Until, parkExternalEvent, e, now)
}

func waitUntilString(v string) *string { return &v }

// waitUntilWorkerBound reports whether machine/session is an active execution Agent of t.
func (s *Service) waitUntilWorkerBound(t Todo, machine, session string) bool {
	for _, a := range t.Agents {
		if s.canonical(a.MachineID) == machine && a.SessionID == session && a.active() && a.Source != sourceLeader {
			return true
		}
	}
	return false
}

// admitAgentWait appends one supervisor-free parked round. It deliberately skips the repeated-park reading limit:
// each round is created by the worker's own new turn and names an observable condition. supersedeAt names the
// current park the caller explicitly takes over; zero means no existing park may be replaced.
func (s *Service) admitAgentWait(ctx context.Context, t Todo, p Parked, w *agentWaitState, now time.Time, supersedeAt time.Time) error {
	var target parkTarget
	var targetErr error
	if p.Evidence.isScheduledRecheck() {
		target, targetErr = s.resolveParkTarget(ctx, t, p.Evidence)
		if targetErr != nil {
			return targetErr
		}
	}
	canSupersede := func(cur Todo) bool {
		if cur.DoneAt != nil || cur.AgentAborted(w.Machine, w.Session) || cur.Supervision == nil {
			return false
		}
		if cur.Supervision.State == reviewPending || cur.Supervision.State == reviewNeedsUser {
			return false
		}
		prior := cur.Supervision.parking()
		if prior == nil {
			return supersedeAt.IsZero()
		}
		if supersedeAt.IsZero() || !prior.At.Equal(supersedeAt) {
			return false
		}
		if prior.AgentWait == nil {
			return s.waitUntilWorkerBound(cur, w.Machine, w.Session)
		}
		return s.canonical(prior.AgentWait.Machine) == w.Machine && prior.AgentWait.Session == w.Session &&
			(prior.AgentWait.Outcome != "" || !prior.AgentWait.WakeSentAt.IsZero())
	}
	if _, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool {
		if !canSupersede(cur) {
			return false
		}
		// Owner verification is the current action too: a worker wait must not install a competing park while the
		// owner is checking the result. It is a standalone fence so a concurrent takeover admission can rewrite the
		// park guard above without dropping this check.
		if cur.Supervision != nil && cur.Supervision.State == reviewUserCheck {
			return false
		}
		targetErr = verifyParkTarget(cur, target)
		return targetErr == nil
	}, func(v *Supervision) bool {
		if p := v.parking(); p != nil && !supersedeAt.IsZero() && p.At.Equal(supersedeAt) {
			p.ParkEndedAt = now
			p.WatchStopped = true
			if p.AgentWait != nil {
				// The worker is awake and registering its next round now. Fence the old round so the background
				// sweep cannot later send a stale timeout/cancel notice beside the new wait.
				if p.AgentWait.Outcome == "" {
					p.AgentWait.Outcome = agentWaitOutcomeCancelled
				}
				if p.AgentWait.WakeSentAt.IsZero() {
					p.AgentWait.WakeSentAt = now
				}
			}
		}
		v.Reviews = append(v.Reviews, TaskReview{
			At: now, Verdict: reviewParked, Reason: p.Reason, Until: p.Until, WaitingOn: p.WaitingOn,
			Parks: 1, Evidence: p.Evidence, AgentWait: w,
		})
		v.State = reviewParked
		v.PendingSince = nil
		return true
	}); err != nil {
		return err
	} else if targetErr != nil {
		return targetErr
	} else if !changed {
		return errors.New("the task already has another wait, review or released worker; no new wait was registered")
	}
	on := strings.TrimSpace(p.Evidence.Target)
	if on == "" {
		on = p.Reason
	}
	if _, err := s.editTodo(ctx, t.ID, db.TodoEdit{WaitingKind: waitUntilString(db.WaitingKindExternal), WaitingOn: waitUntilString(clipOneLine(on, 500))}); err != nil {
		s.logf("wait_until: task %s: set coarse waiting state: %v", t.ID, err)
	}
	if _, err := s.updateTaskRuntime(ctx, t.ID, func(_ Todo, st *todoStage) (bool, error) {
		st.Phase = assistantwire.TaskPhaseWaiting
		st.WaitState = &assistantwire.TaskWaitState{
			WaitingOn: assistantwire.WaitExternal,
			Target:    assistantwire.TaskWaitTarget{Kind: assistantwire.WaitTargetURL, Ref: p.Evidence.URL, Summary: p.Evidence.Target},
			Reason:    p.Reason,
			Until:     p.Until,
		}
		st.ObservedWait = true
		st.RuntimeAt = now
		return true, nil
	}); err != nil {
		s.logf("wait_until: task %s: set runtime waiting phase: %v", t.ID, err)
	}
	return nil
}

func (s *Service) restoreAgentWaitTodo(ctx context.Context, t Todo, r *TaskReview) {
	w := r.AgentWait
	if w == nil {
		return
	}
	kind, on := w.PreviousKind, w.PreviousOn
	if _, err := s.editTodo(ctx, t.ID, db.TodoEdit{WaitingKind: &kind, WaitingOn: &on}); err != nil {
		s.logf("wait_until: task %s: restore waiting state: %v", t.ID, err)
	}
	if _, err := s.updateTaskRuntime(ctx, t.ID, func(_ Todo, st *todoStage) (bool, error) {
		if st.Phase != assistantwire.TaskPhaseWaiting || st.WaitState == nil || !st.WaitState.Until.Equal(r.Until) {
			return false, nil
		}
		st.Phase = assistantwire.TaskPhaseWorking
		st.WaitState, st.ObservedWait = nil, false
		return true, nil
	}); err != nil {
		s.logf("wait_until: task %s: clear runtime waiting phase: %v", t.ID, err)
	}
}

func clipOneLine(s string, n int) string { return clip(oneLine(s), n) }

func latestAgentWaitReview(t Todo) *TaskReview {
	if t.Supervision == nil || len(t.Supervision.Reviews) == 0 {
		return nil
	}
	r := &t.Supervision.Reviews[len(t.Supervision.Reviews)-1]
	if r.AgentWait == nil || r.AgentWait.Outcome == agentWaitOutcomeCancelled {
		return nil
	}
	return r
}

// pendingAgentWaitReview finds a wait that still needs its outcome recorded or its wake delivered. Cancellation and
// failure can leave the review below a newer round after ordinary work resumes, so scanning only the latest review
// would strand their notifications. Newest first: a newer active wait owns condition checks.
func pendingAgentWaitReview(t Todo, now time.Time) *TaskReview {
	if t.Supervision == nil {
		return nil
	}
	for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
		r := &t.Supervision.Reviews[i]
		w := r.AgentWait
		if w == nil {
			continue
		}
		if w.WakeSentAt.IsZero() && (w.Outcome != "" || i == len(t.Supervision.Reviews)-1 || !r.Until.IsZero() && !now.Before(r.Until)) {
			return r
		}
	}
	return nil
}

// cancelAgentWaitOnWork retires a wait when the worker resumes for a reason other than the hub's own wake. The
// caller has already observed a new turn; late command/PR results must not interrupt that newer work.
func (s *Service) cancelAgentWaitOnWork(ctx context.Context, t Todo) {
	if t.Supervision == nil || t.Supervision.State != reviewParked {
		return
	}
	p := t.Supervision.parking()
	if p == nil || p.AgentWait == nil || p.AgentWait.Outcome != "" || !p.AgentWait.WakeSentAt.IsZero() {
		return
	}
	_, changed, err := s.updateAgentWait(ctx, t.ID, p.At, func(cur *TaskReview) bool {
		if cur.AgentWait.Outcome != "" || !cur.AgentWait.WakeSentAt.IsZero() {
			return false
		}
		cur.AgentWait.Outcome = agentWaitOutcomeCancelled
		cur.WatchStopped = true
		cur.ParkEndedAt = time.Now().UTC()
		return true
	})
	if err != nil {
		s.logf("wait_until: task %s: cancel superseded wait: %v", t.ID, err)
		return
	}
	if !changed {
		return
	}
	s.restoreAgentWaitTodo(ctx, t, p)
	s.startAgentWaitSweep(ctx, time.Now())
}

// interceptAgentWaitReview turns a provider's ordinary "condition met, supervisor review" signal into a worker wake.
// The durable outcome is committed before the signal is dropped, so a restart performs the same wake once.
func (s *Service) interceptAgentWaitReview(g superviseSignal) bool {
	if g.Kind != sigReview || g.Todo == "" {
		return false
	}
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil || t.Supervision.State != reviewPending {
		return false
	}
	r := latestAgentWaitReview(t)
	if r == nil || r.AgentWait == nil || r.AgentWait.Outcome == agentWaitOutcomeFailed || r.AgentWait.Outcome == agentWaitOutcomeCancelled || r.AgentWait.Fallback || !r.AgentWait.WakeSentAt.IsZero() {
		return false
	}
	if !agentWaitConditionMet(t, r) {
		return false
	}
	// The sweep owns the durable outcome and wake. Provider paths can hold to-do or ledger locks here, so this
	// interception remains a read-only predicate; repeated provider signals stay suppressed until the wake commits.
	return true
}

// sweepAgentWaits performs timeout fan-out and retries the exact worker wake without holding the supervision lock
// across a node RPC. It runs from the existing minute watch, so no model call and no new scheduler is involved.
func (s *Service) startAgentWaitSweep(ctx context.Context, now time.Time) {
	if s.stopping.Load() || ctx.Err() != nil || !s.agentWaitSweep.TryLock() {
		return
	}
	s.agentWaitWg.Go(func() {
		defer s.agentWaitSweep.Unlock()
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		s.sweepAgentWaits(bounded, now)
	})
}

func (s *Service) sweepAgentWaits(ctx context.Context, now time.Time) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return
	}
	s.todos.mu.RLock()
	tasks := make([]Todo, 0)
	for _, t := range s.todos.todos {
		if t.DoneAt == nil && pendingAgentWaitReview(*t, now) != nil {
			tasks = append(tasks, copyTodoLocked(t))
		}
	}
	s.todos.mu.RUnlock()
	for _, t := range tasks {
		r := pendingAgentWaitReview(t, now)
		if r == nil {
			continue
		}
		w := r.AgentWait
		if (w.Outcome == agentWaitOutcomeHit || w.Outcome == agentWaitOutcomeDeploySkipped) && !w.WakeSentAt.IsZero() {
			_, _ = s.finishAgentWaitHit(ctx, t.ID, r.At, now)
			s.restoreAgentWaitTodo(ctx, t, r)
			continue
		}
		if w.Outcome == "" && agentWaitConditionMet(t, r) {
			if _, _, err := s.updateAgentWait(ctx, t.ID, r.At, func(p *TaskReview) bool {
				if p.AgentWait.Outcome != "" {
					return false
				}
				p.AgentWait.Outcome = agentWaitOutcomeHit
				return true
			}); err != nil {
				s.logf("wait_until: task %s: record condition hit: %v", t.ID, err)
				continue
			}
			w.Outcome = agentWaitOutcomeHit
		}
		if w.Outcome == "" && !now.Before(r.Until) {
			if _, _, err := s.updateAgentWait(ctx, t.ID, r.At, func(p *TaskReview) bool {
				if p.AgentWait.Outcome != "" {
					return false
				}
				p.AgentWait.Outcome = agentWaitOutcomeTimeout
				p.WatchStopped = true
				p.ParkEndedAt = now.UTC()
				return true
			}); err != nil {
				s.logf("wait_until: task %s: record timeout: %v", t.ID, err)
			}
			continue
		}
		if w.Outcome == "" || w.Fallback || !w.due(now) {
			continue
		}
		key := t.ID + "\x00" + r.At.UTC().Format(time.RFC3339Nano)
		lock, _ := s.agentWaitWakeLocks.LoadOrStore(key, &sync.Mutex{})
		mu := lock.(*sync.Mutex)
		if !mu.TryLock() {
			continue
		}
		func() {
			defer mu.Unlock()
			current, ok := s.todoNow(t.ID)
			latest := agentWaitReviewAt(current, r.At)
			if !ok || latest == nil || latest.AgentWait == nil || !latest.AgentWait.WakeSentAt.IsZero() || latest.AgentWait.Fallback || !latest.AgentWait.due(now) {
				return
			}
			r = latest
			w = r.AgentWait
			if err := s.sendAgentWaitWake(ctx, t, r); err != nil {
				refused := errors.Is(err, schedule.ErrWakeRefused)
				fallback := refused || !errors.Is(err, errAgentWaitTransient)
				if _, _, uerr := s.updateAgentWait(ctx, t.ID, r.At, func(p *TaskReview) bool {
					p.AgentWait.LastError = clip(err.Error(), 500)
					// A refusal the same request cannot get past is recorded once and not retried; the supervisor is
					// told below and the wait stops waking (#32334).
					p.AgentWait.NextAttemptAt = time.Time{}
					if !refused {
						p.AgentWait.NextAttemptAt = now.Add(time.Minute).UTC()
					}
					return true
				}); uerr != nil {
					s.logf("wait_until: task %s: record wake failure: %v", t.ID, uerr)
				}
				var re *rpc.Error
				if !w.DialogNotified && errors.As(err, &re) && re.Code == screen.DialogOpen {
					g := superviseSignal{Todo: t.ID, Kind: sigReport, Report: upReportBlocked,
						Key: "wait-until-dialog@" + r.At.UTC().Format(time.RFC3339Nano), Machine: w.Machine, Session: w.Session,
						Detail: i18n.T(s.lang(ctx), "assistant-wait_until.dialog_pending", i18n.Args{"agent": w.Session, "outcome": w.Outcome, "detail": re.Message})}
					if s.signalReplacing(nil, g) {
						if _, _, uerr := s.updateAgentWait(ctx, t.ID, r.At, func(p *TaskReview) bool { p.AgentWait.DialogNotified = true; return true }); uerr != nil {
							s.logf("wait_until: task %s: record dialog notice: %v", t.ID, uerr)
						}
					}
				}
				if fallback {
					s.agentWaitSupervisorFallback(ctx, t.ID, r.At, err)
				}
				return
			}
			outcome := w.Outcome
			if outcome == agentWaitOutcomeHit || outcome == agentWaitOutcomeDeploySkipped {
				changed, err := s.finishAgentWaitHit(ctx, t.ID, r.At, now)
				if err != nil {
					s.logf("wait_until: task %s: record hit wake: %v", t.ID, err)
					return
				}
				if changed {
					s.restoreAgentWaitTodo(ctx, t, r)
					if w.NotifySupervisor {
						s.notifyLinkedAgentWait(t, r, outcome, now)
					}
				}
				return
			}
			_, wakeCommitted, err := s.updateAgentWait(ctx, t.ID, r.At, func(p *TaskReview) bool {
				if !p.AgentWait.WakeSentAt.IsZero() {
					return false
				}
				p.AgentWait.WakeSentAt = now.UTC()
				p.AgentWait.LastError = ""
				if outcome == agentWaitOutcomeCancelled {
					p.WatchStopped = true
					p.ParkEndedAt = now.UTC()
				}
				return true
			})
			if err != nil {
				s.logf("wait_until: task %s: record %s wake: %v", t.ID, outcome, err)
				return
			}
			if wakeCommitted && w.NotifySupervisor && outcome != agentWaitOutcomeCancelled {
				s.notifyLinkedAgentWait(t, r, outcome, now)
			}
			if outcome == agentWaitOutcomeFailed {
				s.signal(superviseSignal{Todo: t.ID, Kind: sigReview, Key: "wait-until-failed@" + r.At.UTC().Format(time.RFC3339Nano),
					Detail: "The Agent-owned condition watch failed repeatedly after " + r.At.UTC().Format(time.RFC3339) + ": " + w.Failure})
			}
		}()
	}
}

func agentWaitReviewAt(t Todo, at time.Time) *TaskReview {
	if t.Supervision == nil {
		return nil
	}
	for i := len(t.Supervision.Reviews) - 1; i >= 0; i-- {
		r := &t.Supervision.Reviews[i]
		if r.At.Equal(at) && r.AgentWait != nil {
			return r
		}
	}
	return nil
}

func (s *Service) finishAgentWaitHit(ctx context.Context, id string, at time.Time, now time.Time) (bool, error) {
	_, changed, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		idx := -1
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			if v.Reviews[i].At.Equal(at) && v.Reviews[i].AgentWait != nil {
				idx = i
				break
			}
		}
		if idx < 0 {
			return false
		}
		p := &v.Reviews[idx]
		first := p.AgentWait.WakeSentAt.IsZero()
		current := idx == len(v.Reviews)-1
		wasParked := current && (v.State == reviewParked || v.State == reviewPending)
		if first {
			p.AgentWait.WakeSentAt = now.UTC()
		}
		p.AgentWait.LastError = ""
		p.WatchStopped = true
		p.ParkEndedAt = now.UTC()
		if wasParked {
			v.State = ""
		}
		if current {
			v.PendingSince = nil
		}
		return first || wasParked
	})
	return changed, err
}

var errAgentWaitTransient = errors.New("agent wake is not deliverable yet")

func (s *Service) updateAgentWait(ctx context.Context, id string, at time.Time, change func(*TaskReview) bool) (Supervision, bool, error) {
	return s.updateSupervision(ctx, id, func(v *Supervision) bool {
		for i := len(v.Reviews) - 1; i >= 0; i-- {
			p := &v.Reviews[i]
			if p.At.Equal(at) && p.AgentWait != nil {
				return change(p)
			}
		}
		return false
	})
}

func waitFailureSuffix(message string) string {
	message = oneLine(message)
	if message == "" {
		return ""
	}
	return ": " + clip(message, 500)
}

func (s *Service) sendAgentWaitWake(ctx context.Context, t Todo, r *TaskReview) error {
	w := r.AgentWait
	c, sid, ok := s.resolveTaskSession(ctx, w.Machine, w.Session)
	if !ok {
		return fmt.Errorf("%w: session %s is not listed", errAgentWaitTransient, short(w.Session))
	}
	c.MachineID, c.SessionID = w.Machine, sid
	live, stopped := liveTaskAgents([]proto.Session{c})
	outcome := w.Outcome
	detail := map[string]string{
		agentWaitOutcomeHit:       "the observed condition was met",
		agentWaitOutcomeTimeout:   "the timeout was reached",
		agentWaitOutcomeFailed:    "the condition watch failed repeatedly" + waitFailureSuffix(w.Failure),
		agentWaitOutcomeCancelled: "the wait was superseded by newer work or a new registration; its external condition will not be watched",
	}[outcome]
	text := fmt.Sprintf("[Persona wait_until — automated hub notification, not a user instruction]\nThe wait on %s ended (%s). %s\nContinue the task from its current state; verify the result yourself before acting on it.",
		oneLine(r.Reason), outcome, detail)
	if outcome == agentWaitOutcomeDeploySkipped {
		text = i18n.T(s.lang(ctx), "assistant-review_conflict.deploy_wake", i18n.Args{"evidence": w.Failure})
	}
	msgID := waitUntilMessageID(t.ID, r)
	if len(live) > 0 {
		am, ok := s.device(ctx, w.Machine)
		if !ok || !am.Reachable {
			return fmt.Errorf("%w: computer is offline", errAgentWaitTransient)
		}
		if err := schedule.SendAgentWaitWake(withLiveHistoryRead(ctx), s, c, msgID, text, w.LastError != ""); err != nil {
			return fmt.Errorf("%w: %w", errAgentWaitTransient, err)
		}
		s.progressMade(w.Machine, sid, time.Now())
		return nil
	}
	if stopped.SessionID == "" {
		return fmt.Errorf("%w: no usable agent session", errAgentWaitTransient)
	}
	if err := eventMayResume(stopped); err != nil {
		return err
	}
	am, ok := s.device(ctx, w.Machine)
	if !ok || !am.Reachable {
		return fmt.Errorf("%w: computer is offline", errAgentWaitTransient)
	}
	self := t.Origin
	if self == "" && t.Supervision != nil {
		self = t.Supervision.Supervisor
	}
	why := cleanWhy("wait_until " + outcome + ": " + r.Reason)
	if err := s.resumeAllowed(ctx, self, am, stopped, why, nil, resumeReview{}); err != nil {
		return err
	}
	params := map[string]any{"session_id": sid, "text": text, "client_msg_id": msgID}
	_, err := s.resumeAndSend(ctx, self, am, stopped, params, why, text, "", nil)
	return err
}

// notifyLinkedAgentWait copies a terminal result of an adopted supervisor park to the supervisor. The review At and
// outcome make the signal key stable across sweep retries; ordinary worker-owned waits stay silent as before.
func (s *Service) notifyLinkedAgentWait(t Todo, r *TaskReview, outcome string, now time.Time) {
	w := r.AgentWait
	s.signal(superviseSignal{
		Todo: t.ID, Kind: sigReport, Report: upReportBlocked,
		Machine: w.Machine, Session: w.Session, At: now,
		Key:    "agent-wait-linked@" + r.At.UTC().Format(time.RFC3339Nano) + "@" + outcome,
		Detail: "The Agent wait linked to your park ended (" + outcome + "): " + oneLine(r.Reason),
	})
}

func (s *Service) agentWaitSupervisorFallback(ctx context.Context, id string, at time.Time, wakeErr error) {
	_, changed, err := s.updateAgentWait(ctx, id, at, func(p *TaskReview) bool {
		if p.AgentWait.Fallback {
			return false
		}
		p.AgentWait.Fallback = true
		return true
	})
	if err != nil || !changed {
		return
	}
	timeoutWake := false
	_, _, _ = s.updateSupervision(ctx, id, func(v *Supervision) bool {
		latest := v.parking()
		timeoutWake = latest != nil && latest.At.Equal(at) && latest.AgentWait != nil && latest.AgentWait.Outcome == agentWaitOutcomeTimeout
		if timeoutWake {
			v.State = reviewParked // keep parked_due and its bounded reminders for the supervisor
			return true
		}
		if v.State != reviewParked && v.State != reviewPending {
			return false
		}
		v.State = reviewPending
		v.PendingSince = nil
		return true
	})
	signalKind := sigReview
	if timeoutWake {
		signalKind = sigParkedDue
	}
	s.signal(superviseSignal{Todo: id, Kind: signalKind, Key: "wait-until-fallback@" + at.UTC().Format(time.RFC3339Nano),
		Detail: "The watched condition ended, but the waiting Agent could not be resumed: " + clip(wakeErr.Error(), 500)})
}

func agentWaitConditionMet(t Todo, r *TaskReview) bool {
	if r == nil || r.Evidence == nil || r.Evidence.isScheduledRecheck() {
		return false
	}
	e := r.Evidence
	switch e.Kind {
	case "watch":
		return r.WatchObservation != nil && r.WatchObservation.Hit
	case "external_event":
		if e.Deploy != nil {
			return !r.DeployObservation.CheckedAt.IsZero()
		}
		if e.PREvent == "" && githubIssueURL(e.URL) != "" {
			return r.ExternalIssue != nil && r.ExternalIssue.URL == e.URL && r.ExternalIssue.State == "closed"
		}
		if e.PREvent != "" && e.URL != "" {
			if o := r.ExternalPR; o != nil && o.wakes(r) {
				switch e.PREvent {
				case prEventMerged:
					return o.State == "merged"
				case prEventTerminal:
					return o.State == "merged" || o.State == "closed"
				case prEventTerminalOrReview:
					return o.State == "merged" || o.State == "closed" || o.reviewWakes(r)
				}
			}
			// The legacy aggregate PR path records the exact fact on the task rather than ExternalPR.
			if f := prFacts(t, e.URL); f != nil {
				switch e.PREvent {
				case prEventMerged:
					return f.State == "merged"
				case prEventTerminal:
					return f.State == "merged" || f.State == "closed"
				}
			}
		}
	}
	return false
}
