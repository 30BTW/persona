package cardpolicy

import (
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkCard constructs the question interaction for a work state waiting on the user.
func WorkCard(machine string, c proto.Session, w proto.WorkState, id, toolName, sessionTitle string, ttl time.Duration, now time.Time) proto.Interaction {
	ix := proto.Interaction{
		ID: id, MachineID: machine, SessionID: c.SessionID, SessionTitle: sessionTitle, Cwd: c.Cwd,
		Kind: proto.IxQuestion, ToolName: toolName, Summary: w.Line, Questions: w.Questions, CanCancel: true, NoHandBack: true,
		CreatedAt: now.UTC(), ExpiresAt: w.TurnAt.Add(ttl).UTC(),
	}
	if c.Agent != "" && c.Agent != "claude" {
		ix.Agent, ix.AgentLabel = c.Agent, c.AgentLabel
	}
	return ix
}

// MarkWorkCardDefers marks options that the manager settles locally without messaging the agent.
func MarkWorkCardDefers(ix proto.Interaction, isLocal func(proto.Question, string) bool) proto.Interaction {
	ix.Questions = append([]proto.Question(nil), ix.Questions...)
	for i, q := range ix.Questions {
		q.Options = append([]proto.QuestionOption(nil), q.Options...)
		for j, o := range q.Options {
			if o.Action != "" || q.MultiSelect {
				continue
			}
			if isLocal(q, o.Label) {
				q.Options[j].Action = proto.QuestionOptionDefer
			}
		}
		ix.Questions[i] = q
	}
	return ix
}

// WorkResolutionIsContinue reports whether r selects an offered retry/handled option rather than free-text input.
func WorkResolutionIsContinue(ix proto.Interaction, r proto.Resolution, continueOnly bool, canonical func(string) string) bool {
	if r.Cancel || r.Dismiss || !continueOnly {
		return false
	}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(r.Answers[q.Question])
		if a == "" {
			continue
		}
		offered := false
		for _, opt := range q.Options {
			if opt.Label == a || canonical(opt.Label) == canonical(a) {
				offered = true
				break
			}
		}
		if !offered {
			return false
		}
	}
	return true
}

// ParseWorkResolution collects non-empty answers paired with ix's questions and their canonical keys.
func ParseWorkResolution(ix proto.Interaction, r proto.Resolution, skipKey string, isDeferred func(proto.Question, string) bool, canonical func(string) string) ([][2]string, map[string]bool) {
	var items [][2]string
	only := map[string]bool{}
	for _, q := range ix.Questions {
		a := strings.TrimSpace(r.Answers[q.Question])
		if a == "" {
			continue
		}
		items = append(items, [2]string{q.Question, a})
		if isDeferred(q, a) {
			only[skipKey] = true
		} else {
			only[canonical(a)] = true
		}
	}
	return items, only
}

// JoinWorkAnswerSummary joins non-empty trimmed answer strings with "; ".
func JoinWorkAnswerSummary(answers []string) string {
	parts := make([]string, 0, len(answers))
	for _, a := range answers {
		if a = strings.TrimSpace(a); a != "" {
			parts = append(parts, a)
		}
	}
	return strings.Join(parts, "; ")
}

// PrependLinkQuestion prepends an authorization link question and caps the card at 4 questions.
func PrependLinkQuestion(questions []proto.Question, q proto.Question) []proto.Question {
	out := append([]proto.Question{q}, questions...)
	if len(out) > 4 {
		out = out[:4]
	}
	return out
}

// WorkDefers reports whether canonicalized answers consist solely of a local defer choice.
func WorkDefers(only map[string]bool, skip, notNow, stop, hold string) bool {
	return len(only) == 1 && (only[skip] || only[notNow] || only[stop] || only[hold])
}

// IsWorkContinueOnly reports whether parsed answers select only a continue/retry/authed option.
func IsWorkContinueOnly(itemCount int, only map[string]bool, retry, handled, authed string) bool {
	return itemCount > 0 && len(only) == 1 && (only[retry] || only[handled] || only[authed])
}

// WorkResolutionSends reports whether resolving ix with r sends a message to the agent.
func WorkResolutionSends(ix proto.Interaction, r proto.Resolution, skip, notNow, stop, hold, wait string, isDeferred func(proto.Question, string) bool, canonical func(string) string) bool {
	if r.Cancel || r.Dismiss {
		return false
	}
	items, only := ParseWorkResolution(ix, r, skip, isDeferred, canonical)
	return len(items) > 0 && !WorkDefers(only, skip, notNow, stop, hold) && !(len(only) == 1 && only[wait])
}

// RetiredInferredCard reports whether a persisted work entry is a legacy card read off reply prose.
func RetiredInferredCard(by, interactionID string, questionCount int, byConvReply, byModel string) bool {
	return by == byConvReply || by == byModel && (interactionID != "" || questionCount > 0)
}

// AnswerLabel renders canonical answer a in language l using keys and tr.
func AnswerLabel(l i18n.Lang, a string, keys map[string]string, tr func(i18n.Lang, string) string) string {
	if k, ok := keys[a]; ok {
		return tr(l, k)
	}
	return a
}

// CanonicalAnswer maps a localized card answer label back to its canonical key across all supported languages.
func CanonicalAnswer(a string, keys map[string]string, tr func(i18n.Lang, string) string) string {
	for name, k := range keys {
		for _, l := range i18n.Langs {
			if tr(l, k) == a {
				return name
			}
		}
	}
	return a
}

// ApprovalCovers reports whether an approved next step covers w's risky wait without new risky actions or links.
func ApprovalCovers(approvedThen string, w *proto.WorkState) bool {
	if approvedThen == "" || w.Phase != proto.WorkBlocked || w.Wait == "" || w.Link != nil {
		return false
	}
	approved := strings.ToLower(approvedThen)
	for _, word := range RiskyWordsIn(w.Then) {
		if !strings.Contains(approved, word) {
			return false
		}
	}
	return true
}

// SupersededCard drops curInteractionID from cards when a later turn's work entry replaces it.
func SupersededCard(curInteractionID string, curTurnAt time.Time, curOn string, curRetries int, nextInteractionID string, nextTurnAt time.Time, nextPhase proto.WorkPhase, nextBy string, cards map[string]proto.Interaction) (string, bool) {
	if curInteractionID == "" || curInteractionID == nextInteractionID {
		return "", false
	}
	later := nextTurnAt.After(curTurnAt.Add(2 * time.Second))
	retired := curOn == proto.WaitUser && curRetries > 0 && nextPhase == "" && nextBy == "rule" && nextTurnAt.After(curTurnAt)
	if !later && !retired {
		return "", false
	}
	_, out := cards[curInteractionID]
	delete(cards, curInteractionID)
	return curInteractionID, out
}

// CardSessionGone tracks how long a card's session has been missing from its machine's list.
func CardSessionGone(id, why string, now time.Time, goneAfter time.Duration, gone map[string]time.Time) bool {
	if why != "gone" || id == "" {
		delete(gone, id)
		return false
	}
	since, ok := gone[id]
	if !ok {
		if len(gone) > 1000 {
			clear(gone)
		}
		gone[id] = now
		return false
	}
	return now.Sub(since) >= goneAfter
}

// HTTPSLink reports whether u is a valid http(s) URL with a non-empty host.
func HTTPSLink(u string) bool {
	p, err := url.Parse(strings.TrimSpace(u))
	return err == nil && (p.Scheme == "https" || p.Scheme == "http") && p.Host != ""
}

// MayBeRuleUserWorkCard is a lock-free superset check for AdvanceOverdue: it reports whether ix may be a
// manager-raised rule work card that only the user can resolve, to be verified off-lock against the session's
// work state.
func MayBeRuleUserWorkCard(ix proto.Interaction) bool {
	return !ix.Private && ix.Kind == proto.IxQuestion && ix.ToolName == assistantwire.WorkCardTool && len(ix.Questions) > 0
}

var ruleUserWorkHeaders = []string{
	"assistant-agents_work.header_wakes",
	"assistant-agents_work.header_limit",
	"assistant-agents_work.header_model",
}

// RuleUserWorkCard reports whether ix is a manager-raised rule work card that only the user can unblock:
// wake cap reached, usage limit (no reset time without automatic resume, or still hit after maxLimitContinues
// automatic continues), invalid-argument stop, model fallback unavailable, or non-transient model error.
//
// When hasWork is true, work is the card's matching SessionWork entry (same interaction ID) and decides
// authoritatively, excluding closeout statement cards (Closeout != nil) and link-attached auth cards
// (Link != nil; authorization-link cards with external login URLs go straight to the owner via
// OwnerAuthLinkQuestion rather than parking on the ladder). Without a matching SessionWork entry, localized
// rule headers (header_wakes, header_limit, header_model) identify the card, while header_auth is excluded.
func RuleUserWorkCard(ix proto.Interaction, hasWork bool, work proto.WorkState) bool {
	if !MayBeRuleUserWorkCard(ix) {
		return false
	}
	if hasWork {
		return work.By == "rule" && work.On == proto.WaitUser && work.Closeout == nil && work.Link == nil
	}
	header := strings.TrimSpace(ix.Questions[0].Header)
	if header == "" {
		return false
	}
	for _, key := range ruleUserWorkHeaders {
		for _, l := range i18n.Langs {
			if i18n.T(l, key) == header {
				return true
			}
		}
	}
	return false
}

// RuleUserWorkCardFor checks RuleUserWorkCard using lookup for ix's machine and canonical machine fallback.
// Only a SessionWork entry whose interactionID matches ix.ID decides via work state; missing or mismatched
// entries fall back to localized rule headers.
func RuleUserWorkCardFor(ix proto.Interaction, canonicalMachine string, lookup func(machine, session string) (interactionID string, work proto.WorkState, ok bool)) bool {
	if !MayBeRuleUserWorkCard(ix) {
		return false
	}
	if id, work, ok := lookup(ix.MachineID, ix.SessionID); ok && id == ix.ID {
		return RuleUserWorkCard(ix, true, work)
	}
	if canonicalMachine != "" && canonicalMachine != ix.MachineID {
		if id, work, ok := lookup(canonicalMachine, ix.SessionID); ok && id == ix.ID {
			return RuleUserWorkCard(ix, true, work)
		}
	}
	return RuleUserWorkCard(ix, false, proto.WorkState{})
}

// LadderRoutable is Routable for a supervised task's ladder (routeAsk, restoreRoute, waitingCards). A work card
// that only states what its agent waits for goes up too: its supervisor can act on it, and the ladder holds and
// reminds, where handNonOwnerCard would hold it until it expires. A custody chain keeps Routable.
func LadderRoutable(ix proto.Interaction, asksForInput bool) bool {
	return Routable(ix, asksForInput) || ix.Kind == proto.IxQuestion && ix.ToolName == assistantwire.WorkCardTool && len(ix.Questions) > 0
}

// AsksForInput reports whether ix actually asks something. An agent's own question (AskUserQuestion, a Codex
// request) waits for input by itself. A card the manager made from a stopped turn's text (WorkCardTool) asks only
// when one of its questions has a question mark or at least two non-canned options.
func AsksForInput(ix proto.Interaction, isCanned func(string) bool) bool {
	if ix.ToolName != assistantwire.WorkCardTool {
		return true
	}
	for _, q := range ix.Questions {
		if strings.ContainsAny(q.Question, "?？") {
			return true
		}
		own := 0
		for _, o := range q.Options {
			if !isCanned(o.Label) {
				own++
			}
		}
		if own >= 2 {
			return true
		}
	}
	return false
}
