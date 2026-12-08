package codexq

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

var (
	ErrUnavailable    = i18n.Err("assistant-codex_delivery.unavailable_source")
	ErrTerminalReview = i18n.Err("assistant-codex_delivery.terminal_review")
	ErrTerminalOnly   = i18n.Err("assistant-codex_delivery.terminal_only")
	ErrQueued         = errors.New("the answer is queued")
	ErrUnconfirmed    = i18n.Err("assistant-codex_delivery.unconfirmed")
	ErrInvalidAnswer  = i18n.Err("assistant-codex_delivery.invalid_answer")
)

// SyncPayload is the parsed body of a node codex.interactions notification.
type SyncPayload struct {
	Interactions   []proto.Interaction       `json:"interactions"`
	NativeEvidence bool                      `json:"native_evidence"`
	Facts          []proto.CodexQuestionFact `json:"question_facts"`
}

// ParseSyncPayload decodes a codex.interactions payload, rejecting native-evidence frames with nil interactions.
func ParseSyncPayload(params json.RawMessage) (SyncPayload, bool) {
	var p SyncPayload
	if json.Unmarshal(params, &p) != nil || p.NativeEvidence && p.Interactions == nil {
		return SyncPayload{}, false
	}
	return p, true
}

// StripNodeOwnedFields clears manager-owned display/policy fields on a node-reported Codex card.
func StripNodeOwnedFields(ix proto.Interaction) proto.Interaction {
	ix.MirrorOf, ix.MirrorMain = "", false
	ix.TodoID = ""
	ix.AnswerState = proto.AnswerDelivery{}
	ix.Delegating, ix.Delegate, ix.PushLevel = false, nil, ""
	ix.ApprovalBatchID, ix.ApprovalItemID = "", ""
	ix.OwnerProposal, ix.NoExpiry = false, false
	ix.OwnerApprovalPhrases = nil
	ix.NoHandBack = false
	ix.OutwardWrite = ix.OutwardWrite && ix.Kind == proto.IxPermission
	if ix.Kind != proto.IxPermission {
		ix.GatedCommand = nil
	}
	ix.DecisionClass, ix.ContextView = "", nil
	ix = ix.WithoutQuestionBodies()
	ix.SenderOptions, ix.DefaultSender = nil, ""
	return ix
}

// SameNativeCall reports whether two interactions denote the same native Codex question call occurrence.
func SameNativeCall(a, b proto.Interaction) bool {
	return a.MachineID == b.MachineID && a.SessionID == b.SessionID && a.ToolUseID == b.ToolUseID && a.CreatedAt.Equal(b.CreatedAt)
}

// MachineScopedID derives a deterministic per-machine ID when two machines clone the same Codex profile.
func MachineScopedID(raw, machine string) string {
	sum := sha256.Sum256([]byte(machine))
	return raw + "_m" + hex.EncodeToString(sum[:8])
}

// ResolveCollisions re-keys native Codex question IDs that collide with another machine's live or durable record,
// dropping entries whose durable lookup fails so partial storage errors do not hijack another machine's card.
func ResolveCollisions(
	machine string,
	listed map[string]proto.Interaction,
	liveMachine func(id string) (string, bool),
	loadRecord func(id string) (*db.InteractionRecord, error),
) map[string]*db.InteractionRecord {
	recs := make(map[string]*db.InteractionRecord)
	for raw, ix := range maps.Clone(listed) {
		if !ix.IsNativeCodexQuestion() {
			continue
		}
		existMachine, hasLive := liveMachine(raw)
		if hasLive && existMachine == machine {
			continue
		}
		var rec *db.InteractionRecord
		if loadRecord != nil && !hasLive {
			var err error
			rec, err = loadRecord(raw)
			if err != nil {
				delete(listed, raw)
				continue
			}
		}
		if hasLive && existMachine != machine || rec != nil && rec.Interaction.MachineID != machine {
			delete(listed, raw)
			ix.ID, ix.NodeQuestionID = MachineScopedID(raw, machine), proto.CodexQuestionID(raw)
			listed[ix.ID] = ix
			if _, scopedLive := liveMachine(ix.ID); loadRecord != nil && !scopedLive {
				var err error
				rec, err = loadRecord(ix.ID)
				if err != nil {
					delete(listed, ix.ID)
					continue
				}
			}
		}
		recs[ix.ID] = rec
	}
	return recs
}

// Outcome is the resolved terminal state of a native Codex question derived from node rollout facts.
type Outcome struct {
	Status      string
	By          string
	Res         *proto.Resolution
	TurnAborted bool
}

// EvaluateResult reconciles a pending native Codex question against reported rollout facts.
func EvaluateResult(ix proto.Interaction, intent *db.CodexQuestionIntent, facts []proto.CodexQuestionFact) (Outcome, bool) {
	answers := map[string]string{}
	var withdrawn, turnAborted bool
	for i, index := range ix.NativeQuestionIndices {
		var answered, closed, definitelyClosed bool
		for _, f := range facts {
			if string(f.SessionID) != ix.SessionID || string(f.CallID) != ix.ToolUseID || f.Index != index || !f.CreatedAt.Equal(ix.CreatedAt) {
				continue
			}
			if f.Answer != nil && !f.Withdrawn {
				answers[ix.Questions[i].Question] = *f.Answer
				answered = true
				break
			}
			if f.Withdrawn && f.Answer == nil {
				closed = true
				// Older nodes only say withdrawn. An authorized interrupt can
				// produce that observation before the actual answer is recorded.
				if f.WithdrawalReason == proto.CodexQuestionSuperseded || f.WithdrawalReason == proto.CodexQuestionRejected {
					definitelyClosed = true
				}
			}
		}
		if answered {
			continue
		}
		if !closed {
			return Outcome{}, false
		}
		withdrawn = true
		turnAborted = turnAborted || !definitelyClosed
	}
	if turnAborted && intent != nil && intent.InterruptAuthorized {
		return Outcome{}, false
	}
	if withdrawn {
		out := Outcome{Status: "cancelled", By: db.EndedByWithdrawn, TurnAborted: turnAborted}
		if len(answers) > 0 {
			out.Res = &proto.Resolution{Answers: answers}
		}
		return out, true
	}
	if intent != nil && maps.Equal(answers, intent.Resolution.Answers) {
		r := intent.Resolution
		return Outcome{Status: "resolved", By: intent.By, Res: &r}, true
	}
	return Outcome{Status: "resolved", By: db.EndedByTerminal, Res: &proto.Resolution{Answers: answers}}, true
}

// DisplayInteraction overlays manager-owned delivery/source status onto a pending interaction copy.
func DisplayInteraction(ix proto.Interaction, delivery proto.AnswerDelivery, terminalOnly, sourceUnknown bool, waitReason string, interruptRequested bool) proto.Interaction {
	ix.AnswerState = delivery
	ix.TerminalOnly = ix.TerminalOnly || terminalOnly
	ix.QuestionSourceUnavailable = sourceUnknown || ix.QuestionSourceUnavailable
	ix.AnswerWaitReason = waitReason
	ix.CanInterruptAnswer = ix.CanInterruptAnswer && delivery.IsQueued() && !interruptRequested
	return ix
}

// ValidateAnswer ensures every question in ix carries a non-blank answer in r.
func ValidateAnswer(ix proto.Interaction, r proto.Resolution) error {
	if len(ix.Questions) == 0 || len(r.Answers) != len(ix.Questions) {
		return ErrInvalidAnswer
	}
	for _, q := range ix.Questions {
		if strings.TrimSpace(r.Answers[q.Question]) == "" {
			return ErrInvalidAnswer
		}
	}
	return nil
}

// DeliveryParams constructs the node codex.answer RPC payload for a queued question answer.
func DeliveryParams(ix proto.Interaction, r proto.Resolution) map[string]any {
	params := map[string]any{
		"session_id": ix.SessionID, "id": cmp.Or(string(ix.NodeQuestionID), ix.ID), "created_at": ix.CreatedAt,
		"resolution": r, "wait_until_idle": true,
	}
	if ix.CanAnswerWorking || ix.CanInterruptAnswer {
		params["allow_native_question"] = true
	}
	return params
}

// WaitReason extracts the structured waiting reason from a CodexAnswerBusy RPC error.
func WaitReason(ix proto.Interaction, re *rpc.Error) string {
	reason := "busy"
	if !ix.CanAnswerWorking {
		reason = "older_peer"
	}
	if re != nil {
		var detail struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal(re.Data, &detail)
		if detail.Reason != "" {
			reason = detail.Reason
		}
	}
	return reason
}

// PruneHistory removes announced/ended/answered Codex card markers older than ttl.
func PruneHistory(now time.Time, ttl time.Duration, announced, ended, answered map[string]time.Time) {
	for id, at := range announced {
		if now.Sub(at) > ttl {
			delete(announced, id)
		}
	}
	for id, at := range ended {
		if now.Sub(at) > ttl {
			delete(ended, id)
			delete(answered, id)
		}
	}
}

// DeliveryHooks abstracts Service interactions needed by the queued answer retry loop.
type DeliveryHooks struct {
	IsCurrent   func() bool
	Show        func()
	CallNode    func(ctx context.Context, params map[string]any) error
	SetWait     func(reason string) bool
	LogWait     func(reason string)
	MarkGone    func()
	MarkFailure func(ctx context.Context, code string)
	Finish      func(r proto.Resolution, by, failure string)
}

// Deliver owns one occurrence's answer delivery loop until confirmed, gone, or unconfirmed.
func Deliver(ctx context.Context, ix proto.Interaction, r proto.Resolution, by string, retry, timeout time.Duration, interruptCh <-chan struct{}, h DeliveryHooks) {
	ctx, cancel := context.WithDeadline(ctx, ix.ExpiresAt)
	defer cancel()
	h.Show()
	params := DeliveryParams(ix, r)
	for {
		if !h.IsCurrent() {
			return
		}
		if ctx.Err() != nil {
			h.Finish(r, by, proto.CodexAnswerGone)
			return
		}
		attempt, stop := context.WithTimeout(ctx, timeout)
		err := h.CallNode(attempt, params)
		stop()
		if err == nil {
			h.Finish(r, by, "")
			return
		}
		var re *rpc.Error
		code := proto.AnswerUnconfirmed
		if errors.As(err, &re) {
			code = re.Code
		}
		switch code {
		case proto.CodexAnswerBusy:
			reason := WaitReason(ix, re)
			if h.SetWait(reason) {
				h.LogWait(reason)
				h.Show()
			}
			timer := time.NewTimer(retry)
			select {
			case <-ctx.Done():
				timer.Stop()
			case <-timer.C:
			case <-interruptCh:
				timer.Stop()
				r.Action = "interrupt_and_deliver"
				params["resolution"] = r
				h.Show()
			}
		case proto.CodexAnswerGone, screen.PromptChanged:
			if ix.IsNativeCodexQuestion() {
				h.MarkGone()
				h.Show()
				return
			}
			h.Finish(r, by, code)
			return
		default:
			if code != screen.InputDraft && code != screen.DialogOpen {
				code = proto.AnswerUnconfirmed
			}
			h.MarkFailure(ctx, code)
			h.Show()
			return
		}
	}
}

// LocalHooks abstracts Service callbacks for one direct (non-queued) Codex card answer.
type LocalHooks struct {
	OnDismiss func(ctx context.Context)
	CallNode  func(ctx context.Context, params map[string]any) error
	MarkEnded func(ended time.Time)
	Reopen    func()
}

// AnswerLocal executes a direct node codex.answer RPC for a Codex TUI card.
func AnswerLocal(answerCtx context.Context, ix proto.Interaction, r proto.Resolution, timeout, askedAgain time.Duration, h LocalHooks) error {
	if r.Dismiss {
		h.OnDismiss(answerCtx)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(answerCtx), timeout)
	defer cancel()
	err := h.CallNode(ctx, map[string]any{"session_id": ix.SessionID, "id": cmp.Or(string(ix.NodeQuestionID), ix.ID), "created_at": ix.CreatedAt, "resolution": r})
	var re *rpc.Error
	changed := errors.As(err, &re) && (re.Code == screen.PromptChanged || re.Code == "command_input_gone")
	if (err == nil || changed) && !r.Dismiss {
		ended := time.Now()
		if err == nil && ix.Kind == proto.IxPermission {
			ended = ended.Add(-askedAgain)
		}
		h.MarkEnded(ended)
	}
	if err != nil && !r.Dismiss && !changed {
		h.Reopen()
	}
	return err
}
