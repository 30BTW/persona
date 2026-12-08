package assistant

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	codexAnswerTimeout = time.Minute
	codexAskedAgain    = time.Minute
)

const codexAnnouncedFor = 24 * time.Hour

func (s *Service) syncCodexInteractions(machine string, params json.RawMessage) {
	p, ok := codexq.ParseSyncPayload(params)
	if !ok {
		return
	}
	lang := s.commandInputLang(p.Interactions)
	listed := codexq.BuildListed(machine, p.Interactions, reservedCard,
		func(ix proto.Interaction) { s.logf("[%s] codex card %s: %v", machine, ix.ID, errReservedCard) },
		func(ix proto.Interaction, input bool) proto.Interaction {
			ix = cleanTitle(ix)
			if input {
				ix = commandInputCard(lang, ix)
			}
			ix.DecisionClass = permissionDecisionClass(ix)
			ix.Private = ix.Private || s.justMeNow(ix.MachineID, ix.SessionID)
			ix = s.resolveInteractionSessionTitle(context.Background(), ix)
			if intent, at, found := s.recordedApprovalMirrorIntent(context.Background(), ix); found {
				ix.MirrorMain, ix.CreatedAt = intent, at
			} else if _, ok := s.mainApprovalMirror(context.Background(), ix); ok {
				ix.MirrorMain = true
			}
			return s.bindInteractionTodo(context.Background(), ix)
		})
	s.fleet.mu.Lock()
	m := s.ixMapLocked()
	loadRec := s.codexRecordLoader()
	recs := codexq.ResolveCollisions(machine, listed, func(id string) (string, bool) {
		if pd := m[id]; pd != nil {
			return pd.ix.MachineID, true
		}
		return "", false
	}, loadRec)
	existing := make([]codexq.ExistingCard, 0, len(m))
	for id, pd := range m {
		existing = append(existing, codexq.ExistingCard{ID: id, Ix: pd.ix, Codex: pd.codex, Intent: pd.answerIntent, Delivery: pd.answerDelivery, NativeSourceUnknown: pd.nativeSourceUnknown, NativeTerminalOnly: pd.nativeTerminalOnly})
	}
	diff := codexq.ReconcileExisting(machine, p.NativeEvidence, p.Facts, existing, listed, sameDurableApprovalOccurrence)
	var completed []nativeQuestionOutcome
	for _, c := range diff.Completed {
		completed = append(completed, nativeQuestionOutcome{p: m[c.ID], Outcome: c.Outcome})
	}
	var changed, gone, screens []*pending
	for _, ch := range diff.Changed {
		pd := m[ch.ID]
		if ch.SetTerminal {
			pd.nativeTerminalOnly = ch.TerminalOnly
		}
		pd.nativeSourceUnknown = ch.SourceUnknown
		changed = append(changed, pd)
	}
	for _, id := range diff.Gone {
		gone = append(gone, m[id])
		delete(m, id)
	}
	var added []proto.Interaction
	for _, ix := range listed {
		if codexq.ShouldSkipListed(ix, m[ix.ID] != nil, s.fleet.codexAnswered[ix.ID], func() bool { return hasOwnedNativeCall(m, ix) }) {
			continue
		}
		intent, skip := codexq.RestoreIntent(recs[ix.ID], ix, sameDurableApprovalOccurrence)
		if skip {
			continue
		}
		pd := s.newCodexPending(machine, ix, intent)
		for id, old := range m {
			if coversScreen(pd) && old.ix.Kind == proto.IxScreen && old.ix.MachineID == ix.MachineID && old.ix.SessionID == ix.SessionID {
				delete(m, id)
				screens = append(screens, old)
			}
		}
		m[ix.ID] = pd
		added = append(added, pd.displayInteraction())
	}
	if s.fleet.codexAnnounced == nil {
		s.fleet.codexAnnounced = map[string]time.Time{}
	}
	if s.fleet.codexEnded == nil {
		s.fleet.codexEnded = map[string]time.Time{}
	}
	quiet := codexq.TrackAnnounced(time.Now(), codexAnnouncedFor, codexAskedAgain, s.fleet.codexAnnounced, s.fleet.codexEnded, s.fleet.codexAnswered, diff.Gone, added, recs, diff.Replaced, sameDurableApprovalOccurrence)
	s.fleet.mu.Unlock()
	for _, out := range completed {
		s.settleNativeQuestion(out)
	}
	for _, pd := range changed {
		s.showCodexAnswer(pd)
	}
	for _, old := range screens {
		s.recordEndBy(old.ix.ID, "cancelled", db.EndedByCleared, nil)
		s.finished(old)
	}
	for _, old := range gone {
		if err := s.recordEndOccurrenceStrictBy(old.ix, "cancelled", codexq.GoneReason(diff.Replaced[old.ix.ID]), nil); err != nil {
			s.logf("record Codex occurrence outcome: %v", err)
		}
		s.finished(old)
	}
	codexq.PublishAdded(added, quiet, codexq.PublishHooks{
		Record: s.record, TellApps: func(ix proto.Interaction) { s.tellApps(ix) }, Show: s.show, Announce: s.announce,
		AskBack: func(ix proto.Interaction) { go s.larkModule().AskBack(ix, resumeGrace) },
	})
}

func hasOwnedNativeCall(m map[string]*pending, ix proto.Interaction) bool {
	for _, e := range m {
		if e.answerIntent != nil && codexq.SameNativeCall(e.ix, ix) {
			return true
		}
	}
	return false
}

func (s *Service) newCodexPending(machine string, ix proto.Interaction, intent *db.CodexQuestionIntent) *pending {
	pd := s.codexPending(machine, ix)
	if intent != nil {
		pd.answerIntent, pd.answerDelivery = intent, proto.QueueAnswer(intent.At).AfterAttempt(proto.AnswerUnconfirmed)
	}
	pd.nativeSourceUnknown, pd.ix.QuestionSourceUnavailable = ix.QuestionSourceUnavailable, false
	if ix.IsNativeCodexQuestion() {
		pd.nativeTerminalOnly, pd.ix.TerminalOnly = ix.TerminalOnly, false
	}
	if proto.IsCommandInputCard(ix) {
		return s.commandInputPending(machine, ix)
	}
	return pd
}

func (s *Service) codexPending(machine string, ix proto.Interaction) *pending {
	ix.AlwaysHonored, ix.ToolTitle, ix.ToolNameTitle, ix.NoHandBack = nil, "", "", false
	p := &pending{ix: ix, codex: true}
	p.local = func(answerCtx context.Context, r proto.Resolution) error {
		return codexq.AnswerLocal(answerCtx, ix, r, codexAnswerTimeout, codexAskedAgain, codexq.LocalHooks{
			OnDismiss: func(ctx context.Context) {
				s.fleet.mu.Lock()
				delete(s.fleet.codexAnnounced, ix.ID)
				delete(s.fleet.codexEnded, ix.ID)
				s.fleet.mu.Unlock()
				s.cardBurstTracker().ResetPattern(s.cardBurstScope(ctx, ix), ix)
			},
			CallNode: func(ctx context.Context, params map[string]any) error {
				return s.nodeCall(ctx, machine, "codex.answer", params, nil)
			},
			MarkEnded: func(ended time.Time) {
				s.fleet.mu.Lock()
				if cur := s.ixMapLocked()[ix.ID]; cur == nil || sameDurableApprovalOccurrence(cur.ix, ix) {
					if s.fleet.codexEnded == nil {
						s.fleet.codexEnded = make(map[string]time.Time)
					}
					s.fleet.codexEnded[ix.ID] = ended
				}
				s.fleet.mu.Unlock()
			},
			Reopen: func() {
				s.fleet.mu.Lock()
				reopened := s.ixMapLocked()[ix.ID] == nil
				if reopened {
					s.ixMapLocked()[ix.ID] = p
				}
				s.fleet.mu.Unlock()
				if reopened {
					s.show(ix)
				}
			},
		})
	}
	return p
}

func (s *Service) codexRecordLoader() func(string) (*db.InteractionRecord, error) {
	recorder, durable := s.store().(interactionRecorder)
	if !durable {
		return nil
	}
	return func(id string) (*db.InteractionRecord, error) {
		ctx, cancel := context.WithTimeout(s.runCtx(), historyTimeout)
		defer cancel()
		return recorder.InteractionRecord(ctx, id)
	}
}
