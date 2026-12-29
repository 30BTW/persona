package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/outboundonce"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ---- POST /api/v1/inbox/{id}/suggestion ----

// Actions on a suggestion.
const (
	suggestConfirm  = "confirm"
	suggestReject   = "reject"
	suggestInstruct = "instruct"
)

type suggestionReq struct {
	Version int     `json:"version"`
	Action  string  `json:"action"`
	Text    *string `json:"text"`
	// Changes is the exact document-move selection a legacy mirror confirmation made. Nil preserves the card's stored
	// selection; a non-nil empty slice explicitly deselects every stored move.
	Changes *[]DocChange `json:"changes,omitempty"`
	// Due is a to-do suggestion's due time as the user left it (a day or a moment, "" none); absent keeps the suggestion's.
	Due            *string         `json:"due"`
	Section        *string         `json:"section,omitempty"`
	StartNew       *bool           `json:"start_new,omitempty"`
	Readonly       *bool           `json:"readonly,omitempty"`
	ClientID       string          `json:"client_id"`
	SelectedSender proto.SenderKey `json:"selected_sender,omitempty"`
}

var (
	errSuggestionStale    = i18n.ErrEnglish("inbox-errors.suggestion_stale")
	errReplyTargetChanged = i18n.ErrEnglish("assistant-inbox.reply_target_changed")
	errAnswerOnly         = requestrole.ErrAnswerOnly
)

func (s *Service) inboxSuggestionRoutes() {
	s.handle("POST /api/v1/inbox/{id}/suggestion", func(w http.ResponseWriter, r *http.Request) {
		if !inboxItemUp(s, w, r) {
			return
		}
		var in suggestionReq
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if key := inboxreconcile.ValidateSuggestionAction(in.Action, in.Text); key != "" {
			apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish(key))
			return
		}
		if !inboxcontext.CheckExtensionSuggestionConfirm(w, r, in.Action, suggestConfirm) {
			return
		}
		if in.SelectedSender != "" && !ownFullDevice(r) {
			apierr.Write(w, http.StatusForbidden, errAnswerOnly)
			return
		}
		it, err := s.actOnSuggestion(r.Context(), r.PathValue("id"), in, fullRole(r))
		if err == nil {
			apierr.WriteJSON(w, it)
			return
		}
		if inboxreconcile.WriteSuggestionRouteError(w, err, it, it.ID != "", ledger.ErrNoItem,
			errSuggestionStale, errInboxItemDone, errInboxInvalidSender, errInboxSenderChanged, errAnswerOnly,
			errInboxTodoSection, errMailReplyTargetChanged, errReplyPolicyBlocked, errors.As(err, new(errSuggestion))) {
			return
		}
		if !s.writeInboxSendError(w, r, "suggestion", r.PathValue("id"), err, it) {
			status, body := apierr.NodeSendError(w, inboxreconcile.NormalizeSuggestionSendErr(err, db.ErrConversationDeleted, ErrNoDevice))
			if it.ID != "" {
				body["item"] = it
			}
			apierr.WriteBody(w, status, body)
		}
	})
}

// actOnSuggestion confirms, rejects or answers the item's current suggestion, at the version the user saw. An
// instruction at version 0 is also accepted when no suggestion is current. full is false for an answer-only device
// (the watch): it may only confirm a reply or a conclusion, as text.
func (s *Service) actOnSuggestion(ctx context.Context, id string, in suggestionReq, full bool) (InboxItem, error) {
	if in.SelectedSender != "" {
		if !full {
			return InboxItem{}, errAnswerOnly
		}
		if in.Action != suggestConfirm || !validSelectedSenderKey(in.SelectedSender) {
			return InboxItem{}, errInboxInvalidSender
		}
	}
	inboxCfg := s.inboxConfig(ctx)
	haveFreshCfg := false
	var preVeto *InboxReplyPolicySnapshot
	var vetoErr error
	if in.Action == suggestConfirm {
		b := &s.inbox
		b.Hold()
		it := b.Held().Items()[id]
		unlockListed := func(err error) (InboxItem, error) {
			out := it.Listed()
			b.Release()
			return out, err
		}
		policyConfirm, policyReply, edited := false, false, false
		var itemData replyPolicyItemData
		if it != nil {
			g := record.CurrentSuggestion(it)
			if g != nil && g.Kind == SuggestReply && !g.Handback && g.Version == in.Version {
				if a := record.SuggestionAttempt(it, g.Version); a != nil && (a.Status == suggestionSending || a.Status == suggestionUnknown) {
					return unlockListed(unknownSuggestionReply())
				}
				if g.ReplyPublicationFailed || g.ReplyPublicationPending {
					return unlockListed(errInboxNotPersisted)
				}
			}
			if in.SelectedSender != "" && g != nil && g.Version == in.Version {
				_, eligible := extractInboxOutboundSpec(it)
				if !eligible || g.Kind != SuggestReply || g.Handback || len(g.Changes) > 0 || (in.Changes != nil && len(*in.Changes) > 0) {
					return unlockListed(errInboxInvalidSender)
				}
			}
			policyReply = g != nil && g.Kind == SuggestReply && !g.Handback && g.Version == in.Version
			policyConfirm = g != nil && (g.Kind == SuggestReply || g.Kind == SuggestAgent) && g.Version == in.Version
			if policyConfirm && in.Text != nil {
				proposed := strings.TrimSpace(*in.Text)
				edited = proposed != "" && proposed != g.Text
				if edited {
					itemData = snapshotItemForReplyPolicyLocked(it)
					instruction := it.ReplyInstruction
					if instruction == nil {
						instruction = record.ChainReplyInstruction(it.Chain)
					}
					itemData = replyPolicyItemWithInstruction(itemData, instruction)
				}
			}
		}
		b.Release()
		if policyConfirm {
			// Reply and Agent confirmations use fresh authorization. The edit veto runs before consuming any card or
			// reserving a send, and a second fresh read closes a policy transition during its model call.
			freshErr := func(fallback error) error {
				if !full {
					return errAnswerOnly
				}
				return fallback
			}
			checkVisLocked := func(live *InboxItem, vis *assistantwire.InboxVisibilityConfig) (InboxItem, bool) {
				if live != nil && b.VisibilityWithMembersExcludedLocked(live, vis) {
					return live.Listed(), true
				}
				return InboxItem{}, false
			}
			checkAgentHandbackDenied := func(gate func(*InboxItem, *InboxSuggestion) error) bool {
				b.Hold()
				defer b.Release()
				live := b.Held().Items()[id]
				g := record.CurrentSuggestion(live)
				return live != nil && g != nil && g.Version == in.Version &&
					(g.Kind == SuggestAgent || g.Kind == SuggestReply && g.Handback) && gate(live, g) != nil
			}
			vetoCfg, err := s.inboxConfigFresh(ctx)
			if err != nil {
				return InboxItem{}, freshErr(errReplyPolicyBlocked)
			}
			b.Hold()
			visibilityItem, visibilityDenied := checkVisLocked(b.Held().Items()[id], vetoCfg.Visibility)
			b.Release()
			if visibilityDenied {
				return visibilityItem, errCannotReply
			}
			recheckFresh := func(failErr error) (assistantwire.InboxConfig, bool, InboxItem, error) {
				freshCfg, err := s.inboxConfigFresh(ctx)
				if err != nil {
					return assistantwire.InboxConfig{}, false, InboxItem{}, freshErr(failErr)
				}
				b.Hold()
				live := b.Held().Items()[id]
				changed := live != nil && replyPolicyItemApplies(freshCfg.ReplyPolicy, live) &&
					(!replyPolicyItemApplies(vetoCfg.ReplyPolicy, live) || !reflect.DeepEqual(vetoCfg.ReplyPolicy, freshCfg.ReplyPolicy))
				visItem, visDenied := checkVisLocked(live, freshCfg.Visibility)
				b.Release()
				if visDenied {
					return assistantwire.InboxConfig{}, false, visItem, errCannotReply
				}
				return freshCfg, changed, InboxItem{}, nil
			}
			if legacyReplyPolicyConfig(vetoCfg.ReplyPolicy) {
				vetoErr = s.vetoEditedReply(ctx, id, in, vetoCfg.ReplyPolicy)
				freshCfg, configChanged, visItem, err := recheckFresh(errReplyPolicyDenied)
				if err != nil {
					return visItem, err
				}
				if vetoErr != nil {
					return InboxItem{}, vetoErr
				}
				if configChanged || checkAgentHandbackDenied(func(l *InboxItem, g *InboxSuggestion) error { return replyPolicyActionGate(l, g, freshCfg.ReplyPolicy) }) {
					return InboxItem{}, errReplyPolicyDenied
				}
				inboxCfg, haveFreshCfg = freshCfg, true
			} else {
				vetoPolicy := compileReplyPolicy(vetoCfg.ReplyPolicy)
				b.Hold()
				vetoApplies := vetoPolicy.appliesToItem(b.Held().Items()[id])
				b.Release()
				if edited && vetoApplies {
					preVeto, vetoErr = s.gateReplyPolicySend(ctx, vetoPolicy, itemData, strings.TrimSpace(*in.Text))
				}
				freshCfg, configChanged, visItem, err := recheckFresh(errReplyPolicyBlocked)
				if err != nil {
					return visItem, err
				}
				freshPolicy := compileReplyPolicy(freshCfg.ReplyPolicy)
				recordVeto := vetoErr != nil && policyReply && !configChanged && freshPolicy.enabled &&
					reflect.DeepEqual(vetoCfg.ReplyPolicy, freshCfg.ReplyPolicy)
				if (vetoErr != nil || configChanged) && !recordVeto {
					return InboxItem{}, errReplyPolicyBlocked
				}
				if vetoErr == nil && checkAgentHandbackDenied(func(l *InboxItem, g *InboxSuggestion) error {
					return verifyReplyPolicySuggestionLocked(l, g, nil, freshPolicy)
				}) {
					return InboxItem{}, errReplyPolicyBlocked
				}
				inboxCfg, haveFreshCfg = freshCfg, true
			}
		} else if it != nil {
			// Local to-do/conclusion operations need fresh configuration only when a visibility boundary is configured.
			// With no such boundary, retain upstream's behavior during a reply-policy configuration outage.
			freshCfg, err := s.inboxConfigFresh(ctx)
			if err != nil {
				if inboxCfg.Visibility != nil {
					return InboxItem{}, errCannotReply
				}
			} else {
				inboxCfg, haveFreshCfg = freshCfg, true
			}
		}
	}
	enabled := inboxCfg.Agent.Enabled
	policy := compileReplyPolicy(inboxCfg.ReplyPolicy)
	b := &s.inbox
	b.Hold()
	it := b.Held().Items()[id]
	if it == nil {
		b.Release()
		return InboxItem{}, ledger.ErrNoItem
	}
	unlockListed := func(err error) (InboxItem, error) {
		out := it.Listed()
		b.Release()
		return out, err
	}
	g := record.CurrentSuggestion(it)
	switch {
	case !it.Open():
		b.Release()
		return InboxItem{}, errInboxItemDone
	case g == nil && (in.Version != 0 || in.Action != suggestInstruct), g != nil && g.Version != in.Version:
		return unlockListed(errSuggestionStale)
	}
	if b.VisibilityWithMembersExcludedLocked(it, inboxCfg.Visibility) && in.Action != suggestReject {
		return unlockListed(errCannotReply)
	}
	text := ""
	if g != nil {
		text = g.Text
	}
	if in.Text != nil && strings.TrimSpace(*in.Text) != "" {
		text = strings.TrimSpace(*in.Text)
	}
	if !full && (g == nil || in.Action != suggestConfirm || g.Kind == SuggestAgent || g.Kind == SuggestTodo || g.Kind == SuggestHandoff || g.Handback || len(g.Changes) > 0 || !haveFreshCfg || inboxCfg.AgentPrefixesUnreadable || assistantwire.AsksAgentWith(text, inboxCfg.AgentPrefixes)) {
		b.Release()
		return InboxItem{}, errAnswerOnly
	}
	if g != nil && in.Action == suggestConfirm && !record.ReplySuggestionTargetChanged(it, g) && legacyReplyPolicyConfig(inboxCfg.ReplyPolicy) {
		if err := replyPolicyActionGate(it, g, inboxCfg.ReplyPolicy); err != nil {
			return unlockListed(err)
		}
	}
	if g != nil && g.Kind == SuggestReply && in.Action == suggestConfirm && !g.Handback {
		if it.Agent != nil && it.Agent.AutoAgentNotify != nil && it.Agent.AutoAgentNotify.AgentStopped {
			it.Agent.AutoAgentNotify = nil
		}
		return s.confirmSuggestionReplyLocked(ctx, it, g, in, inboxCfg.ReplyPolicy, policy, preVeto, vetoErr)
	}
	if in.SelectedSender != "" {
		return unlockListed(errInboxInvalidSender)
	}
	ownerPromise := it.Connector != nil && it.Connector.OwnerPromise != nil
	if ownerPromise && g != nil && g.Kind == SuggestTodo && in.Action == suggestReject {
		write := ledger.BeginWrite(it)
		it.Suggestion = nil
		b.File(it, time.Now(), "dismissed")
		b.Settle(write)
		b.Release()
		if s.saveWrites(ctx, []*ledger.Write{write}, "the dismissed promise")[it.ID] {
			return InboxItem{}, errInboxNotPersisted
		}
		b.Hold()
		defer b.Release()
		return it.Listed(), nil
	}
	// Older external to-do cards also carry a conversation. Dispatch by kind.
	if g != nil && g.Conversation != nil && (g.Kind == SuggestReply || g.Kind == SuggestAgent || g.Kind == SuggestConclusion) {
		resetInboxFollowChecks(it)
		return s.actOnHandedSuggestion(ctx, it, g, in, text) // it lets b.mu go
	}
	var todoFields db.PersonalTodoFieldsEdit
	if g != nil && g.Kind == SuggestTodo && in.Action == suggestConfirm && !g.Handback {
		var err error
		todoFields, err = inboxTodoFields(in.Section)
		if err != nil {
			b.Release()
			return InboxItem{}, err
		}
	}
	w := ledger.BeginWrite(it)
	if in.Action == suggestInstruct {
		it.InvalidateExternalReview()
	}
	resetInboxFollowChecks(it)
	if it.Agent == nil { // an old draft's item, or a first instruction: its conversation's bookkeeping starts here
		it.Agent = &InboxAgent{State: AgentSkipped}
	}
	now := time.Now()
	l := b.UserLang()
	edited := g != nil && text != g.Text
	// The suggestion is taken now, under the lock: a second confirmation of it (another device, a retry) is stale.
	if g != nil && g.OnDemand && (in.Action == suggestReject || in.Action == suggestInstruct) {
		rememberRejectedReplyDraft(it, g.Text)
	}
	it.Suggestion = nil
	it.Agent.ClearTurnRetry(true)
	if in.Action == suggestConfirm || in.Action == suggestReject {
		it.ReplyInstruction = nil
		if it.Agent.AutoAgentNotify != nil && it.Agent.AutoAgentNotify.AgentStopped {
			it.Agent.AutoAgentNotify = nil
		}
	}
	if it.Agent.State == AgentDrafted {
		it.Agent.State = AgentSkipped
	}
	execute := g != nil && in.Action == suggestConfirm && !g.Handback
	switch {
	case in.Action == suggestReject:
		it.ReplyInstruction = nil
		if g.OnDemand {
			it.RejectedReplyDraft = g.Text // legacy single-value field; keep it for stored-row compatibility
			it.RejectedReplyDrafts = append(it.RejectedReplyDrafts, g.Text)
		}
		b.ChainAdd(it, rejectedEntry(l, g.Text, now))
		b.flushInboxWakes(it, now)
		b.tell(it, inboxNote{Name: prompts.NoteRejected, Text: g.Text}, true, now)
		it.SetHandling(HandlingLooking, "", now)
	case in.Action == suggestInstruct:
		words := strings.TrimSpace(*in.Text)
		b.ChainAdd(it, instructedEntry(l, words, now))
		instruction := it.Chain[len(it.Chain)-1]
		it.ReplyInstruction = &instruction
		b.flushInboxWakes(it, now)
		b.tell(it, inboxNote{Name: prompts.NoteInstructed, Text: words}, true, now)
		it.SetHandling(HandlingLooking, "", now)
	case !execute: // handback: the conversation does it
		b.ChainAdd(it, confirmedEntry(l, text, edited, now))
		b.flushInboxWakes(it, now)
		b.tell(it, inboxNote{Name: prompts.NoteHandback, Text: text, Edited: edited}, true, now)
		it.SetHandling(HandlingLooking, "", now)
	case g.Kind == SuggestConclusion:
		b.ChainAdd(it, confirmedEntry(l, text, false, now))
		record.ClearClosedAgent(it.Agent)
		it.SetHandling(HandlingDone, "", now)
		b.File(it, now, "user")
	case g.Kind == SuggestHandoff:
		b.Relist(it.ID)
	default:
		b.ChainAdd(it, confirmedEntry(l, text, edited, now))
	}
	if !enabled && !execute {
		b.releaseInboxAgent(it, HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), now, false)
	}
	guarded := !execute && (!enabled || w.UnderReview())
	if guarded {
		b.Settle(w)
	}
	tell := enabled && it.Agent != nil && len(it.Agent.Pending) > 0
	last, externalAsked := it.Last, it.ExternalAsked
	b.Release()
	if !execute || g.Kind == SuggestConclusion {
		if guarded {
			if failed := s.saveWrites(ctx, []*ledger.Write{w}, "its suggestion response"); failed[it.ID] {
				return InboxItem{}, errInboxNotPersisted
			}
		} else {
			s.saveInbox(ctx, []*InboxItem{it})
		}
		if tell {
			s.tellSoon(ctx, it)
		}
		if execute && g.Kind == SuggestConclusion {
			settleInboxSpawnedTodos(ctx, s, it.ID, inboxcontext.TriggerArchived)
		}
		b.Hold()
		out := it.Listed()
		b.Release()
		return out, nil
	}
	if g.Kind == SuggestAgent {
		return s.confirmAgent(ctx, it, g, text, edited, in.StartNew, in.Readonly)
	}
	if g.Kind == SuggestHandoff {
		return s.confirmHandoff(ctx, it, g, text, edited, in.ClientID)
	}
	if g.Kind == SuggestTodo {
		due := g.Due
		if in.Due != nil {
			due = strings.TrimSpace(*in.Due)
		}
		var sourceNote *string
		if externalAsked != "" && g.SourceOf == externalAsked {
			sourceNote = &g.Note
		}
		out, err := s.confirmTodo(ctx, it, text, due, todoFields, sourceNote)
		if err != nil {
			b.Hold()
			if b.Held().Items()[id] == it && it.Open() && it.Suggestion == nil && it.SuggestSeq == g.Version {
				// The same card can retry a failed task write. A new
				// suggestion or any explicit filing has priority.
				it.Suggestion = g
			}
			b.Release()
		}
		return out, err
	}
	if g.Kind != SuggestReply {
		return InboxItem{}, errSuggestionStale
	}
	return s.confirmReply(ctx, it, g, text, edited, last, in.ClientID)
}

func confirmedEntry(l i18n.Lang, text string, edited bool, now time.Time) InboxChainEntry {
	return InboxChainEntry{Kind: ChainConfirmed, At: now.UTC(), Text: inboxreconcile.ConfirmedChainText(l, edited), Detail: text, Edited: edited}
}
func rememberRejectedReplyDraft(it *InboxItem, text string) {
	if it != nil {
		it.RejectedReplyDraft, it.RejectedReplyDrafts = inboxreconcile.RememberRejectedDraft(it.RejectedReplyDraft, it.RejectedReplyDrafts, text)
	}
}
func rejectedEntry(l i18n.Lang, text string, now time.Time) InboxChainEntry {
	return InboxChainEntry{Kind: ChainRejected, At: now.UTC(), Text: i18n.T(l, "assistant-inbox_chain.rejected"), Detail: clip(text, 600)}
}
func instructedEntry(l i18n.Lang, words string, now time.Time) InboxChainEntry {
	return InboxChainEntry{Kind: ChainInstructed, At: now.UTC(), Text: i18n.T(l, "assistant-inbox_chain.instructed", i18n.Args{"text": clip(oneLine(words), 40)}), Detail: words}
}

// confirmReply sends the confirmed reply as shown (or as the user edited it) through the same once-only path as
// /reply, but keeps the event open: it waits for the other side (handling waiting), and the conversation is told.
// A send that fails leaves the event Needs you without a suggestion.
func (s *Service) confirmReply(ctx context.Context, it *InboxItem, g *InboxSuggestion, text string, edited bool, last, clientID string) (InboxItem, error) {
	if !validClientID(clientID) { // the same suggestion confirmed again is the same send
		clientID = namedClientID(fmt.Sprintf("suggestion\n%s\n%d", it.ID, g.Version))
	}
	var err error
	if target := g.MailTarget; target != nil {
		_, err = s.replyInboxCheckedDo(ctx, it.ID, text, clientID, false, false, &target.UID, &target.Version, g.Changes...)
	} else if it.Mail != nil {
		// A pre-upgrade mail suggestion cannot prove which message its text answered. Never guess after a read sync.
		err = errMailReplyTargetChanged
	} else {
		// Non-mail suggestions keep their legacy path; new mail suggestions always name a target.
		_, err = s.replyInboxDoMentions(ctx, it.ID, text, clientID, false, false, activeReplyMentions(text, g.Mentions), g.Changes...)
	}
	b := &s.inbox
	now := time.Now()
	loc := s.location(ctx)
	b.Hold()
	if err != nil {
		b.failHandling(it, i18n.T(b.UserLang(), "assistant-inbox_chain.failed_send"), now)
	} else {
		it.Agent.SentOf = last
		b.waitForOtherSide(it, defaultInboxFollow(now), ViaUser, now, loc, false)
		b.tell(it, inboxNote{Name: prompts.NoteSent, Text: text, Edited: edited}, false, now)
	}
	out := it.Listed()
	b.Release()
	s.saveInbox(ctx, []*InboxItem{it})
	if err == nil {
		s.tellSoon(ctx, it)
		settleInboxSpawnedTodos(ctx, s, it.ID, inboxcontext.TriggerReplied)
	}
	return out, err
}

func executeInboxAgentConfirm(ctx context.Context, s *Service, it *InboxItem, g *InboxSuggestion, text, callerSession string,
	startNewOverride, readonlyOverride *bool, auto bool, queryFresh func(context.Context) (assistantwire.InboxConfig, error), hs *handoffStart) (continued bool, machine, session string, turnFloor *time.Time, aborted bool, abortedOut InboxItem, err error) {
	hubMachine := s.settings(ctx).MachineID
	continueSession, effectiveReadonly := inboxreconcile.ResolveAgentConfirmOverrides(g.SessionID != "", g.Readonly, startNewOverride, readonlyOverride)
	launchPrompt := text
	if auto {
		launchPrompt = inboxautoagent.WrapPrompt(text)
	}
	b := &s.inbox
	var priorStopTurnAt *time.Time
	linked, cwd := false, ""
	if continueSession {
		machine, session = g.MachineID, g.SessionID
		b.Hold()
		linked = inboxItemLinksAgent(it, machine, session)
		priorStopTurnAt = inboxreconcile.LatestTurnAt(it.Chain, func(e InboxChainEntry) (*time.Time, bool) {
			return e.TurnAt, e.Kind == ChainAgentStopped && inboxChainSession(e, machine, session)
		})
		b.Release()
	} else {
		machine = cmp.Or(g.MachineID, hubMachine)
		cwd, _, _ = guardInboxAgentCwd(ctx, s, callerSession, machine, g.Cwd, "~", false)
		cwd = cmp.Or(cwd, "~")
	}
	loc := s.location(ctx)
	// Settings resolution can block. Reauthorize the live item and exact suggestion immediately before launch/send.
	freshCfg, cfgErr := queryFresh(ctx)
	if cfgErr != nil {
		err = errReplyPolicyBlocked
	} else {
		b.Hold()
		if auto {
			allowed, pauseReason := inboxautoagent.AllowsAutoStartForTierAt(freshCfg.Agent, b.PolicyAutoAgentLocked(it), it.ResponseTier, time.Now(), loc)
			abortedNow, saveNow := inboxautoagent.CheckAutoConfirmGuard(b.Held().Items()[it.ID] == it, it.Open(), freshCfg.Agent.Enabled, allowed, pauseReason,
				func() {
					if it.Agent != nil {
						it.Agent.AutoAgentNotify = nil
					}
				},
				func(reason string) {
					if it.Suggestion == nil && it.SuggestSeq == g.Version {
						restored := *g
						restored.AutoStartAt, restored.AutoStartPaused = nil, reason
						it.Suggestion = &restored
					}
				},
				func() {
					b.releaseInboxAgent(it, HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), time.Now(), false)
				})
			if abortedNow {
				var out InboxItem
				if saveNow {
					out = it.Listed()
				}
				b.Release()
				if saveNow {
					s.saveInbox(ctx, []*InboxItem{it})
				}
				return continueSession, machine, session, nil, true, out, nil
			}
		}
		var legacyErr error
		if legacyReplyPolicyConfig(freshCfg.ReplyPolicy) {
			legacyErr = replyPolicyActionGate(it, g, freshCfg.ReplyPolicy)
		}
		switch {
		case b.VisibilityWithMembersExcludedLocked(it, freshCfg.Visibility):
			err = errCannotReply
		case auto && b.PolicyTwinLocked(it) == TwinNever:
			err = errCannotReply
		case legacyErr != nil:
			err = legacyErr
		case verifyReplyPolicySuggestionLocked(it, g, nil, compileReplyPolicy(freshCfg.ReplyPolicy)) != nil:
			err = errReplyPolicyBlocked
		}
		b.Release()
	}
	if err != nil {
		return continueSession, machine, session, nil, false, InboxItem{}, err
	}
	continued, machine, session, turnFloor, err = inboxreconcile.DispatchAgentConfirm(
		continueSession, machine, cwd, session, launchPrompt, g.Tier, g.Model, effectiveReadonly, linked, priorStopTurnAt,
		func(m, sid string) bool { return inboxSessionDeleted(ctx, s, m, sid) },
		func(m, sid string) (proto.Session, bool, bool) { return s.inboxAgentSession(ctx, m, sid) },
		func(args json.RawMessage) error {
			_, err := s.runTool(withInboxAgentResume(outboundonce.WithOwnerConfirmed(ctx)), hubMachine, callerSession, "agent_send", args)
			return err
		},
		func(args json.RawMessage) error {
			runCtx := outboundonce.WithOwnerConfirmed(ctx)
			if hs != nil {
				runCtx = context.WithValue(runCtx, handoffStartKey{}, hs)
			}
			_, err := s.runTool(runCtx, hubMachine, callerSession, "agent_start", args)
			return err
		},
	)
	return continued, machine, session, turnFloor, false, InboxItem{}, err
}

// confirmAgent starts or continues the Agent with the confirmed instruction: new starts use agent_start with
// optional tier/model/readonly routing, while verified ChainAgent continuations use agent_send (with resume).
func (s *Service) confirmAgent(ctx context.Context, it *InboxItem, g *InboxSuggestion, text string, edited bool, startNewOverride, readonlyOverride *bool) (InboxItem, error) {
	return startConfirmedInboxAgent(ctx, s, it, g, text, edited, false, startNewOverride, readonlyOverride)
}

func startConfirmedInboxAgent(ctx context.Context, s *Service, it *InboxItem, g *InboxSuggestion, text string, edited, auto bool, startNewOverride, readonlyOverride *bool) (InboxItem, error) {
	b := &s.inbox
	b.Hold()
	self := it.Agent.SessionID
	b.Release()
	continued, machine, session, turnFloor, aborted, abortedOut, err := executeInboxAgentConfirm(ctx, s, it, g, text, self, startNewOverride, readonlyOverride, auto, s.queryInboxConfig, nil)
	if aborted {
		return abortedOut, nil
	}
	enabled := s.inboxConfig(ctx).Agent.Enabled
	now := time.Now()
	var failNotify *assistantwire.Notification
	var lateAutoBrake *inboxautoagent.HardBrakeTarget
	b.Hold()
	if err != nil {
		reason := inboxreconcile.FormatAgentConfirmFailureReason(b.UserLang(), continued, err)
		if auto && it.Agent != nil && it.Agent.AutoAgentNotify != nil {
			n := inboxautoagent.BuildFailedNotification(b.UserLang(), it.ID, it.Title, reason,
				cmp.Or(it.Agent.MachineID, machine), it.Agent.SessionID, it.Agent.AutoAgentNotify.TriggerVersion)
			failNotify = &n
			it.Agent.AutoAgentNotify = nil
		}
		b.failHandling(it, reason, now)
	} else if auto && (b.Held().Items()[it.ID] != it || !it.Open()) {
		if !continued {
			if latest := it.LatestAgentLink(); latest != nil {
				machine, session = cmp.Or(latest.MachineID, machine), latest.SessionID
			}
		}
		if it.Agent != nil {
			it.Agent.AutoAgentNotify = nil
		}
		if session != "" {
			t := inboxautoagent.NewHardBrakeTarget(it.ID, "self_replied", "", "", machine, session)
			lateAutoBrake = &t
		}
	} else {
		if continued {
			b.ChainAdd(it, InboxChainEntry{Kind: ChainAgent, At: now.UTC(), TurnAt: turnFloor,
				Text: inboxreconcile.AgentConfirmText(b.UserLang(), true, text), Detail: text, Link: &InboxChainLink{Type: LinkSession, MachineID: machine, SessionID: session}})
			t := now.UTC()
			it.Agent.StartedAt = &t
		} else {
			if latest := it.LatestAgentLink(); latest != nil {
				machine, session = cmp.Or(latest.MachineID, machine), latest.SessionID
			}
			if self == "" { // no conversation recorded the start: the chain still links it
				b.ChainAdd(it, InboxChainEntry{Kind: ChainAgent, At: now.UTC(), Text: inboxreconcile.AgentConfirmText(b.UserLang(), false, text)})
			}
		}
		if session != "" {
			b.hardBrakes.Unsuppress(machine, session)
		}
		if auto && it.Agent != nil && it.Agent.AutoAgentNotify != nil {
			it.Agent.AutoAgentNotify.MachineID, it.Agent.AutoAgentNotify.SessionID = cmp.Or(machine, it.Agent.AutoAgentNotify.MachineID), session
		} else if !auto && it.Agent != nil {
			it.Agent.AutoAgentNotify = nil
		}
		it.SetHandling(HandlingAgent, "", now)
		b.tell(it, inboxNote{Name: prompts.NoteAgentStarted, Text: text, Edited: edited, AutoStarted: auto, Machine: machine, Session: session, Continued: continued}, false, now)
	}
	if !enabled && lateAutoBrake == nil {
		b.releaseInboxAgent(it, HandlingFailed, i18n.T(b.UserLang(), "assistant-inbox_agent.disabled"), now, false)
	}
	out := it.Listed()
	b.Release()
	if lateAutoBrake != nil {
		go executeInboxHardBrakes(context.WithoutCancel(ctx), s, []inboxautoagent.HardBrakeTarget{*lateAutoBrake})
		return out, nil
	}
	s.saveInbox(ctx, []*InboxItem{it})
	if failNotify != nil {
		sendInboxAutoAgentNotification(ctx, s, *failNotify)
	}
	if err == nil {
		s.tellSoon(ctx, it)
	}
	return out, err
}

func reconcileInboxAutoStarts(ctx context.Context, s *Service) {
	b := &s.inbox
	if !b.Loaded() {
		return
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		cfg = s.inboxConfig(ctx)
	}
	loc, now := s.location(ctx), time.Now()
	b.Hold()
	writes := inboxautoagent.MapWrites(b.Held().Items(), func(it *InboxItem) (*ledger.Write, bool) {
		if it == nil || it.Suggestion == nil || it.Suggestion.Kind != SuggestAgent || it.Suggestion.Handback || it.Suggestion.Conversation != nil {
			return nil, false
		}
		allowed, pause := inboxautoagent.AllowsAutoStartForTierAt(cfg.Agent, b.PolicyAutoAgentLocked(it), it.ResponseTier, now, loc)
		clearDeadline, nextPaused, changed := inboxautoagent.ReconcileSuggestionAutoStart(
			allowed, b.PolicyTwinLocked(it) == TwinNever, pause, it.Suggestion.AutoStartAt != nil, it.Suggestion.AutoStartPaused)
		if !changed {
			return nil, false
		}
		w := ledger.BeginWrite(it)
		if clearDeadline {
			it.Suggestion.AutoStartAt = nil
		}
		it.Suggestion.AutoStartPaused = nextPaused
		b.Settle(w)
		return w, true
	})
	b.Release()
	s.saveWrites(ctx, writes, "reconciled auto-start deadlines")
	syncInboxAutoStartWake(s, cfg.Agent, now)
}

func clearInboxDebouncesForCfg(ctx context.Context, s *Service, cfg InboxAgentConfig, now time.Time, only ...inboxMove) {
	b := &s.inbox
	if !inboxautoagent.HasAnyChatDebounce(cfg) {
		b.debounceWake.Stop()
	}
	b.Hold()
	writes := inboxautoagent.MapWrites(b.Held().Items(), func(it *InboxItem) (*ledger.Write, bool) {
		if it == nil || it.Agent == nil || it.Agent.DebounceUntil.IsZero() ||
			(len(only) > 0 && !slices.Contains(only, inboxMove{it.ID, it.Last})) ||
			!inboxautoagent.ChatDebounceExpired(it.Agent.DebounceUntil, now, inboxItemDebounceEnabled(b, it, cfg, now)) {
			return nil, false
		}
		w := ledger.BeginWrite(it)
		it.Timing().Released(it.Last)
		it.Agent.DebounceUntil = time.Time{}
		b.Settle(w)
		return w, true
	})
	b.Release()
	s.saveWrites(ctx, writes, "cleared chat debounce deadlines")
}

func syncInboxDebounceWake(s *Service, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	inboxautoagent.SyncOpenItemWake(b.Loaded(), cfg.Enabled && inboxautoagent.HasAnyChatDebounce(cfg),
		&b.debounceWake, b.live, b.Hold, b.Release, func(it *InboxItem) (time.Time, bool) {
			if it != nil && it.Open() && it.Agent != nil {
				return it.Agent.DebounceUntil, !it.Agent.DebounceUntil.IsZero()
			}
			return time.Time{}, false
		}, now, func() { s.handInbox(s.runCtx()) })
}

func syncInboxAutoStartWake(s *Service, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	inboxautoagent.SyncOpenItemWake(b.Loaded(), cfg.Enabled,
		&b.autoStartWake, b.live, b.Hold, b.Release, func(it *InboxItem) (time.Time, bool) {
			if it != nil && it.Open() && it.Suggestion != nil && it.Suggestion.Kind == SuggestAgent && !it.Suggestion.Handback && it.Suggestion.Conversation == nil && it.Suggestion.AutoStartAt != nil {
				return *it.Suggestion.AutoStartAt, true
			}
			return time.Time{}, false
		}, now, func() { checkInboxAutoAgents(s.runCtx(), s, time.Now(), false) })
}

func syncInboxDeliveryWake(s *Service, cfg InboxAgentConfig, now time.Time) {
	b := &s.inbox
	inboxautoagent.SyncOpenItemWake(b.Loaded(), cfg.Enabled && !s.stopping.Load(), &b.deliveryWake, b.live, b.Hold, b.Release, func(it *InboxItem) (time.Time, bool) {
		if it != nil && it.Open() && !it.VisibilityExcluded && it.Agent != nil && it.Agent.SessionID != "" && it.Agent.Wake && it.Agent.HasReadyPending() {
			return it.Agent.DeliveryHeldUntil()
		}
		return time.Time{}, false
	}, now, func() {
		if !s.stopping.Load() {
			s.handInbox(s.runCtx())
		}
	})
}

type autoAgentCandidate struct {
	id      string
	version int
	at      time.Time
}

func checkInboxAutoAgents(ctx context.Context, s *Service, now time.Time, wakeDebounced ...bool) {
	b := &s.inbox
	if !b.Loaded() {
		return
	}
	b.Hold()
	cands, debounceDeadlines, running := inboxautoagent.ScanAutoAgentSweep(b.Held().Items(),
		func(it *InboxItem) bool { return it != nil && it.Open() },
		func(it *InboxItem) bool {
			return b.Held().Acting(it.ID) || (it.Handling != nil && it.Handling.State == HandlingAgent && it.Agent != nil && it.Agent.AutoAgentNotify != nil)
		},
		func(it *InboxItem) (autoAgentCandidate, bool) {
			if g := it.Suggestion; g != nil && g.Kind == SuggestAgent && !g.Handback && g.Conversation == nil && g.AutoStartAt != nil {
				return autoAgentCandidate{id: it.ID, version: g.Version, at: *g.AutoStartAt}, true
			}
			return autoAgentCandidate{}, false
		},
		func(it *InboxItem) time.Time {
			if it.Agent != nil {
				return it.Agent.DebounceUntil
			}
			return time.Time{}
		})
	b.Release()
	if (len(wakeDebounced) == 0 || wakeDebounced[0]) && len(debounceDeadlines) > 0 {
		inboxautoagent.CollectDebounceWake(&b.debounceWake, debounceDeadlines, now, func() { s.handInbox(s.runCtx()) })
	}
	if len(cands) == 0 {
		b.autoStartWake.Stop()
		return
	}
	loc := s.location(ctx)
	inboxautoagent.RunDueAutoStartSweep(cands,
		func(c autoAgentCandidate) time.Time { return c.at },
		func(c autoAgentCandidate) string { return c.id }, now, running,
		func() (assistantwire.InboxConfig, bool) { c, err := s.inboxConfigFresh(ctx); return c, err == nil },
		func(c assistantwire.InboxConfig) bool { return c.Agent.Enabled },
		func(c assistantwire.InboxConfig) int { return inboxautoagent.AutoAgentConcurrency(c.Agent) },
		func() { reconcileInboxAutoStarts(ctx, s) },
		func(c assistantwire.InboxConfig) { syncInboxAutoStartWake(s, c.Agent, time.Now()) },
		func(cand autoAgentCandidate, stepCfg assistantwire.InboxConfig) {
			policy := compileReplyPolicy(stepCfg.ReplyPolicy)
			var it *InboxItem
			var gCopy InboxSuggestion
			inboxautoagent.RunAutoStartCandidate(cand.id, b.Hold, b.Release,
				func() (*ledger.Write, *ledger.Write, bool, bool) {
					live := b.Held().Items()[cand.id]
					if live == nil || !live.Open() || b.Held().Acting(cand.id) || (live.Handling != nil && live.Handling.State == HandlingAgent) {
						return nil, nil, false, false
					}
					g := live.Suggestion
					if g == nil || g.Version != cand.version || g.Kind != SuggestAgent || g.Handback || g.Conversation != nil || g.AutoStartAt == nil || g.AutoStartAt.After(now) {
						return nil, nil, false, false
					}
					allowed, pauseReason := inboxautoagent.AllowsAutoStartForTierAt(stepCfg.Agent, b.PolicyAutoAgentLocked(live), live.ResponseTier, now, loc)
					lastAuto := ""
					if live.Agent != nil {
						lastAuto = live.Agent.AutoStartOf
					}
					if blocked, paused := inboxautoagent.EvaluateAutoStartBlocked(allowed, b.PolicyTwinLocked(live) == TwinNever,
						b.VisibilityWithMembersExcludedLocked(live, stepCfg.Visibility),
						legacyReplyPolicyConfig(stepCfg.ReplyPolicy) && replyPolicyActionGate(live, g, stepCfg.ReplyPolicy) != nil,
						verifyReplyPolicySuggestionLocked(live, g, nil, policy) != nil, pauseReason, live.Last, lastAuto); blocked {
						cw := ledger.BeginWrite(live)
						g.AutoStartAt, g.AutoStartPaused = nil, paused
						b.Settle(cw)
						return cw, nil, true, false
					}
					w := ledger.BeginWrite(live)
					resetInboxFollowChecks(live)
					if live.Agent == nil {
						live.Agent = &InboxAgent{State: AgentSkipped}
					}
					gCopy = *g
					live.Suggestion, live.ReplyInstruction = nil, nil
					if live.Agent.State == AgentDrafted {
						live.Agent.State = AgentSkipped
					}
					live.Agent.AutoStartOf, live.Agent.AutoAgentNotify = live.Last, &inboxAutoAgentNotify{TriggerVersion: gCopy.Version}
					b.ChainAdd(live, InboxChainEntry{Kind: ChainConfirmed, At: now.UTC(), Via: ViaAssistant,
						Text: i18n.T(b.UserLang(), "assistant-inbox_chain.auto_started_agent"), Detail: gCopy.Text})
					b.Settle(w)
					b.Held().Act(cand.id)
					it = live
					return nil, w, false, true
				},
				func(cw *ledger.Write) { s.saveWrites(ctx, []*ledger.Write{cw}, "clearing blocked auto-start") },
				func(w *ledger.Write) bool {
					return !s.saveWrites(ctx, []*ledger.Write{w}, "auto-starting its Agent")[cand.id] && !w.Undone()
				},
				func() { _, _ = startConfirmedInboxAgent(ctx, s, it, &gCopy, gCopy.Text, false, true, nil, nil) },
				func() { b.Held().Acted(cand.id) })
		})
}

func notifyAutoAgentReady(ctx context.Context, s *Service, id string, version, triggerSeq int) {
	b := &s.inbox
	inboxautoagent.RunReadyNotification(b.Hold, b.Release,
		func() (*InboxItem, assistantwire.Notification, bool) {
			live := b.Held().Items()[id]
			if live == nil || !live.Open() || live.Suggestion == nil || live.Suggestion.Version != version ||
				live.Agent == nil || live.Agent.AutoAgentNotify == nil || !live.Agent.AutoAgentNotify.AgentStopped ||
				live.Agent.AutoAgentNotify.TriggerVersion != triggerSeq {
				return nil, assistantwire.Notification{}, false
			}
			return live, inboxautoagent.BuildReadyNotification(b.UserLang(), live.ID, live.Title, live.Suggestion.Text, live.Suggestion.Note,
				cmp.Or(live.Agent.MachineID, live.Agent.AutoAgentNotify.MachineID),
				cmp.Or(live.Agent.SessionID, live.Agent.AutoAgentNotify.SessionID), version), true
		},
		func(n assistantwire.Notification) { sendInboxAutoAgentNotification(ctx, s, n) },
		func(it *InboxItem) bool {
			if b.Held().Items()[id] == it && it.Agent != nil && it.Agent.AutoAgentNotify != nil && it.Agent.AutoAgentNotify.TriggerVersion == triggerSeq {
				it.Agent.AutoAgentNotify = nil
				return true
			}
			return false
		},
		func(it *InboxItem) { s.saveInbox(ctx, []*InboxItem{it}) },
	)
}

func sendInboxAutoAgentNotification(ctx context.Context, s *Service, n assistantwire.Notification) {
	if s.hub == nil {
		return
	}
	if _, err := s.hub.NotifyRequest(ctx, NotifyRequest{Notification: n}); err != nil {
		s.logf("inbox auto-agent notification %s: %v", n.ID, err)
	}
}
