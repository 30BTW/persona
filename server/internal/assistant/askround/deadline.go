package askround

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround/askroundwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	deadlineMin = time.Minute
	deadlineMax = 30 * 24 * time.Hour
)

// DefaultTaken / DefaultNever are the wire values of an expired question ask's `default` (todoAsk.Default): the
// recommended option is taken at the deadline, or nothing is ever taken by default. Owned here with the rule that
// picks them so the assistant root package only wires the record to the ask.
const (
	DefaultTaken = "taken"
	DefaultNever = "never"
)

// ExpiredQuestionDeadline is the deadline question a's to-do shows and what happens at it (#18758): "taken" while
// each recommended option is still taken by default at the deadline (askTodoDue, reversible and not handled yet);
// "never" once nothing will be, for a question that cannot be undone or one whose default failed (askDefaultFailed
// leaves DueAt set and is not retried), both of which keep waiting past the deadline and so keep showing it. None for
// a question asked without one.
func ExpiredQuestionDeadline(a AskTodo) (time.Time, string) {
	switch {
	case a.Deadline.IsZero():
		return time.Time{}, ""
	case !a.Reversible || !a.DueAt.IsZero():
		return a.Deadline, DefaultNever
	case len(a.Recommends) > 0:
		return a.Deadline, DefaultTaken
	default:
		return a.Deadline, ""
	}
}

// DecisionDeadline is the deadline a decision's to-do shows and what happens at it. Takes: its recommendation can still
// be taken by default. OwnerOnly: only the owner can decide it. Blocked: its answer is recorded but did not reach the
// agent, so it has no default and no deadline (#25490).
func DecisionDeadline(deadline, due time.Time, takes, ownerOnly, blocked bool) (time.Time, string) {
	switch {
	case takes && !deadline.IsZero() && due.IsZero() && !blocked:
		return deadline, DefaultTaken
	case !ownerOnly && deadline.IsZero():
		return time.Time{}, ""
	case blocked || !due.IsZero() && due.Before(deadline):
		// Handled before its deadline (the owner answered, asked for the background): nothing more happens at it. By the
		// record, not the clock, so the list stays the same bytes while nothing changes.
		return time.Time{}, DefaultNever
	}
	// It cannot be undone, others will see it, or its default failed at the deadline: the decision still waits past it
	// and its row says by how long (#18758).
	return deadline, DefaultNever
}

// Deadline is a question's deadline and each question's recommended option in question order.
type Deadline = askroundwire.Deadline

// DeadlineArgs are ask_user's deadline arguments.
type DeadlineArgs = askroundwire.DeadlineArgs

// ParseDeadline reads a duration from now or an RFC 3339 time. Empty means no deadline.
func ParseDeadline(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	var at time.Time
	if d, err := time.ParseDuration(raw); err == nil {
		at = now.Add(d)
	} else if t, err := time.Parse(time.RFC3339, raw); err == nil {
		at = t
	} else {
		return time.Time{}, fmt.Errorf("deadline %q: give a duration such as 2h or 90m, or an RFC 3339 time", raw)
	}
	if d := at.Sub(now); d < deadlineMin || d > deadlineMax {
		return time.Time{}, fmt.Errorf("deadline %q: must be between 1 minute and 30 days from now", raw)
	}
	return at.UTC(), nil
}

// ReadDeadline checks deadline arguments: a deadline, reversibility, and one recommended existing option per question.
func ReadDeadline(a DeadlineArgs, now time.Time) (Deadline, error) {
	at, err := ParseDeadline(a.Deadline, now)
	if err != nil || at.IsZero() {
		return Deadline{}, err
	}
	if !a.Reversible.Known() {
		return Deadline{}, errors.New("deadline: say whether the decision can be undone (reversible); deleting, sending to other people, spending money and production changes cannot")
	}
	d := Deadline{At: at, Reversible: a.Reversible.Bool()}
	for _, q := range a.Questions {
		rec := strings.TrimSpace(q.Recommend)
		if !slices.ContainsFunc(q.Options, func(o proto.QuestionOption) bool { return strings.TrimSpace(o.Label) == rec }) || rec == "" {
			return Deadline{}, fmt.Errorf("deadline: question %q needs recommend, the label of one of its options", strings.TrimSpace(q.Question))
		}
		d.Recommends = append(d.Recommends, rec)
	}
	return d, nil
}

// Recommend is question i's recommended option when it is one of its options' labels; "" for none.
func Recommend(a DeadlineArgs, i int, options []proto.QuestionOption) string {
	if i >= len(a.Questions) {
		return ""
	}
	rec := strings.TrimSpace(a.Questions[i].Recommend)
	if rec == "" || !slices.ContainsFunc(options, func(o proto.QuestionOption) bool { return strings.TrimSpace(o.Label) == rec }) {
		return ""
	}
	return rec
}

// KeepDecision records the deadline and reversibility on an ask_user card for its history,
// leaving them unset when the caller gave none and never guessing.
func KeepDecision(ix *proto.Interaction, a DeadlineArgs, d Deadline) {
	if !d.At.IsZero() {
		at := d.At.UTC()
		ix.Deadline = &at
	}
	if a.Reversible.Known() {
		r := a.Reversible.Bool()
		ix.Reversible = &r
	}
}

// DeadlineOf reads back the deadline stored on an ask_user interaction.
func DeadlineOf(ix proto.Interaction) (Deadline, bool) {
	var a DeadlineArgs
	if ix.ToolName != "ask_user" || json.Unmarshal(ix.ToolInput, &a) != nil || a.Deadline == "" || !a.Reversible.Known() {
		return Deadline{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, a.Deadline)
	if err != nil {
		return Deadline{}, false
	}
	d := Deadline{At: at.UTC(), Reversible: a.Reversible.Bool()}
	for _, q := range a.Questions {
		d.Recommends = append(d.Recommends, strings.TrimSpace(q.Recommend))
	}
	d.Reversible = d.Reversible && !RecommendsGrant(a)
	return d, true
}

// RecommendsGrant reports whether a question recommends an option that grants execution. Only the owner's own answer
// grants it, so such a card is never answered by default: its owner is only reminded at the deadline.
func RecommendsGrant(a DeadlineArgs) bool {
	for _, q := range a.Questions {
		if grantsLabel(q.Options, q.Recommend) {
			return true
		}
	}
	return false
}

// GrantCard reports whether an option question card ix recommends grants execution.
func GrantCard(ix proto.Interaction) bool {
	return slices.ContainsFunc(ix.Questions, func(q proto.Question) bool { return grantsLabel(q.Options, q.Recommend) })
}

func grantsLabel(options []proto.QuestionOption, label string) bool {
	return slices.ContainsFunc(options, func(o proto.QuestionOption) bool {
		return o.GrantsExecute && strings.TrimSpace(o.Label) == strings.TrimSpace(label)
	})
}

// withoutGrantDefault is saved question a without the default an earlier server gave it, when a recommended option
// grants execution: it keeps its deadline, which then only reminds.
func withoutGrantDefault(a AskTodo) AskTodo {
	if a.RecommendsGrant() {
		a.Reversible, a.ByDefault = false, false
	}
	return a
}

// RecommendsGrant reports whether an option saved question a recommends grants execution.
func (a AskTodo) RecommendsGrant() bool {
	for i, q := range a.QuestionDetails {
		if i < len(a.Recommends) && grantsLabel(q.Options, a.Recommends[i]) {
			return true
		}
	}
	return false
}

// CardDeadlineText is DeadlineText for a decision whose recommendation may grant execution: its deadline only reminds,
// because the owner has to press it, not because it cannot be undone.
func CardDeadlineText(l i18n.Lang, loc *time.Location, deadline time.Time, reversible, grants bool, now time.Time) string {
	if !grants || deadline.IsZero() {
		return DeadlineText(l, loc, deadline, reversible, now)
	}
	args := i18n.Args{"when": deadline.In(loc).Format("01-02 15:04")}
	if now.Before(deadline) {
		return i18n.T(l, "assistant-reports.deadline_grant", args)
	}
	return i18n.T(l, "assistant-reports.deadline_grant_overdue", args)
}

// DecisionDeadlineText is CardDeadlineText for a task's or an outside decision. Manual: only the owner can carry the
// recommendation out, in the Agent's terminal. Waits: the owner keeps decisions like it waiting
// (assistant.direction_decisions_wait), so one that would be taken at its deadline is only reminded there. Handled: when
// its deadline was handled without a default (zero: not yet). Nothing is taken at it any more, whatever the setting is
// now, as DecisionDeadline says of the same decision.
func DecisionDeadlineText(l i18n.Lang, loc *time.Location, deadline, handled, now time.Time, manual, reversible, grants, waits bool) string {
	key := "assistant-reports.deadline_waiting"
	switch {
	case deadline.IsZero():
		return ""
	case manual:
		key = "assistant-reports.deadline_manual_resume"
	case !reversible || grants:
		return CardDeadlineText(l, loc, deadline, reversible, grants, now)
	case !handled.IsZero() && handled.Before(deadline):
		return i18n.T(l, "assistant-reports.decision_never_default")
	case !handled.IsZero() && !waits:
		return i18n.T(l, "assistant-reports.deadline_handled", i18n.Args{"when": deadline.In(loc).Format("01-02 15:04")})
	case !waits:
		return CardDeadlineText(l, loc, deadline, reversible, grants, now)
	}
	if !now.Before(deadline) {
		key += "_overdue"
	}
	return i18n.T(l, key, i18n.Args{"when": deadline.In(loc).Format("01-02 15:04")})
}

// DeadlineText is the card/push line for a deadline; empty without one.
func DeadlineText(l i18n.Lang, loc *time.Location, deadline time.Time, reversible bool, now time.Time) string {
	if deadline.IsZero() {
		return ""
	}
	args := i18n.Args{"when": deadline.In(loc).Format("01-02 15:04")}
	switch {
	case reversible:
		return i18n.T(l, "assistant-reports.deadline_default", args)
	case now.Before(deadline):
		return i18n.T(l, "assistant-reports.deadline_irreversible", args)
	}
	return i18n.T(l, "assistant-reports.deadline_overdue", args)
}

// DefaultReason is the localized reason recorded for a decision taken at its deadline.
func DefaultReason(l i18n.Lang, loc *time.Location, deadline time.Time) string {
	return i18n.T(l, "assistant-reports.deadline_taken_reason", i18n.Args{"when": deadline.In(loc).Format("01-02 15:04")})
}

// MaxTime returns the later instant.
func MaxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// MarkRecommended annotates the recommended option without changing its answer label or the caller's options.
func MarkRecommended(l i18n.Lang, loc *time.Location, qs []proto.Question, d Deadline) {
	if d.At.IsZero() {
		return
	}
	key := "assistant-ask_todo.option_recommended_default"
	if !d.Reversible {
		key = "assistant-ask_todo.option_recommended_irreversible"
	}
	args := i18n.Args{"when": d.At.In(loc).Format("01-02 15:04")}
	for i := range qs {
		if i >= len(d.Recommends) {
			return
		}
		qs[i].Options = slices.Clone(qs[i].Options)
		for j := range qs[i].Options {
			o := &qs[i].Options[j]
			if strings.TrimSpace(o.Label) != d.Recommends[i] {
				continue
			}
			note := i18n.T(l, key, args)
			if o.GrantsExecute { // its deadline only reminds because the owner has to choose it, not because it cannot be undone
				note = i18n.T(l, "assistant-ask_todo.option_recommended_grant", args)
			}
			if desc := strings.TrimSpace(o.Description); desc != "" {
				o.Description = note + "\n" + desc
			} else {
				o.Description = note
			}
			break
		}
	}
}

// QuestionTimeoutLead is how long before its card's own expiry a question is answered at the latest: more than one
// check apart (expireLoop, every 30 seconds), so the card does not expire first.
const QuestionTimeoutLead = time.Minute

// QuestionDeadline is when question ix, given timeout, is answered: timeout after it was asked, or QuestionTimeoutLead
// before its card expires when that is sooner. false for a card with no real time it was asked.
func QuestionDeadline(ix proto.Interaction, timeout time.Duration) (time.Time, bool) {
	if ix.CreatedAt.Unix() <= 0 {
		return time.Time{}, false // a zero or epoch time is not when it was asked: never overdue by it
	}
	at := ix.CreatedAt.Add(timeout)
	if !ix.ExpiresAt.IsZero() {
		if last := ix.ExpiresAt.Add(-QuestionTimeoutLead); last.Before(at) {
			at = last
		}
	}
	return at, true
}
