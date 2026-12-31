package assistant

import (
	"context"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func (s *Service) FleetSessionView(id string) (SessionView, bool) {
	s.fleet.rep.mu.RLock()
	v, ok := s.fleet.rep.sessions[id]
	s.fleet.rep.mu.RUnlock()
	return v, ok
}
func (r *fleetReport) tagsKnown() bool {
	r.mu.RLock()
	known := r.got || r.seedComplete
	r.mu.RUnlock()
	return known
}

func (r *fleetReport) clearUnknownTag(machine string) {
	r.mu.Lock()
	r.unknownTags.Clear(machine)
	r.mu.Unlock()
}

func (s *Service) refreshUnknownTagMachines() {
	r := &s.fleet.rep
	r.mu.Lock()
	refresh := r.unknownTags.Pending(r.got || r.seedComplete)
	r.mu.Unlock()
	for _, mid := range refresh {
		s.sessionsChanged(mid)
	}
}

// seedFleetSessionViews seeds the cache from durable metadata before the first complete snapshot.
func (s *Service) seedFleetSessionViews(ctx context.Context) {
	if !s.fleetOn() {
		return
	}
	r := &s.fleet.rep
	r.mu.RLock()
	ready := r.got || r.seedComplete
	needTodos := !r.got && r.links == nil && r.completed == nil && r.quiet == nil && r.originWork == nil
	r.mu.RUnlock()
	if needTodos && fleetinventory.SeedLinksNow(ctx, s.todosLoaded) && s.ensureTodosLoaded(ctx) == nil {
		if report := s.loadedTodoReport(); report != nil {
			r.mu.Lock()
			if !r.got {
				r.links, r.completed, r.quiet, r.originWork, _ = fleetinventory.SeedTodoLinks(report, r.links, r.completed, r.quiet, r.originWork)
				r.rev.Add(1)
			}
			r.mu.Unlock()
		}
	}
	if ready {
		return
	}
	cfg := s.settings(ctx)
	views, view, _, partial := s.seedBookSessionViews(ctx, cfg)
	if cfg.Main != "" {
		view(cfg.Main, cfg.mainRouteMachine()).Title = mainTitle
	}
	var refresh []string
	r.mu.Lock()
	if !r.got && !r.seedComplete {
		next, tagChanged := fleetinventory.SeedSessionViews(views, r.sessions, partial)
		r.sessions, r.seedComplete = next, !partial // #29441
		r.unknownTags.MarkAll(tagChanged)
		r.rev.Add(1)
	}
	if !fleetinventory.SeedTagRefreshDeferred(ctx) {
		refresh = r.unknownTags.Pending(r.got || r.seedComplete)
	}
	r.mu.Unlock()
	for _, mid := range refresh {
		s.sessionsChanged(mid)
	}
}

// fleetKeepSnapshot updates Fleet's cache during publication and returns its follow-up work.
func (s *Service) fleetKeepSnapshot(snap Snapshot) func() {
	if !s.fleetOn() {
		return nil
	}
	r := &s.fleet.rep
	r.mu.Lock()
	defer r.mu.Unlock()
	if snap.Seq > 0 {
		if snap.Seq <= r.seq {
			return nil
		}
		r.seq = snap.Seq
	}
	oldWork, oldOn, oldLinks, oldQuiet, oldMarks, oldCompleted, oldOrigins := r.work, r.workOn, r.links, r.quiet, r.marks, r.completed, r.originWork
	oldProfile, oldInbox, oldReady := r.profile, r.inbox, r.got && !r.stalePartial
	r.stalePartial = snap.Partial
	r.rev.Add(1)
	var changed []string
	// An empty cache can use provisional views until the first complete report.
	if !snap.Partial || !r.got && len(r.sessions) == 0 {
		views := fleetinventory.IndexSessionViews(snap.Sessions)
		changed = fleetinventory.ChangedMachines(r.sessions, views)
		r.sessions, r.got = views, !snap.Partial
	}
	if w := snap.Work; w != nil {
		r.work, r.workOn = fleetinventory.IndexWorkSnapshot(w)
	}
	if t := snap.Todos; t != nil {
		r.links, r.completed, r.quiet, r.originWork = fleetinventory.IndexTodoSnapshot(t)
	}
	if c := snap.Channels; c != nil {
		r.marks, r.turns = fleetinventory.IndexChannelSnapshot(c)
	}
	if snap.Tasks != nil {
		r.tasks = snap.Tasks
	}
	if snap.Profile != nil {
		r.profile = snap.Profile
	}
	if in := snap.Inbox; in != nil {
		r.inbox = fleetinventory.IndexInboxAgents(in)
	}
	changed = fleetinventory.AppendUniqueStrings(changed, r.unknownTags.Pending(r.got || r.seedComplete)...)
	if oldOn != r.workOn || fleetinventory.UnreadInputsChanged(s.agentPrefs().UnreadQuietPolicy().Any(), oldReady, r.got && !r.stalePartial, oldProfile, r.profile, oldInbox, r.inbox) {
		for _, m := range s.listFleetMachines(true) {
			changed = fleetinventory.AppendUniqueStrings(changed, m.ID)
		}
	}
	main, mainMachine, profileMachine := "", "", ""
	if p := r.profile; p != nil {
		main, mainMachine, profileMachine = p.Main, p.MainMachineID, p.MachineID
	}
	changed = fleetinventory.AppendUniqueStrings(changed, fleetinventory.ChangedOriginMachines(oldOrigins, r.originWork, r.sessions, main, mainMachine, profileMachine)...)
	changed, left := fleetinventory.DiffFleetSnapshotMaps(changed, oldWork, r.work, oldLinks, r.links, oldCompleted, r.completed, oldQuiet, r.quiet, oldMarks, r.marks)
	return func() {
		s.tasks.quiet.Left(left) // before publishing the affected lists
		s.pubMu.Lock()
		// A newer publication may have superseded these phone cards.
		if snap.Seq == 0 || snap.Seq == s.seq {
			s.askOnPhone(snap.Interactions)
		}
		s.pubMu.Unlock()
		for _, mid := range changed {
			s.sessionsChanged(mid)
		}
		go s.deliverAnswers() // answers its Action could not take yet
	}
}

// quietSession: mid/sid works (or worked) for a quiet task: the main conversation hears about it, nothing else does.
func (s *Service) quietSession(mid, sid string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.quiet[[2]string{mid, sid}]
}

func (s *Service) pendingInteractionsForSession(machine, session string) []proto.Interaction {
	var raw []proto.Interaction
	for _, v := range s.fleet.cards.ViewsOf(session) {
		if v.Claimed() || v.GraceEnded() || v.Expired() || v.Routed() || v.MachineID() != machine {
			continue
		}
		raw = append(raw, v.Display())
	}

	reviewCards, _ := s.sessionReviewInteractions(context.Background())
	reviewCurrent := make(map[string]bool, len(reviewCards))
	for _, ix := range reviewCards {
		reviewCurrent[ix.ID] = true
	}

	seen := make(map[string]bool, len(raw)+len(reviewCards))
	var out []proto.Interaction
	add := func(ix proto.Interaction) {
		if seen[ix.ID] {
			return
		}
		seen[ix.ID] = true
		if ix.MachineID != machine || ix.SessionID != session {
			return
		}
		if ix.FoldedUnder != "" || ix.FoldedSide != "" || ix.MirrorOf != "" {
			return
		}
		if ix.Delegating || cardpolicy.InternalAsk(ix) || s.channels().OverFor(ix) {
			return
		}
		if enriched := s.withTask(ix); enriched.FoldedUnder != "" || enriched.FoldedSide != "" {
			return
		}
		switch ix.Kind {
		case proto.IxQuestion, proto.IxPlan, proto.IxPermission, proto.IxScreen, proto.IxElicitation:
			out = append(out, ix)
		}
	}
	for _, ix := range raw {
		if ix.ToolName == sessionReviewTool && !reviewCurrent[ix.ID] {
			continue
		}
		add(ix)
	}
	for _, ix := range reviewCards {
		add(ix)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

// withTask names, on an interaction sent to clients, the task its agent works for (the watch and the cards show it), the bot whose chat its session is (the Inbox shows it), and the session its agent is folded under, whose chat shows the card, and why (a tab's worker, a side session), and the side session it belongs to when it folds through one, whose chat the card is in (fleet_fold.go).
func (s *Service) withTask(ix proto.Interaction) proto.Interaction {
	r := &s.fleet.rep
	r.mu.RLock()
	l, ok := r.links[[2]string{ix.MachineID, ix.SessionID}]
	r.mu.RUnlock()
	if ok && l.Task {
		ix.TaskTitle, ix.Titles.TaskTodo = l.Title, wireids.TodoID(l.TodoID)
	}
	ix, _ = s.followRow(ix)
	return s.withPreparedStaleness(ix)
}

// followRow is ix as its session's row has it now, titled as the title policy lets it, and what it calls a bot's chat.
func (s *Service) followRow(ix proto.Interaction) (proto.Interaction, fleetinventory.ChatName) {
	return fleetinventory.PlaceCard(ix, s.lookupNodeSession, s.resolveInteractionSessionTitleCached, s.foldedUnderWithMachine, fleetinventory.BlockedChats(s.agentDirs),
		func() string { return i18n.T(s.lang(context.Background()), "card-answer_in.orca_push") })
}

// outgoing is ix, a card as it is held, as anything outside the manager may have it (fleetinventory.Outgoing).
func (s *Service) outgoing(ix proto.Interaction) proto.Interaction {
	return fleetinventory.Outgoing(ix, s.followRow, fleetinventory.BlockedChats(s.agentDirs))
}

// isInboxAgent: the conversation is an inbox agent's (no "finished" push for it: the draft in the inbox is the result).
func (s *Service) isInboxAgent(sessionID string) bool {
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.inbox[sessionID]
}

// channelAnsweredPush: the conversation's turn is (or just was) answered in a channel, so the phone's "finished" push leaves it alone. "Just": within the finished push's delay, which is when it looks — not much longer, or the push of the next turn, asked in the app, would be dropped too.
func (s *Service) channelAnsweredPush(session string) bool {
	window := 30*time.Second + s.notifyTimings().doneDelay()
	r := &s.fleet.rep
	r.mu.RLock()
	defer r.mu.RUnlock()
	for k, at := range r.turns {
		if k[1] == session && (at.IsZero() || time.Since(at) < window) {
			return true
		}
	}
	return false
}
