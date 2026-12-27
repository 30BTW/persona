package ownerstyle

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/prompts"
)

// EntityLines selects visible communication styles for explicitly named contacts.
func (s *Component) EntityLines(lookupCtx context.Context, e *kb.Engine, visCfg *assistantwire.InboxVisibilityConfig, queryLower, lang string, limit int) []string {
	deadline, hasDeadline := lookupCtx.Deadline()
	if !hasDeadline {
		deadline = time.Now().Add(100 * time.Millisecond)
	}
	peopleDeadline := deadline
	if rem := time.Until(deadline); rem > 0 {
		peopleDeadline = time.Now().Add(rem / 2)
	}

	type styleHit struct {
		kind       string
		id         string
		name       string
		style      string
		longestHit int
		relevance  int
	}
	var hits []styleHit

	for _, p := range e.Store.PeopleWithCommunicationStyle(peopleDeadline) {
		if lookupCtx.Err() != nil || time.Now().After(peopleDeadline) {
			break
		}
		if p == nil || p.Status == "ignored" || p.Status == "self" {
			continue
		}
		hitLen, ok := memrecall.MatchEntityInQuery(queryLower, p.Name)
		if !ok {
			continue
		}
		siblings, okSib := PersonSiblingsStrict(e, p)
		if !okSib {
			continue
		}
		sensitive := false
		for _, sp := range siblings {
			if EntitySensitive(e, sp.Tagging, sp.Projects) {
				sensitive = true
				break
			}
			for _, cid := range sp.Chats {
				c, exists, chatErr := e.Store.ChatStrict(cid)
				if chatErr != nil || (exists && c != nil && EntitySensitive(e, c.Tagging, c.Projects)) {
					sensitive = true
					break
				}
			}
			if sensitive {
				break
			}
		}
		if sensitive {
			continue
		}
		style, safe := ProfileContentSafe(p.CommunicationStyle)
		if !safe {
			continue
		}
		// Enforce visibility/privacy boundaries for the contact, sibling records, and linked chats.
		personTarget := Target{Source: PersonConnector(p), Conversation: p.SourceID, ContactID: p.SourceID, IsDirect: true}
		if s.VisibilityExcluded(lookupCtx, personTarget, nil, TargetIDs(personTarget, nil), visCfg) {
			continue
		}
		if s.PersonDMExcluded(lookupCtx, e, p, visCfg) {
			continue
		}
		hits = append(hits, styleHit{kind: kb.KindPerson, id: p.ID, name: p.Name, style: style, longestHit: hitLen, relevance: p.Relevance})
	}

	for _, c := range e.Store.ChatsWithCommunicationStyle(deadline) {
		if lookupCtx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if c == nil || c.Ended() {
			continue
		}
		hitLen, ok := memrecall.MatchEntityInQuery(queryLower, c.Name)
		if !ok {
			continue
		}
		if EntitySensitive(e, c.Tagging, c.Projects) || ChatDirectPersonSensitive(e, c) {
			continue
		}
		style, safe := ProfileContentSafe(c.CommunicationStyle)
		if !safe {
			continue
		}
		ct := Target{Source: knowledge.ChatConnector(c), Conversation: c.SourceID, KbChat: c.ID, IsDirect: c.Kind != "group"}
		chats, okChats := ResolveChats(e, ct)
		if !okChats {
			continue
		}
		if len(chats) == 0 {
			chats = []*kb.Chat{c}
		}
		peerBlocked := false
		for _, pc := range chats {
			if EntitySensitive(e, pc.Tagging, pc.Projects) ||
				ChatDirectPersonSensitive(e, pc) ||
				s.ChatDirectPeopleExcluded(lookupCtx, e, pc, visCfg) {
				peerBlocked = true
				break
			}
		}
		if peerBlocked {
			continue
		}
		if s.VisibilityExcluded(lookupCtx, ct, chats, TargetIDs(ct, chats), visCfg) {
			continue
		}
		hits = append(hits, styleHit{kind: kb.KindChat, id: c.ID, name: c.Name, style: style, longestHit: hitLen, relevance: c.Relevance})
	}

	if len(hits) == 0 {
		return nil
	}
	slices.SortStableFunc(hits, func(x, y styleHit) int {
		return cmp.Or(cmp.Compare(y.longestHit, x.longestHit), cmp.Compare(y.relevance, x.relevance),
			cmp.Compare(x.kind, y.kind), cmp.Compare(x.id, y.id))
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]string, 0, len(hits))
	for _, h := range hits {
		if line := prompts.FormatEntityCommunicationStyle(lang, h.name, h.style); line != "" {
			out = append(out, line)
		}
	}
	return out
}
