package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

var (
	errNativeQuestionUnavailable  = codexq.ErrUnavailable
	errCodexTerminalReview        = codexq.ErrTerminalReview
	errCodexTerminalOnly          = codexq.ErrTerminalOnly
	errCodexAnswerQueued          = codexq.ErrQueued
	errCodexAnswerUnconfirmed     = codexq.ErrUnconfirmed
	errInvalidCodexQuestionAnswer = codexq.ErrInvalidAnswer
)

const codexAnswerRetry = time.Second

func (s *Service) persistNativeIntent(ctx context.Context, ix proto.Interaction, intent *db.CodexQuestionIntent) error {
	st, ok := s.store().(codexq.IntentStore)
	if !ok {
		return errNoTable
	}
	return codexq.PersistIntent(ctx, historyTimeout, st, ix, intent)
}

func sameNativeCall(a, b proto.Interaction) bool { return codexq.SameNativeCall(a, b) }

type nativeQuestionOutcome struct {
	p *pending
	codexq.Outcome
}

func (p *pending) interruptAuthorized() bool {
	return p.answerIntent != nil && p.answerIntent.InterruptAuthorized
}

func (p *pending) displayInteraction() proto.Interaction {
	return codexq.DisplayInteraction(p.ix, p.answerDelivery, p.nativeTerminalOnly, p.nativeSourceUnknown, p.answerWaitReason, p.answerInterruptRequested)
}

func validateCodexQuestionAnswer(ix proto.Interaction, r proto.Resolution) error {
	return codexq.ValidateAnswer(ix, r)
}

func (s *Service) deliverCodexAnswer(ctx context.Context, p *pending, r proto.Resolution, by string) {
	ix := p.ix
	codexq.Deliver(ctx, ix, r, by, codexAnswerRetry, codexAnswerTimeout, p.answerInterrupt, codexq.DeliveryHooks{
		IsCurrent: func() bool {
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			return s.fleet.interactions[ix.ID] == p
		},
		Show: func() { s.showCodexAnswer(p) },
		CallNode: func(c context.Context, params map[string]any) error {
			return s.nodeCall(c, ix.MachineID, "codex.answer", params, nil)
		},
		SetWait: func(reason string) bool {
			s.fleet.mu.Lock()
			defer s.fleet.mu.Unlock()
			changed := p.answerWaitReason != reason
			p.answerWaitReason = reason
			return changed
		},
		LogWait: func(reason string) {
			s.logf("Codex answer waiting session=%s card=%s reason=%s", ix.SessionID, ix.ID, reason)
		},
		MarkGone: func() {
			s.fleet.mu.Lock()
			if s.fleet.interactions[ix.ID] == p {
				p.answerDelivery = p.answerDelivery.AfterAttempt(proto.AnswerUnconfirmed)
			}
			s.fleet.mu.Unlock()
		},
		MarkFailure: func(c context.Context, code string) {
			s.fleet.mu.Lock()
			if s.fleet.interactions[ix.ID] == p {
				if p.answerIntent != nil && (code == screen.InputDraft || code == screen.DialogOpen) {
					if err := s.persistNativeIntent(c, ix, nil); err == nil {
						p.answerIntent = nil
					} else {
						code = proto.AnswerUnconfirmed
					}
				}
				p.answerDelivery = p.answerDelivery.AfterAttempt(code)
			}
			s.fleet.mu.Unlock()
		},
		Finish: func(res proto.Resolution, who, failure string) { s.finishCodexAnswer(p, res, who, failure) },
	})
}

func (s *Service) showCodexAnswer(p *pending) {
	s.fleet.mu.Lock()
	ix := p.displayInteraction()
	current := s.fleet.interactions[ix.ID] == p
	s.fleet.mu.Unlock()
	if current {
		s.show(ix)
	}
}

func (s *Service) recordCodexEndLocked(ix proto.Interaction, at time.Time) {
	s.fleet.codexAnswered, s.fleet.codexEnded = codexq.RecordMapEnd(s.fleet.codexAnswered, s.fleet.codexEnded, ix, at)
}

func (s *Service) finishCodexAnswer(p *pending, r proto.Resolution, by, failure string) {
	ix := p.ix
	if ix.IsNativeCodexQuestion() && failure == "" {
		told := redacted(ix, r)
		s.settleNativeQuestion(nativeQuestionOutcome{p: p, Outcome: codexq.Outcome{Status: endStatus(r), By: by, Res: &told}})
		return
	}
	s.fleet.mu.Lock()
	if s.fleet.interactions[ix.ID] != p {
		s.fleet.mu.Unlock()
		return
	}
	delete(s.fleet.interactions, ix.ID)
	p.answerDelivery = p.answerDelivery.AfterAttempt(failure)
	status, kept := codexq.FinishState(failure, func() string { return endStatus(r) }, func() proto.Resolution { return redacted(ix, r) })
	if kept != nil {
		s.recordCodexEndLocked(ix, time.Now())
		p.answeredBy, p.answeredReason, p.answeredWith = r.AnsweredBy, r.Reason, r.Answers
	}
	s.fleet.mu.Unlock()
	if err := s.recordEndOccurrenceStrictBy(ix, status, by, kept); err != nil {
		s.logf("record Codex answer delivery: %v", err)
	}
	s.notifyCodexSettled(p, ix, status, kept)
}

func (s *Service) settleNativeQuestion(out nativeQuestionOutcome) {
	p, ix := out.p, out.p.ix
	s.fleet.mu.Lock()
	if s.fleet.interactions[ix.ID] != p || out.TurnAborted && p.interruptAuthorized() {
		s.fleet.mu.Unlock()
		return
	}
	if err := s.recordEndOccurrenceStrictBy(ix, out.Status, out.By, out.Res); err != nil {
		s.fleet.mu.Unlock()
		s.logf("persist native question receipt: %v", err)
		return
	}
	delete(s.fleet.interactions, ix.ID)
	s.recordCodexEndLocked(ix, time.Now())
	p.answerDelivery = p.answerDelivery.AfterAttempt("")
	if out.Res != nil {
		p.answeredBy, p.answeredReason, p.answeredWith = out.Res.AnsweredBy, out.Res.Reason, out.Res.Answers
	}
	s.fleet.mu.Unlock()
	if out.Status == "resolved" {
		s.notifyCodexSettled(p, ix, out.Status, out.Res)
		return
	}
	s.finished(p)
}

func (s *Service) notifyCodexSettled(p *pending, ix proto.Interaction, status string, res *proto.Resolution) {
	if res != nil {
		s.channelsEnded(ix, res)
	}
	s.finished(p)
	if res != nil {
		s.interactionResolvedSoon(context.Background(), InteractionResolved{Interaction: ix, Resolution: *res, Status: status})
	}
}
