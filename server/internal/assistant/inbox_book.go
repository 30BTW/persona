package assistant

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxtranslate"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/triagepace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The unified inbox (docs/assistant/inbox.md) is the manager's: Feishu messages, mail and the connectors' threads in one list,
// one row per "thing" — the new messages in a chat, a mail thread — not per message and not per chat. The hub reads
// the sources when a round is due and hands what it read over (InboxCollected); the inbox keeps the items in Postgres
// (table inbox_items, only it reads and writes it) with their AI triage (inbox_triage.go) and whether the user has
// dealt with them, answers the /api/v1/inbox… routes the hub relays, and tells the apps {"type":"inbox"} (through the
// hub, assistantwire.EventInboxChanged) when the list changes.

const (
	inboxWindow = 7 * 24 * time.Hour // older unread chats / mail are history, not inbox
	inboxText   = 600                // characters of one message kept for triage
)

// Item kinds; mail's is package record's.
const (
	KindDM      = "dm"      // a person wrote to me
	KindMention = "mention" // @me / @all in a group
	KindGroup   = "group"   // new messages in a group I follow (not muted)
	KindBot     = "bot"     // a bot or app chat
)

const TierNoise = "noise" // "Noise"; the other triage tiers are package record's (inbox_triage.go)

// InboxTranslation is one translated field of an inbox item, in the wire's shape.
type InboxTranslation = assistantwire.InboxTranslation

type InboxLark = assistantwire.InboxLark

// Values of InboxLark.ThreadKind.
const (
	LarkThreadTopic  = "topic"
	LarkThreadThread = "thread"
)

// MailAddress is a mail's sender or recipient.
type MailAddress = assistantwire.MailAddress

// ownCopy is a copy of *p of its own; nil for nil.
func ownCopy[T any](p *T) *T {
	if p == nil {
		return nil
	}
	c := *p
	return &c
}

// inboxBook is the Inbox's items with what the flows around them keep. The items, their lock, the saves and the user's
// rules are the ledger's; what is declared here is guarded as each field says ("under mu" is the ledger's hold), and
// leaves with the flow that uses it (#43790).
type inboxBook struct {
	*ledger.Book
	timings               inboxreconcile.Sessions
	larkAccount           int             // lark.account (InboxConfig.LarkAccount); zero is primary account 1
	scopes                inboxScopeCache // the extensions' scopes and what each covers, as last read (inbox_scope.go)
	triaging              sync.Mutex      // one triage pass at a time (inbox_triage.go)
	titling               sync.WaitGroup  // merged rows' titles being written (inbox_merge_title.go; tests wait for it)
	handing               sync.Mutex      // one judge / agent pass at a time (inbox_agent.go)
	handAgain             atomic.Bool     // a pass is asked for: the goroutine holding handing runs it (handInbox)
	passHook, trHook      func()          // tests: pass start; translation pause before commit
	waitHook              func()          // tests: replaces the poll sleep while suggestFrom waits for startup
	workbenchDraftHook    func()          // tests: runs after Workbench generation and before its card item is reloaded
	onDemandDraftSaveHook func()          // tests: runs after an on-demand draft save attempt, before its failure tombstone
	translating           sync.Mutex      // one translation pass at a time (inbox_collect.go)
	replies               sync.Map        // item id -> *inboxReply: replies to one item, one at a time (inbox_triage.go)
	handingOff            sync.Map        // item id -> *sync.Mutex: hand-offs of one item, one at a time (inbox_handoff.go)
	botHandoff            sync.Mutex      // one pass forwarding explicit owner bot mentions to the main conversation
	telling               sync.Map        // item id -> *sync.Mutex: deliveries to one item's conversation, one at a time (deliverNotes)
	watchWakes            sync.Map        // session id -> externalWatchWakeMark: active same-chat or dedicated external watch wake (inbox_external_watch.go)
	folderCfg             InboxFolderConfig
	folderCfgMu           sync.Mutex // one read-change-save of the folder settings at a time (inbox_folders.go)
	foldering             sync.Mutex // one folder pass at a time
	cardSends             cardLocks  // a message card's id → the lock its "Send" holds (sendFromCard)
	// translation is the translation component (internal/assistant/inboxtranslate), with the translations made and the
	// replies being translated: inboxtranslate() reads it and makes it at its first use (inbox_hub.go).
	translation atomic.Pointer[inboxtranslate.Component]

	// What the rounds and the hub's settings said of the sources (under srcMu, which is taken after mu when both
	// are): the plugins' connectors (their new items are triaged before they enter; InboxConfig.Extensions names them
	// from the start), the built-in ones a round read, how they describe their kinds, every connector's name.
	srcMu      sync.RWMutex
	extensions map[string]bool
	builtin    map[string]bool
	kinds      map[string]string // "<connector>/<kind>" → words
	names      map[string]string
	vias       map[string]inboxVia // a subscription's, by its id (#6222)

	// admitting is one triage of a round's new plugin items at a time (admitInbox): a round meanwhile does not start
	// them again.
	admitting sync.Mutex
	recon     entityReconCtx       // the running round's, under mu
	held      map[string]inboxHeld // by source: the new items its last collection held back (inbox_admit.go)
	// readErrs: the sources the last round could not read, by id, as a short code (assistantwire.ReadFailed…): the
	// apps say which one is behind (InboxTriage.Sources). mailReadErrs: the same of the mail accounts the last mail
	// round could not read, by account id, after the transient-failure grace rounds. Memory only.
	readErrs         map[string]string
	mailReadErrs     map[string]assistantwire.InboxMailFailed
	mailReadFailures map[string]int // consecutive failed mail rounds, capped at mailNoticeFailures
	grouping         inboxGrouping  // the batches being related to events (inbox_group.go)
	// mailAsked: when the mail of an open mail item off its account's page was last looked up (inbox_mail_off_page.go),
	// by item id, under mu: the lookups take the longest unasked first. Memory only.
	mailAsked map[string]time.Time
	// retriaged: the stale "Needs you" items sorted again this run (retriageStale), tried once each. settling: one
	// handled-elsewhere pass at a time; settleAsked: when each item was last looked at by one (inbox_settle.go). Memory
	// only, under mu.
	retriaged     map[string]bool
	settling      sync.Mutex
	settleAsked   map[string]time.Time
	settleSeen    map[string]string // the newest later position the settle model said "open" to, by item
	settleNoGroup map[string]bool   // connector ids known to lack group.tool / messages_around support
	settleGrouped map[string]bool   // connector ids last seen with Group capability enabled
	settlePass    time.Time         // when the last handled-elsewhere pass started
	// pace: when the triage model may be asked again (triagepace): cooldowns, the rule-tiered retries, failed asks.
	pace triagepace.Book
	// mailBaselines: by mail folder key, the baseline, UIDVALIDITY and generation (inbox_mail.go mailBaseline),
	// stored (inboxMailBaselinesKey) when dirty. Under mu.
	mailBaselines      map[string]uint32
	mailBaselinesDirty bool

	cfgMu    sync.Mutex
	cfg      assistantwire.InboxConfig // the hub's (InboxConfigMethod), as last read
	cfgAt    time.Time
	cfgEpoch uint64 // Only a settings notification fences an outstanding fresh read.

	taskLinkCache taskapp.InboxTaskLinkCache // parsed item references for task routing, under mu

	// Scoped routing receives source arrivals under mu and wakes the outbox worker after persistence.
	externalCapture bool
	externalTriage  externalInboxTriager
	externalWake    chan struct{}

	// Deterministic PR/Issue to-do auto-forwarding state (inbox_forward.go).
	forwarding         sync.Mutex
	forwardAgain       atomic.Bool
	forwardStoreMu     sync.Mutex // serializes ledger DB load and save (lock order: forwardStoreMu -> forwardMu)
	forwardMu          sync.Mutex
	forwardLoaded      bool
	forwardGen         uint64
	forwardLedger      map[string]inboxTodoForwardRecord
	forwardPending     map[string]inboxTodoForwardRecord
	forwardInFlight    map[string]bool
	taskTerm           taskapp.TerminalQueue
	debounceWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when chat debounce elapses
	autoStartWake      inboxautoagent.WakeAlarm         // single coalesced timer waking checkInboxAutoAgents for sub-minute delays
	deliveryWake       inboxautoagent.WakeAlarm         // single coalesced timer waking handInbox when deliveryAfter backoff elapses
	activeChats        inboxautoagent.ActiveChatTracker // recent owner direct replies per chat for active-chat cooldown
	hardBrakes         inboxautoagent.HardBrakeQueue    // post-commit interrupt / auto-agent stop queue & approval suppression
	sessionReuses      inboxautoagent.ChatSessionReuseTracker
	draftAgentStarting inboxcontext.DraftAgentTracker
}

// inboxVia is what the last round said a subscription reads (the connector's id and the source's name), for the AI
// twin, and the knowledge-base chat of each of its rows' threads while its knowledge base is on (#6222). Memory only:
// every round says it again before any item of it is handled.
type inboxVia struct {
	connector, source string
	chats             map[string]string
}

// assemble gives the book its ledger and its empty records, once: a second module of the same Service keeps them.
func (b *inboxBook) assemble(host inboxHost) {
	if b.Book != nil {
		return
	}
	b.Book = ledger.New(host, host, host, &b.hardBrakes, new(taskapp.MainHandoffTitleState))
	b.externalWake = make(chan struct{}, 1)
	b.extensions, b.builtin, b.kinds, b.names = map[string]bool{}, map[string]bool{}, map[string]string{}, map[string]string{}
	b.vias = map[string]inboxVia{}
	b.retriaged, b.settleAsked, b.settleSeen = map[string]bool{}, map[string]time.Time{}, map[string]string{}
	b.settleNoGroup, b.settleGrouped = map[string]bool{}, map[string]bool{}
}

// live are the items, for a rule that takes them once it holds them.
func (b *inboxBook) live() map[string]*InboxItem { return b.Held().Items() }

// forgotten clears what the flows keep of an item the ledger dropped; the ledger holds the items.
func (b *inboxBook) forgotten(id string) {
	b.draftAgentStarting.Drop(id)
	b.replies.Delete(id)
	b.telling.Delete(id)
	b.handingOff.Delete(id)
	b.pace.Forget(id)
}

// fromExtension says whether a connector (an item's source) is a plugin's, as the rounds said: its new items are
// triaged before they enter (inbox_admit.go).
func (b *inboxBook) fromExtension(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.extensions[source]
}

// builtinSource says whether a connector is one of the hub's own, as a round said. A connector's item from a source
// neither a round nor the settings named (the manager just started) has no fallback tier: never noise by default.
func (b *inboxBook) builtinSource(source string) bool {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.builtin[source] && !b.extensions[source]
}

// knowExtensions takes the plugins' connectors the hub's settings name (InboxConfig.Extensions).
func (b *inboxBook) knowExtensions(ids []string) {
	b.srcMu.Lock()
	defer b.srcMu.Unlock()
	for _, id := range ids {
		b.extensions[id] = true
	}
}

// kindWords is how a plugin's connector describes one of its kinds of things ("" when it does not).
func (b *inboxBook) kindWords(source, kind string) string {
	b.srcMu.RLock()
	defer b.srcMu.RUnlock()
	return b.kinds[source+"/"+kind]
}

// byRules is an item's reason when its rules, not the model, filed it.
func (b *inboxBook) byRules() string { return i18n.T(b.UserLang(), "assistant-inbox.by_rules") }

// mutedReason is an item's reason when mute name closed it.
func (b *inboxBook) mutedReason(name string) string {
	return i18n.T(b.UserLang(), "assistant-inbox.muted", i18n.Args{"name": name})
}

// sourceName is an inbox source for people: Lark (Feishu), mail, a connector's name as the hub last said it.
func (b *inboxBook) sourceName(source string) string {
	b.srcMu.RLock()
	name := b.names[source]
	b.srcMu.RUnlock()
	return inboxcontext.CleanSourceName(b.UserLang(), source, name)
}

// inboxParentWrite tracks one optimistic parent update for generation-guarded rollback on persistence failure.
type inboxParentWrite struct {
	it         *InboxItem
	prev, next *InboxParent
	gen        uint64
}

// stageParent validates and applies a user parent update under b.mu, returning a rollback handle and cloned snapshot.
func (b *inboxBook) stageParent(id string, p *InboxParent) (*inboxParentWrite, InboxItem, int, error) {
	b.Hold()
	defer b.Release()
	it, ok := b.Held().Items()[id]
	if !ok {
		return nil, InboxItem{}, http.StatusNotFound, ledger.ErrNoItem
	}
	if p != nil {
		if err := checkParentRef(p.Kind, p.ID); err != nil {
			return nil, InboxItem{}, http.StatusBadRequest, err
		}
		if p.Kind == ParentInbox {
			if _, ok := b.Held().Items()[p.ID]; !ok {
				return nil, InboxItem{}, http.StatusNotFound, ledger.ErrNoItem
			}
			if err := b.parentFits(id, p.ID); err != nil {
				return nil, InboxItem{}, http.StatusConflict, err
			}
		}
		p = &InboxParent{Kind: p.Kind, ID: p.ID, By: ParentByUser}
	}
	prev := it.Parent
	it.Parent = p
	gen := b.Touched(id)
	return &inboxParentWrite{it: it, prev: prev, next: p, gen: gen}, it.Listed(), http.StatusOK, nil
}

// rollbackParentLocked restores the previous parent on write failure only if no concurrent move landed, under b.mu.
func (b *inboxBook) rollbackParentLocked(w *inboxParentWrite) {
	if b.SameMark(w.it, w.gen) && w.it.Parent == w.next {
		w.it.Parent = w.prev
	}
}

// stageMergeLocked snapshots, merges and stamps all items participating in a merge under b.mu.
func (b *inboxBook) stageMergeLocked(items []*InboxItem, now time.Time) (sv *InboxItem, took, changed []*InboxItem, before map[string]InboxItem, applied map[string][]byte, gens map[string]uint64) {
	before = map[string]InboxItem{}
	for _, it := range items {
		before[it.ID] = *it
		it.MergedFrom = slices.Clone(it.MergedFrom)
		it.Chain = slices.Clone(it.Chain)
		for _, ref := range it.MergedFrom {
			if m := b.Held().Items()[ref.ID]; m != nil {
				before[m.ID] = *m
			}
		}
	}
	sv, took = b.merge(items, now)
	changed = append([]*InboxItem{sv}, took...)
	applied, gens = make(map[string][]byte, len(changed)), make(map[string]uint64, len(changed))
	for _, it := range changed {
		applied[it.ID] = record.StateOf(it)
		gens[it.ID] = b.Touched(it.ID)
	}
	return sv, took, changed, before, applied, gens
}

// rollbackMergeLocked conditionally restores each merged item whose state and generation still match the failed merge.
func (b *inboxBook) rollbackMergeLocked(changed []*InboxItem, before map[string]InboxItem, applied map[string][]byte, gens map[string]uint64) {
	for _, it := range changed {
		if b.HoldsState(it, gens[it.ID], applied[it.ID]) {
			*it = before[it.ID]
			b.Touched(it.ID)
		}
	}
	b.ForgetListed(changed)
}

// ---- helpers ----

// Hold new candidates until the route is known. Only plugin items need model
// admission. An urgent signal must be visible even during a slow route lookup.
func (b *inboxBook) add(from string, it *InboxItem) {
	if r := b.Held().Round(); r != nil && !it.Urgent {
		if r.Scoped() || !b.fromExtension(from) {
			from = ""
		}
		if from != "" || it.CheckingRoute() {
			r.Stage(it, from)
			return
		}
	}
	b.Publish(it.ID, it)
}

// inboxChatTitle returns the best known display title for a Lark chat feed from Inbox items, or "".
func (s *Service) inboxChatTitle(feed string) string {
	if feed == "" {
		return ""
	}
	ib := &s.inbox
	ib.Hold()
	defer ib.Release()
	for _, it := range ib.Held().Items() {
		if it == nil {
			continue
		}
		if it.Lark != nil && it.Lark.FeedID == feed {
			if title := clip(oneLine(cmp.Or(it.Where, it.Title)), 60); title != "" {
				return title
			}
		}
		if it.Connector != nil {
			for _, tag := range it.Connector.Tags {
				if tag.Key == connector.TagChat && tag.Value == feed {
					if title := clip(oneLine(cmp.Or(it.Where, it.Title)), 60); title != "" {
						return title
					}
				}
			}
		}
	}
	return ""
}

// What the Inbox tells a scheduled briefing's preflight (schedule_briefing_preflight.go) and web_publish origin checks,
// read under the book's own lock so callers outside the Inbox never reach s.inbox directly.

// inboxBookLoaded says whether what the database keeps has been read into the Inbox yet.
func (s *Service) inboxBookLoaded() bool { return s.inbox.Loaded() }

// followingInboxItems returns deep copies of open inbox matters waiting on follow-up without mutating state.
func (s *Service) followingInboxItems(ctx context.Context) []InboxItem {
	if s.inboxReady(ctx) != nil {
		return nil
	}
	b := &s.inbox
	b.Hold()
	defer b.Release()
	var out []InboxItem
	for _, it := range b.Held().Items() {
		if !it.Open() {
			continue
		}
		if now := it.NowKey(); now != NowWaiting && now != NowFollowUpAsk && now != NowCheckDue {
			continue
		}
		out = append(out, it.Listed())
	}
	return out
}

// inboxOriginAgentCopies returns deep copies of loaded items bound to Agent sessions without mutating state.
func (s *Service) inboxOriginAgentCopies() map[string]*InboxItem {
	out := map[string]*InboxItem{}
	b := &s.inbox
	if !b.Loaded() {
		return out
	}
	b.Hold()
	defer b.Release()
	for _, it := range b.Held().Items() {
		if it.Agent != nil && it.Agent.SessionID != "" {
			cp := inboxread.Clone(*it)
			out[it.Agent.SessionID] = &cp
		}
	}
	return out
}

// inboxItemCopy returns a read-only deep clone of item id from memory.
func (s *Service) inboxItemCopy(id string) (InboxItem, bool) {
	b := &s.inbox
	b.Hold()
	defer b.Release()
	if it := b.Held().Items()[id]; it != nil {
		return inboxread.Clone(*it), true
	}
	return InboxItem{}, false
}

// inboxHasBriefingUpdates says whether the Inbox has something a briefing would report: an open, shown item past the
// noise tier that needs action, or that changed since since.
func (s *Service) inboxHasBriefingUpdates(since time.Time) bool {
	s.inbox.Hold()
	defer s.inbox.Release()
	for _, it := range s.inbox.Held().Items() {
		if it.Open() && !it.VisibilityExcluded && it.Tier != TierNoise &&
			(it.Tier == TierAction || !it.UpdatedAt.Before(since)) {
			return true
		}
	}
	return false
}

// inboxSessionLinked reports whether (machine, session) is linked to any Inbox item; fails closed on error.
func (s *Service) inboxSessionLinked(ctx context.Context, machine, session string, assistant bool) (bool, error) {
	if session == "" {
		return false, nil
	}
	if err := s.inboxReady(ctx); err != nil {
		return false, err
	}
	same := func(m string) bool { return machine == "" || m == "" || s.sameMachine(m, machine) }
	s.inbox.Hold()
	defer s.inbox.Release()
	for _, it := range s.inbox.Held().Items() {
		if it == nil {
			continue
		}
		if (it.Agent != nil && it.Agent.SessionID == session && same(it.Agent.MachineID)) ||
			(it.Handling != nil && it.Handling.SessionID == session && same(it.Handling.MachineID)) {
			return true, nil
		}
		for _, e := range it.Chain {
			if (e.Kind == ChainAgent || e.Kind == ChainAgentStopped) && e.Link != nil && e.Link.SessionID == session && same(e.Link.MachineID) {
				return true, nil
			}
		}
		for _, ho := range it.Handoffs {
			if !assistant && ho.SessionID == session && same(ho.MachineID) {
				return true, nil
			}
		}
	}
	return false, nil
}

// inboxSessionOwnership summarizes how an OriginInbox session relates to loaded Inbox items under s.inbox.mu.
func (s *Service) inboxSessionOwnership(machine, sid, ref string) (hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld bool) {
	same := func(m string) bool { return machine == "" || m == "" || s.sameMachine(m, machine) }
	s.inbox.Hold()
	defer s.inbox.Release()
	for _, it := range s.inbox.Held().Items() {
		if it == nil {
			continue
		}
		var aSess, aMach, aState, hSess, hMach, hState string
		var aWake, aLost bool
		if it.Agent != nil {
			aSess, aMach, aState, aWake, aLost = it.Agent.SessionID, it.Agent.MachineID, it.Agent.State, it.Agent.Wake, it.Agent.FoundGone(sid)
		}
		if it.Handling != nil {
			hSess, hMach, hState = it.Handling.SessionID, it.Handling.MachineID, it.Handling.State
		}
		o, l, f, p, d := inboxreconcile.ItemSessionOwnership(it.ID, it.Open(), it.Agent != nil, aSess, aMach, aState, aWake, aLost,
			it.Handling != nil, hSess, hMach, hState, it.Handoffs, sid, ref, same)
		hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld = hasOpen || o, openLooking || l, openFailed || f, hasPendingHandoff || p, hasDetachedOrOld || d
	}
	if !hasOpen && !hasPendingHandoff && ref != "" && s.inbox.Held().Items()[ref] == nil {
		hasDetachedOrOld = true
	}
	return hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld
}
