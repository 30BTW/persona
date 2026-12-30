package transcript

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// TurnResumeReason says why an owner turn may or may not be resumed. It is a string alias, not a
// new named primitive, because the verdict is a closed set of diagnostics shared across packages.
type TurnResumeReason = string

const (
	TurnResumeEligible        TurnResumeReason = ""
	TurnResumeNoOwner         TurnResumeReason = "owner input is not present in the readable transcript scope"
	TurnResumeTruncated       TurnResumeReason = "the turn page is truncated"
	TurnResumeStopped         TurnResumeReason = "the turn was stopped or interrupted"
	TurnResumeNewInput        TurnResumeReason = "a newer message from the owner followed the owner turn"
	TurnResumeDanglingTool    TurnResumeReason = "a tool call has no complete result"
	TurnResumeUnsafeTool      TurnResumeReason = "a tool may have side effects or is not proven read-only"
	TurnResumeAlreadyAnswered TurnResumeReason = "the owner turn already has a final answer"
	TurnResumeBadBoundary     TurnResumeReason = "the transcript boundary cannot be verified"
)

// danglingToolSummaryCap bounds how much of an unknown-result call's input is quoted in the
// continuation prompt. The full input already lives in the transcript; only a short identification
// is needed so the model can judge whether the call may have taken effect.
const danglingToolSummaryCap = 160

// TurnResumeBoundary is the verified end of the owner's latest unfinished turn. Fields stay
// unexported: transcript is a frozen application package and the verdict leaves it only through
// accessors.
type TurnResumeBoundary struct {
	ownerSeq                int
	ownerItemID             string
	lastSeq                 int
	lastItemID              string
	toolCalls               int
	dangling                []TurnResumeDanglingCall
	cutOffSeq               int
	ownerFailure            string
	hasFinalAnswer          bool
	failedAfterAnswer       bool
	failedBefore            bool
	continuationInterrupted bool
	continuationEnded       bool
	continuationSeen        bool
	lastActivity            time.Time
}

func (b TurnResumeBoundary) OwnerSeq() int        { return b.ownerSeq }
func (b TurnResumeBoundary) OwnerItemID() string  { return b.ownerItemID }
func (b TurnResumeBoundary) LastSeq() int         { return b.lastSeq }
func (b TurnResumeBoundary) LastItemID() string   { return b.lastItemID }
func (b TurnResumeBoundary) ToolCalls() int       { return b.toolCalls }
func (b TurnResumeBoundary) HasFinalAnswer() bool { return b.hasFinalAnswer }
func (b TurnResumeBoundary) ContinuationEnded() bool {
	return b.continuationEnded || b.continuationInterrupted
}
func (b TurnResumeBoundary) ContinuationInterrupted() bool { return b.continuationInterrupted }
func (b TurnResumeBoundary) ContinuationSeen() bool        { return b.continuationSeen }

// FailedAfterAnswer reports that the last reply ended its round and only a later round failed, such
// as the one a finished background task starts.
func (b TurnResumeBoundary) FailedAfterAnswer() bool { return b.failedAfterAnswer }

// FailedBefore reports that the owner's message joined a running turn and is recorded behind the error that ended this
// turn, with no work after it (#41397). It failed with that turn.
func (b TurnResumeBoundary) FailedBefore() bool { return b.failedBefore }

// LastActivity is when the turn last showed work of its own: the owner's input, model
// output, a tool call or its result. Notices, errors, placeholders and results written for
// killed calls do not count, since a restarted runtime can add them to a long-dead turn.
// The interruption by the restart itself does: the turn was at work until then.
// It is zero when the transcript carries no time for any of these.
func (b TurnResumeBoundary) LastActivity() time.Time { return b.lastActivity }

// MatchesOwnerFailure ties a settled session's error to the owner's own transcript segment. Runtimes can add an API
// Error prefix to the transcript. Either side can be cut: a node that says the error only as the row's last words has
// them as a preview on one line, and a page shortens a very long item. A cut text ends with an ellipsis.
func (b TurnResumeBoundary) MatchesOwnerFailure(text string) bool {
	own, said := textfmt.OneLine(b.ownerFailure), textfmt.OneLine(resumeFailureText(text))
	return own != "" && (own == said || cutFrom(own, said) || cutFrom(said, own))
}

// minCutFailure is how much of an error a cut text must hold to tell it from another one that starts alike.
const minCutFailure = 100

// cutFrom: short is the cut start of whole, which can be cut itself further on.
func cutFrom(short, whole string) bool {
	start, cut := strings.CutSuffix(short, "…")
	return cut && utf8.RuneCountInString(start) >= minCutFailure && strings.HasPrefix(strings.TrimSuffix(whole, "…"), start)
}

// failureText is the error an item says, as MatchesOwnerFailure compares it.
func failureText(it proto.Item) string {
	text := resumeFailureText(Unclipped(it))
	if it.FullSize > 0 {
		text += "…"
	}
	return text
}

func resumeFailureText(text string) string {
	return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "API Error:"))
}

// OwnerItems is the part of the owner's own segment that can have handed the turn over, without its input.
// A call that the stop cut off is unfinished work: what the turn told the owner before it does not count.
func (b TurnResumeBoundary) OwnerItems(items []proto.Item) []proto.Item {
	return itemsBetween(items, max(b.ownerSeq, b.cutOffSeq-1), b.lastSeq)
}

// LaterItems is the same for what follows the owner's own segment, the continuation included.
func (b TurnResumeBoundary) LaterItems(items []proto.Item) []proto.Item {
	return itemsBetween(items, max(b.lastSeq, b.cutOffSeq-1), math.MaxInt)
}

func itemsBetween(items []proto.Item, after, through int) []proto.Item {
	var out []proto.Item
	for _, it := range items {
		if it.Seq > after && it.Seq <= through {
			out = append(out, it)
		}
	}
	// This slice is used only for recovery handoffs. An answered question
	// followed by more work is no longer a request to wait for the owner.
	// Keep the transcript itself intact, including its original sequence IDs.
	lastTool := 0
	for _, it := range out {
		if it.Kind == proto.KindToolUse {
			lastTool = it.Seq
		}
	}
	paired, _ := PairedToolResults(out)
	var resolved map[int]bool
	for i, result := range paired {
		if result.Seq < lastTool && OwnerAnsweredDecisionTool(out[i], *result) == "ask_user" {
			if resolved == nil {
				resolved = make(map[int]bool)
			}
			resolved[out[i].Seq], resolved[result.Seq] = true, true
		}
	}
	if resolved != nil {
		out = slices.DeleteFunc(out, func(it proto.Item) bool { return resolved[it.Seq] })
	}
	return out
}

// LastCallReachedUser reports that the last tool call of items succeeded in reaching the
// owner. A trailing review can close internal work after a question or delivery;
// keep that earlier handoff. Other calls may represent new unfinished work.
func LastCallReachedUser(items []proto.Item) bool {
	// Reading more context cannot withdraw an outstanding question.
	if awaitingOwnerDecision(items) {
		return true
	}
	for i := len(items) - 1; i >= 0; i-- {
		if items[i].Kind == proto.KindToolUse {
			if name, _ := supervisionToolCall(items[i]); name == "task_review" {
				return TurnReachedUser(items)
			}
			return HasUserVisibleAction(items[i:])
		}
	}
	return false
}

// TurnReachedUser checks successful handoffs for recovery. A review can be
// visible in the supervision timeline without answering the owner.
func TurnReachedUser(items []proto.Item) bool {
	return hasSuccessfulUserAction(items, pairedToolUses(items), reviewReachedUser)
}

func reviewReachedUser(review reviewActionInput, result proto.Item) bool {
	switch review.Verdict {
	case "needs_user":
		return true
	case "parked", "rework":
		// Another model taking over the rework is internal, although the timeline keeps that receipt visible.
		return taskReviewEscalatedToOwner(result) && !strings.Contains(result.Text, "started on the next model candidate")
	case "accepted":
		// AcceptedReviewReply distinguishes a plain closeout from a result
		// already delivered in the originating conversation or on a card.
		body := StripToolResultTimestampHeaders(result.Text)
		return review.UserCheck || taskReviewEscalatedToOwner(result) ||
			strings.Contains(body, "is accepted and closed. Its result is in the originating conversation.") ||
			strings.Contains(body, "is accepted and closed. Its conclusion card (")
	}
	return false
}

// DanglingCalls returns the tool calls whose result is absent or says the call was cut off. The resume
// prompt names them so the model can verify whether they took effect before repeating anything.
func (b TurnResumeBoundary) DanglingCalls() []TurnResumeDanglingCall {
	if len(b.dangling) == 0 {
		return nil
	}
	out := make([]TurnResumeDanglingCall, len(b.dangling))
	copy(out, b.dangling)
	return out
}

// AssessTurnResume inspects an unfolded page containing exactly the latest exchange(s).
// ownerID is the authenticated app message identity. The owner must be the first
// ordinary input and no later ordinary input, wake or injected round may follow.
// AssessTurnResume inspects a page that contains the owner's input and everything after it.
// ownerID is the authenticated app message identity. The durable control row is the authority
// that no newer owner message or Stop exists; this pass only re-checks the transcript shape.
// Persona-generated lines after the owner (supervisor reports, notices, snapshots, wakes) are not
// owner inputs and never block a resume.
func AssessTurnResume(items []proto.Item, hasMore bool, ownerID string, ownerHash ...[]byte) (TurnResumeBoundary, TurnResumeReason) {
	var hash []byte
	if len(ownerHash) > 0 {
		hash = ownerHash[0]
	}
	return AssessTurnResumeWithCause(items, ownerID, hash, proto.StopUnknown, false)
}

// AssessTurnResumeWithCause checks a pending turn at claim and again at send.
// The manager may include a settled missing-reply round for the same owner.
// Only the manager has the admission time for matching untagged owner input.
func AssessTurnResumeWithCause(items []proto.Item, ownerID string, ownerHash []byte, cause proto.StopCause, settled bool, admitted ...time.Time) (TurnResumeBoundary, TurnResumeReason) {
	return assessTurnResume(items, ownerID, ownerHash, cause, settled, 0, "", 0, admitted...)
}

// AssessTurnResumeSettled allows the single exact continuation prompt emitted by this feature
// after the original checkpoint. It is used only to observe the continuation's terminal state,
// never to dispatch another attempt.
func AssessTurnResumeSettled(items []proto.Item, ownerID string, checkpointSeq int, ownerHash []byte, continuationID string) (TurnResumeBoundary, TurnResumeReason) {
	return assessTurnResume(items, ownerID, ownerHash, proto.StopUnknown, true, checkpointSeq, continuationID, 0)
}

// AssessClaimedContinuation checks the current delivery after the earlier
// interrupted prompts already accounted for by the locked claim history.
func AssessClaimedContinuation(items []proto.Item, ownerID string, checkpointSeq int, ownerHash []byte, continuationID string, cause proto.StopCause, previous int, admitted ...time.Time) (TurnResumeBoundary, TurnResumeReason) {
	return assessTurnResume(items, ownerID, ownerHash, cause, true, checkpointSeq, continuationID, previous, admitted...)
}

// AutoResumeClientIDPrefix marks the ordinary "continue" message the bounded
// restart recovery sends into the conversation. It is not an owner delivery:
// the transcript assessment treats it as the fenced continuation, and channel
// watchers re-point their run at this id so the answer returns to the original
// topic.
const AutoResumeClientIDPrefix = "turn-resume:"

// IsAutoResumeContinuationID reports whether id names the recovery's own
// continuation message rather than an owner input.
func IsAutoResumeContinuationID(id string) bool {
	return strings.HasPrefix(id, AutoResumeClientIDPrefix)
}

// InjectedInput reads a user line as one Persona wrote for the model. The continuation sent
// after a restart is told by its ID; other text under that ID is not Persona's.
func InjectedInput(it proto.Item) *proto.Injected {
	in := prompts.ParseInjected(it.Text)
	if !IsAutoResumeContinuationID(it.ClientMsgID) {
		return in
	}
	if in == nil || in.State != "answer_again" {
		return nil
	}
	in.State, in.Line = "restart_continued", "重启后已自动接着回答" // i18n-ignore: hub/injected.go translates it
	return in
}

// SystemTurnClientIDPrefix marks a manager-initiated (non-owner) turn in the
// durable turn execution ledger: supervision, scheduled runs, inbox
// auto-processing, and inter-conversation relays.
const SystemTurnClientIDPrefix = "sys-turn:"

// IsSystemTurnID reports whether id names a recorded manager-initiated turn
// rather than a foreground owner input.
func IsSystemTurnID(id string) bool {
	return strings.HasPrefix(id, SystemTurnClientIDPrefix)
}

// TurnResumeDanglingCall identifies one tool_use whose result is absent. Fields stay
// unexported so the verdict adds no exported record to the frozen transcript package;
// the assistant layer reads it through the accessors.
type TurnResumeDanglingCall struct {
	name      string
	summary   string
	atRestart bool
}

func (c TurnResumeDanglingCall) Name() string    { return c.name }
func (c TurnResumeDanglingCall) Summary() string { return c.summary }

// EndedAtRestart reports that the runtime recorded the end of this command behind the
// interruption of the restart: it was at work in the turn when the restart killed it.
func (c TurnResumeDanglingCall) EndedAtRestart() bool { return c.atRestart }

// The scan phase separates the owner's own interrupted segment from Persona-generated rounds that
// may have been inserted after the kill and from the single fenced continuation prompt. Untyped
// constants avoid adding a named primitive to the frozen transcript package.
const (
	phaseOwner = iota
	phaseInserted
	phasePrevious
	phaseContinuation
)

func automatedResumeInput(it proto.Item) bool {
	return it.Wake || it.From != "" || it.Injected != nil ||
		prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil
}

// A delivery ID anywhere in the page outranks every text match. Keep the
// first part of a multipart delivery so the entire opening is assessed.
func resumeInputIndex(items []proto.Item, rawID string, system bool, hash []byte, admitted []time.Time) int {
	for i, it := range items {
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) || rawID == "" {
			continue
		}
		if it.ClientMsgID == rawID || system && (it.ClientMsgID == proto.SegmentOnceIDPrefix+rawID || prompts.RelayMessageID(it.Text) == rawID) {
			return i
		}
	}
	if len(hash) != sha256.Size {
		return -1
	}
	// A queued input can reach the transcript much later. Bound only the
	// early side, allowing the same clock skew as other restart evidence.
	var earliest time.Time
	if !system && len(admitted) > 0 {
		if admitted[0].IsZero() {
			return -1
		}
		earliest = admitted[0].Add(-serverRestartKillSkew)
	}
	match := -1
	for i, it := range items {
		if it.Role != "user" || it.ToolUseID != "" || it.Kind != proto.KindText || it.ClientMsgID != "" {
			continue
		}
		if !system && automatedResumeInput(it) {
			continue
		}
		if !earliest.IsZero() && !it.TS.IsZero() && it.TS.Before(earliest) {
			continue
		}
		// Earlier clipped history cannot veto a complete later request.
		// A newer clip could itself be the pending delivery, so ask the
		// caller to hydrate it before acting on an older text match.
		if it.FullSize > 0 {
			if match >= 0 {
				return -1
			}
			continue
		}
		if !matchesTurnTextHash(it.Text, hash) {
			continue
		}
		if system {
			return i
		}
		// Some runtimes omit both ID and time. An undated match can
		// stand alone, but cannot disambiguate another plausible input.
		if match >= 0 {
			return -1
		}
		match = i
	}
	return match
}

func assessTurnResume(items []proto.Item, ownerID string, wantHash []byte, cause proto.StopCause, settled bool, checkpointSeq int, continuationID string, previous int, admitted ...time.Time) (TurnResumeBoundary, TurnResumeReason) {
	var out TurnResumeBoundary
	if len(items) == 0 || ownerID == "" {
		return out, TurnResumeTruncated
	}
	systemTurn := IsSystemTurnID(ownerID)
	rawID := ownerID
	if systemTurn {
		rawID = strings.TrimPrefix(ownerID, SystemTurnClientIDPrefix)
	}
	ownerIndex := resumeInputIndex(items, rawID, systemTurn, wantHash, admitted)
	if ownerIndex < 0 {
		return out, TurnResumeNoOwner
	}
	owner := items[ownerIndex]
	// Clock tolerance lets work resume on a slow node. It cannot prove that
	// a withdrawn or already answered repeat belongs to a new pending input.
	uncertain := !systemTurn && owner.ClientMsgID == "" && checkpointSeq == 0 &&
		len(admitted) > 0 && owner.TS.Before(admitted[0])
	// Queued transcript items were absorbed into a running turn. The owner's
	// latest delivery can be one of them, while a system turn needs its own opening.
	if owner.Withdrawn {
		if uncertain {
			return out, TurnResumeNoOwner
		}
		return out, TurnResumeStopped
	}
	if systemTurn && owner.Queued {
		return out, TurnResumeNoOwner
	}
	if !systemTurn {
		if owner.From != "" || owner.Injected != nil ||
			prompts.ItemSource(owner) != nil || prompts.ParseInjected(owner.Text) != nil {
			return out, TurnResumeNoOwner
		}
	} else if in := prompts.ParseInjected(owner.Text); in != nil && in.State == "answer_again" {
		return out, TurnResumeNoOwner
	}
	if isNonResumableTurnCommand(owner.Text) {
		out.hasFinalAnswer = true
		return out, TurnResumeAlreadyAnswered
	}
	out.ownerSeq, out.ownerItemID = owner.Seq, owner.ID
	// The checkpoint is the last durable item of the owner's own segment, initialized to the
	// owner input itself for a turn killed before any model output.
	out.lastSeq, out.lastItemID = owner.Seq, owner.ID
	out.lastActivity = owner.TS
	if owner.Queued {
		out.ownerFailure = failureBeforeInput(items[:ownerIndex], owner.TS)
		out.failedBefore = out.ownerFailure != ""
	}
	uses := make(map[string]proto.Item)
	results := make(map[string]proto.Item)
	phase := phaseOwner
	inOwnerOpening := true
	continuationPrompts := 0
	currentIdentified := false
	previousAnswered, previousEnded := false, false
	anonymous := false
	ownerAnswered := false
	answerEnded := false
	continuationAnswered := false
	silentFinish := false
	reactionFinish := -1
	interruptedAt := 0 // the notice of the restart that stopped the turn
	if systemTurn {
		reactionFinish = silentReactionIndex(items[ownerIndex:])
	}
	for offset, it := range items[ownerIndex+1:] {
		// Claude can append a synthetic placeholder on reopening a transcript.
		// It neither answers the user nor invalidates a previous answer or end.
		if resumePlaceholder(it) {
			continue
		}
		if phase != phaseInserted && phase != phasePrevious && it.Kind == proto.KindNotice && it.Text == InterruptedNotice {
			if ownerAnswered || previousAnswered || continuationAnswered || silentFinish {
				// A short-circuit cancel/interrupt emitted after a completed silent
				// supervision_finish or final answer does not undo the completed turn.
				// Nor does the end of a command the restart killed behind it.
				if phase == phaseOwner && cause == proto.StopRestart && restartTail(it, items[ownerIndex+offset+2:], uses, results) {
					break
				}
				continue
			}
			// A runtime can report the restart itself as an interrupt. Only the
			// trailing notice can belong to this stop. Keep it as the checkpoint
			// so settlement recognizes it after the process clears its stop cause.
			atRestart := cause == proto.StopRestart && restartTail(it, items[ownerIndex+offset+2:], uses, results)
			atClaim := continuationID != "" && checkpointSeq > 0 && it.Seq == checkpointSeq
			if phase == phaseContinuation && cause == proto.StopUnknown {
				// A transcript interrupt alone cannot distinguish a restart from a stop.
				return out, TurnResumeBadBoundary
			}
			if phase == phaseContinuation && atRestart {
				interruptedAt = it.Seq
				if it.TS.After(out.lastActivity) {
					out.lastActivity = it.TS
				}
				break
			}
			if phase != phaseOwner || (!atClaim && !atRestart) {
				return out, TurnResumeStopped
			}
			out.lastSeq, out.lastItemID = it.Seq, it.ID
			if atRestart {
				interruptedAt = it.Seq
				// The runtime interrupts only a turn at work, however long ago the
				// transcript last showed any of it: one command can run for an hour.
				if it.TS.After(out.lastActivity) {
					out.lastActivity = it.TS
				}
				break
			} // maintenance after the abort is not another checkpoint
			continue
		}
		if it.Role == "user" && it.ToolUseID == "" && (it.Kind == proto.KindText || it.Kind == proto.KindImage) {
			injected := prompts.ParseInjected(it.Text)
			if injected != nil && injected.State == "answer_again" && it.Seq > checkpointSeq &&
				(it.ClientMsgID == "" || IsAutoResumeContinuationID(it.ClientMsgID)) && !it.Queued {
				inOwnerOpening = false
				if !settled {
					// A continuation prompt already exists but this is the pre-dispatch
					// assessment: the budget must not send a second one.
					return out, TurnResumeNewInput
				}
				if previous > 0 {
					if it.ClientMsgID == continuationID {
						return out, TurnResumeBadBoundary
					}
					previous--
					// A late answer to an earlier recovery still settles this owner
					// turn. Never borrow the answer of an unrelated inserted round.
					anonymous = anonymous || it.ClientMsgID == ""
					phase = phasePrevious
					continue
				}
				continuationPrompts++
				// Ordinary missing-reply follow-ups before the restart belong to the owner's
				// turn, however many there were. Only a claimed continuation is limited to one.
				if continuationID != "" && continuationPrompts > 1 {
					return out, TurnResumeNewInput
				}
				// Older peers can preserve the generated prompt without echoing its
				// ID. An explicit ID must match the claimed continuation.
				if it.ClientMsgID != "" && it.ClientMsgID != continuationID {
					phase = phaseInserted
					continue
				}
				// Only the latest continuation's tool outcomes can block its replay.
				if continuationID != "" {
					uses, results = make(map[string]proto.Item), make(map[string]proto.Item)
					interruptedAt = 0
				}
				currentIdentified = !anonymous && continuationID != "" && it.ClientMsgID == continuationID
				out.continuationSeen = true
				phase = phaseContinuation
				continue
			}
			// A different authenticated owner delivery is the one transcript-level
			// preemption. The durable control row is the primary fence; this is the
			// matching in-transcript check.
			// IDs the manager assigns to its own once-only deliveries are not the owner's.
			if it.ClientMsgID != "" && it.ClientMsgID != rawID && !strings.HasPrefix(it.ClientMsgID, proto.SegmentOnceIDPrefix) {
				return out, TurnResumeNewInput
			}
			if (phase == phaseContinuation || phase == phasePrevious) && continuationID != "" && !IsServerRestartNotice(it) {
				return out, TurnResumeNewInput
			}
			if phase == phaseOwner && inOwnerOpening && isSameOwnerPromptPart(owner, it) {
				out.lastSeq, out.lastItemID = it.Seq, it.ID
				continue
			}
			if systemTurn && isPlainHumanFollowup(it) {
				return out, TurnResumeNewInput
			}
			inOwnerOpening = false
			// Any other user line (supervisor report, system notice, context snapshot,
			// wake or unattested text) is Persona/automation, not the owner: it starts an
			// inserted round that must not move the owner checkpoint or count as the
			// owner's answer.
			phase = phaseInserted
			continue
		}
		inOwnerOpening = false
		if phase != phaseInserted && it.TS.After(out.lastActivity) && isTurnActivity(it) {
			out.lastActivity = it.TS
		}
		switch phase {
		case phaseOwner:
			failed := isTurnFailure(it)
			if failed || it.Role == "assistant" || it.Kind == proto.KindToolResult {
				out.failedBefore = false
			}
			switch {
			case failed:
				// Only the end of the round proves a reply whole: Claude Code records stop_reason
				// end_turn on most replies that broke off, too.
				out.failedAfterAnswer = out.failedAfterAnswer || ownerAnswered && answerEnded
				ownerAnswered = false
				out.ownerFailure = failureText(it)
			case it.Kind == "turn_duration":
				answerEnded = true
			case it.Role == "assistant" || it.Kind == proto.KindToolResult:
				out.ownerFailure = ""
			}
			if !failed && clearsResumeAnswer(it) {
				ownerAnswered, out.failedAfterAnswer = false, false
			}
			switch it.Kind {
			case proto.KindToolUse:
				if it.ToolUseID == "" {
					return out, TurnResumeBadBoundary
				}
				if _, duplicate := uses[it.ToolUseID]; duplicate {
					return out, TurnResumeBadBoundary
				}
				uses[it.ToolUseID] = it
			case proto.KindToolResult:
				if it.ToolUseID == "" {
					return out, TurnResumeBadBoundary
				}
				if _, duplicate := results[it.ToolUseID]; duplicate {
					return out, TurnResumeBadBoundary
				}
				results[it.ToolUseID] = it
				if use, ok := uses[it.ToolUseID]; systemTurn && ok {
					if name, _ := supervisionToolCall(use); silentSupervisionFinish(name, it) || offset+1 == reactionFinish {
						silentFinish = true
					}
				}
			}
			out.lastSeq, out.lastItemID = it.Seq, it.ID
			if isFinalResumeAnswer(it) {
				ownerAnswered, answerEnded, out.failedAfterAnswer = true, false, false
			}
		case phasePrevious:
			if isFinalResumeAnswer(it) {
				previousAnswered = true
			}
			if it.Kind == "turn_duration" {
				previousEnded = true
			}
		case phaseContinuation:
			// The automatic continuation is an ordinary fully-tooled turn (the
			// owner asked to keep every tool available), so tool calls after the
			// checkpoint are expected rather than a fence bypass.
			if clearsResumeAnswer(it) {
				continuationAnswered = false
				out.continuationEnded = false
			}
			if it.Kind == "turn_duration" || it.Kind == proto.KindNotice && it.IsError {
				out.continuationEnded = true
			}
			switch it.Kind {
			case proto.KindToolUse:
				if _, duplicate := uses[it.ToolUseID]; it.ToolUseID == "" || duplicate {
					return out, TurnResumeBadBoundary
				}
				uses[it.ToolUseID] = it
			case proto.KindToolResult:
				if _, duplicate := results[it.ToolUseID]; it.ToolUseID == "" || duplicate {
					return out, TurnResumeBadBoundary
				}
				results[it.ToolUseID] = it
				if use, ok := uses[it.ToolUseID]; systemTurn && ok {
					if name, _ := supervisionToolCall(use); silentSupervisionFinish(name, it) || offset+1 == reactionFinish {
						silentFinish = true
					}
				}
			}
			if isFinalResumeAnswer(it) {
				continuationAnswered = true
			}
		}
	}
	if ownerAnswered || previousAnswered || continuationAnswered || silentFinish {
		if uncertain {
			return TurnResumeBoundary{}, TurnResumeNoOwner
		}
		out.hasFinalAnswer = true
		return out, TurnResumeAlreadyAnswered
	}
	out.continuationEnded = out.continuationEnded || previousEnded
	out.continuationInterrupted = currentIdentified && phase == phaseContinuation && cause == proto.StopRestart && !out.continuationEnded
	// Every call with a durable result is complete: --resume keeps its result in the history
	// and the continuation never re-executes it. Tool names are not an eligibility gate.
	var dangling []TurnResumeDanglingCall
	for id, use := range uses {
		result, ok := results[id]
		if !ok || result.Seq < use.Seq || unknownToolOutcome(result) {
			atRestart := ok && interruptedAt > 0 && result.Seq > interruptedAt
			dangling = append(dangling, TurnResumeDanglingCall{
				name:      canonicalAutoResumeToolName(use.ToolName),
				summary:   summarizeToolInput(use.ToolInput),
				atRestart: atRestart,
			})
			if !ok || result.Seq < use.Seq || atRestart || cutOffResult(result, cause) {
				out.cutOffSeq = max(out.cutOffSeq, use.Seq)
			}
		}
	}
	sort.Slice(dangling, func(i, j int) bool {
		if dangling[i].name != dangling[j].name {
			return dangling[i].name < dangling[j].name
		}
		return dangling[i].summary < dangling[j].summary
	})
	out.toolCalls = len(uses)
	out.dangling = dangling
	return out, TurnResumeEligible
}

// isTurnFailure: it is the error a turn broke off with.
func isTurnFailure(it proto.Item) bool {
	return (it.Role == "assistant" || it.Role == "system") && (it.Kind == proto.KindText || it.Kind == proto.KindNotice) &&
		(it.IsError || assistantwire.CutOff(it.Text))
}

// failureBeforeInput is the error a turn ended with before an input it had absorbed was recorded: the last thing the
// turn did in before, and no older than the input, sent at.
func failureBeforeInput(before []proto.Item, at time.Time) string {
	for _, it := range slices.Backward(before) {
		switch {
		case it.Role == "user" && it.ToolUseID == "" && it.Queued, it.Kind == "turn_duration":
			continue // other messages that joined the turn, and its end mark
		case !isTurnFailure(it) || at.IsZero() || it.TS.Before(at):
			return ""
		}
		return failureText(it)
	}
	return ""
}

// Results a runtime writes for a call it cut off, as seen in its transcripts. They say how the
// call ended, not what it did.
const (
	claudeCutOff       = "This command was cut off: it was killed while Claude Code was shutting down"
	claudeSessionEnded = "[Tool call interrupted: the session ended before this call's result was recorded"
	codexAborted       = "aborted by user after "
)

// unknownToolOutcome reports that a recorded result does not tell what the call did: it was
// stopped, still running, or ended by a signal.
func unknownToolOutcome(result proto.Item) bool {
	lead := strings.TrimLeft(result.Text, " \t\r\n")
	if strings.HasPrefix(lead, codexAborted) {
		return true
	}
	if result.IsError && (strings.HasPrefix(lead, claudeSessionEnded) || strings.HasPrefix(lead, claudeInterrupted) ||
		strings.Contains(result.Text, claudeCutOff)) {
		return true
	}
	o := result.Outcome
	if o == nil {
		return false
	}
	switch o.Status {
	case proto.OutcomeInterrupted, proto.OutcomeTimedOut, proto.OutcomeBackground:
		return true
	}
	if o.ExitCode != nil {
		switch *o.ExitCode {
		case -1, 130, 137, 143: // Codex ended it, or SIGINT, SIGKILL or SIGTERM did
			return true
		}
	}
	return result.IsError && strings.Contains(o.Tail, claudeCutOff)
}

// cutOffResult reports that the stop of the turn ended a call whose outcome is unknown. A command that went to the
// background or ran out of time ended on its own, and one killed by a signal did unless a restart stopped the turn.
func cutOffResult(result proto.Item, cause proto.StopCause) bool {
	o := result.Outcome
	if o == nil || o.Status == proto.OutcomeInterrupted {
		return true // only the cut-off markers of a runtime say so without an outcome
	}
	return cause == proto.StopRestart && o.Status != proto.OutcomeTimedOut && o.Status != proto.OutcomeBackground
}

// AnsweredRewordedInput preserves the fallback for a runtime that rewrote
// one input after admission. An unbound reply or an ambiguous repeat must
// never silence the restart notice for a missing input.
func AnsweredRewordedInput(items []proto.Item, since time.Time, hash []byte) bool {
	candidate := -1
	for i, it := range items {
		if it.Role != "user" || it.ToolUseID != "" || it.Kind != proto.KindText || automatedResumeInput(it) {
			continue
		}
		if matchesTurnTextHash(it.Text, hash) {
			return false
		}
		if !it.TS.After(since) {
			continue
		}
		if candidate >= 0 || it.ClientMsgID != "" || it.Withdrawn || it.FullSize > 0 {
			return false
		}
		candidate = i
	}
	return candidate >= 0 && AnsweredSince(items[candidate:], items[candidate].TS)
}

// AnsweredSince reports whether the transcript ends its work after since with a finished
// answer in a turn that Persona did not open itself. It needs no identified input.
func AnsweredSince(items []proto.Item, since time.Time) bool {
	automated, answered := false, false
	for _, it := range items {
		if it.Role == "user" && it.ToolUseID == "" && it.Kind == proto.KindText {
			automated = it.From != "" || it.Injected != nil || prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil
			continue
		}
		switch {
		case automated || resumePlaceholder(it):
		case clearsResumeAnswer(it):
			answered = false
		case isFinalResumeAnswer(it) && it.TS.After(since):
			answered = true
		}
	}
	return answered
}

func isTurnActivity(it proto.Item) bool {
	switch it.Kind {
	case proto.KindToolUse:
		return true
	case proto.KindToolResult:
		return !unknownToolOutcome(it)
	case proto.KindThinking, proto.KindText:
		return it.Role == "assistant" && !it.IsError && !assistantwire.CutOff(it.Text) &&
			!ReplyPlaceholder(strings.TrimSpace(it.Text))
	default:
		return false
	}
}

// An unanswered card still belongs to this owner input after a later tool
// call. An owner answer in the result lets subsequent work continue.
func awaitingOwnerDecision(items []proto.Item) bool {
	paired, _ := PairedToolResults(items)
	for i, result := range paired {
		if result.IsError {
			continue
		}
		var call highlightEvent
		extractToolUseHighlight(&call, items[i])
		switch call.supervisionTool {
		case "ask_user":
			if OwnerAnsweredDecisionTool(items[i], *result) == "" {
				return true
			}
		case "task_review":
			// A rework handed to another model stays with the agents, although the timeline keeps it visible.
			if taskReviewEscalatedToOwner(*result) && !strings.Contains(result.Text, "started on the next model candidate") ||
				call.taskReviewVerdict == "needs_user" ||
				call.taskReviewVerdict == "accepted" && call.taskReviewUserCheck {
				return true
			}
		}
	}
	return false
}

func resumePlaceholder(it proto.Item) bool {
	return it.RuntimePlaceholder && it.Role == "assistant" && !it.IsError &&
		(it.Kind == proto.KindText || it.Kind == proto.KindThinking) && ReplyPlaceholder(it.Text)
}

func clearsResumeAnswer(it proto.Item) bool {
	return it.Kind == proto.KindToolUse || it.Kind == proto.KindToolResult ||
		it.Role == "assistant" && (it.Kind == proto.KindThinking || it.Kind == proto.KindText &&
			(it.IsError || it.Narration || it.ModelRefusal != nil || it.CodexHeartbeatQuiet || assistantwire.CutOff(it.Text) ||
				it.FullSize == 0 && strings.TrimSpace(it.Text) != "" && isPlaceholderText(it.Text)))
}

func isSameOwnerPromptPart(owner, it proto.Item) bool {
	if it.Queued != owner.Queued || it.Withdrawn || it.Wake || it.From != "" || it.Injected != nil ||
		prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
		return false
	}
	if owner.ClientMsgID != "" && it.ClientMsgID != owner.ClientMsgID &&
		!(it.Kind == proto.KindImage && it.ClientMsgID == "") {
		return false
	}
	pp, cp := settledInputPrefix(owner.ID), settledInputPrefix(it.ID)
	if pp != "" && cp != "" && pp != cp {
		return false
	}
	if owner.Seq > 0 || it.Seq > 0 {
		return it.Seq > 0 && it.Seq == owner.Seq
	}
	return pp != "" && pp == cp && it.ID != owner.ID
}

func isFinalResumeAnswer(it proto.Item) bool {
	if it.Role != "assistant" || it.Kind != proto.KindText || it.Narration ||
		it.IsError || it.ModelRefusal != nil || it.CodexHeartbeatQuiet || assistantwire.CutOff(it.Text) {
		return false
	}
	if it.FullSize > 0 {
		return true
	}
	return strings.TrimSpace(it.Text) != "" && !isPlaceholderText(it.Text)
}

func summarizeToolInput(raw json.RawMessage) string {
	compact := strings.TrimSpace(string(raw))
	if compact == "" || compact == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		if b, err := json.Marshal(v); err == nil {
			compact = string(b)
		}
	}
	compact = strings.Join(strings.Fields(compact), " ")
	r := []rune(compact)
	if len(r) > danglingToolSummaryCap {
		return string(r[:danglingToolSummaryCap]) + "…"
	}
	return compact
}

func canonicalAutoResumeToolName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, "__"); i >= 0 && strings.HasPrefix(name, "mcp__") {
		// The server may be renamed by configuration; the tool suffix remains the same.
		if strings.Contains(name, "persona") {
			return "mcp__persona__" + name[i+2:]
		}
	}
	return name
}

func isPlaceholderText(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == "" || trimmed == "..." || trimmed == "…" || ReplyPlaceholder(trimmed)
}

func matchesTurnTextHash(text string, wantHash []byte) bool {
	digest := sha256.Sum256([]byte(text))
	if string(digest[:]) == string(wantHash) {
		return true
	}
	// The first message after an engine switch follows a handoff the hash does not cover.
	trimmed := strings.TrimSpace(StripAutomaticPromptContext(text))
	if trimmed == text {
		return false
	}
	digest = sha256.Sum256([]byte(trimmed))
	return string(digest[:]) == string(wantHash)
}

func isNonResumableTurnCommand(text string) bool {
	if _, end := compat.FindLeadingContextBlocks(text); end > 0 {
		text = text[end:]
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || !strings.HasPrefix(trimmed, "/") {
		return false
	}
	cmd := strings.Fields(trimmed)[0]
	switch strings.ToLower(cmd) {
	case "/compact", "/clear", "/exit", "/quit":
		return true
	default:
		return false
	}
}

func isPlainHumanFollowup(it proto.Item) bool {
	if it.Queued || it.Withdrawn || it.Wake || it.From != "" || it.Injected != nil ||
		prompts.ItemSource(it) != nil || prompts.ParseInjected(it.Text) != nil {
		return false
	}
	if it.Kind == proto.KindImage {
		return true
	}
	return strings.TrimSpace(compat.StripSnapshotBlocks(it.Text)) != ""
}

// A restart may leave bookkeeping after the interruption, and the end of a command
// it killed (#8868). A second stop, new work or an unrecognized notice cannot attest
// the same interruption. The commands join the turn's calls, so the caller still
// judges what an unfinished one may have done.
func restartTail(notice proto.Item, items []proto.Item, uses, results map[string]proto.Item) bool {
	open := map[string]bool{} // commands first recorded here, by their end
	for _, it := range items {
		switch it.Kind {
		case proto.KindToolUse:
			if _, seen := uses[it.ToolUseID]; seen || it.ToolUseID == "" || it.ToolName != "Bash" {
				return false
			}
			uses[it.ToolUseID], open[it.ToolUseID] = it, true
		case proto.KindToolResult:
			_, called := uses[it.ToolUseID]
			if _, ended := results[it.ToolUseID]; !called || ended || open[it.ToolUseID] && !ranBefore(it, notice.TS) {
				return false
			}
			results[it.ToolUseID] = it
			delete(open, it.ToolUseID)
		default:
			if meta, _ := IsCompactionMetaItem(it); !meta && !IsServerRestartNotice(it) && !resumePlaceholder(it) {
				return false
			}
		}
	}
	return len(open) == 0
}

// ranBefore reports that the call result ends had started by at. A result without a
// recorded duration does not tell.
func ranBefore(result proto.Item, at time.Time) bool {
	o := result.Outcome
	return o != nil && o.DurationMS != nil && !at.IsZero() && !result.TS.IsZero() &&
		!result.TS.Add(-time.Duration(*o.DurationMS)*time.Millisecond).After(at)
}
