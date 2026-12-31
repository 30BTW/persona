package acceptance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/acceptexpiry"
	"github.com/nwverse/persona/server/internal/assistant/acceptfeedback"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/workspace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// acceptPostWindow is how long after an ask its card that did not go out (the bot's status could not be read, the send
// failed or timed out) is tried again, once a tick of acceptLoop. Every try goes under the round's own key
// (CardKey), and Feishu drops a repeated key only for about an hour: a try later than that could post a second
// card, so past the window the ask stays card-less (NoCard) instead. The window, not a count of tries, is what keeps
// that true when ticks come late (a restart in between); with ticks every 10 minutes it is at most six sends (the
// first and five retries).
const acceptPostWindow = 45 * time.Minute

// CardKey is the key (feishu.post's uuid) the card of task id's round asked at goes out under: the same for every
// try of that round, so a try that did land though its answer was lost (a timeout) is not posted again by the next.
func CardKey(id string, asked time.Time) string {
	sum := sha256.Sum256([]byte("accept\x00" + id + "\x00" + strconv.FormatInt(asked.UnixNano(), 10)))
	return "pv:" + hex.EncodeToString(sum[:16])
}

// Short names for the contracts' types that the stored record is made of.
type (
	visualLink            = proto.TodoCardLink
	decisionOption        = assistantwire.TodoDecisionOption
	sessionRef            = assistantwire.SessionRef
	askFrom               = assistantwire.TodoDecisionOrigin
	outsideAnswer         = assistantwire.OutsideDecisionAnswer
	decisionAnswerReceipt = agentdelivery.DecisionAnswerReceipt
)

// Ask is a task's round, as stored: a "Please verify" of deployed work, a conclusion, or a decision. The book gives out
// copies; only its operations change the round itself.
type Ask struct {
	Depth string `json:"depth,omitempty"`
	// prepared is the complete conclusion behind an in-flight claim. Saves keep it instead of the empty claim,
	// while this process still excludes the claim from retries and duplicate initial posts.
	prepared  *Ask
	deciding  time.Time // the claim is the one of the decision asked at this time (stands, claimFor)
	MessageID string    `json:"message_id"`         // the first card ("" while none went out, see NoCard)
	Messages  []string  `json:"messages,omitempty"` // every card asking it (the first and the reminders)
	// Earlier are the cards of the task's rounds before this one (#4853): dead, so a press or a reply on one is answered
	// "already handled" and never accepts this round or reaches the chat.
	Earlier    []string     `json:"earlier,omitempty"`
	MachineID  string       `json:"machine_id"`
	SessionID  string       `json:"session_id"`
	Changed    string       `json:"changed"`
	Link       string       `json:"link,omitempty"`
	Links      []visualLink `json:"links,omitempty"`
	How        string       `json:"how"`
	AskedAt    time.Time    `json:"asked_at"`
	RemindedAt time.Time    `json:"reminded_at,omitzero"`
	AcceptedAt time.Time    `json:"accepted_at,omitzero"`
	// BySupervisor: passed by the task's supervisor, whose task_review accepted it having checked the evidence, not by
	// the owner (supervisorVerified, #3240).
	BySupervisor bool `json:"by_supervisor,omitempty"`
	// NoCard: no card is due (the bot is off or not paired, or task reports are off, when the ask was made or when its
	// card was tried again), or its card could not be posted within acceptPostWindow, so MessageID stays empty for good;
	// the owner is asked by the briefing, the board and the web app instead. An empty MessageID without it (and with
	// AskedAt) is a card that did not go out yet: retryAcceptance posts it, also once its supervisor passed it
	// (CardDue).
	NoCard bool `json:"no_card,omitempty"`
	// Conclusion: the ask is a supervised task's conclusion (#1226, conclusion.go), told once its review gives a result: its
	// card says the verdict, one sentence of why and one link instead of the three lines. Outcome is the verdict
	// (OutcomeDone, OutcomeCannot, OutcomeDecide; "" reads as done: a deployed task's ask says that on top of its three
	// lines), Reason the sentence, Recommend the option a decision recommends, which "OK" takes.
	Conclusion     bool                   `json:"conclusion,omitempty"`
	Outcome        string                 `json:"outcome,omitempty"`
	Headline       string                 `json:"headline,omitempty"`
	Reason         string                 `json:"reason,omitempty"`
	EvidenceDetail string                 `json:"evidence_detail,omitempty"`
	Story          *workspace.StoryNotice `json:"story,omitempty"`         // immutable: copies of an ask share it
	StoryRefresh   bool                   `json:"story_refresh,omitempty"` // an existing raised card still needs the current story saved/redrawn
	Recommend      string                 `json:"recommend,omitempty"`
	// ResumeTerminal identifies the Agent whose resume was refused before this decision was raised.
	ResumeTerminal *sessionRef `json:"resume_terminal,omitempty"`
	// Deadline: a decision's deadline (#3127, decision_deadline.go); zero: none. Past it unanswered, a Reversible one
	// takes Recommend by default (ByDefault), one that is not is reminded once and keeps waiting; DueAt is when the
	// deadline was handled either way.
	Deadline   time.Time `json:"deadline,omitzero"`
	Reversible bool      `json:"reversible,omitempty"`
	DueAt      time.Time `json:"due_at,omitzero"`
	ByDefault  bool      `json:"by_default,omitempty"`
	// AgentReply pauses the default while the supervisor checks an owner message in the task's Agent chat.
	// A handled reply takes the ask out of the owner's queue and leaves verification to the supervisor.
	AgentReply *DecisionAgentReply `json:"agent_reply,omitempty"`
	// ByAssistant: a deployed task the supervising assistant accepted itself, not a big feature (ownerVerifies, #3205).
	ByAssistant bool `json:"by_assistant,omitempty"`
	// A decision's own (#3804, decision.go). WhyOwner: why only the owner can decide; Options: what they choose from, the
	// recommended first, each with what it leads to; CostOfWaiting: what waiting costs. From and Stands are the hub's:
	// where the task came from and where it stood when the decision was asked. RecheckAt: when it went back to its
	// supervisor for having waited long; RaisedAt: when it came back to the owner because the supervisor let it lie;
	// Response: the fixed answer the owner gave instead of an option (ownerResponses).
	WhyOwner          string                               `json:"why_owner,omitempty"`
	Options           []decisionOption                     `json:"options,omitempty"`
	OptionLeadsFull   []string                             `json:"option_leads_full,omitempty"`
	OptionFollowUps   []*assistantwire.CompositeBotMessage `json:"option_follow_ups,omitempty"`
	VisualEvidence    *VisualEvidence                      `json:"visual_evidence,omitempty"`
	CostOfWaiting     string                               `json:"cost_of_waiting,omitempty"`
	CostOfWaitingFull string                               `json:"cost_of_waiting_full,omitempty"`
	From              *askFrom                             `json:"from,omitempty"`
	Stands            string                               `json:"stands,omitempty"`
	RecheckAt         time.Time                            `json:"recheck_at,omitzero"`
	RaisedAt          time.Time                            `json:"raised_at,omitzero"`
	Response          string                               `json:"response,omitempty"`
	// Chosen: the option the owner chose when it was not the recommended one, or their own words (answerDecisionText).
	// A recurring check's decision answered where its Agent works keeps even the recommended one (decisionTold): its
	// card then does not say the Agent was not told.
	Chosen string `json:"chosen,omitempty"`
	// TextDelivery records Agent delivery or recording for supervisor follow-up, saved with the answered round. Empty: an older
	// record or another answer path; the text matching an option label is not evidence of its recipient.
	TextDelivery string `json:"text_delivery,omitempty"`
	// OptionTaken distinguishes an explicit option from older Chosen text that may only spell the same label.
	OptionTaken bool `json:"option_taken,omitempty"`
	// Answer is the durable delivery receipt for a round recorded after this change. Its presence makes retries of
	// the same round idempotent; nil on older answered rounds.
	Answer *decisionAnswerReceipt `json:"answer_receipt,omitempty"`
	// Unsettled are the answers of the task's ended rounds that are still on their way, as saved (Book.replaced).
	Unsettled []decisionAnswerReceipt `json:"unsettled_answers,omitempty"`
	// Feedback is the owner feedback round currently being recovered for a user_check task. It carries the round key,
	// text and delivery shape so a failed reopen/pipeline/feed write can resume in the same acceptance round without
	// duplicating the rework round, feed item or Agent delivery.
	Feedback *acceptfeedback.Round `json:"feedback_round,omitempty"`
	// Check: the recurring schedule whose progress check raised this decision (schedule_todo.go, #11587). The option
	// the owner takes is about the supervisor's approach, so it goes to the task's supervisor, not its Agent
	// (checkDecided).
	Check string `json:"check,omitempty"`
	// ForBriefing: a decision that can wait (#4930, decision_wait.go), raised without a push and without a card, while
	// it waits for a briefing to bring it to the owner; cleared once one did, or once it was pushed after all, either way
	// at PushedAt: a pushed one's card is due from then (retryAcceptance), and it stays the owner's for a while (WithOwner).
	ForBriefing bool      `json:"for_briefing,omitempty"`
	PushedAt    time.Time `json:"pushed_at,omitzero"`
	// Unpushed: its push when it was raised did not go out, or the attention mode held it back (Unpushed). It stays
	// the owner's, and the sweep pushes it.
	Unpushed bool `json:"unpushed,omitempty"`
	// RaisedBy: while a decision is held for a briefing, the conversation that raised it when the main conversation is
	// to hear of it once it is pushed after all: the task's leader conversation, or the background supervisor, whose
	// tasks' ledgers name the main conversation (heldEscalates, supervise_background.go).
	RaisedBy string `json:"raised_by,omitempty"`
	// MainToldAt: the main conversation was already told about this held decision because it blocked
	// the direction's only active work (#33596), or by the no-briefing fallback. The later push-time
	// escalation skips an ask with this set, so each decision is told once. Zero on old ledgers.
	MainToldAt time.Time `json:"main_told_at,omitzero"`
	// OutsideID identifies a script or extension's decision. Its durable caller
	// record lives beside this book (outside_decisions.go), so replacing this
	// card cannot erase an answer the caller has not polled yet.
	OutsideID         string         `json:"outside_id,omitempty"`
	OutsideSource     string         `json:"outside_source,omitempty"`
	OutsideKind       string         `json:"outside_kind,omitempty"`
	OutsideBackground string         `json:"outside_background,omitempty"`
	OutsideAnswer     *outsideAnswer `json:"outside_answer,omitempty"`
	DefaultAllowed    bool           `json:"default_allowed,omitempty"`
	WithdrawnAt       time.Time      `json:"withdrawn_at,omitzero"`
	// Superseded marks a pending needs_user decision that supervision cleared via task_review (for example after new
	// external information resolved it), with SupersededReason explaining why in natural language (#13112).
	Superseded       bool   `json:"superseded,omitempty"`
	SupersededReason string `json:"superseded_reason,omitempty"`
}

// IsDecision says that a needs the owner to choose; the other conclusions only tell them.
func (a *Ask) IsDecision() bool { return a.Conclusion && a.Outcome == OutcomeDecide }

// Stale says an ask belongs to an earlier round: the todo was reopened (PATCH done:false, change feedback
// on its card, or a failed start's retry) after the ask, so the old card is dead and the next deploy asks fresh.
// A legacy owner-priority park also superseded its old decision: moving that park to needs_user cannot revive the
// old card. A fresh needs_user review replaces that marker. Non-decision verification asks are unaffected.
// A ReopenedAt the auto-judge's second close leaves is harmless (the new ask is younger); zero AskedAt is a claim.
func (a *Ask) Stale(t Task) bool {
	// A feedback round with a persisted recovery marker is still open for the same-round retry; its reopened task and
	// rewritten pipeline are recovery steps, not a new round.
	if a.AskedAt.IsZero() || a.PendingFeedback() != nil {
		return false
	}
	// A saved rework review supersedes verification even if its work-round write failed.
	if !a.Conclusion && t.refusedAt.After(a.AskedAt) {
		return true
	}
	return t.reopenedAt != nil && a.AskedAt.Before(*t.reopenedAt) || a.IsDecision() && t.ownerPark
}

// Ended reports whether a's round ended. A policy also retires closed tasks' rounds past
// acceptexpiry.Window under autonomous orchestration. Auto-closed and review-accepted (#1226) tasks stay waiting
// otherwise; decisions end on close/non-needs_user; supervisor-passed asks end if acceptance fell (#9253).
func (a *Ask) Ended(t Task, policy string) bool {
	if a.OutsideID != "" || t.doneAt != nil && acceptexpiry.Retired(policy, a.AskedAt, *t.doneAt, time.Now()) {
		return t.doneAt != nil
	}
	if t.doneAt != nil && len(a.Messages) == 0 && !a.IsDecision() && acceptexpiry.CardlessReview(a.NoCard, t.doneBy == db.DoneByReview, a.MessageID, a.AskedAt, *t.doneAt, time.Now()) {
		return true
	}
	if a.BySupervisor && t.state != "accepted" {
		return true
	}
	if a.Conclusion {
		return a.Outcome == OutcomeDecide && (t.doneAt != nil || t.state != "needs_user")
	}
	return t.doneAt != nil && t.doneBy != db.DoneByAuto && !(t.doneBy == db.DoneByReview && t.state == "accepted")
}

// Open says a is a decision still waiting for the owner on task t as the caller read it: asked, not answered,
// not from before the to-do's latest reopen. t may be a moment old, but not from before the review that raised a: an old
// owner-priority park still on top of its reviews makes a stale (withReviewsNow).
func (a *Ask) Open(t Task) bool {
	return a.IsDecision() && !a.AskedAt.IsZero() && a.AcceptedAt.IsZero() && t.doneAt == nil && !a.Stale(t)
}

// CardDue says a's card is still to be posted: asked (not a claim in flight), no card and none meant to be, and
// passed by nobody or only by the task's supervisor. The supervisor's pass (BySupervisor: a done or cannot conclusion it
// checked is passed as it is asked, before its card goes out; a "Please verify" it passed while its card waited)
// settles the work, not the telling: the card is how the owner hears of it, so it still goes out, saying the supervisor
// checked it (#9253). The owner's own pass, or a decision settled, leaves nothing to tell.
func (a *Ask) CardDue() bool {
	return a != nil && !a.AskedAt.IsZero() && a.MessageID == "" && !a.NoCard && (a.AcceptedAt.IsZero() || a.BySupervisor) &&
		a.RecheckAt.IsZero()
}

// sameState identifies the exact owner-facing state of a round, including a supervisor recheck or raise-again.
func (a *Ask) sameState(b *Ask) bool {
	return a != nil && b != nil && a.AskedAt.Equal(b.AskedAt) && a.RaisedAt.Equal(b.RaisedAt) && a.RecheckAt.Equal(b.RecheckAt)
}

// stands says that a, what the book has of t, is a decision being asked or still open: a "Please verify" that is
// written or sent meanwhile gives way to it (#3804, #41890).
func (a *Ask) stands(t Task) bool {
	return a != nil && (!a.deciding.IsZero() || a.Open(t))
}

// claimFor says that a is a claim ask b may take the place of. A decision takes its own, not that of another one asked
// for the same to-do meanwhile.
func (a *Ask) claimFor(b *Ask) bool {
	return a != nil && a.AskedAt.IsZero() && (a.deciding.IsZero() || !b.IsDecision() || a.deciding.Equal(b.AskedAt))
}

// load reads the persisted asks once; failed reads stay unloaded so a later write cannot replace stored cards.
func (b *Book) load(ctx context.Context) bool {
	if b.loaded {
		return true
	}
	asks := map[string]*Ask{}
	outside := map[string]*OutsideDecision{}
	if st := b.host.Settings(); st != nil {
		if _, err := st.Setting(ctx, acceptanceKey, &asks); err != nil {
			b.logf("acceptance: load: %v", err)
			return false
		}
		if _, err := st.Setting(ctx, outsideDecisionsKey, &outside); err != nil {
			b.logf("acceptance: load outside decisions: %v", err)
			return false
		}
		if asks == nil {
			asks = map[string]*Ask{}
		}
		if outside == nil {
			outside = map[string]*OutsideDecision{}
		}
	}
	for id, a := range asks {
		if a != nil {
			b.replaced.Loaded(id, a.Unsettled)
		}
		if a == nil || a.AskedAt.IsZero() {
			b.logf("acceptance: load: task %s: dropped a claim left in flight", id)
			delete(asks, id)
			continue
		}
		b.replaced.Saving(id, a.AskedAt, a.AcceptedAt, a.Answer)
	}
	b.asks, b.outside, b.loaded = asks, outside, true
	b.host.WaitsChanged() // work counted before the book was read held nothing for a briefing
	return true
}

// lock takes the book and reads it if nothing did; false: it could not be read. The caller unlocks either way.
func (b *Book) lock(ctx context.Context) bool {
	b.mu.Lock()
	return b.load(ctx)
}

// save writes the book as it is.
func (b *Book) save(ctx context.Context) error { return b.write(ctx, "", false, false) }

// saveOrLog is save for a change that holds in memory although it could not be written.
func (b *Book) saveOrLog(ctx context.Context) {
	if err := b.save(ctx); err != nil {
		b.logf("acceptance: save: %v", err)
	}
}

// write saves the asks and outside decisions in one write, with outside decision id's action when it has one: create
// and undo say that the decision is new, or that its answer is taken back.
func (b *Book) write(ctx context.Context, id string, create, undo bool) error {
	defer b.host.WaitsChanged()
	return b.gate.Write(ctx, func(ctx context.Context) error { return b.put(ctx, id, create, undo) })
}

func (b *Book) put(ctx context.Context, id string, create, undo bool) error {
	asks := make(map[string]*Ask, len(b.asks))
	for id, a := range b.asks {
		cp := *a
		if a.prepared != nil {
			cp = *a.prepared
			cp.Earlier = a.Earlier // an earlier round's in-flight retry may have added its card meanwhile
		}
		cp.Unsettled = b.replaced.Saving(id, cp.AskedAt, cp.AcceptedAt, cp.Answer)
		asks[id] = &cp
	}
	for id, left := range b.replaced.Dropped(func(id string) bool { return asks[id] != nil }) {
		asks[id] = &Ask{Unsettled: left, AcceptedAt: left[0].DecisionAskedAt} // no round, and nothing to accept: only the answers are read back
	}
	var outside map[string]*OutsideDecision
	if len(b.outside) > 0 {
		outside = make(map[string]*OutsideDecision, len(b.outside))
		for id, rec := range b.outside {
			cp := rec.clone()
			if a := asks[rec.AskTodoID]; a != nil && a.OutsideID == id && a.AskedAt.Equal(rec.Ask.AskedAt) {
				cp.Ask = a.clone()
			}
			outside[id] = &cp
		}
	}
	if err := b.store(ctx, asks, outside, id, create, undo); err != nil {
		return err
	}
	if outside != nil {
		b.outside = outside
	}
	return nil
}

func (b *Book) store(ctx context.Context, asks map[string]*Ask, outside map[string]*OutsideDecision, id string, create, undo bool) error {
	st := b.host.Settings()
	if rec := outside[id]; rec != nil && rec.Action != nil {
		return b.storeAction(ctx, st, rec, create, undo, asks, outside)
	}
	if st == nil {
		return nil
	}
	if fenced, ok := st.(interface {
		PutAcceptanceSettings(context.Context, any, any) error
	}); ok {
		if outside == nil {
			return fenced.PutAcceptanceSettings(ctx, asks, nil)
		}
		return fenced.PutAcceptanceSettings(ctx, asks, outside)
	}
	if outside == nil {
		return st.PutSetting(ctx, acceptanceKey, asks)
	}
	batch, ok := st.(interface {
		PutSettings(context.Context, map[string]any) error
	})
	if !ok {
		return errors.New("outside decisions need atomic settings storage")
	}
	return batch.PutSettings(ctx, map[string]any{acceptanceKey: asks, outsideDecisionsKey: outside})
}

// storeAction saves the book with an outside action: the to-do change the owner approved is made in the same transaction.
func (b *Book) storeAction(ctx context.Context, st roundbind.RoundStore, rec *OutsideDecision, create, undo bool, asks map[string]*Ask, outside map[string]*OutsideDecision) error {
	write := db.OutsideActionWrite{ID: rec.ID, Caller: rec.Caller, Key: rec.Ref}
	if undo {
		store, ok := st.(interface {
			RestoreOutsideAction(context.Context, db.OutsideActionWrite, any, any) error
		})
		if !ok {
			return ErrOutsideStore
		}
		return store.RestoreOutsideAction(ctx, write, asks, outside)
	}
	store, ok := st.(outsideActionStore)
	if !ok {
		return ErrOutsideStore
	}
	action := rec.Action
	receipt := &action.Receipt
	if !rec.Ask.AcceptedAt.IsZero() {
		receipt.FinishedAt = rec.Ask.AcceptedAt
		answer := rec.Ask.OutsideAnswer
		switch {
		case !rec.Ask.WithdrawnAt.IsZero():
			receipt.Status = "revoked"
		case answer != nil && answer.AnsweredBy == assistantwire.OutsideAnswerOwner && answer.OptionID == "approve" && answer.Response == "" && answer.Text == "":
			write.Target = action.Target
		default:
			receipt.Status = "declined"
		}
	}
	write.Create, write.Priority, write.Receipt = create, action.Priority, receipt
	row, err := store.SaveOutsideAction(ctx, write, asks, outside)
	if err == nil && row != nil {
		b.host.TaskSaved(*row)
	}
	return err
}
