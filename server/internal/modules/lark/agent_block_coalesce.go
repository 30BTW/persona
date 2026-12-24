package lark

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/i18n"
)

// blockCoalescer keeps one editable card per session for a waiting episode. The first event posts;
// later events inside the idle window edit it with the latest body and repeat count: blocked repeats
// match kind alone (wait reasons evolve), while asks require an identical signature so new questions
// still post. Kind changes and idle expiry post fresh; failure/completion retires the episode.
const (
	// blockCoalesceIdle is the sliding idle bound; only delivered edits renew it, longer gaps start fresh.
	blockCoalesceIdle = 2 * time.Hour
	// blockCoalesceMaxKeys bounds the session map; once reached, idle episodes are reaped.
	blockCoalesceMaxKeys = 256
)

// Waiting kinds are untyped strings to avoid the app-named-primitive ratchet; kind changes post fresh.
const (
	blockWaitBlocked = "blocked"
	blockWaitAsks    = "asks"
)

func blockWaitKindOf(v assistantwire.LarkAgentDone) string {
	switch {
	case v.Blocked:
		return blockWaitBlocked
	case v.AwaitsReply:
		return blockWaitAsks
	default:
		return ""
	}
}

// blockCoalescer maps sessions to waiting cards; postMu serializes each session's network calls.
type blockCoalescer struct {
	l *Layer

	mu    sync.Mutex
	cards map[string]*blockCardState
}

type blockCardState struct {
	// postMu serializes the network post/edit for this session and is held across the call.
	postMu sync.Mutex
	mu     sync.Mutex

	messageID string
	kind      string
	sig       string
	count     int
	lastAt    time.Time
}

func newBlockCoalescer(l *Layer) *blockCoalescer {
	return &blockCoalescer{l: l, cards: map[string]*blockCardState{}}
}

// blockCardKey is the per-agent-session identity of a waiting card. IDs never contain NUL.
func blockCardKey(to assistantwire.SessionRef) string {
	return to.MachineID + "\x00" + to.SessionID
}

// blockSignature hashes kind and normalized head/body, excluding timing/place but keeping volatile digits.
// Asks match it strictly; blocked episodes match kind alone.
func blockSignature(kind string, v assistantwire.LarkAgentDone) string {
	normalized := strings.Join([]string{
		kind,
		blockNormalize(v.Head),
		blockNormalize(v.Text),
	}, "\x00")
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

func blockNormalize(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// forKey returns the session state, creating it once and reaping idle episodes at the map bound.
func (c *blockCoalescer) forKey(key string) *blockCardState {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.cards[key]
	if st == nil {
		if len(c.cards) >= blockCoalesceMaxKeys {
			now := c.l.chat().h.PostNow()
			for k, old := range c.cards {
				old.mu.Lock()
				idle := old.messageID != "" && now.Sub(old.lastAt) > blockCoalesceIdle
				old.mu.Unlock()
				if idle {
					delete(c.cards, k)
				}
			}
		}
		st = &blockCardState{}
		c.cards[key] = st
	}
	return st
}

// retire ends the episode after failure/completion without changing the delivered card.
func (c *blockCoalescer) retire(to assistantwire.SessionRef) {
	key := blockCardKey(to)
	c.mu.Lock()
	st := c.cards[key]
	c.mu.Unlock()
	if st == nil {
		return
	}
	st.postMu.Lock()
	defer st.postMu.Unlock()
	c.mu.Lock()
	// Only delete if the map still points at this exact state (a later event may have replaced it).
	if c.cards[key] == st {
		delete(c.cards, key)
	}
	c.mu.Unlock()
}

// wait posts first, changed-kind and expired states. Repeats edit in place and bump the count:
// blocked reasons may evolve; asks must match the signature.
func (c *blockCoalescer) wait(ctx context.Context, to assistantwire.SessionRef, v assistantwire.LarkAgentDone) {
	key := blockCardKey(to)
	st := c.forKey(key)
	st.postMu.Lock()
	defer st.postMu.Unlock()

	s := c.l.chat()
	now := s.h.PostNow()
	kind := blockWaitKindOf(v)
	sig := blockSignature(kind, v)

	st.mu.Lock()
	coalesce := st.messageID != "" && !now.Before(st.lastAt) && now.Sub(st.lastAt) <= blockCoalesceIdle &&
		(st.sig == sig || kind == blockWaitBlocked && st.kind == kind)
	var (
		mid   string
		count int
	)
	if coalesce {
		st.count++
		mid = st.messageID
		count = st.count
	}
	st.mu.Unlock()

	if coalesce {
		card := c.repeatCard(ctx, to, v, count)
		if err := s.botUpdateCard(ctx, mid, card); err == nil {
			st.mu.Lock()
			st.kind, st.sig = kind, sig
			st.lastAt = now // the sliding window is renewed only by a delivered edit, not by an attempted one.
			st.mu.Unlock()
			return
		} else {
			s.logf("bots: blocked card edit: %v", err)
			// Throttling/transient errors keep the card and count for a later edit, never a duplicate.
			// A gone card is forgotten and replaced below.
			if botcard.RateLimited(err) || (botcard.Transient(err) && !botcard.MessageGone(err)) {
				return
			}
			if botcard.MessageGone(err) {
				st.mu.Lock()
				if st.messageID == mid {
					st.messageID = ""
				}
				st.mu.Unlock()
			}
			// Any other permanent edit failure falls through to a fresh card so the block is not lost.
		}
	}

	card, fallback := agentDoneCard(s.botLang(ctx), v, s.openButton(ctx, to.MachineID, to.SessionID))
	posted, err := s.botPost(ctx, "", card, fallback)
	if err != nil && posted == "" {
		s.logf("bots: blocked card: %v", err)
		// Keep the prior episode intact where possible: the next event re-evaluates and retries.
		return
	}
	st.mu.Lock()
	st.messageID, st.kind, st.sig = posted, kind, sig
	st.count = 1
	st.lastAt = now
	st.mu.Unlock()
	// A reply to the card talks to that agent, as with one picked with /agents.
	s.rememberBotThread(posted, botTarget{Kind: targetAgent, MachineID: to.MachineID, SessionID: to.SessionID}, v.ThreadTitle)
}

// repeatCard renders the latest event, adding the repeat note after the first delivery.
func (c *blockCoalescer) repeatCard(ctx context.Context, to assistantwire.SessionRef, v assistantwire.LarkAgentDone, count int) *botcard.Card {
	s := c.l.chat()
	lang := s.botLang(ctx)
	card, _ := agentDoneCard(lang, v, s.openButton(ctx, to.MachineID, to.SessionID))
	if count > 1 {
		card.Note(i18n.T(lang, "assistant-feishu_cards.agent_done_repeated", i18n.Args{"count": count}))
	}
	return card
}

// count reports one session's coalesced count (tests).
func (c *blockCoalescer) count(to assistantwire.SessionRef) int {
	c.mu.Lock()
	st := c.cards[blockCardKey(to)]
	c.mu.Unlock()
	if st == nil {
		return 0
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.count
}

// messageID reports the tracked card id for one session (tests).
func (c *blockCoalescer) messageID(to assistantwire.SessionRef) string {
	c.mu.Lock()
	st := c.cards[blockCardKey(to)]
	c.mu.Unlock()
	if st == nil {
		return ""
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.messageID
}
