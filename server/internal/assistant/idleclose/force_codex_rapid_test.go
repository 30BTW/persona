package idleclose

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

func nativeCodexQuestion(id, machine, session string) proto.Interaction {
	return proto.Interaction{
		ID:                    id,
		MachineID:             machine,
		SessionID:             session,
		Kind:                  proto.IxQuestion,
		Agent:                 "codex",
		ToolName:              "request_user_input_async",
		ToolUseID:             "call_1",
		NativeQuestionIndices: []int{0},
		Questions:             []proto.Question{{Question: "Proceed?"}},
		CreatedAt:             time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC),
		ExpiresAt:             time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC),
	}
}

func TestForceCancellableCodexQuestionBoundaries(t *testing.T) {
	base := nativeCodexQuestion("cxq_deadlock", "m1", "s1")
	now := time.Date(2026, 12, 30, 8, 5, 0, 0, time.UTC)

	allowCases := map[string]func(*proto.Interaction){
		"skippable native":   func(ix *proto.Interaction) { ix.CanCancel = true },
		"source unavailable": func(ix *proto.Interaction) { ix.QuestionSourceUnavailable = true },
		"failed input_draft": func(ix *proto.Interaction) { ix.AnswerState = proto.QueueAnswer(now).AfterAttempt(screen.InputDraft) },
		"failed dialog_open": func(ix *proto.Interaction) { ix.AnswerState = proto.QueueAnswer(now).AfterAttempt(screen.DialogOpen) },
		"unconfirmed": func(ix *proto.Interaction) {
			ix.AnswerState = proto.QueueAnswer(now).AfterAttempt(proto.AnswerUnconfirmed)
		},
		"codex_answer_gone": func(ix *proto.Interaction) {
			ix.AnswerState = proto.QueueAnswer(now).AfterAttempt(proto.CodexAnswerGone)
		},
		"queued waiting draft": func(ix *proto.Interaction) { ix.AnswerState = proto.QueueAnswer(now); ix.AnswerWaitReason = "draft" },
		"queued native_unavailable": func(ix *proto.Interaction) {
			ix.AnswerState = proto.QueueAnswer(now)
			ix.AnswerWaitReason = "native_unavailable"
		},
		"queued transcript_unavail": func(ix *proto.Interaction) {
			ix.AnswerState = proto.QueueAnswer(now)
			ix.AnswerWaitReason = "transcript_unavailable"
		},
		"machine-scoped cxq id": func(ix *proto.Interaction) { ix.ID = "cxq_deadlock_m0123456789abcdef"; ix.CanCancel = true },
	}
	for name, mut := range allowCases {
		t.Run("allow/"+name, func(t *testing.T) {
			ix := base
			mut(&ix)
			if !ForceCancellableCodexQuestion(ix) {
				t.Fatalf("ForceCancellableCodexQuestion(%s) = false, want true", name)
			}
		})
	}

	refuseCases := map[string]func(*proto.Interaction){
		"open non-skippable":      func(*proto.Interaction) {},
		"terminal only":           func(ix *proto.Interaction) { ix.CanCancel = true; ix.TerminalOnly = true },
		"ordinary question":       func(ix *proto.Interaction) { ix.Agent = "claude"; ix.ToolName = "AskUserQuestion"; ix.CanCancel = true },
		"sync request_user_input": func(ix *proto.Interaction) { ix.ToolName = "request_user_input"; ix.CanCancel = true },
		"non-cxq id":              func(ix *proto.Interaction) { ix.ID = "waiting-question"; ix.CanCancel = true },
		"queued waiting busy":     func(ix *proto.Interaction) { ix.AnswerState = proto.QueueAnswer(now); ix.AnswerWaitReason = "busy" },
		"queued checking":         func(ix *proto.Interaction) { ix.AnswerState = proto.QueueAnswer(now); ix.AnswerWaitReason = "checking" },
		"permission kind":         func(ix *proto.Interaction) { ix.Kind = proto.IxPermission; ix.CanCancel = true },
	}
	for name, mut := range refuseCases {
		t.Run("refuse/"+name, func(t *testing.T) {
			ix := base
			mut(&ix)
			if ForceCancellableCodexQuestion(ix) {
				t.Fatalf("ForceCancellableCodexQuestion(%s) = true, want false", name)
			}
		})
	}
}

func TestEvaluateForceArchivePrecheckDeadlockAndGuards(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 5, 0, 0, time.UTC)
	cxq := nativeCodexQuestion("cxq_old", "mac", "s1")
	cxq.CanCancel = true
	cxq.AnswerState = proto.QueueAnswer(now).AfterAttempt(screen.InputDraft)

	// Resting Codex (StatusIdle / StatusDone) with draft-blocked cxq_ card passes precheck.
	for _, status := range []string{proto.StatusIdle, proto.StatusDone, proto.StatusBlocked} {
		row := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: status, State: proto.StateNeedsYou, PendingInteractions: 1}
		raw := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: status}
		ids, key := EvaluateForceArchivePrecheck(row, raw, true, "s1", []proto.Interaction{cxq})
		if key != "" || !slices.Equal(ids, []string{"cxq_old"}) {
			t.Fatalf("status=%s: got (%v, %q), want ([cxq_old], \"\")", status, ids, key)
		}
	}

	// Ordinary question mixed with cxq_ card MUST still fail closed with force_question on a blocked row.
	ordinary := proto.Interaction{ID: "waiting-question", MachineID: "mac", SessionID: "s1", Kind: proto.IxQuestion}
	blockedCodex := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusBlocked, State: proto.StateNeedsYou, PendingInteractions: 2}
	rawBlocked := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusBlocked}
	if ids, key := EvaluateForceArchivePrecheck(blockedCodex, rawBlocked, true, "s1", []proto.Interaction{cxq, ordinary}); key != "force_question" || len(ids) != 0 {
		t.Fatalf("mixed ordinary question: got (%v, %q), want (nil, force_question)", ids, key)
	}

	// Working raw Codex snapshot refuses even when decorated row is idle/blocked with cxq_.
	idleRow := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusIdle, State: proto.StateNeedsYou, PendingInteractions: 1}
	workingRaw := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusWorking}
	if ids, key := EvaluateForceArchivePrecheck(idleRow, workingRaw, true, "s1", []proto.Interaction{cxq}); key != "running" || len(ids) != 0 {
		t.Fatalf("working raw: got (%v, %q), want (nil, running)", ids, key)
	}

	// Idle Codex with NO pending cxq_ card stays refused with force_not_blocked.
	plainIdle := proto.Session{MachineID: "mac", SessionID: "s1", Agent: "codex", Status: proto.StatusIdle, State: proto.StateIdle}
	if ids, key := EvaluateForceArchivePrecheck(plainIdle, plainIdle, true, "s1", nil); key != "force_not_blocked" || len(ids) != 0 {
		t.Fatalf("plain idle: got (%v, %q), want (nil, force_not_blocked)", ids, key)
	}
}

func TestCancelCapturedConfirmationsUsesSafeCancelOrDismissForCodexQ(t *testing.T) {
	now := time.Date(2026, 12, 30, 8, 5, 0, 0, time.UTC)
	skippable := nativeCodexQuestion("cxq_skip", "mac", "s1")
	skippable.CanCancel = true
	unskippable := nativeCodexQuestion("cxq_draft", "mac", "s1")
	unskippable.AnswerState = proto.QueueAnswer(now).AfterAttempt(screen.InputDraft)
	otherSession := nativeCodexQuestion("cxq_other", "mac", "s2")
	otherSession.CanCancel = true
	late := nativeCodexQuestion("cxq_late", "mac", "s1")
	late.CanCancel = true
	perm := proto.Interaction{ID: "ix_perm", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission}
	plan := proto.Interaction{ID: "ix_plan", MachineID: "mac", SessionID: "s1", Kind: proto.IxPlan}

	got := map[string]proto.Resolution{}
	CancelCapturedConfirmations(
		[]proto.Interaction{skippable, unskippable, otherSession, late, perm, plan},
		"mac", "s1",
		[]string{"cxq_skip", "cxq_draft", "ix_perm", "ix_plan"},
		func(id string, r proto.Resolution) error {
			got[id] = r
			return nil
		},
		func(id string, err error) { t.Errorf("unexpected err for %s: %v", id, err) },
	)
	if len(got) != 4 {
		t.Fatalf("resolved %d cards (%+v), want 4", len(got), got)
	}
	if !got["cxq_skip"].Cancel || got["cxq_skip"].Dismiss {
		t.Fatalf("skippable cxq_ resolution = %+v, want Cancel=true", got["cxq_skip"])
	}
	if !got["cxq_draft"].Dismiss || got["cxq_draft"].Cancel {
		t.Fatalf("unskippable cxq_ resolution = %+v, want Dismiss=true", got["cxq_draft"])
	}
	if got["ix_perm"].Allow == nil || *got["ix_perm"].Allow {
		t.Fatalf("permission resolution = %+v, want Allow=false", got["ix_perm"])
	}
	if got["ix_plan"].Approve == nil || *got["ix_plan"].Approve {
		t.Fatalf("plan resolution = %+v, want Approve=false", got["ix_plan"])
	}
	if _, touched := got["cxq_other"]; touched {
		t.Fatal("other session card was resolved")
	}
	if _, touched := got["cxq_late"]; touched {
		t.Fatal("uncaptured late card was resolved")
	}
}

func drawRapidInteraction(rt *rapid.T, label string) proto.Interaction {
	kind := rapid.SampledFrom([]string{
		proto.IxPermission, proto.IxPlan, proto.IxScreen, proto.IxQuestion, proto.IxElicitation,
	}).Draw(rt, label+"_kind")
	machine := rapid.SampledFrom([]string{"mac", "other-mac"}).Draw(rt, label+"_machine")
	session := rapid.SampledFrom([]string{"s1", "s2"}).Draw(rt, label+"_session")
	id := rapid.SampledFrom([]string{"cxq_1", "cxq_2_m0123456789abcdef", "ix_1", "waiting-question", ""}).Draw(rt, label+"_id")
	agent := rapid.SampledFrom([]string{"codex", "claude", ""}).Draw(rt, label+"_agent")
	tool := rapid.SampledFrom([]string{"request_user_input_async", "request_user_input", "AskUserQuestion", "Bash"}).Draw(rt, label+"_tool")
	canCancel := rapid.Bool().Draw(rt, label+"_canCancel")
	terminalOnly := rapid.Bool().Draw(rt, label+"_terminalOnly")
	sourceUnavail := rapid.Bool().Draw(rt, label+"_sourceUnavail")
	deliveryCode := rapid.SampledFrom([]string{
		"", proto.AnswerQueued, screen.InputDraft, screen.DialogOpen, proto.AnswerUnconfirmed, proto.CodexAnswerGone,
	}).Draw(rt, label+"_delivery")
	waitReason := rapid.SampledFrom([]string{
		"", "draft", "native_unavailable", "transcript_unavailable", "busy", "checking",
	}).Draw(rt, label+"_waitReason")
	hasNativeIdx := rapid.Bool().Draw(rt, label+"_hasNativeIdx")

	now := time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)
	ix := proto.Interaction{
		ID:                        id,
		MachineID:                 machine,
		SessionID:                 session,
		Kind:                      kind,
		Agent:                     agent,
		ToolName:                  tool,
		ToolUseID:                 "call_1",
		CanCancel:                 canCancel,
		TerminalOnly:              terminalOnly,
		QuestionSourceUnavailable: sourceUnavail,
		AnswerWaitReason:          waitReason,
		Questions:                 []proto.Question{{Question: "Q?"}},
		CreatedAt:                 now,
		ExpiresAt:                 now.Add(time.Hour),
	}
	if hasNativeIdx {
		ix.NativeQuestionIndices = []int{0}
	}
	if deliveryCode == proto.AnswerQueued {
		ix.AnswerState = proto.QueueAnswer(now)
	} else if deliveryCode != "" {
		ix.AnswerState = proto.QueueAnswer(now).AfterAttempt(deliveryCode)
	}
	return ix
}

func TestForceArchiveGateInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		agent := rapid.SampledFrom([]string{"codex", "claude", "agy"}).Draw(rt, "agent")
		rowStatus := rapid.SampledFrom([]string{
			proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusWorking, proto.StatusOffline, proto.StatusUnknown,
		}).Draw(rt, "rowStatus")
		rawStatus := rapid.SampledFrom([]string{
			proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusWorking, proto.StatusOffline, proto.StatusUnknown,
		}).Draw(rt, "rawStatus")
		rowState := rapid.SampledFrom([]string{
			proto.StateNeedsYou, proto.StateIdle, proto.StateWorking, proto.StateUnread,
		}).Draw(rt, "rowState")
		listed := rapid.Bool().Draw(rt, "listed")
		assistant := rapid.Bool().Draw(rt, "assistant")
		starting := rapid.Bool().Draw(rt, "starting")
		bgWorking := rapid.Bool().Draw(rt, "bgWorking")
		hasLoop := rapid.Bool().Draw(rt, "hasLoop")
		hasQueued := rapid.Bool().Draw(rt, "hasQueued")
		hasPorts := rapid.Bool().Draw(rt, "hasPorts")
		rawWorking := rapid.Bool().Draw(rt, "rawWorking")

		nCards := rapid.IntRange(0, 4).Draw(rt, "nCards")
		pending := make([]proto.Interaction, nCards)
		for i := range nCards {
			pending[i] = drawRapidInteraction(rt, "card")
		}

		row := proto.Session{
			MachineID:         "mac",
			SessionID:         "s1",
			Agent:             agent,
			Assistant:         assistant,
			Status:            rowStatus,
			State:             rowState,
			Starting:          starting,
			BackgroundWorking: bgWorking,
		}
		if hasLoop {
			row.Loop = &proto.LoopInfo{}
		}
		if hasQueued {
			row.Queued = []string{"next"}
		}
		if hasPorts {
			row.Ports = []proto.Port{{Port: 5173}}
		}
		raw := proto.Session{
			MachineID: "mac",
			SessionID: "s1",
			Agent:     agent,
			Assistant: assistant,
			Status:    rawStatus,
		}
		if rawWorking {
			raw.Status = proto.StatusWorking
		}

		ixIDs, refusalKey := EvaluateForceArchivePrecheck(row, raw, listed, "s1", pending)

		// Invariant 1: Never allow when assistant, unlisted, working, starting, background, loop, queued, or ports.
		unsafeRow := assistant || !listed || rowStatus == proto.StatusWorking || rowStatus == proto.StatusOffline || rowStatus == proto.StatusUnknown ||
			rowState == proto.StateWorking || starting || bgWorking || hasLoop || hasQueued || hasPorts ||
			raw.Status == proto.StatusWorking || raw.Status == proto.StatusOffline || raw.Status == proto.StatusUnknown
		if unsafeRow && refusalKey == "" {
			rt.Fatalf("force-archive allowed unsafe session: row=%+v raw=%+v listed=%v pending=%+v", row, raw, listed, pending)
		}

		// Invariant 2: Any pending non-confirmation, non-ForceCancellableCodexQuestion card for (mac, s1) MUST refuse.
		hasTargetOrdinaryQuestion := false
		hasTargetCancellableCodexQ := false
		for _, ix := range pending {
			if ix.MachineID != "mac" || ix.SessionID != "s1" {
				continue
			}
			switch ix.Kind {
			case proto.IxPermission, proto.IxPlan, proto.IxScreen:
			case proto.IxQuestion:
				if ForceCancellableCodexQuestion(ix) {
					hasTargetCancellableCodexQ = true
				} else {
					hasTargetOrdinaryQuestion = true
				}
			default:
				hasTargetOrdinaryQuestion = true
			}
		}
		if hasTargetOrdinaryQuestion && refusalKey == "" {
			rt.Fatalf("force-archive allowed despite blocking ordinary question: pending=%+v", pending)
		}

		// Invariant 3: Non-blocked status (Idle/Done) is ONLY allowed for codex with a ForceCancellableCodexQuestion.
		if refusalKey == "" && (rowStatus != proto.StatusBlocked || raw.Status != proto.StatusBlocked) {
			if agent != "codex" || !hasTargetCancellableCodexQ {
				rt.Fatalf("non-blocked force-archive allowed without cancellable codex question: agent=%q row=%s raw=%s", agent, rowStatus, raw.Status)
			}
		}

		// Invariant 4: Every captured resolution MUST be strictly non-approving (never Allow=true, Approve=true, Always, Mode, Answers, Option, Keys).
		if refusalKey == "" {
			captured := CapturedIDSet(ixIDs)
			for _, ix := range pending {
				if ix.MachineID != "mac" || ix.SessionID != "s1" || !captured[ix.ID] {
					continue
				}
				r, ok := CancelResolutionFor(ix)
				if !ok {
					rt.Fatalf("captured interaction %+v has no CancelResolutionFor", ix)
				}
				if r.Allow != nil && *r.Allow || r.Approve != nil && *r.Approve || r.Always || r.Mode != "" ||
					len(r.Answers) > 0 || r.Option != "" || len(r.Keys) > 0 {
					rt.Fatalf("CancelResolutionFor(%+v) granted approval or input: %+v", ix, r)
				}
			}
		}
	})
}
