// Package supervisepure recognizes recommendations and progress in supervisor inputs.
//
//persona:layer library
package supervisepure

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Recognize explicit recommendation labels. Prose is advisory evidence and never blocks acceptance.
var nextStepLine = lazyre.New(`(?i)^(?:suggested next steps?|recommended next steps?|next steps?|recommendations?|next|建议(?:的)?下一步|下一步(?:建议)?|建议|次のステップ|提案)(?:[[:space:]]*[:：][[:space:]]*(.*))?$`) // i18n-ignore: labels found in agent reports
var recommendationLine = lazyre.New(`(?i)(?:^|[。！？][[:space:]]*|[.!?][[:space:]]+)(?:I recommend[[:space:]]+|建议[[:space:]]*)([^。！？]+)`)                                                             // i18n-ignore: recommendation wording in agent reports
var recommendationBullet = lazyre.New(`^(?:[-*]|[0-9]+[.)])[[:space:]]+(.+)$`)

func ReviewRecommendations(texts []string) []string {
	var actions []string
	for _, text := range texts {
		inSection := false
		for _, raw := range strings.Split(text, "\n") {
			line := strings.TrimSpace(raw)
			bullet := recommendationBullet.FindStringSubmatch(line)
			if len(bullet) != 0 {
				line = bullet[1]
			}
			line = strings.TrimLeft(strings.ReplaceAll(line, "**", ""), "# ")
			action := ""
			label, prose := nextStepLine.FindStringSubmatch(line), recommendationLine.FindStringSubmatch(line)
			switch {
			case len(label) != 0:
				action = label[1]
				inSection = strings.TrimSpace(action) == ""
			case len(prose) != 0:
				action = prose[1]
			case line == "":
				continue
			case inSection && len(bullet) != 0:
				action = line
			default:
				inSection = false
			}
			action = strings.Trim(action, " \t*。.") // i18n-ignore: punctuation in source recommendations
			if action != "" && !slices.Contains(actions, action) {
				actions = append(actions, action)
			}
		}
	}
	return actions
}

// MissingNextStepAdvisory returns the follow-up advisory for any suggested next step not explicitly
// declined in note/reason and not already covered by an open linked follow-up to-do text.
func MissingNextStepAdvisory(recommendations []string, note, reason string, openFollowUpTexts []string) string {
	if len(recommendations) == 0 {
		return ""
	}
	dispositions := strings.Split(strings.ToLower(note+"\n"+reason), "\n")
	var missing []string
	for _, recommendation := range recommendations {
		action := strings.ToLower(textfmt.OneLine(recommendation))
		if slices.ContainsFunc(dispositions, func(line string) bool {
			line = strings.TrimLeft(strings.TrimSpace(line), "-* ")
			return (strings.HasPrefix(line, "no follow-up:") || strings.HasPrefix(line, "不做：") || strings.HasPrefix(line, "不做:")) && strings.Contains(textfmt.OneLine(line), action) // i18n-ignore: explicit supervisor dispositions
		}) {
			continue
		}
		if !slices.ContainsFunc(openFollowUpTexts, func(covered string) bool {
			return strings.Contains(strings.ToLower(textfmt.OneLine(covered)), action)
		}) {
			missing = append(missing, textfmt.Clip(recommendation, 160))
		}
	}
	if len(missing) == 0 {
		return ""
	}
	return " Follow-up needed for suggested next steps: " + textfmt.Clip(strings.Join(missing, "; "), 600) +
		". Link each open to-do via part_of or after and record deferred_scope with follow_up_todo_id, or explicitly record No follow-up: <action>."
}

// ValidateReviewDeadline validates a parsed task_review deadline against decision and reversibility rules.
func ValidateReviewDeadline(deadline time.Time, parseErr error, decided bool, reversible *bool, neverDefault, hasFollowUp, grants bool, whyOwner string) error {
	switch {
	case parseErr != nil:
		return parseErr
	case deadline.IsZero():
		return nil
	case !decided:
		return fmt.Errorf("deadline applies to needs_user only")
	case reversible == nil:
		return fmt.Errorf("deadline: say whether the recommendation can be undone (reversible); deleting, sending to other people, spending money and production changes cannot")
	case *reversible && neverDefault:
		return fmt.Errorf("deadline: a decision whose why_owner is %s is never taken by default: reversible must be false (the user is only reminded at the deadline)", whyOwner)
	case *reversible && hasFollowUp:
		return fmt.Errorf("deadline: a decision option with follow_up_message is never taken by default: reversible must be false")
	case *reversible && grants:
		return fmt.Errorf("deadline: a recommended option with grants_execute is never taken by default: reversible must be false (the user is only reminded at the deadline)")
	default:
		return nil
	}
}

// DecisionDefault is the deadline a raised decision gets and whether its recommendation is taken there unanswered.
// cardOnly: no answer is not consent (a delayed park, findings to drop), so it has no deadline at all. ownerOnly: only the
// owner may take the recommendation (it cannot be undone, others will see it, it sends a follow-up, it grants execution):
// a deadline the review gave only reminds them, and none is added. Any other decision without one is taken at after.
func DecisionDefault(deadline time.Time, reversible *bool, cardOnly, ownerOnly bool, after time.Time) (time.Time, bool) {
	switch {
	case cardOnly:
		return time.Time{}, false
	case !deadline.IsZero():
		return deadline, !ownerOnly && reversible != nil && *reversible
	case ownerOnly:
		return time.Time{}, false
	}
	return after, reversible == nil || *reversible
}

// OwnerWaits is the deadline at (DecisionDefault, from the review's own asked) when the owner keeps a decision that would be
// taken there waiting (assistant.direction_decisions_wait), and whether they do: a deadline the review gave only reminds,
// and the ordinary one is not set. The recommendation can still be undone, so its risk, batch answers and holds for the
// briefing stay as they are; whether it waits for a briefing is read from at, not from what this returns.
func OwnerWaits(asked, at time.Time, waits bool) (time.Time, bool) {
	if waits && asked.IsZero() {
		at = time.Time{}
	}
	return at, waits
}

// NoDefaultReason is why a decision is never taken by default, for task_review's answer: ownerWaits (OwnerWaits), else
// other.
func NoDefaultReason(ownerWaits bool, other string) string {
	if ownerWaits {
		return "the user keeps priority and acceptance decisions waiting for their own answer"
	}
	return other
}

// ValidateReviewPreDecision checks verdict-scoped task_review arguments before decision parsing.
func ValidateReviewPreDecision(verdict, outcome, coveredBy string, coverEnabled, hasNote, reworkHasUnmet bool) error {
	if coverEnabled && coveredBy != "" && verdict != "accepted" && verdict != "parked" {
		return fmt.Errorf("covered_by_todo_id applies to accepted or parked only")
	}
	switch outcome {
	case "", "done", "cannot":
	default:
		return fmt.Errorf("outcome must be done or cannot")
	}
	if verdict == "rework" && !hasNote && !reworkHasUnmet {
		return fmt.Errorf("rework: say what is missing (a check that is not met, or note)")
	}
	return nil
}

// ValidateReviewPostDecision checks decision- and park-only fields after decision parsing.
func ValidateReviewPostDecision(verdict string, decided, hasVisual, canWait, hasRecheckURL, hasParkFields bool) error {
	if hasVisual && !decided {
		return fmt.Errorf("visual_evidence applies to needs_user only")
	}
	if canWait && !decided {
		return fmt.Errorf("can_wait applies to needs_user only")
	}
	if verdict != "parked" {
		if hasRecheckURL {
			return fmt.Errorf("recheck_url_if_approval_required applies to parked only")
		}
		if hasParkFields {
			return fmt.Errorf("until, waiting_on and evidence apply to parked only")
		}
	}
	return nil
}

// NeedsUserReviewReply formats the tool_result text returned after task_review(verdict="needs_user"). OwnerWaits
// (OwnerWaits): the user is reminded at the deadline only while the decision is with them.
func NeedsUserReviewReply(
	todoID, deadlineStr, whyOwner, notHeld, waitBacklogHint, visualNotice string,
	reversible, grants, ownerWaits, over, overSafetyCap, held, briefingOn, heldMainTold bool, pushNotice string, carded, hasRecommend, background bool,
	overCount, reworkCap, maxTotalReworkRounds int,
) string {
	pushed := ""
	switch {
	case deadlineStr == "":
		pushed = " It is never taken by default (" + whyOwner + "): if the user has not answered after a day, the hub hands it back " +
			"to you to confirm its facts still hold, and it leaves their Needs you until you raise it again. If you leave it for a day, it comes back to them as it is."
	case ownerWaits:
		pushed = fmt.Sprintf(" It is never taken by default (%s): at the deadline (%s) nothing is taken, and the user is reminded only if it is "+
			"still waiting for them then. If they have not answered after a day, or later when it was put to them only recently, the hub hands it "+
			"back to you to confirm its facts still hold; once it is back with you, its deadline brings no reminder.", whyOwner, deadlineStr)
	case reversible:
		pushed = fmt.Sprintf(" If the user has not answered by %s, the hub takes the recommendation by default (it goes to the agent and is "+
			"recorded on the to-do as taken at the deadline). Their answer on the card, the push or the to-do ends that; if they answer you "+
			"anywhere else (in this chat), review the task with their decision (task_review) before then, or the recommendation is still taken.",
			deadlineStr)
	case grants:
		pushed = fmt.Sprintf(" It is never taken by default (%s): at the deadline (%s) the user is only reminded again, nothing is taken.", whyOwner, deadlineStr)
	default:
		pushed = fmt.Sprintf(" It cannot be undone: at the deadline (%s) the user is only reminded again, nothing is taken.", deadlineStr)
	}
	overLabel := func() string {
		n := cmp.Or(overCount, reworkCap)
		if overSafetyCap {
			return fmt.Sprintf(" was sent back %d times already (overall rework safety cap %d): it now", n, maxTotalReworkRounds)
		}
		return fmt.Sprintf(" was sent back %d times already: it now", n)
	}
	heldMainNote := ""
	if heldMainTold {
		heldMainNote = " This was the direction's only active work, so the main conversation was told (no push)."
	}
	if held {
		was := ""
		if over {
			was = overLabel()
		}
		where := "the next daily briefing lists it with your recommendation, where they answer it; if no briefing reaches them "
		switch {
		case !briefingOn:
			where = "no daily briefing is on, so it is not pushed in its first 24 hours: they answer it there when they look"
			if !grants && !ownerWaits {
				where += ", and a reversible default is taken at its deadline"
			}
			where += "; one still open after those 24 hours is pushed once"
		case deadlineStr == "":
			where += "with it within 13 hours, the hub pushes it after all"
		default:
			where += "with it within 24 hours, or by 11 hours before its deadline, the hub pushes it after all"
		}
		return fmt.Sprintf("Task %s%s waits for the user (needs_user), and its decision can wait (can_wait): no push and no card went out. "+
			"It is in their Needs you now, and %s. Don't ask them or push it yourself; review it once the agent stops.%s%s",
			todoID, was, where, pushed, heldMainNote) + waitBacklogHint + visualNotice
	}
	if notHeld != "" {
		pushed += " can_wait was ignored (" + notHeld + ")."
	}
	if pushNotice != "" {
		pushed += pushNotice + " Don't push it again."
	}
	if carded {
		said := "a card with what they are to decide went to them in Lark, and their answer goes to the task's agent"
		if hasRecommend {
			said = "a card with what they are to decide and your recommendation went to them in Lark; \"OK\" takes the " +
				"recommendation, and their answer goes to the task's agent"
		}
		if over {
			return fmt.Sprintf("Task %s%s waits for the user (needs_user): %s. Don't ask them "+
				"again; review it once the agent stops.%s", todoID, overLabel(), said, pushed) + waitBacklogHint + visualNotice
		}
		return fmt.Sprintf("Task %s waits for the user: %s. Don't ask them again; review it once the agent stops.%s", todoID, said, pushed) + waitBacklogHint + visualNotice
	}
	if background {
		was := ""
		if over {
			was = overLabel()
		}
		tell := "Push what is to decide, with your recommendation, to the user with notify_user (they do not read this conversation)"
		if pushNotice != "" {
			tell = "Leave the decision in Needs you"
		}
		return fmt.Sprintf("Task %s%s waits for the user (needs_user), and the main conversation was told. %s; review it again once "+
			"they decide (that also ends the decision the briefing lists for it).%s", todoID, was, tell, pushed) + visualNotice
	}
	if over {
		return fmt.Sprintf("Task %s%s waits for the user (needs_user). Tell the user what is "+
			"still missing and ask how to go on (ask_user or in your answer); review it again once they decide (that also ends the decision "+
			"the briefing lists for it).%s", todoID, overLabel(), pushed) + waitBacklogHint + visualNotice
	}
	ask := "Ask them (ask_user, or in your answer, pushed with notify_user if they are away)"
	if pushNotice != "" {
		ask = "Ask them (ask_user or in your answer)"
	}
	return fmt.Sprintf("Task %s waits for the user. %s; "+
		"review it again once they decide (that also ends the decision the briefing lists for it).%s", todoID, ask, pushed) + waitBacklogHint + visualNotice
}

// AcceptedReviewReply formats the tool_result text returned after task_review(verdict="accepted") closes a task.
func AcceptedReviewReply(todoID, against string, withdraw, verifiedBySupervisor, ownerDelivered, carded bool) string {
	switch {
	case withdraw:
		return fmt.Sprintf("Task %s: you withdrew its needs_user and accepted it yourself; it is closed. Its decision card "+
			"is closed as superseded (not recorded as the user's choice), it left Needs you, and no conclusion card or "+
			"push went out. Don't tell the user unless they asked about it.", todoID) + against
	case verifiedBySupervisor:
		return fmt.Sprintf("Task %s is accepted and closed, and marked verified by you: its \"Please verify\" card now says so and the "+
			"user is not asked to pass it. Tell the user the result in a line only if "+
			"they are waiting for it, and hand out or schedule anything that follows (TestFlight, closing an issue).", todoID) + against
	case ownerDelivered:
		return fmt.Sprintf("Task %s is accepted and closed. Its result is in the originating conversation.", todoID) + against
	case carded:
		return fmt.Sprintf("Task %s is accepted and closed. Its conclusion card (the verdict, "+
			"why in a sentence, the link) went to the user in Lark, marked checked by you (nothing waits for them): don't push the result again. Hand out or schedule anything that "+
			"follows (deploy, TestFlight, closing an issue).", todoID) + against
	default:
		return fmt.Sprintf("Task %s is accepted and closed. Tell the user the result in a line or two "+
			"if they are waiting for it, and hand out or schedule anything that follows (deploy, TestFlight, closing an issue).", todoID) + against
	}
}
