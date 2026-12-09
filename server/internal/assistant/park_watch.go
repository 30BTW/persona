package assistant

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// parkWatch is the requested observation; defaults are fixed on admission.
type parkWatch struct {
	Machine  string `json:"machine"`
	Command  string `json:"command"`
	Interval int    `json:"interval_s,omitempty"`
	Timeout  int    `json:"timeout_s,omitempty"`
	Trigger  string `json:"trigger"`
	ExitCode int    `json:"exit_code,omitempty"`
	Match    string `json:"match,omitempty"`
	Risk     string `json:"risk,omitempty"`
}

type parkWatchObservation struct {
	Baseline    string                              `json:"baseline,omitempty"`
	CheckedAt   time.Time                           `json:"checked_at,omitzero"`
	Result      proto.RoutineCheckResult            `json:"result"`
	Failure     *assistantwire.TodoWaitWatchFailure `json:"failure,omitempty"`
	Failures    int                                 `json:"failures,omitempty"`
	FailureTold bool                                `json:"failure_told,omitempty"`
	Hit         bool                                `json:"hit,omitempty"`
}

var errInvalidWatchResult = errors.New("node returned an invalid observation or execution failure")
var errWatchUnavailable = errors.New("computer is offline or does not support command watches")

// Older observations stored a string error. Only storage reads accept that shape;
// new writes and public projections always use the typed failure.
func (o *parkWatchObservation) UnmarshalJSON(data []byte) error {
	type stored parkWatchObservation
	var next stored
	legacy := struct {
		*stored
		LegacyError string `json:"error"`
	}{stored: &next}
	if err := json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if next.Failure == nil && legacy.LegacyError != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: assistantwire.TodoWaitWatchFailureCodeExecutionFailed, Message: legacy.LegacyError}
	}
	*o = parkWatchObservation(next)
	return nil
}

func (o parkWatchObservation) failureMessage() string {
	if o.Failure == nil {
		return ""
	}
	return o.Failure.Message
}

type parkWatchStore interface {
	PutParkWatch(context.Context, db.ParkWatchRow) error
	ClaimParkWatches(context.Context, time.Time) ([]db.ParkWatchRow, error)
	FinishParkWatch(context.Context, db.ParkWatchRow) (bool, error)
	ParkWatchApproved(context.Context, string, string) (bool, error)
	ApproveParkWatch(context.Context, string, string, string, time.Time) error
	ControlParkWatch(context.Context, string, time.Time, bool, time.Time) (bool, error)
}

func readParkWatch(w *parkWatch) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	if w.Interval == 0 {
		w.Interval = 300
	}
	if w.Timeout == 0 {
		w.Timeout = 30
	}
	if strings.TrimSpace(w.Machine) == "" || strings.TrimSpace(w.Command) == "" || len(w.Command) > 4096 || strings.ContainsRune(w.Command, 0) {
		return errors.New("watch requires a computer and a command of at most 4096 bytes")
	}
	if w.Interval < 60 || w.Interval > 30*24*60*60 || w.Timeout < 1 || w.Timeout > 120 {
		return errors.New("watch interval must be at least 60 seconds and timeout between 1 and 120 seconds")
	}
	switch w.Trigger {
	case "exit_code":
		if w.ExitCode < 0 || w.ExitCode > 1 {
			return errors.New("watch exit_code must be 0 or 1; other statuses are execution failures")
		}
	case "changed":
	case "match":
		if w.Match == "" || len(w.Match) > 2048 {
			return errors.New("watch match requires a literal of at most 2048 bytes")
		}
	default:
		return errors.New("watch trigger must be exit_code, changed or match")
	}
	risk, reason := classifyParkWatchCommand(w.Command)
	w.Risk = risk
	if risk == "forbidden" {
		return fmt.Errorf("watch command refused: %s", reason)
	}
	return nil
}

// parkWatchAsk is who asks to watch a command and why: the task it would park, the conversation or Agent that asked
// (Machine, Session; never its own reviewer), and what the watch waits for. Agent: an ordinary Agent reported the wait
// (report_to_supervisor); its task's supervisor reviews the command. Otherwise a supervising conversation parked the
// task (task_review) and the internal reviewer above it reviews the command.
type parkWatchAsk struct {
	Todo                 Todo
	Machine, Session     string
	Agent                bool
	Target, Wake, Reason string
}

// parkWatchAutoApproveOn is assistant.park_watch_auto_approve: off unless explicitly true.
func parkWatchAutoApproveOn(v Settings) bool {
	return v.ParkWatchAutoApprove != nil && *v.ParkWatchAutoApprove
}

// parkWatchAutoApproveKey is the settings catalog key used by the log messages below.
const parkWatchAutoApproveKey = settings.ParkWatchAutoApproveKey

// parkWatchAllowedBySetting applies the independent opt-in switch to both low and high risk, never to forbidden or an
// unknown risk. Callers reclassify immediately before this so a revoked operator allowlist cannot survive a restart.
func (s *Service) parkWatchAllowedBySetting(ctx context.Context, w *parkWatch) bool {
	if w == nil || w.Risk != "low" && w.Risk != "high" {
		return false
	}
	return parkWatchAutoApproveOn(s.settings(ctx))
}

// approveParkWatch admits w when it needs no approval, the owner's switch allows it, or the exact computer and command
// were approved before. Otherwise it raises one approval card, never parks, and says so. The card goes to an internal
// reviewer first (park_watch_route.go): a read-only query is the reviewer's to approve, anything else only the owner
// approves after the reviewer escalates it or its hold runs out. Only a conversation with no reviewer at all keeps the
// older owner card.
func (s *Service) approveParkWatch(ctx context.Context, ask parkWatchAsk, w *parkWatch) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	s.parkWatchApprovedRisk(w)
	if w.Risk == "forbidden" {
		return errors.New("watch command refused: forbidden")
	}
	st, ok := s.store().(parkWatchStore)
	if !ok {
		return errors.New("watch requires durable storage")
	}
	if w.Risk == "low" {
		return nil
	}
	if s.parkWatchAllowedBySetting(ctx, w) {
		s.logf("watch approval automatically allowed by %s: computer %s, command %q", parkWatchAutoApproveKey, w.Machine, clip(w.Command, 500))
		return nil
	}
	approved, err := st.ParkWatchApproved(ctx, w.Machine, w.Command)
	if err != nil || approved {
		return err
	}
	if s.tryAutonomousParkWatch(ctx, ask, w) {
		return nil
	}
	if ask.Session == "" {
		return errors.New("watch approval has no requester; not parked")
	}
	if ask.Machine == "" {
		ask.Machine = s.conversationMachine(ctx, ask.Session, "")
	}
	s.loadAskLater(ctx)
	// Who reviews it may start the background supervisor: known before the lock below, which only covers finding and
	// raising the card.
	scope := parkWatchScopeOwner
	if parkWatchReviewable(w.Command) {
		scope = parkWatchScopeReviewer
	}
	reviewer := s.parkWatchReviewer(ctx, ask)
	// Finding a pending card and raising a new one is one step: two asks of the same command never raise two cards.
	s.parkWatchAsking.Lock()
	defer s.parkWatchAsking.Unlock()
	s.questions.mu.Lock()
	pending, own := "", false
	for id, q := range s.questions.m {
		if !q.later || q.ix.ToolName != "park_watch" || !time.Now().Before(q.ix.ExpiresAt) {
			continue
		}
		var other parkWatchPermission
		if json.Unmarshal(q.ix.ToolInput, &other) == nil && other.Machine == w.Machine && other.Command == w.Command {
			mine := q.ix.SessionID == ask.Session && q.ix.MachineID == ask.Machine
			if pending == "" || mine {
				pending, own = id, mine
			}
		}
	}
	s.questions.mu.Unlock()
	if pending != "" {
		if !own {
			// Another task or conversation asked for the same command on the same computer: wait on its card, which only
			// its asker may withdraw.
			return fmt.Errorf("watch pending approval %s, asked for the same command on this computer elsewhere; not parked; retry after it is approved", pending)
		}
		return parkWatchPendingError(pending, ask.Agent)
	}
	input := parkWatchPermission{Machine: w.Machine, Command: w.Command}
	id := "ix_" + randomHex(6)
	now := time.Now().UTC()
	ix := proto.Interaction{ID: id, Kind: proto.IxPermission, ToolName: "park_watch", SessionTitle: "Persona", CreatedAt: now,
		ExpiresAt: now.Add(settingCardWait)}
	switch {
	case reviewer != "" && reviewer != ask.Session:
		input.Scope, input.Requester, input.Reviewer, input.TodoID = scope, ask.Session, reviewer, ask.Todo.ID
		ix.MachineID, ix.SessionID = ask.Machine, ask.Session
		ix.Summary = s.parkWatchSummary(ctx, ask, w, scope)
	case !ask.Agent:
		// No reviewer exists apart from the conversation that asked: the owner decides, as before reviewers.
		input.WhyOwner = whyPriority
		ix.MachineID, ix.SessionID, ix.DecisionClass = ask.Machine, ask.Session, proto.DecisionDirection
		ix.Summary = s.parkWatchSummary(ctx, ask, w, "")
	default:
		return errors.New("watch approval has no reachable supervisor; not parked")
	}
	if ix.MachineID == "" {
		return errors.New("watch approval has no reachable supervisor; not parked")
	}
	ix.ToolInput, _ = json.Marshal(input)
	if _, err := s.askLaterStart(ctx, ix); err != nil {
		return fmt.Errorf("watch approval could not be published; not parked: %w", err)
	}
	s.logf("watch approval %s: asked by %s on computer %s, reviewer %q, scope %s", id, short(ask.Session), ix.MachineID, reviewer, input.Scope)
	return parkWatchPendingError(id, ask.Agent)
}

// parkWatchPendingError says the watch waits on card id. A supervising conversation may withdraw its own card; an
// Agent's card is its supervisor's to decline, as the Agent has no withdraw tool.
func parkWatchPendingError(id string, agent bool) error {
	if agent {
		return fmt.Errorf("watch pending approval %s by your supervisor; not parked; retry after approval", id)
	}
	return fmt.Errorf("watch pending approval %s; not parked; retry after approval, or withdraw it with ask_user_withdraw (interaction_id %s) if it is no longer needed", id, id)
}

// observeParkWatch evaluates only a successful execution. The first changed result establishes the baseline.
func observeParkWatch(w parkWatch, prev parkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) parkWatchObservation {
	next := prev
	next.CheckedAt = now
	next.Result = result
	next.Failure = nil
	next.Hit = false
	_, hashErr := hex.DecodeString(result.OutputHash)
	if runErr == nil && (hashErr != nil || len(result.OutputHash) != 64 || result.ExitCode < 0 || result.ExitCode > 1) {
		runErr = errInvalidWatchResult
	}
	if runErr != nil {
		code := assistantwire.TodoWaitWatchFailureCodeExecutionFailed
		switch {
		case errors.Is(runErr, context.DeadlineExceeded):
			code = assistantwire.TodoWaitWatchFailureCodeTimeout
		case errors.Is(runErr, context.Canceled):
			code = assistantwire.TodoWaitWatchFailureCodeCancelled
		case errors.Is(runErr, errInvalidWatchResult):
			code = assistantwire.TodoWaitWatchFailureCodeInvalidResult
		case errors.Is(runErr, errWatchUnavailable):
			code = assistantwire.TodoWaitWatchFailureCodeUnavailable
		}
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: code, Message: clip(runErr.Error(), 2048)}
		next.Failures++
		return next
	}
	next.Failures = 0
	switch w.Trigger {
	case "exit_code":
		next.Hit = result.ExitCode == w.ExitCode
	case "changed":
		if result.ExitCode == 0 {
			next.Hit = prev.Baseline != "" && prev.Baseline != result.OutputHash
			next.Baseline = result.OutputHash
		}
	case "match":
		next.Hit = result.ExitCode == 0 && result.Matched
	}
	return next
}

// sweepParkWatches reconstructs jobs from the review ledger and claims due jobs from durable storage.
func (s *Service) sweepParkWatches(ctx context.Context, now time.Time) {
	st, ok := s.store().(parkWatchStore)
	if !ok {
		return
	}
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool { return t.DoneAt == nil && t.Supervision.parking() != nil })
	for _, t := range tasks {
		p := t.Supervision.parking()
		if p.WatchStopped || p.Evidence == nil || p.Evidence.Kind != "watch" || p.Evidence.Watch == nil {
			continue
		}
		w := p.Evidence.Watch
		condition, _ := json.Marshal(w)
		if err := st.PutParkWatch(ctx, db.ParkWatchRow{TodoID: t.ID, ParkAt: p.At, Machine: w.Machine, Command: w.Command, Condition: condition, Until: p.Until, NextAt: now}); err != nil {
			s.logf("task %s: persist watch: %v", t.ID, err)
		}
	}
	rows, err := st.ClaimParkWatches(ctx, now)
	if err != nil {
		s.logf("claim parked watches: %v", err)
		return
	}
	// Each node enforces its own hard cap. The pass is bounded by the caller's context.
	var jobs sync.WaitGroup
	for _, row := range rows {
		jobs.Go(func() { s.checkParkWatch(ctx, st, row, now) })
	}
	jobs.Wait()
}

func (s *Service) checkParkWatch(ctx context.Context, st parkWatchStore, row db.ParkWatchRow, now time.Time) {
	t, ok := s.todoNow(row.TodoID)
	p := t.Supervision.parking()
	if !ok || t.DoneAt != nil || p == nil || p.WatchStopped || !sameWatchRound(p.At, row.ParkAt) || !now.Before(p.Until) {
		row.Stopped = true
		_, _ = st.FinishParkWatch(ctx, row)
		return
	}
	var w parkWatch
	var prev parkWatchObservation
	if json.Unmarshal(row.Condition, &w) != nil || json.Unmarshal(row.Observation, &prev) != nil || readParkWatch(&w) != nil {
		row.Stopped = true
		_, _ = st.FinishParkWatch(ctx, row)
		return
	}
	s.parkWatchApprovedRisk(&w)
	if w.Risk == "forbidden" {
		row.Stopped = true
		_, _ = st.FinishParkWatch(ctx, row)
		return
	}
	if row.WakeKey != "" {
		s.wakeParkWatch(ctx, row, prev)
		return
	}
	settingAllowed := w.Risk != "low" && s.parkWatchAllowedBySetting(ctx, &w)
	if settingAllowed {
		s.logf("task %s: watch execution automatically allowed by %s: computer %s, command %q", row.TodoID, parkWatchAutoApproveKey, w.Machine, clip(w.Command, 500))
	}
	if w.Risk != "low" && !settingAllowed {
		approved, err := st.ParkWatchApproved(ctx, w.Machine, w.Command)
		if err != nil || !approved {
			return
		}
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(w.Timeout+3)*time.Second)
	defer cancel()
	call := s.call
	if s.devs != nil {
		call = s.nodeCall
	}
	var result proto.RoutineCheckResult
	nodes, announced := s.physicalDevices().(nodeAnnouncer)
	var err error
	if !announced || !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatch) {
		err = errWatchUnavailable
	} else {
		err = call(cctx, w.Machine, proto.MethodWatchCheck, proto.RoutineCheckParams{Command: w.Command, Timeout: w.Timeout, Match: w.Match}, &result)
	}
	next := observeParkWatch(w, prev, result, err, time.Now().UTC())
	s.logf("task %s: watch observation park=%s checked=%s baseline=%t hit=%t failures=%d error=%q", row.TodoID,
		row.ParkAt.Format(time.RFC3339Nano), next.CheckedAt.Format(time.RFC3339Nano), next.Baseline != "", next.Hit, next.Failures, next.failureMessage())
	row.NextAt = now.Add(time.Duration(w.Interval) * time.Second)
	agentWaitFailure := next.Failures >= 3 && p.AgentWait != nil && p.AgentWait.Outcome == ""
	wake := ""
	if next.Hit {
		wake = "hit@" + result.OutputHash
	}
	if next.Failures >= 3 && !prev.FailureTold {
		wake = "failures"
		next.FailureTold = true
	}
	if agentWaitFailure {
		row.Stopped = true
		wake = ""
	}
	row.NextAt = time.Now().UTC().Add(time.Duration(w.Interval) * time.Second)
	row.Observation, _ = json.Marshal(next)
	if wake != "" && row.WakeKey == "" {
		row.WakeKey = wake
	}
	changed, err := st.FinishParkWatch(ctx, row)
	if err != nil || !changed {
		return
	}
	s.todos.writing.Lock()
	_, _, publishErr := s.updateSupervision(ctx, row.TodoID, func(v *Supervision) bool {
		p := v.parking()
		current, exists := s.todoNow(row.TodoID)
		if !exists || current.DoneAt != nil || p == nil || p.WatchStopped || !sameWatchRound(p.At, row.ParkAt) {
			return false
		}
		p.WatchObservation = &next
		if agentWaitFailure {
			p.WatchStopped = true
			p.ParkEndedAt = now.UTC()
			p.AgentWait.Outcome = agentWaitOutcomeFailed
			p.AgentWait.Failure = next.failureMessage()
		}
		return true
	})
	s.todos.writing.Unlock()
	if publishErr != nil {
		s.logf("task %s: publish watch observation: %v", row.TodoID, publishErr)
	}
	if agentWaitFailure && publishErr == nil {
		s.startAgentWaitSweep(ctx, time.Now())
		return
	}
	if row.WakeKey != "" {
		s.wakeParkWatch(ctx, row, next)
	}
}

func (s *Service) wakeParkWatch(ctx context.Context, row db.ParkWatchRow, o parkWatchObservation) {
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	v, changed, err := s.updateSupervision(ctx, row.TodoID, func(v *Supervision) bool {
		p := v.parking()
		current, exists := s.todoNow(row.TodoID)
		if !exists || current.DoneAt != nil || p == nil || p.WatchStopped || !sameWatchRound(p.At, row.ParkAt) {
			return false
		}
		p.WatchObservation = &o
		v.State = reviewPending
		return true
	})
	if err != nil {
		s.logf("task %s: watch wake: %v", row.TodoID, err)
	}
	if changed {
		s.logf("task %s: watch requested review park=%s hit=%t failures=%d", row.TodoID, row.ParkAt.Format(time.RFC3339Nano), o.Hit, o.Failures)
		s.signal(superviseSignal{Todo: row.TodoID, Kind: sigReview, Key: reviewKey(&v), ParkWake: true})
	}
}

// startParkWatchSweep never holds up supervision while a node is offline.
func (s *Service) startParkWatchSweep(ctx context.Context, now time.Time) {
	if s.stopping.Load() || ctx.Err() != nil || !s.parkWatchSweep.TryLock() {
		return
	}
	if s.stopping.Load() || ctx.Err() != nil {
		s.parkWatchSweep.Unlock()
		return
	}
	go func() {
		defer s.parkWatchSweep.Unlock()
		bounded, cancel := context.WithTimeout(ctx, 150*time.Second)
		defer cancel()
		s.sweepParkWatches(bounded, now)
	}()
}

// agentParkWatchRequest admits a monitor only for the reporting agent's own task.
type agentParkWatchRequest struct {
	Condition parkWatch `json:"condition"`
	Until     string    `json:"until"`
	Wake      string    `json:"wake"`
	Target    string    `json:"target"`
}

func (s *Service) parkAgentWatch(ctx context.Context, t Todo, machine, session string, input agentParkWatchRequest, reason string, now time.Time) (string, error) {
	if t.DoneAt != nil || t.Supervision == nil {
		return "", errors.New("watch requires your open supervised task")
	}
	evidence := &ParkEvidence{Kind: "watch", Target: input.Target, Wake: input.Wake, NextActor: nextActorExternal, Watch: &input.Condition}
	p, err := readPark(reason, input.Until, parkExternalEvent, evidence, now)
	if err != nil {
		return "", err
	}
	ask := parkWatchAsk{Todo: t, Machine: machine, Session: session, Agent: true, Target: p.Evidence.Target, Wake: p.Evidence.Wake, Reason: p.Reason}
	if err := s.approveParkWatch(ctx, ask, p.Evidence.Watch); err != nil {
		return "", err
	}
	s.todos.writing.Lock()
	defer s.todos.writing.Unlock()
	var admissionErr error
	_, changed, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		current, ok := s.taskOf(ctx, machine, session)
		if !ok || current.ID != t.ID || current.DoneAt != nil {
			return false
		}
		var reading *parkWaitReading
		reading, admissionErr = v.nextParkReading(p, nil)
		if admissionErr != nil {
			return false
		}
		p.Count, p.waitReading = reading.Count, reading
		p.Evidence.RecordedBy = "agent:" + session
		v.Reviews = append(v.Reviews, TaskReview{At: now.UTC(), Verdict: reviewParked, Reason: p.Reason, Until: p.Until, WaitingOn: parkExternalEvent, Evidence: p.Evidence, Parks: reading.Count, WaitReading: reading})
		v.State = reviewParked
		return true
	})
	if err != nil {
		return "", err
	}
	if admissionErr != nil {
		return "", admissionErr
	}
	if !changed {
		return "", errors.New("task changed or consecutive parking limit reached")
	}
	return parkedAnswer(t.ID, p, s.location(ctx)), nil
}

// PostgreSQL timestamps keep microseconds; reviews are JSON and can retain nanoseconds.
func sameWatchRound(a, b time.Time) bool {
	return !a.IsZero() && a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

// Approval authorizes only the exact command/computer. It never parks a task on its own. Scope, Requester, Reviewer and
// TodoID are set on a card that goes to an internal reviewer first; WhyOwner only on the older owner card.
type parkWatchPermission struct {
	WhyOwner  string `json:"why_owner,omitempty"`
	Machine   string `json:"machine"`
	Command   string `json:"command"`
	Scope     string `json:"scope,omitempty"`
	Requester string `json:"requester,omitempty"`
	Reviewer  string `json:"reviewer,omitempty"`
	TodoID    string `json:"todo_id,omitempty"`
}

// The two scopes of a reviewed watch command: a read-only query the internal reviewer may approve, or a command only
// the owner approves (the reviewer may still decline it, or escalate it).
const (
	parkWatchScopeReviewer = "reviewer"
	parkWatchScopeOwner    = "owner"
)

// recordParkWatchPermission keeps the approval of the exact computer and command: the owner's own allow, or the internal
// reviewer's allow of a read-only query. The reviewer is never the requester: the route refuses that answer
// (answerParkWatchCard, routedTo), and the binding says so too.
func (s *Service) recordParkWatchPermission(ctx context.Context, ix proto.Interaction, r proto.Resolution) error {
	if ix.ToolName != "park_watch" || ix.Kind != proto.IxPermission {
		return nil
	}
	var input parkWatchPermission
	if json.Unmarshal(ix.ToolInput, &input) != nil || input.Machine == "" || input.Command == "" {
		return errors.New("invalid watch approval binding")
	}
	if !r.UserAllowed() && !parkWatchReviewerAllowed(ix, input, r) {
		return nil
	}
	st, ok := s.store().(parkWatchStore)
	if !ok {
		return errors.New("watch approval requires durable storage")
	}
	return st.ApproveParkWatch(ctx, input.Machine, input.Command, ix.ID, time.Now().UTC())
}

// parkWatchReviewerAllowed is the internal reviewer's allow of a read-only query on its own card.
func parkWatchReviewerAllowed(ix proto.Interaction, input parkWatchPermission, r proto.Resolution) bool {
	return r.AnsweredBy == proto.AnsweredByAssistant && r.Allow != nil && *r.Allow && !r.Late && !r.Dismiss && !r.Cancel &&
		!ix.DecisionClass.Valid() && input.Scope == parkWatchScopeReviewer && input.Reviewer != "" &&
		input.Requester == ix.SessionID && input.Reviewer != input.Requester
}
