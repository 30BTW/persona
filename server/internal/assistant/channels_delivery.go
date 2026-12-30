package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const channelDispatchEchoSeen = proto.EchoSeen

func (s *Service) executeChannelAdmission(ctx context.Context, binding channelpace.Binding, d *channelbook.Delivery) (*channel.Run, error) {
	if raw := d.Turn(); len(raw) > 0 {
		var turn preparedChannelTurn
		if err := json.Unmarshal(raw, &turn); err != nil {
			return nil, channelpace.NewRetry(err) // it may have been sent: a manager that can read it goes on
		}
		if start := turn.Start; start != nil && start.Owner {
			// Older checkpoints assumed an omitted owner flag meant true.
			m, _, err := d.Message()
			start.Owner = err == nil && m.VerifiedOwner()
		}
		return s.dispatchChannelTurn(ctx, binding, &turn, d, true)
	}
	if d.SingleUse() {
		// An old node or a single-use owner action has no replayable receipt.
		return nil, channelpace.Unconfirmed{}
	}
	m, action, err := d.Message()
	if err != nil {
		return nil, err
	}
	run, err := s.receiveChannelMessage(ctx, binding, m, action, d)
	return run, d.Prepared(err)
}

type preparedChannelTurn struct {
	Run             channel.Run       `json:"run"`
	TransientTarget bool              `json:"transient_target,omitempty"`
	Start           *channelFirstTurn `json:"start,omitempty"`
	Send            map[string]any    `json:"send,omitempty"`
}

type channelModelOverride = wire.ChannelModelOverride

type channelFirstTurn struct {
	Text          string                `json:"text"`
	Images        []proto.Image         `json:"images,omitempty"`
	Main          bool                  `json:"main,omitempty"`
	Public        bool                  `json:"public,omitempty"`
	Owner         bool                  `json:"owner,omitempty"`
	Purpose       string                `json:"purpose,omitempty"`
	DefaultTags   []string              `json:"default_tags,omitempty"`
	Pick          *models.TierCandidate `json:"pick,omitempty"`
	ModelOverride *channelModelOverride `json:"model_override,omitempty"`
	// Epoch is the connected node's receipt lifetime. An older node can be
	// called once, but its lost reply cannot authorize another start.
	Epoch string                       `json:"epoch,omitempty"`
	ID    assistantwire.ChannelStartID `json:"id,omitempty"`
}

type channelStartKey struct{}

type channelStartAttempt struct {
	machine, epoch string
	id             assistantwire.ChannelStartID
	issued         bool
}

func (s *Service) channelStartModel(ctx context.Context, channelID, machine, tier string) *models.TierCandidate {
	if tier == "" {
		return nil
	}
	pick, err := s.models().PickTierCandidate(ctx, tier, models.TierFacts{Machine: machine})
	if err == nil && !pick.Bypass && !pick.QuotaBlocked {
		candidate := pick.Tier.First()
		if candidate.Launcher != "" && candidate.Orchestrator.Empty() && !proto.IsOrchestratorModelID(candidate.Model) {
			if _, found := s.models().TargetMachineLauncher(ctx, machine, candidate.Launcher); found || candidate.Launcher == "claude" {
				return &candidate
			}
		}
	}
	s.logf("channels: %s: requested tier is unavailable for a channel conversation; using the default model", channelID)
	return nil
}

func (s *Service) startChannelConversation(ctx context.Context, channelID, machine string, start *channelFirstTurn) (proto.Session, error) {
	attempt := &channelStartAttempt{machine: machine, epoch: start.Epoch, id: start.ID}
	ctx = context.WithValue(ctx, channelStartKey{}, attempt)
	params := StartParams{Text: start.Text, Images: start.Images, Main: start.Main, MachineID: machine,
		Purpose: start.Purpose, Origin: conversationhistory.OriginChannel, OriginRef: channelID, Public: start.Public}
	if ov := channel.NormalizedModelOverride(start.ModelOverride); ov != nil && !start.Main {
		selected := params
		if pick := start.Pick; pick != nil {
			selected.Launcher, selected.Model, selected.Effort = pick.Launcher, pick.Model, pick.Effort
			selected.Runtime, selected.Channel = pick.Runtime, pick.Channel
		}
		if ov.Launcher != "" {
			selected.Launcher = ov.Launcher
			selected.RequireLauncher = true
		}
		selected.Runtime = cmp.Or(ov.Runtime, selected.Runtime)
		selected.Model = cmp.Or(ov.Model, selected.Model)
		selected.Effort = cmp.Or(ov.Effort, selected.Effort)
		selected.Channel = cmp.Or(ov.Channel, selected.Channel)
		sess, err := s.Start(ctx, selected)
		if err == nil && sess.SessionID != "" {
			if _, saved, readErr := s.models().ReadModelPick(ctx, sess.MachineID, sess.SessionID); !saved && readErr == nil && (selected.Launcher != "" || selected.Model != "" || selected.Effort != "") {
				s.models().KeepStartPick(ctx, &sess, selected.Launcher, selected.Model, selected.Effort, "", "", false)
			}
		}
		if err == nil || attempt.issued || ctx.Err() != nil {
			return sess, err
		}
		s.logf("channels: %s: requested model_override failed start validation; using the default model", channelID)
	}
	if pick := start.Pick; pick != nil && !start.Main {
		selected := params
		selected.Launcher, selected.Model, selected.Effort = pick.Launcher, pick.Model, pick.Effort
		selected.Runtime, selected.Channel = pick.Runtime, pick.Channel
		selected.RequireLauncher = true
		sess, err := s.Start(ctx, selected)
		if err == nil && sess.SessionID != "" {
			if _, saved, readErr := s.models().ReadModelPick(ctx, sess.MachineID, sess.SessionID); !saved && readErr == nil {
				s.models().KeepStartPick(ctx, &sess, pick.Launcher, pick.Model, pick.Effort, "", "", false)
			}
		}
		if err == nil || attempt.issued || ctx.Err() != nil {
			return sess, err
		}
		s.logf("channels: %s: requested tier failed start validation; using the default model", channelID)
	}
	return s.Start(ctx, params)
}

func (s *Service) prepareChannelFirstTurn(ctx context.Context, machine string, turn *channelFirstTurn) error {
	var res assistantwire.ChannelStartResult
	err := s.call(ctx, machine, assistantwire.DeviceChannelStart, map[string]any{}, &res)
	var re *rpc.Error
	if err != nil && (errors.As(err, &re) && re.Code == "unknown_method" ||
		err.Error() == "unknown method "+assistantwire.DeviceChannelStart) {
		turn.Epoch, turn.ID = "", assistantwire.ChannelStartID(newGuestSessionID())
		return nil
	}
	if err != nil {
		return err
	}
	if res.Epoch == "" {
		return errors.New("the node returned no channel start epoch")
	}
	turn.Epoch, turn.ID = res.Epoch, assistantwire.ChannelStartID(newGuestSessionID())
	return nil
}

func (s *Service) dispatchChannelTurn(ctx context.Context, binding channelpace.Binding, turn *preparedChannelTurn, d *channelbook.Delivery, replay bool) (*channel.Run, error) {
	run := turn.Run
	if !s.channels().Current(binding) {
		return nil, channelpace.ErrAdmissionChanged
	}
	var state channelpace.DispatchState
	if d != nil {
		state = d.Dispatch(run.MachineID)
	}
	save := func(st channelpace.DispatchState) error { return s.saveChannelDispatch(binding, d, turn, st) }
	if start := turn.Start; start != nil {
		sess, err := state.DispatchStart(run.Started, start.Epoch != "", replay,
			func() (bool, error) {
				err := s.prepareChannelFirstTurn(ctx, run.MachineID, start)
				return start.Epoch != "", err
			},
			func() (proto.Session, error) {
				return s.startChannelConversation(ctx, binding.Channel(), run.MachineID, start)
			},
			save, func() i18n.Lang { return s.botLang(s.runCtx()) })
		if err != nil {
			return nil, err
		}
		if start.Owner {
			sharedelegation.RecordAssistantOwnerText(ctx, s.store(), sess.MachineID, sess.SessionID, "", start.Text)
		}
		run.MachineID, run.SessionID, run.Probe, run.Head = s.turnResumeComponent().AdoptChannelStart(sess.MachineID, sess.SessionID, run.Channel, run.ReplyTo, start.Text, start.Owner)
	} else if err := state.DispatchSend(run, replay, func() error { return s.sendOnce(ctx, run.MachineID, turn.Send) }, save,
		channelpace.EchoProbe(s.runCtx(), func(pctx context.Context, echo proto.SessionEchoParams) bool {
			var receipt proto.SessionEchoStatus
			return s.call(pctx, run.MachineID, proto.MethodSessionEchoStatus, echo, &receipt) == nil && receipt.State == channelDispatchEchoSeen
		})); err != nil {
		return nil, err
	}
	return &run, nil
}

func (s *Service) saveChannelDispatch(binding channelpace.Binding, d *channelbook.Delivery, turn *preparedChannelTurn, state channelpace.DispatchState) error {
	if d == nil {
		return nil
	}
	raw, err := json.Marshal(turn)
	if err != nil {
		return err
	}
	return channelpace.WithTimeout(s.runCtx(), func(ctx context.Context) error {
		return s.channels().PinDispatch(ctx, binding, d, raw, state)
	})
}
