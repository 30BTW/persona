package schedule

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/schedulewatch"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Only the occurrence and delivery identifiers survive the watch. No question,
// answer text, grant or model choice is needed to observe the continuation.
type ownerAnswerReceipt struct {
	Card      string    `json:"card"`
	Asked     time.Time `json:"asked"`
	Delivery  string    `json:"delivery,omitempty"`
	Ambiguous bool      `json:"ambiguous,omitempty"`
}

// TrackScheduledQuestion runs before the manager publishes an async card.
// Check the live input while its round exists. Later work in the same chat
// cannot acquire this link by being the latest run when the owner answers.
func (c *Component) TrackScheduledQuestion(ctx context.Context, ix proto.Interaction) {
	if !ix.AskedWithoutWaiting() || ix.Kind != proto.IxQuestion || cardpolicy.InternalQuestion(ix) || ix.ID == "" || ix.CreatedAt.IsZero() {
		return
	}
	round, turn := c.questionTurn(ctx, ix.MachineID, ix.SessionID)
	if round.runID == "" || turn[0].Withdrawn {
		return
	}
	// A logical conversation may retain the dispatch ID on its prompt.
	// Accept it only for receipt correlation, never for grants or reports.
	client := turn[0].ClientMsgID
	if client != "" {
		src := prompts.StructuredItemSource(turn[0])
		if src == nil || src.Kind != proto.SourcePatrol || src.ScheduleRunID != round.runID {
			return
		}
		turn = slices.Clone(turn)
		turn[0].Source, turn[0].ClientMsgID = src, ""
	}
	if !c.matchesQuestionRun(round, turn) {
		return
	}
	c.patchOwnerAnswer(ctx, ix, func(r ScheduleRun) bool {
		if client != "" && client != proto.SegmentOnceIDPrefix+scheduledrun.DispatchOnceID(occurrenceKey(r.RefID, r.Manual, r.Briefing), r.Due, r.Of) {
			return false
		}
		return round.matchesRun(r) && isWatchedRun(r) && !r.OwnerAnswer.Ambiguous &&
			(r.OwnerAnswer.Card != ix.ID || !r.OwnerAnswer.Asked.Equal(ix.CreatedAt))
	}, func(r *ScheduleRun) {
		if r.OwnerAnswer.Card != "" {
			// One of several outstanding answers cannot stand for the whole run.
			r.OwnerAnswer.Ambiguous = true
			return
		}
		r.OwnerAnswer = ownerAnswerReceipt{Card: ix.ID, Asked: ix.CreatedAt.UTC()}
	})
}

// TrackScheduledAnswer records the expected once ID before relay admission.
// Only owner answers take this path. Delivery and execution still need proof.
func (c *Component) TrackScheduledAnswer(ctx context.Context, ix proto.Interaction, delivery string) {
	if !ix.AskedWithoutWaiting() || ix.Kind != proto.IxQuestion || ix.ID == "" || delivery == "" || ix.CreatedAt.IsZero() {
		return
	}
	c.patchOwnerAnswer(ctx, ix, func(r ScheduleRun) bool {
		a := r.OwnerAnswer
		return a.Card == ix.ID && a.Asked.Equal(ix.CreatedAt) && !a.Ambiguous && a.Delivery == "" &&
			(isWatchedRun(r) || recentReceipt(r, c.scheduleNow()))
	}, func(r *ScheduleRun) { r.OwnerAnswer.Delivery = delivery })
}

func (c *Component) patchOwnerAnswer(ctx context.Context, ix proto.Interaction, eligible func(ScheduleRun) bool, patch func(*ScheduleRun)) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	defer sc.Mu.Unlock()
	match := func(r ScheduleRun) bool {
		return r.MachineID == ix.MachineID && r.SessionID == ix.SessionID && r.StateClaim.Bound &&
			!r.DeliveryUnknown && !r.Retried && !ix.CreatedAt.Before(r.At) && eligible(r)
	}
	if ctx.Err() != nil || sc.writerEpoch != writerEpoch(c.store()) || !slices.ContainsFunc(sc.Runs, match) {
		return
	}
	if err := c.saveSingleRunPatchLocked(ctx, sc, match, patch); err != nil {
		c.host.Logf("save scheduled question receipt: %v", err)
	}
}

func (c *Component) ownerAnswer(id string) ownerAnswerReceipt {
	c.sched.Mu.Lock()
	defer c.sched.Mu.Unlock()
	for _, r := range c.sched.Runs {
		if r.ID == id {
			return r.OwnerAnswer
		}
	}
	return ownerAnswerReceipt{}
}

// A notice is never a new scheduled input. Only the exact manager relay
// carrying the owner's answer can open this run's separate completion turn.
func (a ownerAnswerReceipt) matches(it proto.Item) bool {
	// session.send_once echoes the raw delivery ID. Only normalize an exact
	// match on this copy so the same envelope checks apply on both transports.
	if it.ClientMsgID != "" && it.ClientMsgID == a.Delivery {
		it.ClientMsgID = proto.SegmentOnceIDPrefix + a.Delivery
	}
	if a.Delivery == "" || a.Asked.IsZero() || a.Ambiguous || it.ToolUseID != "" || it.Queued || it.From != "" || it.TS.Before(a.Asked) ||
		it.ClientMsgID != "" && it.ClientMsgID != proto.SegmentOnceIDPrefix+a.Delivery {
		return false
	}
	src := prompts.StructuredItemSource(it)
	return src != nil && src.Kind == proto.SourceNotice && src.OwnerSubscribed && prompts.RelayMessageID(it.Text) == a.Delivery
}

// This proves execution only. A saved cursor can predate the answer, and
// neither a process exit nor a final message proves any external delivery.
func answerWorkRecorded(turn []proto.Item, state runStateClaim) bool {
	if !state.Bound || state.Saved == 0 && !state.ClosedEmpty {
		return false
	}
	segment, _, valid := receiptItemID(turn[0].ID)
	if !valid {
		return false
	}
	paired, ambiguous := transcript.PairedToolResults(turn)
	if len(paired) == 0 || len(ambiguous) != 0 || !turnread.CardAnswerAttempted(turn) {
		return false
	}
	results := 0
	for i, it := range turn {
		if it.IsError || it.ModelRefusal != nil || it.Fold != nil || it.Wake || it.Withdrawn || it.Queued {
			return false
		}
		if in := it.Injected; in != nil && (i != 0 || in.Kind != proto.InjectedSystem || in.State != "ask_answered") {
			return false
		}
		if i > 0 && it.Role == "user" && it.Kind != proto.KindToolResult && !schedulewatch.IsToolResultMedia(it) {
			return false
		}
		if scope, _, ok := receiptItemID(it.ID); !ok || scope != segment {
			return false
		}
		switch it.Kind {
		case proto.KindText:
			if it.Role == "assistant" && (it.CodexHeartbeatQuiet || assistantwire.CutOff(it.Text)) {
				return false
			}
		case proto.KindToolUse:
			if it.Role != "assistant" || it.ToolName == "" || paired[i] == nil {
				return false
			}
			// An earlier unchanged close cannot confirm a later state write.
			name := personaTool(it)
			if name == "ask_user" || name == "schedule_state_set" && state.Saved == 0 {
				return false
			}
		case proto.KindToolResult:
			results++
			if !answerResultRecorded(it) {
				return false
			}
		}
	}
	return results == len(paired)
}

// Some runtimes include the process status in the output, others keep it
// separately. An empty output or a negative tool receipt cannot confirm work.
func answerResultRecorded(it proto.Item) bool {
	if o := it.Outcome; o != nil && (o.Status != "" && o.Status != proto.OutcomeOK || o.ExitCode != nil && *o.ExitCode != 0) {
		return false
	}
	body := strings.TrimSpace(transcript.StripToolResultTimestampHeaders(it.Text))
	if strings.HasPrefix(body, "Chunk ID: ") {
		_, body, _ = strings.Cut(body, "\nOutput:")
		body = strings.TrimSpace(body)
	}
	switch body {
	case "", "Exit code 0", "Command exited with code 0.", "Process exited with code 0":
		return false
	}
	if transcript.IsAntigravityExternalOutputNotice(body) {
		return false
	}
	var receipt struct {
		OK      *bool           `json:"ok"`
		Success *bool           `json:"success"`
		Error   json.RawMessage `json:"error"`
	}
	if strings.HasPrefix(body, "{") && json.Unmarshal([]byte(body), &receipt) == nil {
		if receipt.OK != nil && !*receipt.OK || receipt.Success != nil && !*receipt.Success {
			return false
		}
		switch string(receipt.Error) {
		case "", "null", "false", `""`:
		default:
			return false
		}
	}
	return true
}

type answerExecutionStore interface {
	TurnExecutionForReply(context.Context, string, string, string) (*db.TurnExecution, error)
}

// answerExecution checks the answer's own input. Recording a new system
// input can cancel its predecessor, so the scheduled prompt's execution
// state says nothing about the answer. A missing ledger keeps the original
// transcript checks. A known pending or cancelled row cannot be overridden.
func (c *Component) answerExecution(ctx context.Context, r ScheduleRun, turn []proto.Item) (recorded, usable bool) {
	if r.OwnerAnswer.Card == "" {
		return false, true
	}
	st, ok := c.store().(answerExecutionStore)
	if !ok {
		return false, true
	}
	input := transcript.SystemTurnClientIDPrefix + r.OwnerAnswer.Delivery
	row, err := st.TurnExecutionForReply(ctx, r.MachineID, r.SessionID, input)
	if err != nil || row == nil {
		return false, err == nil
	}
	if row.State != db.TurnDone || row.Machine != r.MachineID || row.Session != r.SessionID || row.ClientMsgID != input ||
		row.CreatedAt.Before(r.OwnerAnswer.Asked.Truncate(time.Microsecond)) || row.FinishedAt == nil || row.FinishedAt.Before(row.CreatedAt) {
		return false, false
	}
	segment, _, valid := receiptItemID(turn[0].ID)
	if !valid || segment != "" && segment != row.SegmentID ||
		segment == "" && (row.SegmentMachine != r.MachineID || row.SegmentSession != r.SessionID) {
		return false, false
	}
	return true, runWorkFailure(proto.Session{}, turn) == ""
}

// ReconcileAnswer is the second possible observation edge: the turn-end
// callback and the ledger write can run in either order. Reuse the bounded
// history reader only for the matching run, including after a restart.
func (c *Component) ReconcileAnswer(ctx context.Context, machine, sid, delivery string) {
	if !strings.HasPrefix(delivery, "relay-") || ctx.Err() != nil || !c.currentWriter() || c.host.Hello(ctx).Assistant.Standby {
		return
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return
	}
	now := c.scheduleNow()
	for _, r := range sc.Runs {
		if r.MachineID == machine && r.SessionID == sid && r.OwnerAnswer.Delivery == delivery && recentReceipt(r, now) {
			sc.Mu.Unlock()
			c.reconcileReceiptHistory(ctx, []ScheduleRun{r}, "", false)
			return
		}
	}
	sc.Mu.Unlock()
}
