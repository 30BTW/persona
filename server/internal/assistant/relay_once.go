package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Every try carries the same once_id. The node keeps it for ten minutes or until restart (sentLog).
// The queue also saves the start of a try before sending and checks the transcript when the outcome is in doubt.
// A line can appear late even after a successful read, so both a miss and a read error get another look.
const (
	relayCheckWait = 15 * time.Second
	relayLookGap   = 10 * time.Second
	relayLookLimit = 3

	relayDeliveryQueuedMidAfter  = time.Minute
	relayDeliveryQueuedMidGap    = 30 * time.Second
	relayDeliveryQueuedLongAfter = 5 * time.Minute
	relayDeliveryQueuedLongGap   = time.Minute
)

// relayDeliveryQueuedMaxWait bounds how long a relay accepted with queued:true waits for its transcript item
// before releasing DeliveryQueued back to staleness recheck and bounded confirmation/retirement.
var relayDeliveryQueuedMaxWait = 10 * time.Minute

// supervisionConfirmRetryLimit bounds how many transcript-confirmation failure cycles an unconfirmed supervision
// relay undergoes before retiring the stuck queue head so newer supervision can deliver. The notice goes to another
// conversation (reportSupervisionUnconfirmed); it is not an owner push.
var supervisionConfirmRetryLimit = 3

// supervisionConfirmDelays bounds brief post-send settle re-checks for a successful supervision RPC whose
// runtime flushes transcript items asynchronously or coalesced a concurrent pre-send snapshot.
var supervisionConfirmDelays = []time.Duration{
	150 * time.Millisecond,
	350 * time.Millisecond,
	500 * time.Millisecond,
}

// relayMsgID is the once_id every try of message msg to conversation to goes under: made from the message, so
// the same after the manager restarts and for messages queued before ids existed, and different for any other one.
// A detached continuation's text may change when its grant is consumed; its occurrence metadata, not that text,
// identifies the delivery. relayLocked pins the old text hash on pre-upgrade queued continuations.
func relayMsgID(to string, msg relayMsg) string {
	if msg.OnceID != "" {
		return msg.OnceID
	}
	text := msg.Text
	if msg.Continuation {
		text = "continuation\x00" + msg.ContinuationDigest
	}
	return relayMsgIDText(to, msg, text)
}

// legacyRelayMsgID is the identity used before continuation text became
// non-identifying. It is retained only when loading an existing queue.
func legacyRelayMsgID(to string, msg relayMsg) string {
	return relayMsgIDText(to, msg, msg.Text)
}

// sameLegacyContinuationRelay recognizes the journal occurrence of a queued
// pre-upgrade continuation even after its retry text becomes a no-retry notice.
// Its pinned OnceID deliberately remains the old text hash, so comparing only
// the newly computed ID would append the same journal result again.
func sameLegacyContinuationRelay(a, b relayMsg) bool {
	return a.Continuation && b.Continuation && a.ContinuationDigest == "" && b.ContinuationDigest == "" &&
		a.From == b.From && a.Tool == b.Tool && a.State == b.State && a.At.Equal(b.At)
}

func relayMsgIDText(to string, msg relayMsg, text string) string {
	h := sha256.New()
	for _, part := range []string{to, msg.From, msg.Tool, msg.State, msg.At.UTC().Format(time.RFC3339Nano), text} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return "relay-" + hex.EncodeToString(h.Sum(nil)[:12])
}

// relayInDoubt: the send may have gone in though no answer said so — the time ran out, or the link dropped while it
// went. A refusal (the conversation is gone, its launcher cannot start) and an explicit not-sent / not-written
// transport error are no doubt: nothing went in.
func relayInDoubt(err error) bool {
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) {
		return false
	}
	return replyInDoubt(err) || errors.Is(err, rpc.ErrClosed)
}

// relayClockSlack is how much earlier than a try a line may say it was written and still be the try's: the node's
// clock against the manager's.
const relayClockSlack = 30 * time.Second

// relayWords is a line's or a relay's own words: its context blocks left out.
func relayWords(s string) string {
	return strings.TrimSpace(compat.StripContextBlocks(s, "", true))
}

// relayArrived checks the latest turns for the relay's text and source since the first try that may have gone in.
// It bypasses the manager's database history cache on the active source so freshly written turns are visible before
// debounced session revision updates arrive. An error means the transcript could not be read. A successful read
// without a match can still miss a late write.
func (s *Service) relayArrived(machine, to string, msg relayMsg) (bool, error) {
	text := strings.TrimSpace(relayDeliveryText(msg, s.quoteWords(context.Background(), msg.Quote)))
	want := relayWords(text)
	approvalResult := msg.Tool == askAnswerTool && strings.HasPrefix(msg.From, approvalResultFrom)
	if approvalResult {
		want = relayWords(msg.Text)
	}
	ctx, cancel := context.WithTimeout(withLiveHistoryRead(context.Background()), relayCheckWait)
	defer cancel()
	var res struct {
		Items []proto.Item `json:"items"`
	}
	if err := s.call(ctx, machine, DeviceSessionItems, map[string]any{"session_id": to, "turns": 3, "lazy_images": true}, &res); err != nil {
		return false, err
	}
	fromConversation := msg.Tool == "conversation_send" || msg.Tool == "conversation_new"
	var onceID string
	if want == "" {
		onceID = relayMsgID(to, msg)
	}
	for _, it := range res.Items {
		if it.Role != "user" || it.Kind != proto.KindText {
			continue
		}
		if !it.TS.IsZero() && it.TS.Before(msg.TriedAt.Add(-relayClockSlack)) {
			continue
		}
		// New supervision sends carry a delivery ID. A different attempt
		// with the same rendered words cannot confirm this one.
		// Item.Queued is a Claude Code queued_command absorbed mid-turn: the prompt is already in the
		// transcript, so a matching relay id is delivery. It is not the RPC queued:true flag, which has
		// no transcript item yet and never reaches this comparison (#19292).
		markedSupervision := msg.holdsSupervisionTurn() && prompts.RelayMessageID(it.Text) != ""
		if msg.TodoDeliveryID != "" || markedSupervision {
			if prompts.RelayMessageID(it.Text) == relayMsgID(to, msg) {
				return true, nil
			}
			continue
		}
		if fromConversation {
			if src := prompts.ItemSource(it); src == nil || src.Kind != proto.SourceConversation || src.ConversationID != msg.From {
				continue
			}
		}
		if strings.Contains(it.Text, `"expand_event":{"id":"`+eventIDPrefix) &&
			prompts.RelayMessageID(it.Text) == relayMsgID(to, msg) {
			return true, nil // An event summary carries the original delivery identity.
		}
		if want == "" {
			if id := prompts.RelayMessageID(it.Text); id != "" {
				if id == onceID && it.ClientMsgID == "" {
					return true, nil
				}
				continue
			}
			// A relay sent before ids were kept in the transcript must match its rendered context.
			if text == "" || !strings.HasSuffix(strings.TrimSpace(it.Text), text) {
				continue
			}
		}
		got := relayWords(it.Text)
		if approvalResult {
			if it.From != "" || prompts.UserAuthoredContext(it.Text) ||
				it.ClientMsgID != "" && it.ClientMsgID != proto.SegmentOnceIDPrefix+relayMsgID(to, msg) {
				continue
			}
			got = strings.TrimSpace(prompts.ApprovalResultBody(got))
		}
		if got != want {
			continue
		}
		return true, nil
	}
	return false, nil
}

// errSupervisionRelayUnconfirmed marks a supervision send whose RPC returned without a matching user item in the
// destination transcript. It is not a refusal; the caller persists the relay with its attempt state for reconciliation.
var errSupervisionRelayUnconfirmed = errors.New("supervision send not confirmed in transcript")

// errSupervisionConfirmExhausted marks a queued supervision relay that exhausted supervisionConfirmRetryLimit
// transcript-confirmation cycles without matching in the destination transcript.
var errSupervisionConfirmExhausted = errors.New("supervision send unconfirmed after retry limit")

func (msg relayMsg) deliveryQueuedSince() time.Time {
	switch {
	case !msg.TriedAt.IsZero():
		return msg.TriedAt
	case !msg.DoubtedAt.IsZero():
		return msg.DoubtedAt
	case !msg.QueuedAt.IsZero():
		return msg.QueuedAt
	default:
		return msg.At
	}
}

func (msg relayMsg) deliveryQueuedElapsed(now time.Time) time.Duration {
	since := msg.deliveryQueuedSince()
	if since.IsZero() {
		return max(relayDeliveryQueuedMaxWait, 0)
	}
	if elapsed := now.Sub(since); elapsed > 0 {
		return elapsed
	}
	return 0
}

func (msg relayMsg) deliveryQueuedExpired(now time.Time) bool {
	if relayDeliveryQueuedMaxWait <= 0 {
		return true
	}
	since := msg.deliveryQueuedSince()
	return since.IsZero() || now.Sub(since) >= relayDeliveryQueuedMaxWait
}

func relayDeliveryQueuedGap(elapsed time.Duration) time.Duration {
	gap := relayLookGap
	switch {
	case elapsed >= relayDeliveryQueuedLongAfter:
		gap = max(relayLookGap, relayDeliveryQueuedLongGap)
	case elapsed >= relayDeliveryQueuedMidAfter:
		gap = max(relayLookGap, relayDeliveryQueuedMidGap)
	}
	if relayDeliveryQueuedMaxWait > 0 {
		if remaining := relayDeliveryQueuedMaxWait - elapsed; remaining > 0 && remaining < gap {
			gap = max(remaining, relayLookGap)
		}
	}
	return gap
}

// lookForRelay notes a match as delivered. Otherwise it advances the relay's look schedule and returns the wait
// before the next transcript check.
func (s *Service) lookForRelay(machine, to string, msg *relayMsg) (bool, time.Duration) {
	landed, err := s.relayArrived(machine, to, *msg)
	if landed && s.confirmTodoRelay(context.Background(), *msg) {
		s.logf("relay to %s: transcript confirmed a try in doubt; queue retirement pending", short(to))
		s.relayDelivered(context.Background(), to, *msg)
		return true, 0
	}
	if err != nil {
		s.logf("relay to %s: transcript check failed: %v", short(to), err)
	}
	now := time.Now().UTC()
	if msg.DeliveryQueued {
		if !msg.deliveryQueuedExpired(now) {
			// The downstream queue owns this exact attempt. Recheck its transcript with bounded backoff without
			// resending or spending the unconfirmed-delivery budget while it waits for execution.
			wait := relayDeliveryQueuedGap(msg.deliveryQueuedElapsed(now))
			msg.LookAfter = now.Add(wait)
			return false, wait
		}
		elapsed := msg.deliveryQueuedElapsed(now).Truncate(time.Second)
		s.logf("relay to %s: queued delivery unconfirmed after %s; releasing queued wait", short(to), elapsed)
		msg.DeliveryQueued = false
	}
	msg.Looks = min(msg.Looks+1, relayLookLimit)
	msg.LookAfter = now.Add(relayLookGap)
	return false, relayLookGap
}

// confirmSupervisionRelay checks the destination transcript after a supervision send, including a successful RPC
// return (#12567). Delivery is completed only once the rendered supervision user item is confirmed present.
func (s *Service) confirmSupervisionRelay(ctx context.Context, machine, to string, msg *relayMsg, res superviseRoundReply, round, inDoubt bool) (bool, time.Duration) {
	check := func() (bool, error) {
		landed, err := s.relayArrived(machine, to, *msg)
		if !landed && err == nil && res.SessionID != "" && res.SessionID != to {
			landed, err = s.relayArrived(machine, res.SessionID, *msg)
		}
		return landed, err
	}
	landed, err := check()
	if !landed && err == nil && !inDoubt && !res.Queued && !msg.DeliveryQueued {
		for _, wait := range supervisionConfirmDelays {
			if wait > 0 {
				t := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					t.Stop()
					err = ctx.Err()
				case <-t.C:
				}
				if err != nil {
					break
				}
			}
			landed, err = check()
			if landed || err != nil {
				break
			}
		}
	}
	if landed && s.confirmTodoRelay(ctx, *msg) {
		if inDoubt {
			s.logf("relay to %s: transcript confirmed a try in doubt; queue retirement pending", short(to))
		}
		if !inDoubt && round {
			s.superviseRoundAnswered(to, res)
		}
		s.relayDelivered(ctx, to, *msg)
		return true, 0
	}
	if err != nil {
		s.logf("relay to %s: transcript check failed: %v", short(to), err)
	}
	now := time.Now().UTC()
	if (res.Queued || msg.DeliveryQueued) && !msg.deliveryQueuedExpired(now) {
		msg.DeliveryQueued = true
		wait := relayDeliveryQueuedGap(msg.deliveryQueuedElapsed(now))
		msg.LookAfter = now.Add(wait)
		if err == nil && !inDoubt {
			s.logf("relay to %s: supervision send accepted for later delivery; waiting for its transcript item", short(to))
		}
		return false, wait
	}
	if res.Queued || msg.DeliveryQueued {
		msg.DeliveryQueued = false
		s.logf("relay to %s: queued supervision delivery exceeded %s wait limit; resuming bounded confirmation", short(to), relayDeliveryQueuedMaxWait)
	} else if err == nil && !inDoubt {
		s.logf("relay to %s: supervision send returned without a transcript item; waiting to confirm", short(to))
	}
	msg.Looks = min(msg.Looks+1, relayLookLimit)
	msg.LookAfter = now.Add(relayLookGap)
	return false, relayLookGap
}

func (s *Service) noteDoubt(to string, msg relayMsg, tried time.Time) {
	b := &s.relays
	b.mu.Lock()
	if b.doubted == nil {
		b.doubted = map[string]time.Time{}
	}
	id := relayMsgID(to, msg)
	if _, ok := b.doubted[id]; !ok {
		b.doubted[id] = tried
	}
	b.mu.Unlock()
}

func (s *Service) recordQueuedDoubt(to string, msg *relayMsg) {
	b := &s.relays
	b.mu.Lock()
	if b.doubted == nil {
		b.doubted = map[string]time.Time{}
	}
	id := relayMsgID(to, *msg)
	triedAt, ok := b.doubted[id]
	if !ok {
		triedAt = msg.TriedAt
		if !msg.DoubtedAt.IsZero() {
			triedAt = msg.DoubtedAt
		}
		b.doubted[id] = triedAt
	}
	if msg.holdsSupervisionTurn() {
		msg.DoubtedAt = triedAt
		// Keep the doubt with the durable queue head too. A restart loses b.doubted, and a confirmation may rewrite
		// the head's signals while this send is in flight; neither may turn a late-visible original into a replay (#5732).
		q := b.st.Queue[to]
		for i := range q {
			if relayMsgID(to, q[i]) != id {
				continue
			}
			if q[i].DoubtedAt.IsZero() {
				q[i].DoubtedAt = triedAt
			}
			q[i].Looks, q[i].LookAfter, q[i].ConfirmFails = msg.Looks, msg.LookAfter, msg.ConfirmFails
			q[i].DeliveryQueued = msg.DeliveryQueued
			b.st.Queue[to] = q
			s.saveRelayBestEffortLocked()
			break
		}
	}
	b.mu.Unlock()
}

// tryDirectRelay carries an immediate try's start into the queue if the send ends in doubt. Supervision sends always
// confirm their user item in the destination transcript before completing delivery (#12567).
func (s *Service) tryDirectRelay(ctx context.Context, machine, to string, msg *relayMsg) error {
	tried := time.Now().UTC()
	if msg.Tool != superviseTool {
		res, err := s.deliverRelayWithReply(ctx, machine, to, *msg)
		if err == nil && res.Queued && msg.standalonePermission() {
			msg.TriedAt = tried
			msg.DeliveryQueued = true
			msg.DoubtedAt = tried
			s.noteDoubt(to, *msg, tried)
			s.deferSupervisionHoldLease(to, res.holdLease, true)
			return errSupervisionRelayUnconfirmed
		}
		if relayInDoubt(err) {
			msg.TriedAt = tried
			if msg.standalonePermission() && !res.holdLease.at.IsZero() {
				s.deferSupervisionHoldLease(to, res.holdLease, false)
			}
		}
		return err
	}
	if msg.OnceID == "" {
		msg.OnceID = relayMsgID(to, *msg)
	}
	res, round, err := s.sendRelay(ctx, machine, to, *msg)
	if err != nil && !relayInDoubt(err) {
		return err
	}
	msg.TriedAt = tried
	if confirmed, _ := s.confirmSupervisionRelay(ctx, machine, to, msg, res, round, err != nil); confirmed {
		return nil
	}
	msg.DoubtedAt = tried
	s.noteDoubt(to, *msg, tried)
	s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
	if err != nil {
		return err
	}
	return errSupervisionRelayUnconfirmed
}

// tryQueuedRelay sends the queue head after reconciliation and updates head to its saved pre-send state.
// A positive wait keeps the returned message queued for another drain.
func (s *Service) tryQueuedRelay(ctx context.Context, machine, to string, head *relayMsg) (relayMsg, time.Duration, error) {
	return s.tryQueuedRelayText(ctx, machine, to, head, *head)
}

// tryQueuedRelayText separates the durable queue identity from the exact text
// sent. A continuation can change to a no-retry notice without making the head
// either unremovable after success or stale after a restart.
func (s *Service) tryQueuedRelayText(ctx context.Context, machine, to string, head *relayMsg, msg relayMsg) (relayMsg, time.Duration, error) {
	queued := *head
	if err := s.noteTodoRelay(ctx, msg, false); err != nil {
		return queued, relayRetryGap, err
	}
	previous := msg
	if msg.TriedAt.IsZero() {
		msg.TriedAt = time.Now().UTC()
	} else {
		// A duplicate relay is less harmful than a lost one when there is no owner to ask. Retry under the same id.
		s.logf("relay to %s: no match after %d transcript checks; trying again", short(to), relayLookLimit)
		s.handoverRetried(msg.Handover) // an answer that went in meanwhile did not answer it (relay_handover.go)
	}
	msg.Looks, msg.LookAfter, msg.DeliveryQueued = 0, time.Time{}, false

	// The draining head is reserved for this try. A manager stopped during the send must find the mark on restart.
	b := &s.relays
	b.mu.Lock()
	q := b.st.Queue[to]
	if !b.loaded || len(q) == 0 || !sameRelayValue(q[0], queued) {
		// A reload can invalidate the selection before the attempt is saved. Let the next drain pick again.
		b.mu.Unlock()
		return queued, relayRetryGap, nil
	}
	q[0] = msg
	err := s.saveRelayLocked()
	if err != nil {
		q[0] = queued
	}
	b.mu.Unlock()
	if err != nil {
		return queued, relayRetryGap, err
	}
	*head = msg
	if msg.Tool != superviseTool {
		res, err := s.deliverRelayWithReply(ctx, machine, to, msg)
		if err == nil && res.Queued && msg.standalonePermission() {
			confirmed, wait := s.confirmSupervisionRelay(ctx, machine, to, &msg, res, false, false)
			if confirmed {
				return msg, 0, nil
			}
			if !msg.DeliveryQueued && (!previous.TriedAt.IsZero() || !previous.DoubtedAt.IsZero()) {
				msg.ConfirmFails++
			}
			if !msg.DeliveryQueued && msg.ConfirmFails >= supervisionConfirmRetryLimit {
				_ = s.rollbackSupervisionHold(context.Background(), to, res.holdLease)
				s.dropPendingSupervisionHold(context.Background(), to, relayMsgID(to, msg))
				return msg, 0, errSupervisionConfirmExhausted
			}
			s.recordQueuedDoubt(to, &msg)
			s.deferSupervisionHoldLease(to, res.holdLease, true)
			return msg, wait, nil
		}
		if !relayInDoubt(err) {
			// A refusal does not add any doubt. Retain the earlier try's mark, if there was one.
			return previous, 0, err
		}
		landed, wait := s.lookForRelay(machine, to, &msg)
		if landed {
			return msg, 0, nil
		}
		s.recordQueuedDoubt(to, &msg)
		if msg.standalonePermission() && !res.holdLease.at.IsZero() {
			s.deferSupervisionHoldLease(to, res.holdLease, false)
		}
		return msg, wait, nil
	}
	res, round, err := s.sendRelay(ctx, machine, to, msg)
	if err != nil && !relayInDoubt(err) {
		// A refusal does not add any doubt. Retain the earlier try's mark, if there was one.
		return previous, 0, err
	}
	confirmed, wait := s.confirmSupervisionRelay(ctx, machine, to, &msg, res, round, err != nil)
	if confirmed {
		return msg, 0, nil
	}
	if !msg.DeliveryQueued && (!previous.TriedAt.IsZero() || !previous.DoubtedAt.IsZero()) {
		msg.ConfirmFails++
	}
	if !msg.DeliveryQueued && msg.ConfirmFails >= supervisionConfirmRetryLimit {
		_ = s.rollbackSupervisionHold(context.Background(), to, res.holdLease)
		s.dropPendingSupervisionHold(context.Background(), to, relayMsgID(to, msg))
		return msg, 0, errSupervisionConfirmExhausted
	}
	s.recordQueuedDoubt(to, &msg)
	s.deferSupervisionHoldLease(to, res.holdLease, res.Queued)
	return msg, wait, nil
}

// relayLanded says whether an earlier try of msg that ended in doubt has gone in since: its line may come after the
// look (relaySettled), and a node restarted in between no longer knows the once_id. Found, it is noted as delivered.
func (s *Service) relayLanded(machine, to string, msg relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	tried, ok := b.doubted[relayMsgID(to, msg)]
	b.mu.Unlock()
	if !ok && !msg.DoubtedAt.IsZero() {
		tried, ok = msg.DoubtedAt, true // the durable head survived a manager restart
	}
	if !ok && msg.Withdrawn && !msg.At.IsZero() {
		// The original send may have landed just before a restart removed the process, after withdrawal but before the
		// queue head was removed. No doubt was recorded for that acknowledged send; its original timestamp still bounds
		// the transcript lookup, so an older identical line is not accepted as this delivery.
		tried, ok = msg.At, true
	}
	if !ok {
		return false
	}
	msg.TriedAt = tried
	landed, err := s.relayArrived(machine, to, msg)
	if err != nil || !landed || !s.confirmTodoRelay(context.Background(), msg) {
		return false
	}
	s.logf("relay to %s: transcript confirmed an earlier try in doubt; queue retirement pending", short(to))
	s.relayDelivered(context.Background(), to, msg)
	s.forgetDoubt(to, msg)
	return true
}

func (s *Service) forgetDoubt(to string, msg relayMsg) {
	b := &s.relays
	b.mu.Lock()
	delete(b.doubted, relayMsgID(to, msg))
	b.mu.Unlock()
}
