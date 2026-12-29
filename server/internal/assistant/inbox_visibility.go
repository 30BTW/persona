package assistant

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxvisibility"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/knowledge"
	"github.com/nwverse/persona/server/internal/assistant/ownerstyle"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/kb"
)

// Visibility boundary bridge to internal/assistant/inboxvisibility and Inbox-side quarantine/reply checks.
func (s *Service) inboxVisibility() *inboxvisibility.Component {
	return inboxvisibility.New(inboxVisibilityHost{s, s})
}

// ownerstyle is the owner's style and tone component, made on first use for a Service a test builds as a literal too.
// The inbox's target and visibility rules stay here, beside the book they read under the inbox's lock.
func (s *Service) ownerstyle() *ownerstyle.Component {
	if c := s.ownerstyleComponent.Load(); c != nil {
		return c
	}
	s.ownerstyleComponent.CompareAndSwap(nil, assembly.NewOwnerStyle(s, s, assembly.OwnerStylePorts{
		ConversationVisibilityExcluded: s.inboxConversationVisibilityExcluded,
		InboxConfigFresh:               s.inboxConfigFresh,
		Knowledge:                      func() *knowledge.Component { return s.knowledge },
		Models:                         s.models,
		RepositoryConfig:               func() string { return s.repositoryConfig },
		VisibilityProviderAllowed:      s.inboxVisibilityProviderAllowed,
		ToneResolver:                   s.tonecards().Resolve,
	}))
	return s.ownerstyleComponent.Load()
}

type inboxVisibilityHost struct {
	platform.Base
	s *Service
}

var _ inboxvisibility.Host = inboxVisibilityHost{}

func (h inboxVisibilityHost) InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error) {
	return h.s.inboxConfigFresh(ctx)
}
func (h inboxVisibilityHost) IsInboxModelCall(ctx context.Context, machine, session, originHint string) bool {
	return h.s.isInboxModelCall(ctx, machine, session, originHint)
}
func (h inboxVisibilityHost) ToolPreflight(name string) bool {
	preflight, ok := h.s.ext.(interface{ InboxVisibilityPreflight(string) bool })
	return ok && preflight.InboxVisibilityPreflight(name)
}

func (h inboxVisibilityHost) ToolSource(name string) (string, bool) {
	resolve, ok := h.s.ext.(interface{ InboxVisibilitySource(string) (string, bool) })
	if !ok {
		return "", false
	}
	return resolve.InboxVisibilitySource(name)
}

// inboxVisibilityMatch evaluates only stored metadata. Explicit ids match groups and direct chats; the direct-chat
// switch fails closed when a Lark item has no verifiable type. Non-Lark sources are untouched unless named explicitly.
// inboxVisibilityThingItem gives pre-admission batches the same metadata-only decision as stored items. No body or
// connector call is needed: migrated Lark blocks, generic chat tags/kind and the legacy chat:<feed> thread are enough.
func inboxVisibilityThingItem(source string, t connector.InboxThing) *InboxItem {
	it := &InboxItem{Source: source}
	fillConnectorItem(it, t)
	if t.Extra != nil && t.Extra.HasBlock() {
		setBlocks(it, t.Extra)
	}
	if it.Lark == nil && source == migratedConnectorID {
		if feed, ok := larkChatFeed(t.Thread); ok {
			it.Lark = &InboxLark{FeedID: feed, IsGroup: t.Kind == KindGroup || t.Kind == KindMention}
		}
	}
	return it
}

// inboxVisibilityBatchAllowed runs before pre-admission grouping can call its model, group tool, fallback or append.
// The fresh configuration is returned so candidate events from the same batch can be filtered with the same snapshot.
func (s *Service) inboxVisibilityBatchAllowed(ctx context.Context, source string, t connector.InboxThing) (assistantwire.InboxConfig, bool) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return assistantwire.InboxConfig{}, false
	}
	if inboxVisibilityThingItem(source, t).IsVisibilityExcluded(cfg.Visibility) {
		s.quarantineInboxVisibility(ctx, cfg.Visibility)
		return cfg, false
	}
	return cfg, true
}

// inboxVisibilityProviderAllowed requires positive provider support before any selected source's content reaches a
// model. The two Lark providers implement the boundary; every other source must declare it through the extension
// manager. This also protects transient dry-run items, which have no stored quarantine marker.
func (s *Service) inboxVisibilityProviderAllowed(cfg *assistantwire.InboxVisibilityConfig, source string) bool {
	if cfg == nil || !cfg.DirectChats && len(cfg.Chats) == 0 || !cfg.AppliesTo(source) {
		return true
	}
	if source == "lark" || source == "larkcli" {
		return true
	}
	provider, ok := s.ext.(interface{ InboxVisibilityProvider(string) bool })
	return ok && provider.InboxVisibilityProvider(source)
}

func inboxVisGate(s *Service) inboxcontext.VisGate {
	loadCfg := func(ctx context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		cfg, err := s.inboxConfigFresh(ctx)
		return cfg.Visibility, err
	}
	return inboxcontext.NewVisGate(s.inboxUp, loadCfg, s.inboxVisibilityProviders,
		func(ctx context.Context, id string, visCfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) (bool, error) {
			return s.inbox.GateItemVisible(ctx, id, visCfg, allowed)
		}, errInboxUnavailable, ledger.ErrNoItem)
}

func inboxItemUp(s *Service, w http.ResponseWriter, r *http.Request) bool {
	return inboxVisGate(s).ItemUp(w, r)
}

// resolveExtRuleVis resolves the extension-rule visibility snapshot from the hub configuration. It is the root side of
// the ledger's RuleVisibility port.
func resolveExtRuleVis(ctx context.Context, s *Service, hasExt bool) (inboxcontext.RuleVisSnapshot, bool) {
	return inboxcontext.ResolveRuleVis(ctx, hasExt, func(c context.Context) (*assistantwire.InboxVisibilityConfig, error) {
		cfg, err := s.inboxConfigFresh(c)
		return cfg.Visibility, err
	}, s.inboxVisibilityProviders)
}

func inboxExtensionName(s *Service, id string, l i18n.Lang) string {
	if named, ok := s.ext.(interface {
		ExtensionDisplayName(string, i18n.Lang) string
	}); id != "" && ok {
		return inboxcontext.ExtensionLabel(named.ExtensionDisplayName(id, l))
	}
	return ""
}

// inboxVisibilityModelAllowed authorizes one item immediately before any model prompt is built from its content.
// The display cache is not an authorization input. Existing items are quarantined in the same pass; callers handling
// a not-yet-admitted item persist the excluded verdict themselves. A configuration error never permits a model read.
func (s *Service) inboxVisibilityModelAllowed(ctx context.Context, it *InboxItem) (bool, error) {
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil || it == nil {
		return it == nil && err == nil, err
	}
	source, allowed := s.inbox.ModelVisibilityFacts(it, cfg.Visibility)
	if !s.inboxVisibilityProviderAllowed(cfg.Visibility, source) || !allowed {
		s.quarantineInboxVisibility(ctx, cfg.Visibility)
		return false, nil
	}
	return true, nil
}

// quarantineInboxVisibility makes the source boundary retroactive without deleting content or sent-attempt audit.
// The persistent marker also closes old suggestions and direct confirmation calls, including if a source later
// redelivers the same stored item. A matched item's unfinished handling returns to the owner in the same pass.
func (s *Service) quarantineInboxVisibility(ctx context.Context, cfg *assistantwire.InboxVisibilityConfig) {
	writes := s.inbox.QuarantineVisibility(cfg, time.Now())
	s.saveWrites(ctx, writes, "the chat visibility quarantine")
}

// lookupInboxReplyPreview returns a bounded single-line preview for replyTo in
// target from open, non-excluded inbox items matching channel's family,
// enforcing visCfg fail-closed and breaking ties deterministically by
// UpdatedAt descending, then ID ascending.
func (s *Service) lookupInboxReplyPreview(channel, target, replyTo string, visCfg *assistantwire.InboxVisibilityConfig) string {
	return s.inbox.ReplyPreview(channel, target, replyTo, visCfg)
}

func unambiguousConnectorSender(tags []connector.Tag) string {
	return inboxcontext.UnambiguousConnectorSender(tags)
}

// ownerStyleTargetLocked captures the conversation coordinates for an inbox item
// while the caller holds b.mu (takes b.srcMu inside kbChatOf, never disk or DB).
func (b *inboxBook) ownerStyleTargetLocked(it *InboxItem) ownerstyle.Target {
	if it == nil {
		return ownerstyle.Target{}
	}
	var todoID, larkFeed, larkSender, mailAcct, mailFrom, connThread string
	var larkGroup, larkTopic bool
	var connTags []connector.Tag
	if it.Agent != nil {
		todoID = strings.TrimSpace(it.Agent.TodoID)
	}
	if it.Lark != nil {
		larkFeed, larkSender, larkGroup, larkTopic = it.Lark.FeedID, it.Lark.SenderID, it.Lark.IsGroup, it.Lark.IsTopic
	}
	if it.Mail != nil {
		mailAcct, mailFrom = it.Mail.AccountID, it.Mail.From.Email
	}
	if it.Connector != nil {
		connThread, connTags = it.Connector.Thread, it.Connector.Tags
	}
	src, conv, contactID, account, isDirect, isBot, isGroup, _, isMail := inboxreconcile.ResolveOwnerStyleTargetFields(
		it.Source, it.Kind, it.AccountName,
		it.Lark != nil, larkFeed, larkSender, larkGroup, larkTopic,
		it.Mail != nil, mailAcct, mailFrom,
		it.Connector != nil, connThread, connTags,
		migratedConnectorID, messageTarget, larkChatFeed, unambiguousConnectorSender,
	)
	out := ownerstyle.Target{Source: src, Conversation: conv, KbChat: b.kbChatOf(it), ItemID: strings.TrimSpace(it.ID), TodoID: todoID, ContactID: contactID, Account: account, IsDirect: isDirect, IsBot: isBot}
	if isMail {
		out.Chat = assistantwire.ToneChatMail
	} else if it.Lark != nil && strings.TrimSpace(it.Lark.FeedID) != "" {
		out.Chat = ownerstyle.ChatShape(!it.Lark.IsGroup, it.Lark.IsGroup, it.Lark.IsTopic)
	} else if it.Connector != nil {
		out.Chat = ownerstyle.ChatShape(it.Kind == KindDM, isGroup, false)
	}
	return out
}

type ownerStyleSessionRef struct {
	machine string
	session string
}

// inboxConversationVisibilityExcluded reports whether any stored inbox item for
// the conversation (or any item in its bidirectional MergedInto/MergedFrom/
// VisibilityContentRefs connected component) is quarantined by VisibilityExcluded,
// excluded by visCfg, active in a "Just me" private turn, or linked to a session/Todo/
// agent in an isolated/redacting space. Fails closed if inbox, noted-space, or todo
// state cannot be read.
func (s *Service) inboxConversationVisibilityExcluded(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool, visCfg *assistantwire.InboxVisibilityConfig) bool {
	if err := s.inboxReady(ctx); err != nil {
		// Fail closed on cold-start or DB read error so persisted quarantine markers are never bypassed.
		return true
	}
	todoIDs := map[string]bool{}
	if tid := strings.TrimSpace(target.TodoID); tid != "" {
		todoIDs[tid] = true
	}
	sessions := map[ownerStyleSessionRef]bool{}

	b := &s.inbox
	b.Hold()
	wantFamily := inboxcontext.OutboundChannelFamily(target.Source)
	if ownerstyle.IsLarkFamilySource(target.Source) {
		wantFamily = "lark"
	}
	var seeds []*InboxItem
	if target.ItemID != "" {
		if it := b.Held().Items()[target.ItemID]; it != nil {
			seeds = append(seeds, it)
		}
	}
	for _, it := range b.Held().Items() {
		if it == nil {
			continue
		}
		if !ownerStyleItemMatchesConversation(it, wantFamily, chats, targetIDs, target.ContactID) {
			continue
		}
		seeds = append(seeds, it)
	}

	// Traverse the entire bidirectional merge connected component (MergedInto, MergedFrom,
	// VisibilityContentRefs) so hidden members/survivors cannot mask quarantine, "Just me"
	// sessions, or isolated-space Todos.
	visited := map[string]bool{}
	excluded := false
	for _, seed := range seeds {
		if collectOwnerStyleComponentLocked(b, seed, chats, visCfg, visited, todoIDs, sessions) {
			excluded = true
			break
		}
	}
	b.Release()
	if excluded {
		return true
	}
	return s.ownerStyleComponentBlocked(ctx, todoIDs, sessions, false)
}

func (s *Service) ownerStyleComponentBlocked(ctx context.Context, todoIDs map[string]bool, sessions map[ownerStyleSessionRef]bool, requireKnown bool) bool {
	for ref := range sessions {
		if s.ownerStyleSessionBlocked(ctx, ref.machine, ref.session, requireKnown) {
			return true
		}
	}
	for todoID := range todoIDs {
		t, ok, err := s.todo(ctx, todoID)
		if err != nil || (ok && s.ownerStyleTodoBlocked(ctx, t)) {
			return true
		}
	}
	return false
}

// collectOwnerStyleComponentLocked walks the full bidirectional merge component
// starting at seed under b.mu, returning true immediately if any node is excluded.
func collectOwnerStyleComponentLocked(
	b *inboxBook, seed *InboxItem, chats []*kb.Chat, visCfg *assistantwire.InboxVisibilityConfig,
	visited map[string]bool, todoIDs map[string]bool, sessions map[ownerStyleSessionRef]bool,
) bool {
	return inboxreconcile.WalkInboxMergeComponent(seed, nil, visited,
		func(it *InboxItem) string { return it.ID },
		func(cur *InboxItem) (bool, []string) {
			if b.VisibilityWithMembersExcludedLocked(cur, visCfg) {
				return true, nil
			}
			if ownerstyle.VisibilityApplies(visCfg, cur.Source, chats) && visCfg.DirectChats && ((cur.Lark != nil && !cur.Lark.IsGroup) || cur.Kind == KindDM || cur.Kind == KindBot) {
				return true, nil
			}
			if cur.Agent != nil {
				if tid := strings.TrimSpace(cur.Agent.TodoID); tid != "" {
					todoIDs[tid] = true
				}
				if sid := strings.TrimSpace(cur.Agent.SessionID); sid != "" {
					sessions[ownerStyleSessionRef{machine: strings.TrimSpace(cur.Agent.MachineID), session: sid}] = true
				}
			}
			if cur.Handling != nil {
				if sid := strings.TrimSpace(cur.Handling.SessionID); sid != "" {
					sessions[ownerStyleSessionRef{machine: strings.TrimSpace(cur.Handling.MachineID), session: sid}] = true
				}
			}
			neighbors := make([]string, 0, 1+len(cur.MergedFrom)+len(cur.VisibilityContentRefs))
			if cur.MergedInto != "" {
				neighbors = append(neighbors, cur.MergedInto)
			}
			for _, ref := range cur.MergedFrom {
				neighbors = append(neighbors, ref.ID)
			}
			for _, ref := range cur.VisibilityContentRefs {
				neighbors = append(neighbors, ref.ID)
			}
			return false, neighbors
		},
		func(id string) *InboxItem { return b.Held().Items()[id] },
	)
}

// ownerStyleSessionBlocked reports whether session sid is in an active "Just me"
// private turn or belongs to an isolated/redacting track (failing closed on store errors).
func (s *Service) ownerStyleSessionBlocked(ctx context.Context, hintMachine, sid string, requireKnown ...bool) bool {
	sid = strings.TrimSpace(sid)
	if sid == "" {
		return false
	}
	hintMachine = strings.TrimSpace(hintMachine)
	if s.sessionSpacePolicyBlocked(ctx, hintMachine, sid) {
		return true
	}
	cfg := s.settings(ctx)
	seenMachine := map[string]bool{}
	checkJustMe := func(m string) bool {
		m = s.canonical(strings.TrimSpace(m))
		if m == "" || seenMachine[m] {
			return false
		}
		seenMachine[m] = true
		return s.meetingHooks().JustMeNow(m, sid)
	}
	if checkJustMe(hintMachine) || checkJustMe(cfg.MachineID) || checkJustMe(cfg.mainRouteMachine()) || checkJustMe(s.conversationMachine(ctx, sid, "")) {
		return true
	}
	for _, d := range s.devices(ctx) {
		if checkJustMe(d.ID) {
			return true
		}
	}
	noted, err := s.readNotedSpaces(ctx, []string{sid})
	if err != nil {
		return true
	}
	if sp, known := noted[sid]; !known && len(requireKnown) > 0 && requireKnown[0] {
		session, ok := s.session(ctx, hintMachine, sid)
		return !ok || s.trackPolicy(ctx, runSpace(session)).BlocksTaskTransfer()
	} else if sp != "" {
		if pol := s.trackPolicy(ctx, sp); pol.ConfirmsOutbound() || pol.Redacts() {
			return true
		}
	}
	return false
}

// ownerStyleTodoBlocked mirrors visual_evidence.go:askPolicyBlocked across the Todo's
// own spaces, origin, supervisor, and all bound agents (including Cwd-derived spaces,
// "Just me" turns, and noted conversation spaces; store errors fail closed).
func (s *Service) ownerStyleTodoBlocked(ctx context.Context, t Todo) bool {
	hintMachine := lastAgent(t).MachineID
	if s.todoPolicyBlocked(ctx, hintMachine, t) {
		return true
	}
	if t.Origin != "" && s.ownerStyleSessionBlocked(ctx, hintMachine, t.Origin) {
		return true
	}
	if t.Supervision != nil && t.Supervision.Supervisor != "" && s.ownerStyleSessionBlocked(ctx, hintMachine, t.Supervision.Supervisor) {
		return true
	}
	for _, ag := range t.Agents {
		if ag.MachineID != "" && ag.SessionID != "" && s.meetingHooks().JustMeNow(ag.MachineID, ag.SessionID) {
			return true
		}
		if ag.Cwd != "" {
			if sp := identity.SpaceAt(ag.Cwd); sp != "" {
				if pol := s.trackPolicy(ctx, sp); pol.ConfirmsOutbound() || pol.Redacts() {
					return true
				}
			}
		}
		if ag.SessionID != "" && s.ownerStyleSessionBlocked(ctx, ag.MachineID, ag.SessionID) {
			return true
		}
	}
	return false
}

func ownerStyleItemMatchesConversation(it *InboxItem, wantFamily string, chats []*kb.Chat, targetIDs map[string]bool, contactID string) bool {
	itemFamily := inboxcontext.OutboundChannelFamily(it.Source)
	if ownerstyle.IsLarkFamilySource(it.Source) {
		itemFamily = "lark"
	}
	var larkFeed, larkSender, mailAcct, mailFrom, connThread string
	var larkGroup bool
	var connTags []connector.Tag
	if it.Lark != nil {
		larkFeed, larkSender, larkGroup = it.Lark.FeedID, it.Lark.SenderID, it.Lark.IsGroup
	}
	if it.Mail != nil {
		mailAcct, mailFrom = it.Mail.AccountID, it.Mail.From.Email
	}
	if it.Connector != nil {
		connThread, connTags = it.Connector.Thread, it.Connector.Tags
	}
	chatSources := make([][2]string, len(chats))
	for i, c := range chats {
		chatSources[i] = [2]string{c.SourceID, knowledge.ChatConnector(c)}
	}
	return inboxreconcile.OwnerStyleItemMatchesConversation(
		it.Source, it.Kind, itemFamily, wantFamily, contactID, targetIDs,
		it.Lark != nil, larkFeed, larkSender, larkGroup,
		it.Mail != nil, mailAcct, mailFrom,
		it.Connector != nil, connThread, connTags, chatSources,
		messageTarget, larkChatFeed, unambiguousConnectorSender,
	)
}

// ownerStyleHasBotInboxItem reports whether any InboxItem matching the target conversation
// or contact is classified as KindBot. Fails closed if the inbox store cannot be loaded.
func (s *Service) ownerStyleHasBotInboxItem(ctx context.Context, target ownerstyle.Target, chats []*kb.Chat, targetIDs map[string]bool) bool {
	if err := s.inboxReady(ctx); err != nil {
		return true
	}
	wantFamily := inboxcontext.OutboundChannelFamily(target.Source)
	if ownerstyle.IsLarkFamilySource(target.Source) {
		wantFamily = "lark"
	}
	b := &s.inbox
	b.Hold()
	defer b.Release()
	return inboxreconcile.HasMatchingBotItem(b.Held().Items(), wantFamily, target.ContactID, targetIDs, func(it *InboxItem) (bool, bool, bool, string, bool, string, string) {
		if it == nil || it.Kind != KindBot {
			return false, false, false, "", false, "", ""
		}
		var larkDirect bool
		var larkSender, connFamily, connSender string
		if it.Lark != nil && !it.Lark.IsGroup {
			larkDirect, larkSender = true, it.Lark.SenderID
		}
		if it.Connector != nil {
			connFamily = inboxcontext.OutboundChannelFamily(it.Source)
			if ownerstyle.IsLarkFamilySource(it.Source) {
				connFamily = "lark"
			}
			connSender = unambiguousConnectorSender(it.Connector.Tags)
		}
		return true, ownerStyleItemMatchesConversation(it, wantFamily, chats, targetIDs, target.ContactID), larkDirect, larkSender, it.Connector != nil, connFamily, connSender
	})
}

// ownerStyleInboxItemIDExcluded reports whether a specific inbox item (e.g. an OriginInbox
// session's Ref) or any member of its merge component is visibility-excluded or linked to a
// blocked session/todo. Fails closed if the inbox store cannot be loaded.
func (s *Service) ownerStyleInboxItemIDExcluded(ctx context.Context, itemID string, visCfg *assistantwire.InboxVisibilityConfig, requireKnown ...bool) bool {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return false
	}
	if err := s.inboxReady(ctx); err != nil {
		return true
	}
	todoIDs, sessions, visited := map[string]bool{}, map[ownerStyleSessionRef]bool{}, map[string]bool{}
	b := &s.inbox
	b.Hold()
	seed := b.Held().Items()[itemID]
	excluded := seed != nil && collectOwnerStyleComponentLocked(b, seed, nil, visCfg, visited, todoIDs, sessions)
	b.Release()
	return excluded || s.ownerStyleComponentBlocked(ctx, todoIDs, sessions, len(requireKnown) > 0 && requireKnown[0])
}
