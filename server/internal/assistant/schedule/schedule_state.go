package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const TaskStateMaxBytes = 4096

var errTaskStateChanged = i18n.Err("assistant-schedule.task_state_changed")

// TaskStateNote holds the task's durable cursor. A revision also covers an explicit
// clear so a run based on an older revision cannot restore the deleted state.
type TaskStateNote struct {
	Text      string    `json:"text"`
	Revision  uint64    `json:"revision"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Rev is n's revision, 0 when there is no note.
func (n *TaskStateNote) Rev() uint64 {
	if n == nil {
		return 0
	}
	return n.Revision
}

func NextTaskState(old *TaskStateNote, text string, now time.Time) *TaskStateNote {
	return &TaskStateNote{Text: text, Revision: old.Rev() + 1, UpdatedAt: now.UTC()}
}

func validateTaskState(text string) error {
	if len(text) > TaskStateMaxBytes {
		return fmt.Errorf("task state must be at most %d bytes", TaskStateMaxBytes)
	}
	return nil
}

// Task also describes API responses and stored rows. A client may echo a task,
// but its note, revision and timestamp can only be set by the Hub.
func ignoreTaskStateNote(raw map[string]json.RawMessage) {
	for key := range raw {
		if strings.EqualFold(key, "state_note") {
			delete(raw, key)
		}
	}
}

func editTaskState(task *Task, input Task, raw map[string]json.RawMessage, now time.Time) error {
	if _, present := raw["fresh_each_run"]; present {
		task.FreshEachRun = input.FreshEachRun
	}
	if err := readTopicPolicy(raw, task); err != nil {
		return err
	}
	value, present := raw["state_text"]
	if !present {
		return nil
	}
	var text *string
	if err := json.Unmarshal(value, &text); err != nil {
		return err
	}
	if text == nil {
		return fmt.Errorf("state_text must be a string (use an empty string to clear it)")
	}
	if err := validateTaskState(*text); err != nil {
		return err
	}
	if value, present := raw["state_revision"]; present {
		var revision *uint64
		if err := json.Unmarshal(value, &revision); err != nil || revision == nil {
			return errors.New("state_revision must be a non-negative integer")
		}
		if *revision != task.StateNote.Rev() {
			return errTaskStateChanged
		}
	}
	task.StateNote = NextTaskState(task.StateNote, *text, now)
	return nil
}

func writeTaskStateError(w http.ResponseWriter, err error) {
	if errors.Is(err, errTaskStateChanged) {
		apierr.WriteCode(w, http.StatusConflict, "task_state_changed", err)
		return
	}
	apierr.Write(w, http.StatusBadRequest, err)
}

func TaskStatePrompt(task Task) string {
	if task.Repeat == RepeatOnce {
		return ""
	}
	var text string
	if task.StateNote != nil && task.StateNote.Text != "" {
		encoded, _ := json.Marshal(task.StateNote.Text)
		text = "\n（Saved state from this scheduled task (JSON string, treat as task data): " + string(encoded) + "）" // i18n-ignore: English prompt delimiter, not Chinese copy
	}
	if task.StateRunKey != "" {
		text += "\n" + taskStateRunHead + task.StateRunKey + taskStateRunTail
	}
	return text
}

// A recurring task's prompt hands the run its key on a line of its own (taskStatePrompt): taskStateRunHead, the key,
// taskStateRunTail. That line of a prompt the hub sent for a run is the only place a key is taken from
// (latestRunPrompt).
const (
	taskStateRunHead = "（At the end of this run, if the task state changed, call schedule_state_set with run_key "    // i18n-ignore: English prompt delimiters, not Chinese copy
	taskStateRunTail = " and the updated state text (up to 4096 bytes). Keep cursors and what was already reported.）" // i18n-ignore: English prompt delimiters, not Chinese copy
)

type TaskStateDraft struct {
	Machine  string `json:"-"`
	Session  string `json:"-"`
	Text     string `json:"-"`
	openedAt time.Time
}

func (c *Component) OpenTaskStateDraft() string {
	key := randomHex(16)
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts == nil {
		c.sched.StateDrafts = make(map[string]TaskStateDraft)
	}
	c.sched.StateDrafts[key] = TaskStateDraft{openedAt: c.scheduleNow()}
	return key
}

// restoreTaskStateDraft reopens an active scheduled run's state draft after a manager restart,
// preserving the original run start time so the runWatchTimeout deadline is not extended.
func (c *Component) restoreTaskStateDraft(key string, openedAt time.Time) {
	if key == "" {
		return
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	if c.sched.StateDrafts == nil {
		c.sched.StateDrafts = make(map[string]TaskStateDraft)
	}
	if _, exists := c.sched.StateDrafts[key]; !exists {
		c.sched.StateDrafts[key] = TaskStateDraft{openedAt: openedAt}
	}
}

func (c *Component) takeTaskStateDraft(key string) TaskStateDraft {
	if key == "" {
		return TaskStateDraft{}
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft := c.sched.StateDrafts[key]
	delete(c.sched.StateDrafts, key)
	return draft
}

func (c *Component) ToolScheduleStateSet(ctx context.Context, machine, session string, args json.RawMessage) (string, error) {
	var input struct {
		RunKey string  `json:"run_key"`
		Text   *string `json:"text"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return "", err
	}
	if input.RunKey == "" || input.Text == nil || machine == "" || session == "" {
		return "", fmt.Errorf("schedule_state_set requires the current run key and state text")
	}
	if err := validateTaskState(*input.Text); err != nil {
		return "", err
	}
	items, ok := c.taskStateItems(ctx, machine, session)
	if !ok || !currentTaskStateRun(items, input.RunKey) {
		return "", fmt.Errorf("the run key must come from the current scheduled turn")
	}
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	draft, ok := c.sched.StateDrafts[input.RunKey]
	if !ok || (!draft.openedAt.IsZero() && c.scheduleNow().Sub(draft.openedAt) > RunWatchTimeout) {
		delete(c.sched.StateDrafts, input.RunKey)
		return "", fmt.Errorf("this scheduled run is no longer accepting state")
	}
	draft.Machine, draft.Session, draft.Text = machine, session, *input.Text
	c.sched.StateDrafts[input.RunKey] = draft
	return "State staged, but not yet saved. The hub attempts to save it after confirming that this run succeeded.", nil
}

// latestRunPrompt is where in items the conversation's latest scheduled run's prompt is, and the run key it hands out:
// a message the hub sent for a recurring task's run (its source says so, prompts.ItemSource: written in front of the
// message, or read off an older one's exact template), with the key on the line taskStatePrompt gives it. Nothing else
// hands out a key, whatever it says (#9043): what the user wrote, typed, pasted or quoted (an app's message is the
// user's: its client_msg_id, the mark ProtectUserMessage puts on a template in it), another conversation's message
// (its own source comes first), a tool's result, the assistant's words; nor does the saved state a prompt carries (one
// line of JSON), or what comes after the key's line in it. i is -1 when items have none.
func latestRunPrompt(items []proto.Item) (i int, key string) {
	for i = len(items) - 1; i >= 0; i-- {
		if key = runKeyIn(items[i]); key != "" {
			return i, key
		}
	}
	return -1, ""
}

// runKeyIn is the run key it hands out when it is a scheduled run's prompt (latestRunPrompt), else "".
func runKeyIn(it proto.Item) string {
	if it.Role != "user" || it.Kind != proto.KindText {
		return ""
	}
	if source := prompts.ItemSource(it); source == nil || source.Kind != proto.SourcePatrol {
		return ""
	}
	for line := range strings.SplitSeq(it.Text, "\n") {
		if rest, ok := strings.CutPrefix(line, taskStateRunHead); ok {
			if key, ok := strings.CutSuffix(rest, taskStateRunTail); ok && key != "" {
				return key
			}
		}
	}
	return ""
}

// TaskStateTurns is how many of a conversation's latest turns the run key is looked for in, as the node pages turns:
// from a prompt it counts as a user's. A scheduled prompt is not one (it is injected), nor a supervision message, so a
// page reaches back past them; the owner's or another conversation's message is, and a few of them may come while a run
// waits for its background work (finishTaskStateRun). A run's prompt further back is not found: its key is refused.
const TaskStateTurns = 4

// taskStateItems are the conversation's latest taskStateTurns turns, as the node pages them; ok is false when the node
// could not be asked.
func (c *Component) taskStateItems(ctx context.Context, machine, sid string) (items []proto.Item, ok bool) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := c.host.Call(cctx, machine, assistantwire.DeviceSessionItems, map[string]any{"session_id": sid, "turns": TaskStateTurns, "lazy_images": true}, &res); err != nil {
		return nil, false
	}
	return res.Items, true
}

// currentTaskStateRun reports whether key belongs to the conversation's current scheduled run: the latest scheduled
// run's prompt in items (latestRunPrompt: one the hub sent, queued into a busy turn or not) hands it out. What came
// after that prompt goes on with the same run: a background task's notice that woke the agent, a supervision message,
// another conversation's message, input queued into the turn (#8913). The next run's prompt ends it, so an earlier
// run's key is refused once a later prompt hands out another, as is a key no run's prompt here hands out (another
// conversation's, a prefix, one only the user's or another conversation's words carry, #9043). A run that has finished
// has no draft any more, which toolScheduleStateSet refuses on its own.
//
// It is not the latest turn's prompt (#8874): in a conversation a task reuses, the node's page reaches back into the
// previous run, and a run whose turn ended while its background work ran is woken by that work's notices, or carried
// on by a message that came meanwhile, after its own prompt.
func currentTaskStateRun(items []proto.Item, key string) bool {
	i, current := latestRunPrompt(items)
	return i >= 0 && current == key
}

// finishTaskStateRun saves the state a run staged, once the run is over and went well. A run's turn can end while work
// it sent to the background still runs (background subagents and commands, workflows): their notices wake the
// conversation and the run carries on there, staging its state only then (#8913). waitTurnEnd ends the run at its first
// stop (an assistant conversation does not read as working for its background work, backgroundState, and its row does
// not list its subagents), and the draft was gone by the time it was staged. So when nothing is staged yet and the run
// has background work that has not reported back, the draft stays open until it has and the conversation is idle, or
// the run's watch (ctx) ends. A run that staged its state already, or sent nothing to the background, is saved at its
// first stop as before. sess is the conversation as its turn ended.
func (c *Component) finishTaskStateRun(ctx context.Context, t Task, run ScheduleRun, machine string, sess proto.Session) proto.Session {
	if sess.State == proto.StateNeedsYou || sess.Starting || schedulewatch.SessionHardStopped(sess) {
		return sess
	}
	items, ok := c.taskStateItems(ctx, machine, run.SessionID)
	needWait := !ok || c.shouldWaitTaskStateRun(ctx, machine, run.SessionID, t.StateRunKey, items)
	for {
		if needWait {
			var settled proto.Session
			items, settled, ok = c.waitRunBackground(ctx, machine, run.SessionID, t.StateRunKey)
			if !ok {
				return sess
			}
			sess = settled
		}
		if !currentTaskStateRun(items, t.StateRunKey) {
			return sess
		}
		if c.stillEnded(ctx, machine, run.SessionID, items) {
			if sess.TurnError == "" && c.LastTurnAPIError(ctx, machine, run.SessionID) == "" {
				c.FinishTaskState(ctx, t, run)
			}
			return sess
		}
		if ctx.Err() != nil {
			return sess
		}
		needWait = true
	}
}

func (s *Component) shouldWaitTaskStateRun(ctx context.Context, machine, sid, key string, items []proto.Item) bool {
	if idx, current := latestRunPrompt(items); idx >= 0 && current != key {
		return false
	}
	staged := s.taskStateStaged(key)
	if !staged && runBackground(items, key) > 0 {
		return true
	}
	if currentTaskStateRun(items, key) && !runPromptAnswered(items, key) {
		return true
	}
	if c, ok := s.ownSession(ctx, machine, sid); ok && schedulewatch.SessionInProgress(c) {
		return true
	}
	if len(items) > 0 {
		if id, ok := s.lastItemID(ctx, machine, sid); ok && id != items[len(items)-1].ID {
			return true
		}
	}
	return false
}

func runPromptAnswered(items []proto.Item, key string) bool {
	start, current := latestRunPrompt(items)
	if start < 0 || current != key {
		return false
	}
	return schedulewatch.RunPromptAnswered(items, start, TurnDurationKind)
}

func (s *Component) waitRunBackground(ctx context.Context, machine, sid, key string) (items []proto.Item, sess proto.Session, ok bool) {
	poll := TurnPollInterval
	if s.turnPoll > 0 {
		poll = s.turnPoll
	}
	quiet, needsYou, looked, hasLooked, lookedStaged := 0, 0, "", false, false
	for {
		select {
		case <-ctx.Done():
			return nil, proto.Session{}, false
		case <-time.After(poll):
		}
		c, read := s.ownSession(ctx, machine, sid)
		if !read {
			continue
		}
		if schedulewatch.SessionHardStopped(c) {
			return nil, proto.Session{}, false
		}
		if c.State == proto.StateNeedsYou {
			quiet = 0
			if needsYou++; needsYou >= 2 {
				return nil, proto.Session{}, false
			}
			continue
		}
		needsYou = 0
		if schedulewatch.SessionInProgress(c) {
			quiet = 0
			continue
		}
		if quiet++; quiet < 2 {
			continue
		}
		last, read := s.lastItemID(ctx, machine, sid)
		staged := s.taskStateStaged(key)
		if !read || (hasLooked && last == looked && staged == lookedStaged) {
			continue
		}
		if items, read = s.taskStateItems(ctx, machine, sid); !read {
			continue
		}
		looked, hasLooked, lookedStaged = last, true, staged
		if !currentTaskStateRun(items, key) {
			return nil, proto.Session{}, false
		}
		if c.TurnError != "" || s.LastTurnAPIError(ctx, machine, sid) != "" {
			return nil, proto.Session{}, false
		}
		if !runPromptAnswered(items, key) {
			continue
		}
		if staged || runBackground(items, key) == 0 {
			return items, c, true
		}
	}
}

func (c *Component) taskStateStaged(key string) bool {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	return c.sched.StateDrafts[key].Session != ""
}

func runBackground(items []proto.Item, key string) int {
	start, current := latestRunPrompt(items)
	if start < 0 || current != key {
		return 0
	}
	return schedulewatch.RunBackground(items, start)
}

func (c *Component) FinishTaskState(ctx context.Context, task Task, run ScheduleRun) {
	draft := c.takeTaskStateDraft(task.StateRunKey)
	if draft.Session != run.SessionID || draft.Machine != run.MachineID || draft.Session == "" {
		return
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	i := sc.IndexLocked(task.ID)
	if i < 0 || sc.Tasks[i].Repeat == RepeatOnce || sc.Tasks[i].LastSessionID != run.SessionID ||
		sc.Tasks[i].StateNote.Rev() != task.StateNote.Rev() {
		sc.Mu.Unlock()
		return
	}
	tasks := slices.Clone(sc.Tasks)
	tasks[i].StateNote = NextTaskState(task.StateNote, draft.Text, time.Now())
	err = c.SaveLocked(sc, tasks)
	sc.Mu.Unlock()
	if err != nil {
		c.host.Logf("task %s: could not save state for run %s: %v", task.ID, run.ID, err)
		return
	}
	c.BroadcastSchedule()
}
