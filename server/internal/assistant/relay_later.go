package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/custody/custodyadapt"
	"github.com/nwverse/persona/server/internal/assistant/handoffstats"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	kitoutcome "github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// relayLaterSend is the quiet context reserved before the first node write under a delivery ID (an assistant.send
// once_id or a scoped owner client_msg_id). For assistant.send once_ids, an empty reservation is also stored so a
// retry of a send that originally carried nothing does not consume newly arrived quiet messages; owner sends only
// store a reservation when quiet messages are actually carried and delete it once delivery is confirmed.
type relayLaterSend struct {
	At    time.Time  `json:"at"`
	Text  string     `json:"text,omitempty"`
	Items []relayMsg `json:"items,omitempty"`
}

// conversation_send with wake: false (#11614, #12867). Every turn of a supervising conversation re-reads its whole
// context, so a message that only acknowledges or informs should not start one. Such a message is kept for its
// receiver (relayState.Later) and goes in, as a context block in front of it, with the next message delivered there
// for any other reason: a supervision message, another conversation's message, a scheduled follow-up, a notice, or an
// owner message sent with a client_msg_id from an app/web client (via assistant.send_params and settled on
// session.assistant_sent, or retried from undelivered). It never starts a turn of its own, costs no hop and no place
// in the relay rate, and is never guessed from its words. While kept, it shows above the composer (queuedRelays) and
// clears once consumed.

const (
	// externalQuietTool marks a quiet bookkeeping note posted through the external HTTP API or local node CLI
	// (quiet_messages.go). It shares relayState.Later with a dedicated sub-quota and strict external provenance.
	externalQuietTool = "external_quiet_note"
	// relayLaterMax bounds what one conversation keeps; past it the oldest goes.
	relayLaterMax = 20
	// relayLaterExternalMax bounds how many externalQuietTool notes one conversation keeps inside relayLaterMax,
	// so external callers never crowd out internal conversation_send or DeferredWake messages.
	relayLaterExternalMax = 10
	// relayLaterKeep is how long a kept message (and manager assistant.send once_id reservations) waits for a delivery
	// to go with; a conversation that got nothing in that long (deleted, abandoned) lets it go.
	relayLaterKeep = 7 * 24 * time.Hour
	// externalQuietConsumedKeep and externalQuietConsumedMax bound the in-memory short-window deduplication cache
	// for recently consumed external quiet notes that carried an idempotency_key.
	externalQuietConsumedKeep = 10 * time.Minute
	externalQuietConsumedMax  = 512
	// ownerLaterKeep is how long an unsettled owner client_msg_id carry reservation waits before expiring. Confirmed
	// deliveries delete their owner: reservation immediately; 24 hours matches undeliveredGiveUp so kept undelivered
	// messages retain their carry reservation across automatic retries without lingering for a week.
	ownerLaterKeep = 24 * time.Hour
	// ownerLaterDegradedMax and ownerLaterWait bound the in-memory guard for owner sends that degraded during a
	// transient relay-state read outage.
	ownerLaterDegradedMax = 64
	ownerLaterWait        = 10 * time.Minute
)

func buildRelayLaterSend(queued []relayMsg, loc *time.Location, language string) relayLaterSend {
	carry := relayLaterSend{At: time.Now().UTC(), Items: slices.Clone(queued)}
	items := make([]prompts.RelayLaterItem, 0, len(carry.Items))
	for _, m := range carry.Items {
		items = append(items, prompts.RelayLaterItem{
			FromID:    m.From,
			FromTitle: m.FromTitle,
			At:        m.At.In(loc).Format("01-02 15:04"),
			Text:      m.Text,
			External:  m.Tool == externalQuietTool,
		})
	}
	if len(items) > 0 {
		carry.Text = prompts.RenderRelayLater(prompts.RelayLater{Language: language, Items: items})
	}
	return carry
}

// keepRelayLater keeps msg for conversation to, answering how many wait there now; false when the relay state could not
// be read (nothing was kept).
func (s *Service) keepRelayLater(to string, msg relayMsg) (int, bool) {
	n, _, _, err := s.keepRelayLaterWithStatus(to, msg, time.Now().UTC())
	return n, err == nil
}

var (
	errRelayLaterUnavailable = errors.New("quiet-message relay state unavailable")
	errRelayLaterQueueFull   = errors.New("quiet-message queue is full with internal relays")
)

// keepRelayLaterWithStatus appends msg into relayState.Later[to] while enforcing external sub-quota isolation,
// idempotency deduplication, and total capacity. External notes (externalQuietTool) are capped at
// relayLaterExternalMax and evict only the oldest external note; they never evict internal conversation_send or
// DeferredWake entries. When total entries exceed relayLaterMax after an internal append, the oldest external note is
// evicted before falling back to FIFO.
func (s *Service) keepRelayLaterWithStatus(to string, msg relayMsg, now time.Time) (int, time.Time, bool, error) {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return 0, time.Time{}, false, errRelayLaterUnavailable
	}
	now = now.UTC()
	s.pruneRelayLaterLocked(now)
	s.pruneQuietConsumedLocked(now)
	if b.st.Later == nil {
		b.st.Later = map[string][]relayMsg{}
	}
	q := slices.Clone(b.st.Later[to])
	if msg.Tool == prFollowupTool && msg.OnceID != "" && slices.ContainsFunc(q, func(old relayMsg) bool {
		return old.Tool == msg.Tool && old.OnceID == msg.OnceID
	}) {
		return len(q), now.Add(relayLaterKeep), true, nil
	}
	if msg.Tool == externalQuietTool && msg.OnceID != "" {
		if idx := slices.IndexFunc(q, func(old relayMsg) bool {
			return old.Tool == externalQuietTool && old.OnceID == msg.OnceID
		}); idx >= 0 {
			exp := q[idx].QueuedAt.Add(relayLaterKeep)
			if q[idx].QueuedAt.IsZero() {
				exp = now.Add(relayLaterKeep)
			}
			return len(q), exp, true, nil
		}
		if at, ok := b.quietConsumed[[2]string{to, msg.OnceID}]; ok && now.Sub(at) < externalQuietConsumedKeep {
			return len(q), time.Time{}, true, nil
		}
	}
	msg.QueuedAt = now
	if msg.conversationSend() && msg.LookBy.IsZero() {
		msg.LookBy = msg.QueuedAt.Add(keptwatch.LookBy) // read by then, or the receiver's custodian is told
	}
	if msg.Tool == externalQuietTool {
		extCount := 0
		for _, old := range q {
			if old.Tool == externalQuietTool {
				extCount++
			}
		}
		for extCount >= relayLaterExternalMax || (len(q) >= relayLaterMax && extCount > 0) {
			idx := slices.IndexFunc(q, func(old relayMsg) bool { return old.Tool == externalQuietTool })
			if idx < 0 {
				break
			}
			q = slices.Delete(q, idx, idx+1)
			extCount--
		}
		if len(q) >= relayLaterMax {
			// All relayLaterMax slots are occupied by internal relays; refuse honestly rather than evicting them.
			return len(q), time.Time{}, false, errRelayLaterQueueFull
		}
		q = append(q, msg)
	} else {
		q = append(q, msg)
		for len(q) > relayLaterMax {
			if idx := slices.IndexFunc(q, func(old relayMsg) bool { return old.Tool == externalQuietTool }); idx >= 0 {
				q = slices.Delete(q, idx, idx+1)
				continue
			}
			s.noteKeptLocked(keptwatch.Overflow, to, q[0], "") // its sender is told, not left to assume it was read (#22428)
			q = q[1:]
		}
		q = slices.Clone(q)
	}
	b.st.Later[to] = q
	if err := s.saveRelayLocked(); err != nil {
		b.loaded = false // reload durable state before another send or retry
		return 0, time.Time{}, false, errRelayLaterUnavailable
	}
	return len(q), msg.QueuedAt.Add(relayLaterKeep), false, nil
}

// isExternalQuietDuplicate reports whether an external quiet note with onceID for conversation to is already queued
// in relayState.Later or was consumed within externalQuietConsumedKeep.
func (s *Service) isExternalQuietDuplicate(to, onceID string, now time.Time) (int, time.Time, bool, bool) {
	if onceID == "" {
		return 0, time.Time{}, false, true
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return 0, time.Time{}, false, false
	}
	now = now.UTC()
	s.pruneRelayLaterLocked(now)
	s.pruneQuietConsumedLocked(now)
	q := b.st.Later[to]
	if idx := slices.IndexFunc(q, func(old relayMsg) bool {
		return old.Tool == externalQuietTool && old.OnceID == onceID
	}); idx >= 0 {
		exp := q[idx].QueuedAt.Add(relayLaterKeep)
		if q[idx].QueuedAt.IsZero() {
			exp = now.Add(relayLaterKeep)
		}
		return len(q), exp, true, true
	}
	if at, ok := b.quietConsumed[[2]string{to, onceID}]; ok && now.Sub(at) < externalQuietConsumedKeep {
		return len(q), time.Time{}, true, true
	}
	return len(q), time.Time{}, false, true
}

func (s *Service) pruneQuietConsumedLocked(now time.Time) {
	for k, at := range s.relays.quietConsumed {
		if now.Sub(at) >= externalQuietConsumedKeep {
			delete(s.relays.quietConsumed, k)
		}
	}
}

func (s *Service) markQuietConsumedLocked(to, onceID string, now time.Time) {
	if to == "" || onceID == "" {
		return
	}
	b := &s.relays
	s.pruneQuietConsumedLocked(now)
	if b.quietConsumed == nil {
		b.quietConsumed = map[[2]string]time.Time{}
	}
	k := [2]string{to, onceID}
	if _, exists := b.quietConsumed[k]; !exists && len(b.quietConsumed) >= externalQuietConsumedMax {
		var oldestKey [2]string
		var oldestAt time.Time
		for dk, at := range b.quietConsumed {
			if oldestAt.IsZero() || at.Before(oldestAt) {
				oldestKey, oldestAt = dk, at
			}
		}
		delete(b.quietConsumed, oldestKey)
	}
	b.quietConsumed[k] = now
}

// relayLaterFor renders what is kept for conversation to ("" when nothing), and a done that drops exactly those once
// the message carrying them went in (taken). What came meanwhile stays for the next delivery; a send that failed or is
// in doubt keeps them all, so one is at worst read twice, never lost.
func (s *Service) relayLaterFor(ctx context.Context, to string) (string, func(taken bool)) {
	text, done, _ := s.relayLaterSendFor(ctx, to, "")
	return text, done
}

func (s *Service) relayLaterSendFor(ctx context.Context, to, once string) (string, func(bool), error) {
	loc := s.location(ctx)
	language := answerLanguage(s.hello(ctx).Locale)
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return "", func(bool) {}, errors.New("cannot read quiet-message delivery state")
	}
	s.pruneRelayLaterLocked(time.Now())
	key := keptwatch.CarryKey(to, once)
	carry, reserved := b.st.LaterSends[key]
	if once == "" || !reserved {
		carry = buildRelayLaterSend(b.st.Later[to], loc, language)
		if once != "" {
			if b.st.LaterSends == nil {
				b.st.LaterSends = map[string]relayLaterSend{}
			}
			b.st.LaterSends[key] = carry
			if err := s.saveRelayLocked(); err != nil {
				b.loaded = false
				b.mu.Unlock()
				return "", func(bool) {}, err // never send a payload whose carry reservation was not saved
			}
		}
	}
	b.mu.Unlock()
	return carry.Text, func(taken bool) {
		if !taken {
			return
		}
		s.dropRelayLater(context.WithoutCancel(ctx), to, carry.Items)
	}, nil
}

// ownerRelayLaterFor prepares quiet messages kept in relayState.Later for an owner send (#12867).
//
// Unlike manager assistant.send (relayLaterSendFor), an owner send with nothing queued (and no existing reservation
// for clientMsgID) writes nothing to LaterSends and triggers no relay state save. If the relay state cannot be read,
// it logs and degrades gracefully so an unreadable relay setting never blocks the owner's own message (leaving Later
// untouched). When quiet messages are carried under clientMsgID, the reservation is saved before returning (fail-closed
// on save error) and deleted in the same save once delivery is confirmed.
//
// When allowNewCarry is false (an owner Retry of an earlier in-doubt kept send), any existing reservation is still
// reused, but newly arrived Later items are not attached because the node may still deduplicate clientMsgID.
func (s *Service) ownerRelayLaterFor(ctx context.Context, to, clientMsgID string, allowNewCarry bool) (string, func(bool), error) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if once == "" {
		return "", func(bool) {}, nil
	}
	loc := s.location(ctx)
	language := answerLanguage(s.hello(ctx).Locale)
	key := keptwatch.CarryKey(to, once)
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		s.markOwnerLaterDegradedLocked(to, clientMsgID, time.Now())
		b.mu.Unlock()
		s.logf("owner send %s: quiet-message state unavailable; sending without quiet relays", short(to))
		return "", func(bool) {}, nil
	}
	delete(b.ownerLaterDegraded, [2]string{to, clientMsgID})
	s.pruneRelayLaterLocked(time.Now())
	carry, reserved := b.st.LaterSends[key]
	if !reserved {
		if !allowNewCarry || len(b.st.Later[to]) == 0 {
			b.mu.Unlock()
			return "", func(bool) {}, nil
		}
		carry = buildRelayLaterSend(b.st.Later[to], loc, language)
		if b.st.LaterSends == nil {
			b.st.LaterSends = map[string]relayLaterSend{}
		}
		b.st.LaterSends[key] = carry
		if err := s.saveRelayLocked(); err != nil {
			b.loaded = false
			b.mu.Unlock()
			return "", func(bool) {}, err // never carry quiet messages whose reservation was not saved
		}
	}
	if carry.Text != "" {
		s.markOwnerLaterInFlightLocked(to, clientMsgID, time.Now())
	}
	b.mu.Unlock()
	return carry.Text, func(taken bool) {
		b.mu.Lock()
		s.clearOwnerLaterInFlightLocked(to, clientMsgID)
		b.mu.Unlock()
		if !taken {
			return
		}
		s.settleRelayLater(context.WithoutCancel(ctx), to, key, carry.Items)
	}, nil
}

// settleRelayLaterLocked removes items from relayState.Later[to] and, when dropKey is non-empty, deletes that settled
// reservation from relayState.LaterSends in a single save; b.mu is held and relayLocked succeeded. Reports whether
// relayState.Later[to] changed (meaning clients need an updated snapshot) and any senders whose DeferredWake messages
// for to were all consumed by this settlement so their pending deferred wakes can be dropped (#14352).
func (s *Service) settleRelayLaterLocked(to, dropKey string, items []relayMsg) (bool, []string) {
	b := &s.relays
	laterChanged := false
	var dropWakeSenders []string
	var taken []relayMsg
	if len(items) > 0 {
		q := b.st.Later[to]
		rest := slices.DeleteFunc(slices.Clone(q), func(m relayMsg) bool {
			if slices.ContainsFunc(items, func(i relayMsg) bool { return sameKept(i, m) }) {
				taken = append(taken, m)
				return true
			}
			return false
		})
		if len(rest) != len(q) {
			laterChanged = true
			if len(rest) == 0 {
				delete(b.st.Later, to)
			} else {
				b.st.Later[to] = rest
			}
			now := time.Now().UTC()
			for _, m := range q {
				if m.Tool == externalQuietTool && m.OnceID != "" && slices.ContainsFunc(items, func(item relayMsg) bool { return sameKept(item, m) }) {
					s.markQuietConsumedLocked(to, m.OnceID, now)
				}
			}
			seen := map[string]bool{}
			for _, m := range items {
				if m.DeferredWake && m.From != "" && !seen[m.From] {
					seen[m.From] = true
					if !slices.ContainsFunc(rest, func(r relayMsg) bool { return r.DeferredWake && r.From == m.From }) {
						dropWakeSenders = append(dropWakeSenders, m.From)
					}
				}
			}
		}
	}
	keyDeleted := false
	if dropKey != "" {
		if _, ok := b.st.LaterSends[dropKey]; ok {
			delete(b.st.LaterSends, dropKey)
			keyDeleted = true
		}
	}
	if !laterChanged && !keyDeleted {
		return false, nil
	}
	if err := s.saveRelayLocked(); err != nil {
		b.loaded = false
		return laterChanged, nil
	}
	for _, m := range taken {
		if m.conversationSend() {
			s.handoffEvent(to, handoffstats.TakenEvent, handoffstats.Kept, m.At) // read with the message that carried it
		}
	}
	return laterChanged, dropWakeSenders
}

// settleRelayLater removes items from relayState.Later[to] and optionally deletes dropKey from LaterSends in one save,
// publishing an updated snapshot whenever Later[to] changed so queuedRelays clears immediately.
func (s *Service) settleRelayLater(ctx context.Context, to, dropKey string, items []relayMsg) bool {
	if len(items) == 0 && dropKey == "" {
		return false
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return false
	}
	laterChanged, dropWakeSenders := s.settleRelayLaterLocked(to, dropKey, items)
	b.mu.Unlock()
	if len(dropWakeSenders) > 0 {
		s.cancelFanoutWakes(context.WithoutCancel(ctx), to, dropWakeSenders)
	}
	if laterChanged && s.hub != nil {
		s.publish(context.WithoutCancel(ctx))
	}
	return laterChanged
}

// dropRelayLater removes exactly items from relayState.Later[to], saves, and publishes an updated snapshot so clients
// drop cleared quiet relays from queuedRelays immediately.
func (s *Service) dropRelayLater(ctx context.Context, to string, items []relayMsg) bool {
	return s.settleRelayLater(ctx, to, "", items)
}

// forgetOwnerRelayLater removes an abandoned owner carry reservation from LaterSends without touching Later (for
// example when the owner deletes a kept undelivered message).
func (s *Service) forgetOwnerRelayLater(ctx context.Context, sid, clientMsgID string) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if sid == "" || once == "" {
		return
	}
	b := &s.relays
	b.mu.Lock()
	s.clearOwnerLaterInFlightLocked(sid, clientMsgID)
	b.mu.Unlock()
	s.settleRelayLater(ctx, sid, keptwatch.CarryKey(sid, once), nil)
}

// forgetUnusedOwnerRelayLater clears a stale owner: reservation from LaterSends (without touching Later) when
// clientMsgID is reused for a non-carrying send (slash command, public turn, meeting batch, empty text, or owner
// approval reply), so that send's ConversationDelivered notice cannot drop quiet messages it never carried. Any
// reservation whose clientMsgID is still kept in undelivered is preserved for undeliveredLook/deliverKept.
func (s *Service) forgetUnusedOwnerRelayLater(ctx context.Context, sid, clientMsgID string) {
	once := keptwatch.OwnerOnce(clientMsgID)
	if sid == "" || once == "" {
		return
	}
	key := keptwatch.CarryKey(sid, once)
	b := &s.relays
	b.mu.Lock()
	loaded := b.loaded
	_, has := b.st.LaterSends[key]
	if !loaded {
		if s.relayLocked(ctx) {
			_, has = b.st.LaterSends[key]
		}
	}
	b.mu.Unlock()
	if !has {
		return
	}
	if s.hasKeptUndelivered(ctx, sid, clientMsgID) {
		return
	}
	b.mu.Lock()
	s.clearOwnerLaterInFlightLocked(sid, clientMsgID)
	b.mu.Unlock()
	s.settleRelayLater(ctx, sid, key, nil)
}

// managedAssistantConversation reports whether sid on machine is a managed assistant conversation (main chat or a
// known headless assistant conversation, excluding guest rooms and ordinary Agent sessions).
func (s *Service) managedAssistantConversation(ctx context.Context, machine, sid string) bool {
	if sid == "" || s.isGuest(ctx, machine, sid) {
		return false
	}
	cfg := s.settings(ctx)
	if cfg.Main != "" && cfg.Main == sid && (machine == cfg.mainRouteMachine() || s.sameMachine(machine, cfg.mainRouteMachine())) {
		return true
	}
	c, known := s.session(ctx, machine, sid)
	return known && c.Assistant && c.PaneID == ""
}

// canCarryOwnerRelayLater reports whether owner send params p represent a turn that reads messages (non-empty user
// text or images, not a slash command, not a meeting batch, and not a public channel turn).
func canCarryOwnerRelayLater(p map[string]any) bool {
	if p == nil || meetingSource(p) || p["public"] == true {
		return false
	}
	text, _ := p["text"].(string)
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "/") {
		return false
	}
	if trimmed != "" {
		return true
	}
	switch imgs := p["images"].(type) {
	case []any:
		return len(imgs) > 0
	case []proto.Image:
		return len(imgs) > 0
	}
	return false
}

// withOwnerRelayLater reserves and prepends quiet messages kept in relayState.Later for a named owner send
// (clientMsgID != "") to a managed assistant conversation (#12867). Unnamed owner sends lack a durable settlement key
// and leave Later untouched. Retries with the same clientMsgID reuse any saved reservation so quiet messages that
// arrive later are not consumed by a retry; when nothing is queued and no reservation exists, nothing is written to
// LaterSends. Reusing a clientMsgID on a non-carrying send clears any unkept stale reservation without dropping Later.
// Pass allowNewCarry=false for an owner Retry of an earlier in-doubt kept send so it only reuses an existing
// reservation without picking up newer quiet messages.
func (s *Service) withOwnerRelayLater(ctx context.Context, machine, sid, clientMsgID string, p map[string]any, allowNewCarry bool) (func(bool), error) {
	if clientMsgID == "" || !s.managedAssistantConversation(ctx, machine, sid) {
		return func(bool) {}, nil
	}
	if !canCarryOwnerRelayLater(p) {
		s.forgetUnusedOwnerRelayLater(ctx, sid, clientMsgID)
		return func(bool) {}, nil
	}
	later, done, err := s.ownerRelayLaterFor(ctx, sid, clientMsgID, allowNewCarry)
	if err != nil || later == "" {
		return done, err
	}
	later, err = s.budgetQuietRelays(ctx, machine, sid, keptwatch.OwnerOnce(clientMsgID), later)
	if err != nil {
		// Keep the relays queued. A storage outage must not hold the owner's input.
		done(false)
		return func(bool) {}, nil
	}
	if text, _ := p["text"].(string); text != "" {
		p["text"] = later + "\n" + text
	} else {
		p["text"] = later
	}
	s.humanSent.markReplyOnly(sid, clientMsgID)
	return done, nil
}

// markOwnerLaterInFlightLocked records that clientMsgID is actively in flight carrying Later[sid]; b.mu is held.
func (s *Service) markOwnerLaterInFlightLocked(sid, clientMsgID string, now time.Time) {
	b := &s.relays
	s.hasInFlightOwnerLaterLocked(sid, now)
	if b.ownerLaterInFlight == nil {
		b.ownerLaterInFlight = map[string]map[string]time.Time{}
	}
	if b.ownerLaterInFlight[sid] == nil {
		b.ownerLaterInFlight[sid] = map[string]time.Time{}
	}
	b.ownerLaterInFlight[sid][clientMsgID] = now
}

// clearOwnerLaterInFlightLocked removes clientMsgID from sid's active in-flight carry set; b.mu is held.
func (s *Service) clearOwnerLaterInFlightLocked(sid, clientMsgID string) {
	m := s.relays.ownerLaterInFlight[sid]
	if m == nil {
		return
	}
	delete(m, clientMsgID)
	if len(m) == 0 {
		delete(s.relays.ownerLaterInFlight, sid)
	}
}

// hasInFlightOwnerLaterLocked prunes expired marks for sid and reports whether any owner send carrying Later[sid] is
// currently in flight (used by deferred fanout wakes to avoid double-waking); b.mu is held.
func (s *Service) hasInFlightOwnerLaterLocked(sid string, now time.Time) bool {
	m := s.relays.ownerLaterInFlight[sid]
	if len(m) == 0 {
		return false
	}
	for id, at := range m {
		if now.Sub(at) >= ownerLaterWait {
			delete(m, id)
		}
	}
	if len(m) == 0 {
		delete(s.relays.ownerLaterInFlight, sid)
		return false
	}
	return true
}

// pruneOwnerLaterDegradedLocked drops expired relay-read-outage marks; b.mu is held.
func (s *Service) pruneOwnerLaterDegradedLocked(now time.Time) {
	for k, at := range s.relays.ownerLaterDegraded {
		if now.Sub(at) >= ownerLaterWait {
			delete(s.relays.ownerLaterDegraded, k)
		}
	}
}

// markOwnerLaterDegradedLocked records that (sid, clientMsgID) proceeded without quiet relays during a relay state
// read outage; b.mu is held.
func (s *Service) markOwnerLaterDegradedLocked(sid, clientMsgID string, now time.Time) {
	b := &s.relays
	s.pruneOwnerLaterDegradedLocked(now)
	if b.ownerLaterDegraded == nil {
		b.ownerLaterDegraded = map[[2]string]time.Time{}
	}
	k := [2]string{sid, clientMsgID}
	if _, exists := b.ownerLaterDegraded[k]; !exists && len(b.ownerLaterDegraded) >= ownerLaterDegradedMax {
		var oldestKey [2]string
		var oldestAt time.Time
		for dk, at := range b.ownerLaterDegraded {
			if oldestAt.IsZero() || at.Before(oldestAt) {
				oldestKey, oldestAt = dk, at
			}
		}
		delete(b.ownerLaterDegraded, oldestKey)
	}
	b.ownerLaterDegraded[k] = now
}

// relayLaterOwnerOutcome settles quiet relays reserved for a named owner send when session.assistant_sent (or
// undelivered landed detection) reports its outcome (#12867). Only confirmed acceptance (delivered) drops the reserved
// items and deletes the owner: entry from LaterSends in the same save; failed or unknown outcomes keep both intact.
// Settlement runs directly from durable LaterSends so it survives manager restarts and agrees identically with
// deliverKept's done callback (both call settleRelayLaterLocked).
func (s *Service) relayLaterOwnerOutcome(ctx context.Context, sid, clientMsgID string, delivered bool) {
	if sid == "" || clientMsgID == "" {
		return
	}
	b := &s.relays
	b.mu.Lock()
	s.clearOwnerLaterInFlightLocked(sid, clientMsgID)
	s.pruneOwnerLaterDegradedLocked(time.Now())
	if !delivered {
		b.mu.Unlock()
		return
	}
	degradedKey := [2]string{sid, clientMsgID}
	_, degraded := b.ownerLaterDegraded[degradedKey]
	delete(b.ownerLaterDegraded, degradedKey)
	key := keptwatch.CarryKey(sid, keptwatch.OwnerOnce(clientMsgID))
	laterChanged := false
	var dropWakeSenders []string
	if s.relayLocked(context.WithoutCancel(ctx)) {
		if carry, ok := b.st.LaterSends[key]; ok {
			if degraded {
				// This send proceeded without quiet relays during a relay read outage: drop any stale reservation
				// from an earlier failed attempt without removing uncarried items from Later.
				_, _ = s.settleRelayLaterLocked(sid, key, nil)
			} else {
				laterChanged, dropWakeSenders = s.settleRelayLaterLocked(sid, key, carry.Items)
			}
		}
	}
	b.mu.Unlock()
	if len(dropWakeSenders) > 0 {
		s.cancelFanoutWakes(context.WithoutCancel(ctx), sid, dropWakeSenders)
	}
	if laterChanged && s.hub != nil {
		s.publish(context.WithoutCancel(ctx))
	}
}

// withRelayLater puts what is kept for the receiver of an assistant.send in front of its text (params p), answering
// what to call with whether the send was taken. A meeting's batch and a command (a text starting with "/") carry
// nothing: neither is a turn that reads messages.
func (s *Service) withRelayLater(ctx context.Context, machine string, p map[string]any) (func(taken bool), error) {
	id, _ := p["session_id"].(string)
	text, ok := p["text"].(string)
	if id == "" || !ok || meetingSource(p) || strings.HasPrefix(strings.TrimSpace(text), "/") {
		return func(bool) {}, nil
	}
	once, _ := p["once_id"].(string)
	later, done, err := s.relayLaterSendFor(ctx, id, once)
	if err != nil || later == "" {
		return done, err
	}
	later, err = s.budgetQuietRelays(ctx, machine, id, once, later)
	if err != nil {
		return done, err
	}
	p["text"] = later + "\n" + text
	return done, nil
}

func (s *Service) budgetQuietRelays(ctx context.Context, machine, session, once, text string) (string, error) {
	if len(text) <= eventFYIBytes {
		return text, nil
	}
	head, rest, _ := strings.Cut(text, "\n")
	instruction, excerpt, _ := strings.Cut(rest, "\n")
	body, err := s.budgetSystemEvent(ctx, machine, session, systemEvent{
		budget: eventFYIBytes, key: once, title: "Quiet conversation relays", source: "conversations",
		status: "fyi", payload: text, excerpt: excerpt,
	})
	if err != nil {
		return "", err
	}
	return head + "\n" + instruction + "\n" + body + "\n</persona-context>", nil
}

// pruneRelayLaterLocked lets go of expired carry reservations (ownerLaterKeep for owner: client_msg_id entries,
// relayLaterKeep for manager once_id entries) and kept messages older than relayLaterKeep, noting each such message
// for its sender (keptwatch); b.mu is held. The caller's save keeps the notes with what was pruned.
func (s *Service) pruneRelayLaterLocked(now time.Time) {
	for key, sent := range s.relays.st.LaterSends {
		keep := relayLaterKeep
		if keptwatch.IsOwnerCarryKey(key) {
			keep = ownerLaterKeep
		}
		if now.Sub(sent.At) > keep {
			delete(s.relays.st.LaterSends, key)
		}
	}
	for id, q := range s.relays.st.Later {
		q = slices.DeleteFunc(q, func(m relayMsg) bool {
			if now.Sub(m.QueuedAt) <= relayLaterKeep {
				return false
			}
			s.noteKeptLocked(keptwatch.Expired, id, m, "") // its sender is told, not left to assume it was read (#22428)
			return true
		})
		if len(q) == 0 {
			delete(s.relays.st.Later, id)
		} else {
			s.relays.st.Later[id] = q
		}
	}
}

// conversationSend: m is a message conversation_send sent another conversation, the kind a look-by watches when kept.
func (m relayMsg) conversationSend() bool { return m.Tool == "conversation_send" && m.From != "" }

// sameKept: a and b are the same kept message, whatever its look-by notice did meanwhile.
func sameKept(a, b relayMsg) bool {
	a.LookByTold = b.LookByTold
	return sameRelayValue(a, b)
}

// noteKeptLocked saves for the next sweep that m, kept for to, is to be told (why); b.mu is held and the caller saves.
func (s *Service) noteKeptLocked(why, to string, m relayMsg, reason string) {
	if !m.conversationSend() || m.From == to {
		return
	}
	n := keptwatch.NewNote(why, to, m.From, m.FromTitle, m.At, m.LookBy, reason, m.Text)
	s.relays.st.KeptNotes = keptwatch.Add(s.relays.st.KeptNotes, n)
	if n.Left() {
		s.handoffEvent(to, handoffstats.DroppedEvent, handoffstats.Kept, m.At)
	}
}

// sweepKeptRelays tells what came due about kept messages (superviseLoop, keptwatch): every one still unread past its
// look-by, once, to the conversation that answers for its receiver, and the saved notes to their senders.
func (s *Service) sweepKeptRelays(ctx context.Context, now time.Time) {
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(ctx) {
		b.mu.Unlock()
		return
	}
	s.pruneRelayLaterLocked(now)
	notes, due := b.st.KeptNotes, []keptwatch.Note(nil)
	for to, q := range b.st.Later {
		for i := range q {
			if m := &q[i]; m.conversationSend() && !m.LookBy.IsZero() && !m.LookByTold && !now.Before(m.LookBy) {
				m.LookByTold = true
				due = append(due, keptwatch.NewNote(keptwatch.Unread, to, m.From, m.FromTitle, m.At, m.LookBy, "", m.Text))
			}
		}
	}
	b.st.KeptNotes = nil
	if len(notes)+len(due) > 0 && s.saveRelayLocked() != nil {
		b.loaded = false // reloaded before the next sweep, which tells them then
	}
	saved := b.loaded
	b.mu.Unlock()
	if !saved || len(notes)+len(due) == 0 {
		return
	}
	for _, n := range due {
		to, detail := n.UnreadEvent()
		s.workEvent("", to, "kept_unread", detail)
	}
	st := s.settings(ctx)
	custodian := func(to string) string { // the first level above to on its custody chain: its space's lead, or main
		var facts custodyadapt.Facts
		s.custodyPlaces(ctx, map[string]bool{to: true}, &facts)
		chain, f := kitoutcome.Unpack(facts.ResolveConversation(st.Main, to))
		for _, r := range custodyadapt.Levels(chain) {
			if f == nil && r.Session != "" && r.Session != to {
				return r.Session
			}
		}
		return st.Main
	}
	title := func(to string) string {
		if c, ok := s.session(ctx, s.directionMachine(ctx, st, to), to); ok {
			return conversationName(c, st.Main)
		}
		return ""
	}
	keptwatch.Tell(notes, due, s.location(ctx), answerLanguage(s.hello(ctx).Locale), custodian, title, func(to, about, text string) {
		s.relayOrQueueOn(ctx, s.directionMachine(ctx, st, to), to, relayMsg{From: about, FromTitle: "Persona", Tool: keptwatch.Tool,
			Text: text, At: now.UTC()})
	})
}

// handoffEvent records a hand-off of kind, made at handed, for conversation to (handoffstats).
func (s *Service) handoffEvent(to, event, kind string, handed time.Time) {
	if !handed.IsZero() {
		s.workEvent("", to, event, handoffstats.Detail(kind, handed))
	}
}

// handoffDelivered records the hand-offs msg carried into to as taken: its signals that go out at once, or itself.
func (s *Service) handoffDelivered(to string, msg relayMsg) {
	if msg.conversationSend() {
		s.handoffEvent(to, handoffstats.TakenEvent, handoffstats.Send, msg.At)
	} else if msg.Tool == superviseTool {
		signals, _ := decodeDigestSignals(msg.Signals)
		for _, g := range signals {
			if g.immediate() {
				s.handoffEvent(to, handoffstats.TakenEvent, handoffstats.KindOf(g.custodyClass()), g.At)
			}
		}
	}
}

// handoffsPending is what still waits in the running manager: the gathered signals that go out at once, and the
// queued and kept conversation_sends.
func (s *Service) handoffsPending(ctx context.Context) []handoffstats.Pending {
	var out []handoffstats.Pending
	s.supervise.mu.Lock()
	for _, g := range s.supervise.pending {
		if g.Kind != "" && g.immediate() {
			out = append(out, handoffstats.NewPending(handoffstats.KindOf(g.custodyClass()), g.At))
		}
	}
	s.supervise.mu.Unlock()
	s.relays.mu.Lock()
	defer s.relays.mu.Unlock()
	if !s.relayLocked(ctx) {
		return out
	}
	for kind, queues := range map[string]map[string][]relayMsg{handoffstats.Send: s.relays.st.Queue, handoffstats.Kept: s.relays.st.Later} {
		for _, q := range queues {
			for _, m := range q {
				if m.conversationSend() {
					out = append(out, handoffstats.NewPending(kind, m.At))
				}
			}
		}
	}
	return out
}
