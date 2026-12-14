package assistant

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/proto"
)

// Automatic idle compaction for the main conversation (#14686): policy, transcript-load
// evaluation, and per-session state live in internal/assistant/maincompact; this file wires
// Service settings, session reads, relay preemption, and node RPCs to maincompact.Book.

type mainAutoCompactHost struct {
	s *Service
}

var _ maincompact.Host = mainAutoCompactHost{}

func (h mainAutoCompactHost) ReadSession(ctx context.Context, ref maincompact.Ref) (proto.Session, bool) {
	return h.s.readMainSession(ctx, ref.Machine(), ref.Session())
}

func (h mainAutoCompactHost) SessionIdle(ref maincompact.Ref, sess proto.Session, policy maincompact.Policy, ignoreQueuedRelays bool) bool {
	return h.s.mainAutoCompactSessionIdle(ref.Machine(), sess, policy, ignoreQueuedRelays)
}

func (h mainAutoCompactHost) ProbeItems(ctx context.Context, ref maincompact.Ref, limit int) ([]proto.Item, error) {
	pctx, cancel := context.WithTimeout(ctx, maincompact.DefaultProbeTimeout)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	params := map[string]any{"session_id": ref.Session(), "limit": limit, "lazy_images": true}
	if err := h.s.call(pctx, ref.Machine(), DeviceSessionItems, params, &res); err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (h mainAutoCompactHost) Compact(ctx context.Context, ref maincompact.Ref) error {
	return h.s.call(ctx, ref.Machine(), DeviceAssistantCompact, map[string]any{"session_id": ref.Session(), "compact_origin": "auto"}, nil)
}

func (h mainAutoCompactHost) Logf(format string, args ...any) {
	h.s.logf(format, args...)
}

func mainAutoCompactPolicyOf(cfg Settings) maincompact.Policy {
	return maincompact.NewPolicy(idleAutoCompactOf(cfg), mainAutoCompactTurnEndOf(cfg), mainAutoCompactTokensOf(cfg), mainCompactWindowOf(cfg))
}

// isMainSession reports whether (machine, sid) is the currently configured main conversation.
func isMainSession(cfg Settings, machine, sid string) bool {
	return sid != "" && cfg.Main == sid && machine != "" && cfg.mainRouteMachine() == machine
}

// compactRole reports the automatic-compaction role of (machine, sid): "main" for the main
// conversation, "leader" for a current direction lead, "" for any other conversation. Leaders
// share the main chat's compaction window and post-turn policy (#15318 delivered the window;
// this extends the turn-end evaluation that previously matched cfg.Main alone). A leader routed
// to another machine is not claimed on this machine's evaluation.
func (s *Service) compactRole(ctx context.Context, cfg Settings, machine, sid string) string {
	if sid == "" || machine == "" {
		return ""
	}
	if isMainSession(cfg, machine, sid) {
		return "main"
	}
	if slices.Contains(cfg.Leaders, sid) && s.directionMachine(ctx, cfg, sid) == machine {
		return "leader"
	}
	return ""
}

// noteMainAutoCompactInput records that new input was accepted for (machine, sid) so a settled idle check
// racing an in-flight user or relayed send does not interrupt it.
func (s *Service) noteMainAutoCompactInput(machine, sid string) {
	if machine == "" || sid == "" {
		return
	}
	ctx := context.Background()
	cfg := s.settings(ctx)
	if s.compactRole(ctx, cfg, machine, sid) == "" {
		return
	}
	s.mainAutoCompact.NoteInput(maincompact.NewRef(machine, sid))
}

// noteMainAutoCompactTurnEnded records that a tracked conversation's turn finished so settled and delayed-export
// idle checks know when the turn ended.
func (s *Service) noteMainAutoCompactTurnEnded(ctx context.Context, machine, sid string) {
	cfg := s.settings(ctx)
	if s.compactRole(ctx, cfg, machine, sid) == "" {
		return
	}
	s.mainAutoCompact.NoteTurnEnded(maincompact.NewRef(machine, sid))
}

// mainAutoCompactSessions observes session-list updates for the main conversation and every current
// direction lead: tracking compaction completions, native context drops, and delayed token/rev
// exports arriving shortly after a turn ends.
func (s *Service) mainAutoCompactSessions(ctx context.Context, machine string, list []proto.Session) {
	cfg := s.settings(ctx)
	if machine == "" {
		return
	}
	type tracked struct {
		sid  string
		role string
	}
	var refs []tracked
	if cfg.Main != "" && cfg.mainRouteMachine() == machine {
		refs = append(refs, tracked{cfg.Main, "main"})
	}
	for _, sid := range cfg.Leaders {
		if sid == "" || sid == cfg.Main {
			continue
		}
		if s.directionMachine(ctx, cfg, sid) == machine {
			refs = append(refs, tracked{sid, "leader"})
		}
	}
	for _, tr := range refs {
		compactionFinished, scheduleDelayed := s.mainAutoCompact.ObserveSessions(maincompact.NewRef(machine, tr.sid), list)
		if compactionFinished {
			s.schedulePendingSupervision()
		}
		if scheduleDelayed {
			s.scheduleMainAutoCompact(context.WithoutCancel(ctx), s.mainAutoCompactDelayedSettled, machine, tr.sid)
		}
	}
}

// scheduleMainAutoCompact schedules settled for machine's session sid. With assistant.main_auto_compact_turn_end
// off (the default), it matches s.afterSettle exactly. When enabled, it caps the wait at turnEndDelay so an
// over-threshold main conversation compacts shortly after turn end instead of waiting a full DoneDelayMS window.
func (s *Service) scheduleMainAutoCompact(ctx context.Context, settled func(context.Context, string, string), machine, sid string) {
	s.mainAutoCompact.Schedule(s.settleDelay(ctx), s.mainAutoCompactTurnEnd(ctx), func() {
		settled(ctx, machine, sid)
	})
}

func (s *Service) mainAutoCompactInFlight(machine, sid string) bool {
	return s.mainAutoCompact.InFlight(maincompact.NewRef(machine, sid))
}

func isMainAutoCompactPreemptibleRelay(msg relayMsg, queued bool) bool {
	meta := maincompact.NewRelayMeta(
		msg.Owner, msg.Withdrawn, msg.Interject, msg.Continuation,
		!msg.TriedAt.IsZero(), !msg.DoubtedAt.IsZero(),
		msg.standalonePermission(), msg.watchesCardWake(), msg.source() != nil, msg.Tool,
	)
	return maincompact.PreemptibleRelay(meta, queued, superviseTool, noticeTool, askAnswerTool)
}

func (s *Service) mainAutoCompactDelayedSettled(ctx context.Context, machine, sid string) {
	s.mainAutoCompact.ClearDelayedScheduled(maincompact.NewRef(machine, sid))
	s.mainAutoCompactTurnSettled(ctx, machine, sid)
}

// maybeCompactMainBeforeRelay checks whether an unattended wake to the main conversation should wait behind
// automatic compaction when assistant.main_auto_compact_turn_end is enabled. It returns the fallback retry delay,
// whether the caller should hold delivery while compaction runs, and whether compaction is tracked in-flight on
// the manager (so a fast completion racing queue unlock can trigger an immediate re-drain).
func (s *Service) maybeCompactMainBeforeRelay(ctx context.Context, machine, sid string, msg relayMsg, queued bool) (time.Duration, bool, bool) {
	if machine == "" || sid == "" || !isMainAutoCompactPreemptibleRelay(msg, queued) {
		return 0, false, false
	}
	cfg := s.settings(ctx)
	if !mainAutoCompactTurnEndOf(cfg) || !idleAutoCompactOf(cfg) || s.compactRole(ctx, cfg, machine, sid) == "" {
		return 0, false, false
	}
	hold, tracked := s.tryMainAutoCompact(ctx, machine, sid, true)
	if !hold {
		return 0, false, false
	}
	return s.mainAutoCompact.RelayWait(), true, tracked
}

// mainAutoCompactTurnSettled evaluates whether a tracked conversation (main or a direction lead)
// exceeds compaction thresholds and, if so, silently invokes assistant.compact on its node.
func (s *Service) mainAutoCompactTurnSettled(ctx context.Context, machine, sid string) {
	_, _ = s.tryMainAutoCompact(ctx, machine, sid, false)
}

func (s *Service) tryMainAutoCompact(ctx context.Context, machine, sid string, ignoreQueuedRelays bool) (hold, tracked bool) {
	cfg := s.settings(ctx)
	role := s.compactRole(ctx, cfg, machine, sid)
	if !idleAutoCompactOf(cfg) || role == "" {
		return false, false
	}
	policy := mainAutoCompactPolicyOf(cfg)
	if role == "leader" {
		policy = policy.WithTag("leader")
	}
	return s.mainAutoCompact.TryCompact(ctx, mainAutoCompactHost{s: s}, maincompact.NewRef(machine, sid), policy, ignoreQueuedRelays)
}

func (s *Service) readMainSession(ctx context.Context, machine, sid string) (proto.Session, bool) {
	if sess, ok := s.decoratedSession(machine, sid); ok {
		return sess, true
	}
	return s.session(ctx, machine, sid)
}

func (s *Service) mainAutoCompactSessionIdle(machine string, sess proto.Session, policy maincompact.Policy, ignoreQueuedRelays bool) bool {
	if !maincompact.SessionRowIdle(sess, backgroundRunning(sess)) {
		return false
	}
	if !ignoreQueuedRelays {
		if policy.TurnEnd() {
			if s.hasNonPreemptibleQueuedRelay(sess.SessionID) {
				return false
			}
		} else if s.queuedFor(sess.SessionID) > 0 {
			return false
		}
	}
	return !s.meetingTurnNow(machine, sess.SessionID) && !s.hasPendingMainInteraction(machine, sess.SessionID)
}

func (s *Service) hasPendingMainInteraction(machine, sid string) bool {
	matches := func(ix proto.Interaction) bool {
		if ix.SessionID == sid && (ix.MachineID == "" || ix.MachineID == machine) {
			return true
		}
		foldedMachine := ix.FoldedUnderMachineID
		if foldedMachine == "" {
			foldedMachine = ix.MachineID
		}
		return ix.FoldedUnder == sid && (foldedMachine == "" || foldedMachine == machine)
	}
	for _, ix := range s.pendingQuestions() {
		if matches(ix) {
			return true
		}
	}
	if s.fleetOn() {
		for _, ix := range s.pendingInteractions() {
			if matches(ix) {
				return true
			}
		}
	}
	return false
}

func validMainAutoCompactTokens(n int) bool { return maincompact.ValidTokens(n) }

func mainAutoCompactTokensOf(v Settings) int { return maincompact.TokensOf(v.MainAutoCompactTokens) }

func (s *Service) mainAutoCompactTokens(ctx context.Context) int {
	return mainAutoCompactTokensOf(s.settings(ctx))
}

func mainAutoCompactTurnEndOf(v Settings) bool {
	return v.MainAutoCompactTurnEnd != nil && *v.MainAutoCompactTurnEnd
}

func (s *Service) mainAutoCompactTurnEnd(ctx context.Context) bool {
	return mainAutoCompactTurnEndOf(s.settings(ctx))
}
