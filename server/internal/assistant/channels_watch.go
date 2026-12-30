package assistant

import (
	"context"
	"slices"
	"time"

	channelbook "github.com/nwverse/persona/server/internal/assistant/conversation/channels"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// watchChannelRun follows a run until it is answered: the conversation's items come to the assistant (followed), for
// the progress shown meanwhile.
func (s *Service) watchChannelRun(t *channelbook.Turn) {
	ctx := context.Background()
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	removed := s.machineRemoved(cctx, t.Machine())
	cancel()
	if !t.Watch() {
		return // already watched, or ownership changed before this goroutine started
	}
	if removed {
		// The machine was removed: nothing will answer it. The run ends like any other, so the owner is told and the
		// message's reaction changes, rather than left on "OnIt" with no word. An answer that did not go out is tried
		// again (finishChannelRun gives up after channelAnswerTries and ends the run all the same).
		s.logf("channels: %s: its machine was removed", t.ID())
		res := &channel.Result{Note: i18n.T(s.botLang(ctx), "assistant-channels_runs.machine_gone"), End: channel.EndGone}
		for {
			s.finishChannelRun(t, res)
			select {
			case <-t.Done():
				return
			case <-time.After(channelGoneRetry):
			}
		}
	}
	fctx, fcancel := context.WithTimeout(ctx, 10*time.Second) // a node that never answers does not hold the watcher
	s.followSession(fctx, t.Machine(), t.Session())
	fcancel()
	defer s.unfollowSession(t.Machine(), t.Session())
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-t.Done():
			return
		case <-tick.C:
		}
		if st, dropped := t.Dropped(); dropped { // unbound, folded into a later message
			if a, ok := st.(interface{ Abort() }); ok {
				a.Abort() // the sink's own work for the run (the Feishu agent message's worker)
			}
			return
		}
		s.retryFollow(t.Machine(), t.Session())
		s.checkChannelRun(t.ID())
		s.channelProgressTick(t.ID())
	}
}

// sessionNow is a conversation as the hub lists it now; an error when the hub could not be asked.
func (s *Service) sessionNow(ctx context.Context, machine, session string) (proto.Session, bool, error) {
	var res struct {
		Session proto.Session `json:"session"`
		OK      bool          `json:"ok"`
	}
	if err := s.call(ctx, machine, DeviceSessionGet, map[string]any{"session_id": session}, &res); err != nil {
		return proto.Session{}, false, err
	}
	return res.Session, res.OK, nil
}

// channelProgressTick shows a run's progress when it is due: the progress message after a few seconds and then every
// few, "typing" again every few seconds.
func (s *Service) channelProgressTick(id string) {
	t, ok := s.channels().Turn(id)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sink, _ := s.sinkFor(ctx, t.Channel())
	r := t.Run()
	ps, draws := sink.(channelProgress)
	if draws = draws && ps.draws(ctx, &r); draws {
		s.showChannelProgress(ctx, t, r, ps)
		return
	}
	ts, ok := sink.(channelTyping)
	if !ok {
		return
	}
	if r = t.Run(); r.ReceiptPending {
		s.tellUnconfirmed(ctx, t, ts)
		return
	}
	now, due := t.TypingDue()
	if !due {
		return
	}
	if r.Held {
		if sess, _, err := s.sessionNow(ctx, t.Machine(), t.Session()); err != nil || !channel.Working(sess) {
			return
		}
	}
	t.Typed(now)
	ts.typing(ctx, true)
}

// tellUnconfirmed tells the owner once that their message's receipt is still looked for. The note has its own
// idempotency key: the eventual answer still uses the original reply destination and answer key.
func (s *Service) tellUnconfirmed(ctx context.Context, t *channelbook.Turn, ts channelTyping) {
	release, ok := t.TryProgress()
	if !ok {
		return
	}
	defer release()
	replyTo, stopTyping, due := t.UnconfirmedDue()
	if !due {
		return
	}
	if stopTyping {
		ts.typing(ctx, false)
	}
	err := s.channelSend(ctx, t.Channel(), t.ID()+":pending", i18n.T(s.botLang(ctx), "assistant-channels_runs.checking"), channel.OutNote, replyTo)
	t.Told(err == nil)
}

func (s *Service) showChannelProgress(ctx context.Context, t *channelbook.Turn, r channel.Run, ps channelProgress) {
	pending := r.ReceiptPending
	release, ok := t.TryProgress()
	if !ok {
		return
	}
	defer release()
	r = t.Run()
	card := r.Ext["card"]+r.Ext["cot"] != ""
	after, idle := channel.ProgressAfter, channel.ProgressIdle
	if pa, ok := ps.(interface {
		progressAfter(*channel.Run) time.Duration
	}); ok {
		after = pa.progressAfter(&r)
	}
	if pi, ok := ps.(interface{ progressIdle() time.Duration }); ok {
		idle = pi.progressIdle()
	}
	// A new message gets its card before the turn is seen working (it may wait behind another turn, or be starting);
	// a held run only once its background work starts a turn.
	if !card && r.Held {
		sess, _, err := s.sessionNow(ctx, t.Machine(), t.Session())
		if err != nil || !channel.Working(sess) {
			return // nothing going on to show (a held run waiting on its background work)
		}
	}
	if !pending {
		s.locateRun(ctx, t)
		r = t.Run() // that read took a while
	}
	shown, due := t.ShowDue(card, r.WaitFrom(), after, idle)
	if !due {
		return
	}
	shown.Visit(func(took time.Duration, steps []string, words string) { ps.progress(ctx, &r, took, steps, words) })
}

// SessionItems is session.items: new items of a conversation the runs follow; they note the steps.
func (s *Service) SessionItems(ctx context.Context, p SessionItems) {
	s.taskStageItems(ctx, p)
	s.viewsComp().RegisterInlineViews(ctx, p)
	for _, id := range s.channels().Arrived(s.botLang(ctx), p.MachineID, p.SessionID, p.Items) {
		s.finishUnrelatedChannelRun(id)
	}
}

// locateRun looks for a run's message in the conversation when the followed items have not shown it: one page after
// Base, every few seconds, falling back to an exact client_msg_id scan from seq 0 if the transcript history changed or
// shrank below Base.
func (s *Service) locateRun(ctx context.Context, t *channelbook.Turn) {
	l := s.botLang(ctx)
	r, due := t.LocateDue()
	if !due {
		return
	}
	var res struct {
		Items   []proto.Item `json:"items"`
		ToSeq   int          `json:"to_seq"`
		History string       `json:"history"`
	}
	if s.call(ctx, r.MachineID, DeviceSessionItems, map[string]any{"session_id": r.SessionID, "after_seq": r.Base, "lazy_images": true}, &res) != nil {
		return
	}
	if t.Read(l, res.Items) || r.Base <= 0 || len(r.MsgIDs) == 0 {
		return
	}
	historyChanged := r.BaseHistory != "" && res.History != "" && res.History != r.BaseHistory
	shrunk := res.ToSeq > 0 && res.ToSeq < r.Base
	if !historyChanged && !shrunk {
		return
	}
	if located := channel.LocateItemsByMsgID(ctx, s.transcript(&r), r.MsgIDs); len(located) > 0 {
		t.ReadNamed(l, located)
	}
}

// SessionDelta is the text a followed conversation writes now.
func (s *Service) SessionDelta(_ context.Context, p SessionDelta) {
	s.channels().Writing(p.MachineID, p.SessionID, p.Text)
}

// followSession has the hub send on a conversation's items and the text it writes (session.follow), once for every
// run on it; unfollowSession is the other end.
func (s *Service) followSession(ctx context.Context, machine, session string) {
	if s.channels().Follow(machine, session) {
		s.askFollow(ctx, machine, session)
	}
}

// followRetryEvery is how long a run's watcher waits before it asks again for a follow that failed.
var followRetryEvery = 30 * time.Second

// askFollow asks for session.follow; when it fails, a run's watcher asks again later (retryFollow): nothing else does
// while the node stays connected, and a machine not known yet is not followed again when it connects.
func (s *Service) askFollow(ctx context.Context, machine, session string) {
	err := s.call(ctx, machine, DeviceSessionFollow, map[string]any{"session_id": session}, nil)
	if err != nil {
		s.logf("channels: follow %s: %v", short(session), err)
	}
	s.channels().FollowAsked(machine, session, err != nil, followRetryEvery)
}

// retryFollow asks again for a follow of the run's conversation that failed, once it is due. The caller is a run's
// watcher, so the conversation stays followed by it while the call is out.
func (s *Service) retryFollow(machine, session string) {
	if !s.channels().FollowRetryDue(machine, session) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	s.askFollow(ctx, machine, session)
}

func (s *Service) unfollowSession(machine, session string) {
	if s.channels().Unfollow(machine, session) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.call(ctx, machine, DeviceSessionUnfollow, map[string]any{"session_id": session}, nil)
	}
}

// deviceKnown: the hub has machine id (an error: it could not be asked).
func (s *Service) deviceKnown(ctx context.Context, id string) (Device, bool, error) {
	var res struct {
		Devices []Device `json:"devices"`
	}
	if err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &res); err != nil {
		return Device{}, false, err
	}
	for _, d := range res.Devices {
		if d.ID == id {
			return d, true, nil
		}
	}
	return Device{}, false, nil
}

// channelGoneRetry is how soon the answer of a run whose machine was removed is tried again when it did not go out.
var channelGoneRetry = time.Second

// machineRemoved: the hub says machine id is not one of its machines any more. Only when its list is complete (the
// manager reported the machines, the pending computers were read) and the id is not one it keeps out of it (waiting
// to be confirmed, leaving, absorbed by another entry); an older hub, a list it could not give, or any doubt: false,
// and the run is watched as an offline one is.
func (s *Service) machineRemoved(ctx context.Context, id string) bool {
	var res struct {
		Devices  []Device `json:"devices"`
		Complete bool     `json:"complete"`
		Others   []string `json:"others"`
	}
	if err := s.call(ctx, DeviceAll, DeviceDevicesList, map[string]any{}, &res); err != nil || !res.Complete {
		return false
	}
	if slices.Contains(res.Others, id) {
		return false
	}
	return !slices.ContainsFunc(res.Devices, func(d Device) bool { return d.ID == id })
}
