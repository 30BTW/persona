package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/devicecontrol"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func askUserDecisionClass(whyOwner, ownerAction string) proto.DecisionClass {
	return cardpolicy.AskUserDecisionClass(whyOwner, ownerAction)
}

func questionOwnerSource(ix proto.Interaction) string {
	return cardpolicy.QuestionOwnerSource(ix)
}

// internalCard admits only decisions within the supervisor's authority. A source
// tag never overrides a secret, an outward write or an owner-only operation.
func (s *Service) internalCard(ix proto.Interaction) bool {
	if secretOrForm(ix) || ix.Private || ix.OutwardWrite || ix.DecisionClass.Valid() || ix.OwnerProposal || ix.ApprovalBatchID != "" {
		return false
	}
	src := s.inputCardSource(ix, false)
	if ix.ToolName == "ask_user" {
		return questionOwnerSource(ix) == ""
	}
	if src == cardExtensionApproval {
		// The source label alone does not prove authority: an unknown extension
		// operation may charge money or change data. Match the execution gate.
		return proto.InternalMaintenanceApproval(ix)
	}
	if src == cardDeviceControl {
		return devicecontrol.EligibleForSupervisor(ix) && devicecontrol.OwnerRefusalRequired(ix, userApproval(ix)) == ""
	}
	if src == cardConfirmOutbound {
		// Only the owned-Agent path opts in, after the track boundary was checked.
		return ix.ToolName == "agent_send"
	}
	if ix.Kind == proto.IxScreen && (!supervisedScreen(ix) || userScreen(ix) != "") {
		return false
	}
	if ix.Kind == proto.IxPermission && userApproval(ix) != "" {
		return false
	}
	return src == cardAgentPermission || src == cardAgentQuestion ||
		src == cardToolPermission && proto.InternalMaintenanceApproval(ix)
}

// activeInternalCard needs the manager-owned reviewer entry rather than the
// existing task ladder or a node's ordinary answer lookup. An unavailable
// unattended turn enters this route to close unanswered, not to grant authority;
// toolInteractionAnswer separately requires current proof before allowing it.
func (s *Service) activeInternalCard(ix proto.Interaction) bool {
	if !s.internalCard(ix) {
		return false
	}
	src := s.inputCardSource(ix, false)
	if ix.ToolName == "ask_user" || src == cardConfirmOutbound || src == cardExtensionApproval {
		return true
	}
	if src == cardDeviceControl {
		return !s.interactiveOwnerDeviceControl(context.Background(), ix)
	}
	if s.settings(context.Background()).supervisorConversation(ix.SessionID) {
		return !s.ownerStartedSupervisorPermission(context.Background(), ix)
	}
	unattended, _ := s.unattendedAssistantPermission(context.Background(), ix)
	return unattended
}

// unattendedAssistantPermission uses origin only to select conversations to inspect.
// A later owner input, including one queued into a background round, keeps its
// immediate side-chat approval. Missing turn evidence closes a new internal route
// unanswered; an origin alone never grants permission to review a new card.
func (s *Service) unattendedAssistantPermission(ctx context.Context, ix proto.Interaction) (bool, error) {
	src := s.inputCardSource(ix, false)
	if ix.Kind != proto.IxPermission || (src != cardAgentPermission && src != cardDeviceControl) ||
		!s.unattendedAssistantConversation(ctx, ix.MachineID, ix.SessionID) {
		return false, nil
	}
	in := s.permissionTurnInput(ctx, ix)
	if in.err != nil {
		return true, in.err
	}
	return !in.owner, nil
}

// turnInput is who started the turn a permission was raised in, read from that conversation's latest turn: the
// owner's own message (owner, including one queued into a background round), only hub-made input (a patrol, follow-up,
// supervision, extension or inbox round; owner false), or err when that cannot be told.
type turnInput struct {
	owner bool
	err   error
}

func isHubDispatchedClientMsgID(id string) bool {
	return cardpolicy.IsHubDispatchedClientMsgID(id)
}

// permissionTurnInput reads who started the latest turn of the conversation that raised ix. The first owner message
// decides it even after background notices, as an owner keeps an interactive approval for what they asked for.
func (s *Service) permissionTurnInput(ctx context.Context, ix proto.Interaction) turnInput {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	// Always read live turn items from the runtime: an active first turn (for example an Antigravity session whose
	// rev stays 1 between empty start and turn 1) or a newly queued owner input must not read a stale DB snapshot.
	items, read := s.lastTurnItems(withLiveHistoryRead(ctx), s.canonical(ix.MachineID), ix.SessionID)
	if !read || len(items) == 0 {
		return turnInput{err: errors.New("unattended permission turn unavailable")}
	}
	background := false
	for _, it := range items {
		if it.Role != "user" || it.ToolUseID != "" || (it.Kind != proto.KindText && it.Kind != proto.KindImage) {
			continue
		}
		if source := prompts.ItemSource(it); source != nil {
			// A directly answered card can continue an interactive turn. Scheduled
			// sources can also be subscribed without a person starting this turn.
			if source.Kind == proto.SourceNotice && source.OwnerSubscribed {
				return turnInput{owner: true}
			}
			switch source.Kind {
			case proto.SourcePatrol, proto.SourceFollowup, proto.SourceConversation, proto.SourceSupervision, proto.SourceExtension, proto.SourceNotice:
				background = true
				continue
			}
		}
		// Inbox follow-up notices predate MessageSource. Keep
		// its exact injected template, while protected owner messages stay owner input.
		if it.ClientMsgID == "" && !prompts.UserAuthoredContext(it.Text) {
			if in := prompts.ParseInjected(it.Text); in != nil && in.Kind == proto.InjectedSystem && in.State == "inbox" {
				background = true
				continue
			}
		}
		if it.ClientMsgID != "" && !isHubDispatchedClientMsgID(it.ClientMsgID) || prompts.UserAuthoredContext(it.Text) {
			return turnInput{owner: true}
		}
		return turnInput{err: errors.New("unattended permission input provenance unavailable")}
	}
	if !background {
		return turnInput{err: errors.New("unattended permission has no current input")}
	}
	return turnInput{}
}

// ownerStartedSupervisorPermission: a supervising conversation (main, background supervisor, leader) asks for a tool
// or device-control permission in a turn the owner started. The owner is the one waiting for it, so it is theirs to
// allow at once, as a side conversation's is (#17771): its reviewer could only decline it and has no to-do to escalate
// it to (#18719).
func (s *Service) ownerStartedSupervisorPermission(ctx context.Context, ix proto.Interaction) bool {
	src := s.inputCardSource(ix, false)
	if ix.Kind != proto.IxPermission || (src != cardAgentPermission && src != cardDeviceControl) ||
		!s.settings(ctx).supervisorConversation(ix.SessionID) {
		return false
	}
	in := s.permissionTurnInput(ctx, ix)
	return in.err == nil && in.owner
}

// interactiveOwnerDeviceControl reports whether a non-six-class device_control permission card was raised in an
// owner-started interactive Assistant turn (main/supervisor conversation or non-space side chat, never a dispatched
// agent or unattended run), so it stays immediately answerable in-app instead of being held by a supervisor.
func (s *Service) interactiveOwnerDeviceControl(ctx context.Context, ix proto.Interaction) bool {
	if ix.Kind != proto.IxPermission || ix.SessionID == "" {
		return false
	}
	cfg := s.settings(ctx)
	if cfg.supervisorConversation(ix.SessionID) {
		return s.ownerStartedSupervisorPermission(ctx, ix)
	}
	machine := s.canonical(ix.MachineID)
	if _, ok := s.custodyChain(ctx, machine, ix.SessionID); ok {
		return false
	}
	if _, ok := s.custodyConversationChain(ctx, ix.SessionID); ok {
		return false
	}
	if unattended, err := s.unattendedAssistantPermission(ctx, ix); err != nil || unattended {
		return false
	}
	c, err := s.assistantConversation(ctx, ix.SessionID)
	if err != nil || !c.Assistant {
		return false
	}
	in := s.permissionTurnInput(ctx, ix)
	return in.err == nil && in.owner
}

// unattendedAssistantConversation distinguishes hub-started work from the owner's
// interactive side chats. Only manager-owned origins and schedule bindings count;
// a runtime title or Assistant flag does not grant another conversation authority.
// Load origins here too so restoration and deleted schedules retain their boundary.
func (s *Service) unattendedAssistantConversation(ctx context.Context, machine, sid string) bool {
	if machine == "" || sid == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	machine = s.canonical(machine)
	cfg := s.settings(ctx)
	if sc, err := s.schedule().LockedSchedule(ctx); err == nil {
		found := slices.ContainsFunc(sc.Tasks, func(task schedule.Task) bool {
			return task.RunSessionID == sid && s.canonical(task.RunMachineID) == machine ||
				task.SessionID == sid && s.canonical(cmp.Or(task.MachineID, cfg.MachineID)) == machine
		})
		sc.Mu.Unlock()
		if found {
			return true
		}
	}
	b := &s.origins
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.originsLocked(ctx) {
		return false
	}
	o := b.m[sid]
	if o == nil || o.MachineID != "" && s.canonical(o.MachineID) != machine {
		return false
	}
	switch o.Origin {
	case OriginTask, OriginInbox, OriginSpawned, OriginExtension:
		return true
	default:
		return false
	}
}

// internalReviewer never sends an approval back to the conversation that raised
// it. Main's own cards use a separate, auditable background conversation. Failure
// to create it is closed unanswered, never interpreted as approval or owner work.
func (s *Service) internalReviewer(ctx context.Context, ix proto.Interaction) (string, string) {
	cfg := s.settings(ctx)
	home := s.canonical(cfg.MachineID)
	machineOf := func(id string) string {
		if id == cfg.Main {
			return s.canonical(cfg.mainRouteMachine())
		}
		if id == cfg.BackgroundSupervisor {
			return s.canonical(cmp.Or(cfg.BackgroundSupervisorMachineID, cfg.MachineID))
		}
		return s.canonical(s.conversationMachine(ctx, id, ""))
	}
	if cfg.supervisorConversation(ix.SessionID) && ix.SessionID != cfg.Main {
		return cfg.Main, machineOf(cfg.Main) // a source task cannot send a supervisor's own approval downwards
	}
	if ix.SessionID == cfg.Main && cfg.Main != "" {
		s.background.mu.Lock()
		defer s.background.mu.Unlock()
		cfg = s.settings(ctx)
		home = s.canonical(cfg.MachineID)
		if cfg.BackgroundSupervisor != "" && cfg.BackgroundSupervisor != ix.SessionID &&
			s.backgroundReviewerAvailable(ctx, cfg, cfg.BackgroundSupervisor) {
			return cfg.BackgroundSupervisor, machineOf(cfg.BackgroundSupervisor)
		}
		old := cfg.BackgroundSupervisor
		if id, err := s.startBackground(ctx); err == nil && id != "" && id != ix.SessionID {
			rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			cfg = s.settings(rctx)
			return id, machineOf(id)
		} else if err != nil && old != "" {
			s.logf("internal reviewer: background supervisor %s is unavailable and starting a replacement failed: %v", short(old), err)
		}
		return "", home
	}
	to, _ := s.nonOwnerCardTarget(ctx, ix.MachineID, ix.SessionID)
	if to != "" && to != ix.SessionID {
		return to, machineOf(to)
	}
	return "", home
}

func validInternalAnswer(ix proto.Interaction, r proto.Resolution) bool {
	return cardpolicy.ValidInternalAnswer(ix, r, time.Now())
}
