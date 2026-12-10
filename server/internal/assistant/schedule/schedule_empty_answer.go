package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/proto"
)

// failEmpty extends t's persisted empty-answer streak by one (#26235) and reports whether it reached the cap.
func (t *Task) failEmpty(now time.Time) bool {
	return schedulebackoff.FailEmpty(&t.EmptyAnswerFails, &t.EmptyAnswerUntil, &t.EmptyAnswerInput, t.emptyInput(), now)
}

// resetEmpty clears t's empty-answer streak: a real success, a Run now, or switching it back on.
func (t *Task) resetEmpty() {
	schedulebackoff.ResetEmpty(&t.EmptyAnswerFails, &t.EmptyAnswerUntil, &t.EmptyAnswerInput)
}

// emptyInput fingerprints what a run of t sends and where (its prompt, model, effort, permissions, machine and
// conversation): an empty-answer streak recorded against another fingerprint no longer holds the task back, so an
// owner's meaningful edit, whichever route made it, lets it run again. Titles, times and run bookkeeping are left out.
func (t Task) emptyInput() string {
	b, _ := json.Marshal([]any{t.Prompt, t.PromptSelections, t.Launcher, t.Model, t.ModelRevision, t.Effort, t.Tier,
		t.PermissionMode, t.MachineID, t.SessionID, t.ExecutionMachineID, t.Cwd, t.Space, t.Facts, t.Report, t.RunIf})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// emptyHold says whether t's empty-answer streak holds automatic dispatch back at now: capped until the owner acts,
// or backing off until EmptyAnswerUntil.
func (t Task) emptyHold(now time.Time) (capped, backoff bool) {
	if t.EmptyAnswerFails <= 0 {
		return false, false
	}
	return schedulebackoff.EmptyHold(t.EmptyAnswerFails, t.EmptyAnswerUntil, t.EmptyAnswerInput, t.emptyInput(), now)
}

// nextAfterEmptyHold moves a next-due moment for t's empty-answer streak: none while capped, no earlier than the
// backoff deadline while it lasts.
func (t Task) nextAfterEmptyHold(next, now time.Time) time.Time {
	switch capped, backoff := t.emptyHold(now); {
	case capped && t.Enabled:
		return time.Time{}
	case backoff:
		return schedulebackoff.ClampNext(t.Enabled, next, t.EmptyAnswerUntil, now)
	}
	return next
}

// emptyAnswerFailure says whether a failed scheduled turn ended with an empty model answer (#26235): a turn the hub
// marked as having no output, or a direct model call that came back empty. The silent turn the watcher detects itself
// is marked where it is detected.
func emptyAnswerFailure(sess proto.Session, hasSession bool, text string) bool {
	if hasSession && sess.TurnErrorKind == proto.TurnErrorNoOutput {
		return true
	}
	return strings.Contains(text, emptyModelAnswer)
}

// emptyModelAnswer is the error models.Run returns when the model answered with nothing.
const emptyModelAnswer = "model.run: empty answer"

// emptyAnswerOutcome reads back how the record path settled an empty-answer failure of task id's run: the error it
// kept and whether the task's streak reached the cap. text is returned unchanged when the run or task is gone.
func (c *Component) emptyAnswerOutcome(id, runID, text string) (string, bool) {
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		return text, false
	}
	defer sc.Mu.Unlock()
	capped := false
	if i := sc.IndexLocked(id); i >= 0 {
		capped, _ = sc.Tasks[i].emptyHold(time.Now())
	}
	if !capped {
		return text, false
	}
	if j := slices.IndexFunc(sc.Runs, func(r ScheduleRun) bool { return r.ID == runID }); j >= 0 && sc.Runs[j].Error != "" {
		text = sc.Runs[j].Error
	}
	return text, true
}
