package assistant

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// The no_progress signal (#10089): a supervised task's agent keeps its session moving, so `stalled` never comes, but
// what it does is only waiting, polling or the same command again, with no real progress. `stalled` reads whether the
// transcript moved; this reads what moved it.
//
// Progress starts a new stretch: a report_to_supervisor with evidence or a later step (reportNow), a done_when
// criterion whose state or evidence changed (recordCriterionReports), the agent's own plan with more steps done or
// another current step, a tool call that changes something (an edit, a write, a commit, a push, a PR opened or merged,
// a release, a deploy), a real build or test, and a message from the user or the supervisor. Transcript writes, reports
// without evidence and reading or searching are not progress by themselves.
//
// Each tool call the hub sees (a new ActivityAt, from the session lists and the supervision pass) counts once when it
// is a wait, or as a repeated neutral read. A different neutral read is kept out of the denominator. A call is a wait
// when its activity is waiting (sleep, until, while, wait, ScheduleWakeup, Monitor, background output), checking CI,
// a GitHub read after an open delivery PR exists or when the same line repeats, or when it says the same as an earlier
// call of the stretch. The signal comes for a working agent once the stretch is spinAfter old, the hub saw at least
// superviseSpinCalls calls in it, at least four in five were waits, and the latest one is recent (an agent that went
// silent is `stalled`'s).
//
// The watch is in memory: after a manager restart a stretch starts over, so the signal can come later, never sooner.

var (
	// superviseSpinMin is the least time with no progress, only waits, that counts as spinning (or 1.5× what the task
	// should take).
	superviseSpinMin = 30 * time.Minute
	// superviseSpinCalls is the least number of tool calls the hub must have seen in the stretch.
	superviseSpinCalls = 4
	// supervisePostPRSpin is the shorter no-progress window once an open delivery PR is in hand or was created.
	supervisePostPRSpin = 10 * time.Minute
	// superviseSpinIdle is how long an agent's watch is kept after it was last seen in a list.
	superviseSpinIdle = 6 * time.Hour
)

// spinLines bounds the activity lines a stretch remembers; a line past it counts as a new one.
const spinLines = 64

// spinAfter is how long a task that should take expect minutes may go with only waits before its supervisor hears of it.
func spinAfter(expect int) time.Duration {
	return max(superviseSpinMin, time.Duration(expect)*time.Minute*3/2)
}

// spinWatch is what the hub saw of one agent since its last progress.
type spinWatch struct {
	since      time.Time // the stretch began: when the agent was first seen, or its last progress
	progressAt time.Time // the last real progress or message, unlike since, never merely the first observation
	lastCall   time.Time // the latest tool call's ActivityAt
	seen       time.Time // when the agent was last observed
	calls      int       // tool calls seen in the stretch
	waits      int       // of them, waits or repeats
	lines      map[string]int
	plan       bool // a plan was seen: planDone and planCur hold
	planDone   int
	planCur    string
	postPR     bool   // an open delivery PR was created or is associated with the task
	postPRTask string // the task whose open PR postPR describes; empty until a task binds it
	bgSeen     bool   // background work was observed at least once
	bg         bgProgressSnap
	step       int // the latest step its reports named
}

type workflowProgressSnap struct {
	status        proto.WorkflowStatus
	running       bool
	phase         proto.WorkflowPhase
	phaseIndex    int
	agentsStarted int
	agentsDone    int
	agentsFailed  int
	calls         int
	updatedAt     time.Time
	endedAt       time.Time
}

type subagentProgressSnap struct {
	running   bool
	steps     int
	updatedAt time.Time
}

type bgProgressSnap struct {
	workflows map[string]workflowProgressSnap
	subagents map[string]subagentProgressSnap
	tasks     map[string]time.Time
}

func workflowSnapKey(w proto.Workflow, idx int) string {
	return cmp.Or(string(w.RunID), string(w.TaskID), string(w.ToolUseID), w.Name, fmt.Sprintf("idx:%d", idx))
}

func workflowSnapshot(w proto.Workflow) workflowProgressSnap {
	updated := w.UpdatedAt
	for _, a := range w.Agents {
		if a.StartedAt.After(updated) {
			updated = a.StartedAt
		}
		if a.UpdatedAt.After(updated) {
			updated = a.UpdatedAt
		}
		if !a.EndedAt.IsZero() && a.EndedAt.After(updated) {
			updated = a.EndedAt
		}
	}
	var ended time.Time
	if !w.EndedAt.IsZero() {
		ended = w.EndedAt
	}
	return workflowProgressSnap{status: w.Status, running: taskprojection.WorkflowRunning(w), phase: w.Phase, phaseIndex: w.PhaseIndex,
		agentsStarted: w.AgentsStarted, agentsDone: w.AgentsDone, agentsFailed: w.AgentsFailed, calls: w.Calls, updatedAt: updated,
		endedAt: ended}
}

func backgroundProgressSnapshot(c proto.Session) bgProgressSnap {
	var snap bgProgressSnap
	if len(c.Workflows) > 0 {
		snap.workflows = make(map[string]workflowProgressSnap, len(c.Workflows))
		for i, w := range c.Workflows {
			snap.workflows[workflowSnapKey(w, i)] = workflowSnapshot(w)
		}
	}
	if len(c.Subagents) > 0 {
		snap.subagents = make(map[string]subagentProgressSnap, len(c.Subagents))
		for i, a := range c.Subagents {
			key := cmp.Or(a.ID, a.SessionID, a.ToolUseID, fmt.Sprintf("idx:%d", i))
			snap.subagents[key] = subagentProgressSnap{running: a.Running, steps: a.Steps, updatedAt: a.UpdatedAt}
		}
	}
	i := 0
	for t := range c.BlockingBackground() {
		if snap.tasks == nil {
			snap.tasks = make(map[string]time.Time)
		}
		key := cmp.Or(string(t.ID), string(t.RunID))
		if key == "" {
			// Index only the blocking tasks so starting or stopping a daemon
			// cannot make an anonymous command look new.
			key = fmt.Sprintf("%s:%s:%s:%d", t.Kind, t.Command, t.Description, i)
		}
		snap.tasks[key] = t.StartedAt
		i++
	}
	return snap
}

func backgroundProgressed(prev, cur bgProgressSnap) bool {
	for k, w := range cur.workflows {
		p, ok := prev.workflows[k]
		if !ok {
			if w.running || w.status != proto.WorkflowStalled {
				return true
			}
			continue
		}
		if w.phase != p.phase || w.phaseIndex > p.phaseIndex || w.agentsStarted > p.agentsStarted ||
			w.agentsDone > p.agentsDone || w.agentsFailed > p.agentsFailed || w.calls > p.calls ||
			w.updatedAt.After(p.updatedAt) || w.endedAt.After(p.endedAt) ||
			(p.running && !w.running && w.status != proto.WorkflowStalled) {
			return true
		}
	}
	for k, a := range cur.subagents {
		p, ok := prev.subagents[k]
		if !ok {
			if a.running {
				return true
			}
			continue
		}
		if a.steps > p.steps || a.updatedAt.After(p.updatedAt) {
			return true
		}
	}
	for k, started := range cur.tasks {
		prevStarted, ok := prev.tasks[k]
		if !ok || started.After(prevStarted) {
			return true
		}
	}
	return false
}

func (w *spinWatch) restart(now time.Time) {
	w.since, w.progressAt, w.calls, w.waits, w.lines = now, now, 0, 0, nil
}

type progressBook struct {
	mu sync.Mutex
	m  map[[2]string]*spinWatch
}

// watchLocked is k's watch, made on first sight (b.mu held).
func (b *progressBook) watchLocked(k [2]string, now time.Time) *spinWatch {
	if b.m == nil {
		b.m = map[[2]string]*spinWatch{}
	}
	w := b.m[k]
	if w == nil {
		w = &spinWatch{since: now}
		b.m[k] = w
	}
	w.seen = now
	return w
}

// activity kinds, for the watch
const (
	callNeutral = iota
	callWait
	callProgress
)

var (
	waitActivities = []string{"act_waiting", "act_waiting_task", "act_ci"}
	// act_pr_create is deliberately not progress: a failed or dry-run create has no PR identity and must not reset the
	// ordinary window. A recorded open delivery PR changes later reads to waits through bindPostPR.
	progressActivities = []string{"act_edit", "act_write", "act_commit", "act_push", "act_pr_merge", "act_release", "act_deploy", "act_test", "act_build"}
)

func activityKey(line string) string {
	key, _ := transcript.ActivityKey(line)
	if key == "" {
		if verb, _, ok := strings.Cut(line, " "); ok {
			key, _ = transcript.ActivityKey(verb)
		}
	}
	return key
}

// activityCall is what kind of call an activity line (transcript.Activity) says: its fixed line, or its verb.
func activityCall(line string) int {
	key := activityKey(line)
	switch {
	case slices.Contains(waitActivities, key):
		return callWait
	case slices.Contains(progressActivities, key):
		return callProgress
	}
	return callNeutral
}

// observeProgress takes in what c shows now: a plan that moved, background workflow/subagent/task progress,
// and a tool call not seen yet.
func (s *Service) observeProgress(c proto.Session, now time.Time) {
	if c.SessionID == "" || c.Assistant {
		return
	}
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.watchLocked([2]string{c.MachineID, c.SessionID}, now)
	w.observe(c, now)
}

// observeProgressForTask binds the task's post-PR context before observing its session's new activity. The
// supervision prepare pass must use this, not observeProgress, when the same session may be shared by more than one
// task.
func (s *Service) observeProgressForTask(t Todo, c proto.Session, now time.Time) {
	if c.SessionID == "" || c.Assistant {
		return
	}
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.watchLocked([2]string{c.MachineID, c.SessionID}, now)
	bindPostPR(w, t)
	w.observe(c, now)
}

// observe is observeProgress for a watch whose caller already holds progressBook.mu.
func (w *spinWatch) observe(c proto.Session, now time.Time) {
	if p := c.Plan; p != nil {
		if w.plan && (p.Done > w.planDone || p.Current != w.planCur) {
			w.restart(now)
		}
		w.plan, w.planDone, w.planCur = true, p.Done, p.Current
	}
	curBG := backgroundProgressSnapshot(c)
	if w.bgSeen && backgroundProgressed(w.bg, curBG) {
		w.restart(now)
	}
	w.bgSeen, w.bg = true, curBG
	if c.ActivityAt == nil || c.Activity == "" || !c.ActivityAt.After(w.lastCall) {
		return
	}
	w.lastCall = *c.ActivityAt
	line := strings.TrimSpace(c.Activity)
	switch kind := activityCall(line); {
	case kind == callProgress:
		w.restart(now)
	default:
		key := activityKey(line)
		if key == "act_github_read" && (w.postPR || w.lines[line] > 0) || kind == callNeutral && w.postPR {
			kind = callWait
		}
		if kind == callNeutral && w.lines[line] == 0 {
			w.noteLine(line)
			return
		}
		w.calls++
		if kind == callWait || w.lines[line] > 0 {
			w.waits++
		}
		w.noteLine(line)
	}
}

func (w *spinWatch) noteLine(line string) {
	if w.lines == nil {
		w.lines = map[string]int{}
	}
	if _, ok := w.lines[line]; ok || len(w.lines) < spinLines {
		w.lines[line]++
	}
}

func (s *Service) lastProgressAt(machine, session string) time.Time {
	if session == "" {
		return time.Time{}
	}
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	if w := b.m[[2]string{machine, session}]; w != nil {
		return w.progressAt
	}
	return time.Time{}
}

// progressMade: machine/session made progress, or was told something (a new stretch begins).
func (s *Service) progressMade(machine, session string, now time.Time) {
	if session == "" {
		return
	}
	b := &s.progress
	b.mu.Lock()
	b.watchLocked([2]string{machine, session}, now).restart(now)
	b.mu.Unlock()
}

// progressReported: a report_to_supervisor is progress when it carries evidence or names a later step.
func (s *Service) progressReported(machine, session string, evidence, step int, now time.Time) {
	if session == "" {
		return
	}
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.watchLocked([2]string{machine, session}, now)
	if evidence > 0 || step > w.step {
		w.restart(now)
	}
	w.step = max(w.step, step)
}

// progressSessions forgets the watches of machine's sessions the list no longer has, and of any not seen for long.
// It deliberately does not observe activity: a session list has no task context, and a session-level post-PR flag
// must not classify a new ActivityAt before the supervision prepare pass can bind it to a task.
func (s *Service) progressSessions(d DeviceSessions, now time.Time) {
	listed := make(map[string]bool, len(d.Sessions))
	for _, c := range d.Sessions {
		listed[c.SessionID] = true
	}
	b := &s.progress
	b.mu.Lock()
	for k, w := range b.m {
		if k[0] == d.MachineID && !listed[k[1]] || now.Sub(w.seen) > superviseSpinIdle {
			delete(b.m, k)
		}
	}
	for _, c := range d.Sessions {
		if w := b.m[[2]string{d.MachineID, c.SessionID}]; w != nil {
			w.seen = now
		}
	}
	b.mu.Unlock()
}

// noProgressKey names a stretch: the session and when it began.
func noProgressKey(session string, since time.Time) string {
	return session + "@" + since.UTC().Format(time.RFC3339Nano)
}

// noProgressSignal: c, an agent of supervised task t, works but has only waited since its last progress.
func (s *Service) noProgressSignal(t Todo, c proto.Session, now time.Time) (superviseSignal, bool) {
	if t.Supervision == nil || c.Assistant || c.State != proto.StateWorking {
		return superviseSignal{}, false
	}
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.watchLocked([2]string{c.MachineID, c.SessionID}, now)
	bindPostPR(w, t)
	w.observe(c, now)
	if taskprojection.AliveBackgroundWork(c, now) {
		return superviseSignal{}, false
	}
	expect := t.Supervision.ExpectMinutes
	after := spinAfter(expect)
	if w.postPR {
		after = supervisePostPRSpin
	}
	if w.calls < superviseSpinCalls || w.waits*5 < w.calls*4 || now.Sub(w.since) < after ||
		now.Sub(w.lastCall) > stallAfter(expect) {
		return superviseSignal{}, false
	}
	g := superviseSignal{Todo: t.ID, Kind: sigNoProgress, Key: noProgressKey(c.SessionID, w.since), Machine: c.MachineID,
		Session: c.SessionID, Minutes: int(now.Sub(w.since).Minutes()), Calls: w.calls, Waits: w.waits, Detail: w.topLines(3)}
	return g, true
}

// bindPostPR makes the watch describe this task before observing its new activity. A watch is per session, so a task
// with no recorded PR must clear any post-PR state left by another task sharing the session.
func bindPostPR(w *spinWatch, t Todo) {
	if openDeliveryPR(t) {
		w.postPR, w.postPRTask = true, t.ID
		return
	}
	w.postPR, w.postPRTask = false, ""
}

// openDeliveryPR reports whether t has a delivery PR whose current state is open or not yet known.
func openDeliveryPR(t Todo) bool {
	if t.PRURL == "" {
		return false
	}
	p := t.PRStatus
	if p == nil {
		return true
	}
	if p.URL != "" && !sameReplyPR(p.URL, t.PRURL) {
		return false
	}
	return p.State == "" || p.State == "open"
}

// noProgressHolds: g's stretch is still the one its agent is in (no progress came while it waited to go out).
func (s *Service) noProgressHolds(g superviseSignal) bool {
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.m[[2]string{g.Machine, g.Session}]
	return w != nil && noProgressKey(g.Session, w.since) == g.Key
}

// topLines are the n activity lines seen most in the stretch, the most first: what it keeps doing.
func (w *spinWatch) topLines(n int) string {
	type seen struct {
		line  string
		count int
	}
	list := make([]seen, 0, len(w.lines))
	for l, c := range w.lines {
		list = append(list, seen{l, c})
	}
	slices.SortFunc(list, func(a, b seen) int { return cmp.Or(b.count-a.count, strings.Compare(a.line, b.line)) })
	out := make([]string, 0, n)
	for i := 0; i < len(list) && i < n; i++ {
		out = append(out, list[i].line)
	}
	return strings.Join(out, "; ")
}
