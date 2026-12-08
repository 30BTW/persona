package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

type channelDelivery struct {
	store      channelAdmissionStore
	sequence   int64
	key        threadBindingQueueKey
	row        db.ChannelAdmission
	checkpoint channelDeliveryCheckpoint
	result     *channelDeliveryResult
	notice     string
}

type channelDeliveryCheckpoint struct {
	RouteChanged bool                 `json:"route_changed,omitempty"`
	SingleUse    bool                 `json:"single_use,omitempty"`
	Turn         *preparedChannelTurn `json:"turn,omitempty"`
}

type channelDeliveryResult struct {
	state  assistantwire.ChannelAdmissionState
	notice string
	run    *channel.Run
}

type channelDeliveryRetry struct{ error }

var errChannelExecutionUnconfirmed = errors.New("channel delivery could not be confirmed")

func (s *Service) deliverChannelAdmission(ctx context.Context, d *channelDelivery) error {
	read, cancel := context.WithTimeout(ctx, 10*time.Second)
	row, err := d.store.ChannelAdmission(read, d.sequence)
	cancel()
	if err != nil || row.State != assistantwire.ChannelAccepted {
		return err
	}
	d.row = row
	if d.result == nil {
		d.checkpoint = channelDeliveryCheckpoint{}
		if len(row.Checkpoint) > 0 {
			if err := json.Unmarshal(row.Checkpoint, &d.checkpoint); err != nil {
				return err
			}
		}
	}
	c := &s.chans
	c.mu.Lock()
	s.loadChannelsLocked(ctx)
	s.loadChannelStateLocked(ctx)
	binding := threadBindingRef{
		channel: d.key.channel, channelGeneration: d.key.channelGeneration, topic: d.key.topic,
		generation: row.Generation, idleTTL: row.IdleTTL,
	}
	if !c.loaded || !c.stLoaded {
		c.mu.Unlock()
		return errChannelsUnread
	}
	// A queued /new is itself an ordered barrier. Inputs behind it take the
	// generation at their head until they have pinned an execution checkpoint.
	topic, exists := c.threadTopic(binding)
	if len(row.Checkpoint) == 0 && exists && topic.Generation >= binding.generation {
		binding.generation = topic.Generation
	}
	current := c.bindingCurrent(binding)
	channelCurrent := c.bindings.generation(binding.channel) == binding.channelGeneration
	c.mu.Unlock()
	if !current {
		d.result = &channelDeliveryResult{state: assistantwire.ChannelFailed}
		if channelCurrent {
			d.result.notice = i18n.T(s.botLang(ctx), "http-status.unavailable")
		}
	}
	if d.result == nil {
		call, cancel := context.WithTimeout(ctx, 3*time.Minute)
		run, err := s.executeChannelAdmission(call, binding, d)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err() // shutdown leaves the last committed checkpoint for the next process
		}
		var retry channelDeliveryRetry
		if errors.As(err, &retry) {
			return retry.error
		}
		if errors.Is(err, errChannelAdmissionChanged) {
			return err
		}
		d.result = &channelDeliveryResult{state: assistantwire.ChannelDelivered, run: run, notice: d.notice}
		if err != nil {
			s.logf("channels: admission %d: %v", d.sequence, err)
			d.result.state = assistantwire.ChannelFailed
			if d.result.notice == "" {
				if errors.Is(err, errChannelExecutionUnconfirmed) {
					d.result.notice = i18n.T(s.botLang(ctx), "hub-assistant_channels.send_in_doubt")
				} else {
					d.result.notice = channelFailureNotice(s.botLang(ctx), err)
				}
			}
		}
		// /new can have advanced the generation while executing this receipt.
		binding.generation = max(binding.generation, d.row.Generation)
	}
	return s.finishChannelAdmission(ctx, binding, d)
}

func (s *Service) executeChannelAdmission(ctx context.Context, binding threadBindingRef, d *channelDelivery) (*channel.Run, error) {
	if turn := d.checkpoint.Turn; turn != nil {
		return s.dispatchChannelTurn(ctx, binding, turn, true)
	}
	if d.checkpoint.SingleUse {
		// An old node or a single-use owner action has no replayable receipt.
		return nil, errChannelExecutionUnconfirmed
	}
	var payload channelAdmissionPayload
	if err := json.Unmarshal(d.row.Payload, &payload); err != nil {
		return nil, err
	}
	return s.receiveChannelMessage(ctx, binding, payload.Message, payload.Action, d)
}

func (s *Service) checkpointChannelDelivery(ctx context.Context, binding threadBindingRef, d *channelDelivery, checkpoint channelDeliveryCheckpoint) error {
	s.chans.mu.Lock()
	defer s.chans.mu.Unlock()
	if !s.chans.bindingCurrent(binding) {
		return errChannelAdmissionChanged
	}
	return s.writeChannelCheckpointLocked(ctx, d, binding.generation, checkpoint, nil)
}

func (s *Service) writeChannelCheckpointLocked(ctx context.Context, d *channelDelivery, generation uint64, checkpoint channelDeliveryCheckpoint, settings map[string]any) error {
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		return err
	}
	next := d.row
	next.Generation, next.Checkpoint = generation, raw
	if err := writeChannelAdmission(ctx, d, next, settings); err != nil {
		return err
	}
	d.checkpoint = checkpoint
	return nil
}

func writeChannelAdmission(ctx context.Context, d *channelDelivery, next db.ChannelAdmission, settings map[string]any) error {
	saved, err := d.store.UpdateChannelAdmission(ctx, next, settings)
	if err != nil {
		// Check a lost COMMIT response before applying another transition or
		// letting the in-memory projection fall behind its committed generation.
		check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		row, readErr := d.store.ChannelAdmission(check, next.Seq)
		cancel()
		if readErr != nil || row.Revision != next.Revision+1 || row.State != next.State ||
			row.Generation != next.Generation || !bytes.Equal(row.Checkpoint, next.Checkpoint) {
			return channelDeliveryRetry{err}
		}
		saved = true
	}
	if !saved {
		return errChannelAdmissionChanged
	}
	next.Revision++
	d.row = next
	return nil
}

// applyChannelRouteCommand commits the preference and the consumed command
// together. The same input can resume its trailing text after a crash.
func (s *Service) applyChannelRouteCommand(ctx context.Context, r *threadBindingRef, d *channelDelivery, target string) error {
	if d.checkpoint.RouteChanged {
		return nil
	}
	c := &s.chans
	if !r.isThread() || target != channel.TargetNew {
		c.routingMu.Lock()
		defer c.routingMu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.bindingCurrent(*r) {
		return errChannelAdmissionChanged
	}
	p, generation := c.prefsForUpdate(r.channel), r.generation
	if r.isThread() && target == channel.TargetNew {
		var ok bool
		p, generation, ok = c.resetThreadPrefs(*r)
		if !ok {
			return errChannelAdmissionChanged
		}
	} else {
		p.Target = &channel.Target{Kind: target}
	}
	prefs := c.prefsWith(r.channel, p)
	checkpoint := d.checkpoint
	checkpoint.RouteChanged = true
	if err := s.writeChannelCheckpointLocked(ctx, d, generation, checkpoint, map[string]any{channelsKey: prefs}); err != nil {
		// A lost COMMIT response can leave the in-memory generation behind.
		c.loaded = false
		return err
	}
	c.prefs = prefs
	r.generation = generation
	return nil
}

func (s *Service) finishChannelAdmission(ctx context.Context, binding threadBindingRef, d *channelDelivery) error {
	run, folded, gone, err := s.commitChannelAdmission(ctx, binding, d)
	if err != nil {
		return err
	}
	if run != nil {
		s.followChannelRun(run, folded, gone)
	}
	if d.result.notice != "" {
		// A failed outbound notice remains retriable with the same provider ref.
		noticeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		s.sweepChannelAdmissionNotices(noticeCtx, d.store)
	}
	return nil
}

func (s *Service) commitChannelAdmission(ctx context.Context, binding threadBindingRef, d *channelDelivery) (*channel.Run, []*channel.Run, map[string]*chanLive, error) {
	c := &s.chans
	turn := d.checkpoint.Turn
	saveTarget := !binding.isThread() && turn != nil && turn.Start != nil && !turn.Start.Main
	if saveTarget && d.result.state == assistantwire.ChannelDelivered && d.result.run != nil {
		c.routingMu.Lock()
		defer c.routingMu.Unlock()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loaded || !c.stLoaded {
		return nil, nil, nil, errChannelsUnread
	}
	next := d.row
	next.Generation = binding.generation
	next.State, next.Notice, next.Checkpoint = d.result.state, d.result.notice, nil
	if !c.bindingCurrent(binding) {
		next.State = assistantwire.ChannelFailed
		if c.bindings.generation(binding.channel) != binding.channelGeneration {
			next.Notice = ""
		}
	}
	var settings map[string]any
	var prefs map[string]*channelPrefs
	var folded []*channel.Run
	var run *channel.Run
	var state channelsState
	if next.State == assistantwire.ChannelDelivered && d.result.run != nil {
		// Folding changes the staged run. Keep the dispatch result for a retry.
		stagedRun := *d.result.run
		run = &stagedRun
		state = c.st
		state.Runs, folded = c.foldChannelRun(run)
		settings = map[string]any{channelsStateKey: state}
		if binding.isThread() {
			p, _ := c.refreshedThreadPrefs(binding, run.MachineID, run.SessionID)
			prefs = c.prefsWith(binding.channel, p)
		} else if saveTarget {
			p := c.prefsForUpdate(binding.channel)
			p.Target = &channel.Target{Kind: channel.TargetConversation, MachineID: run.MachineID, SessionID: run.SessionID}
			prefs = c.prefsWith(binding.channel, p)
		}
		if prefs != nil {
			settings[channelsKey] = prefs
		}
	}
	write, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := writeChannelAdmission(write, d, next, settings)
	cancel()
	if err != nil {
		return nil, nil, nil, err
	}
	var gone map[string]*chanLive
	if run != nil {
		c.st = state
		gone = c.detachFoldedChannelRuns(folded)
	}
	if prefs != nil {
		c.prefs = prefs
	}
	return run, folded, gone, nil
}

type preparedChannelTurn struct {
	Run   channel.Run       `json:"run"`
	Start *channelFirstTurn `json:"start,omitempty"`
	Send  map[string]any    `json:"send,omitempty"`
}

type channelFirstTurn struct {
	Text    string        `json:"text"`
	Images  []proto.Image `json:"images,omitempty"`
	Main    bool          `json:"main,omitempty"`
	Public  bool          `json:"public,omitempty"`
	Purpose string        `json:"purpose,omitempty"`
	// Epoch is the connected node's receipt lifetime. An older node can be
	// called once, but its lost reply cannot authorize another start.
	Epoch string                       `json:"epoch,omitempty"`
	ID    assistantwire.ChannelStartID `json:"id,omitempty"`
}

type channelStartKey struct{}

type channelStartAttempt struct {
	machine, epoch string
	id             assistantwire.ChannelStartID
}

func (s *Service) prepareChannelFirstTurn(ctx context.Context, machine string, turn *channelFirstTurn) error {
	var res assistantwire.ChannelStartResult
	err := s.call(ctx, machine, assistantwire.DeviceChannelStart, map[string]any{}, &res)
	var re *rpc.Error
	if err != nil && (errors.As(err, &re) && re.Code == "unknown_method" ||
		err.Error() == "unknown method "+assistantwire.DeviceChannelStart) {
		turn.ID = assistantwire.ChannelStartID(newGuestSessionID())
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

func (s *Service) dispatchChannelTurn(ctx context.Context, binding threadBindingRef, turn *preparedChannelTurn, replay bool) (*channel.Run, error) {
	run := turn.Run
	if !s.threadBindingCurrent(binding) {
		return nil, errChannelAdmissionChanged
	}
	if start := turn.Start; start != nil {
		if replay && start.Epoch == "" {
			return nil, errChannelExecutionUnconfirmed
		}
		if start.ID != "" {
			ctx = context.WithValue(ctx, channelStartKey{}, channelStartAttempt{machine: run.MachineID, epoch: start.Epoch, id: start.ID})
		}
		sess, err := s.Start(ctx, StartParams{Text: start.Text, Images: start.Images, Main: start.Main, MachineID: run.MachineID,
			Purpose: start.Purpose, Origin: OriginChannel, OriginRef: binding.channel, Public: start.Public})
		if err != nil {
			if start.Epoch != "" && startResultUnknown(err) && time.Since(run.Started) < channel.QueuedMost {
				return nil, channelDeliveryRetry{err}
			}
			if channelDispatchUncertain(err) {
				return nil, fmt.Errorf("%w: %w", errChannelExecutionUnconfirmed, err)
			}
			return nil, fmt.Errorf("%s%w", i18n.T(s.botLang(ctx), "assistant-channels_plugin.not_started"), err)
		}
		if sess.SessionID == "" {
			return nil, errChannelExecutionUnconfirmed
		}
		run.MachineID, run.SessionID, run.Probe, run.Head = sess.MachineID, sess.SessionID, "", true
	} else {
		err := s.sendOnce(ctx, run.MachineID, turn.Send)
		if err != nil {
			uncertain := channelDispatchUncertain(err)
			if !uncertain && !replay {
				return nil, err
			}
			var receipt proto.SessionEchoStatus
			echo := proto.SessionEchoParams{SessionID: wireids.SessionID(run.SessionID), ClientMsgID: wireids.ClientMsgID(run.MsgIDs[0])}
			if probe := s.call(ctx, run.MachineID, proto.MethodSessionEchoStatus, echo, &receipt); probe != nil || receipt.State != proto.EchoSeen {
				if uncertain && time.Since(run.Started) < channel.QueuedMost {
					return nil, channelDeliveryRetry{err}
				}
				if uncertain {
					return nil, fmt.Errorf("%w: %w", errChannelExecutionUnconfirmed, err)
				}
				return nil, err
			}
		}
	}
	return &run, nil
}

func channelDispatchUncertain(err error) bool {
	var re *rpc.Error
	return sendUnknown(err) || startResultUnknown(err) ||
		errors.As(err, &re) && (re.Code == assistantwire.CodeChannelStartEpoch || re.Code == assistantwire.CodeChannelSendInDoubt)
}
