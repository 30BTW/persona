// Package inboxread collects the owner's Lark messages and document comments for the Inbox by reading as them through
// lark-cli: what is new, how it is grouped, which threads and ids it keeps, and how far it has read. The built-in
// connector and the candidate extension run the same Collector, each with its own reader and store
// (docs/extensions/lark-migration.md "The Inbox in the extension").
//
//persona:layer application
package inboxread

import (
	"context"
	"crypto/sha256"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	larkwire "github.com/nwverse/persona/server/extensions/lark/internal/wire"
	cli "github.com/nwverse/persona/server/extensions/lark/larkcli"
)

// Reader reads Lark as the signed-in user (*larkcli.Runner).
type Reader interface {
	ChatReader
	AuthStatus(ctx context.Context) (cli.AuthStatus, error)
	BotOpenID(ctx context.Context) (string, error)
	ThreadRoot(ctx context.Context, message cli.Message) (cli.Message, error)
	ListDirectChats(ctx context.Context, limit int) (cli.ChatList, error)
	ListMessages(ctx context.Context, chatID, thread, before string, limit int) (cli.MessagePage, error)
	ListMessagesSince(ctx context.Context, chatID, start string, limit int) (cli.MessagePage, error)
	SearchMessages(ctx context.Context, query string, opts cli.SearchOptions) (cli.MessagePage, error)
	OwnedDocuments(ctx context.Context, pageToken string) (docs []cli.OwnedDocument, next string, err error)
	DocumentOwner(ctx context.Context, token, docType string) (string, error)
	InspectDocument(ctx context.Context, link string) (cli.Document, error)
	ListComments(ctx context.Context, link, pageToken string, limit int) (cli.CommentPage, error)
	ListReplies(ctx context.Context, link, commentID, pageToken string, limit int) (cli.ReplyPage, error)
	ListWikiSpaces(ctx context.Context, pageToken string, limit int) (cli.WikiSpaceList, error)
	ListWikiNodes(ctx context.Context, spaceID, parentToken, pageToken string, limit int) (cli.WikiNodeList, error)
}

// StateStore keeps what the collector has read, by key. Setting reports false for a key that was never written.
type StateStore interface {
	Setting(ctx context.Context, key string, value any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// Inbox item values of the connector protocol.
const (
	tagChat    = "chat"
	tagSender  = "sender"
	tierAction = "action"
	tierFYI    = "fyi"

	doneRead    = "read"
	doneReplied = "replied"

	ownerPromiseKind = "owner_promise"
)

// Collector is one login's collection.
type Collector struct {
	runner      Reader
	docs        *documentInbox
	now         func() time.Time
	language    func(context.Context) string
	ownBotAppID func(context.Context) string
	escape      func(string) string

	inboxMu            sync.Mutex
	inboxThings        map[string]wire.ConnectorInboxThing
	inboxVisibleThings map[string]wire.ConnectorInboxThing // previous view while a round has unsaved thread changes
	inboxSeen          map[string]struct{}
	inboxSeenOrder     []string // oldest first, with the same keys as inboxSeen
	inboxTopics        map[string]struct{}
	inboxAllChats      map[string]struct{}
	ownerPromiseGroups map[string]struct{}
	ownerPromiseModel  bool
	// Private-chat visibility controls are opt-in and apply to collection, model tools and retained source things.
	inboxExcludeChats       map[string]struct{}
	inboxExcludeDirectChats bool
	// The manager's central boundary is kept separate from the connector's own options so an options.set cannot clear it.
	managedInboxExcludeChats       map[string]struct{}
	managedInboxExcludeDirectChats bool
	managedInboxVisibilityInvalid  bool
	// triageRules are the user's triage rules for lark-cli's Inbox items, in their words (options.triage_rules): the
	// Inbox's triage reads them instead of the global inbox.rules.
	releaseCardRules []ReleaseCardRule
	triageRules      string
	// Explicit trusted oncall bot senders (app_id/open_bot_id) and optional chat IDs; empty means no card triggers oncall.
	oncallTrustedSenders map[string]struct{}
	oncallTrustedChats   map[string]struct{}
	inboxState           persistedInboxState
	inboxStateLoaded     bool
	inboxCollecting      bool
	inboxLogin           int // counts the logins that ended (SignedOut)
	inboxPendingMove     bool
	inboxSavedThings     [sha256.Size]byte
	inboxSavedState      [sha256.Size]byte
	inboxLegacyState     *persistedInboxState // fallback until the first separate progress write
	inboxStore           StateStore
	inboxPrefer          string
	gatewayAvailable     func(context.Context) bool
	inboxPoll            time.Duration
	inboxPageLimit       int
	inboxDirectOffset    int
	inboxBotAppID        string
	inboxBotOpenID       string
}

// New is a collector with the default limits. now nil is time.Now.
func New(reader Reader, now func() time.Time) *Collector {
	return &Collector{runner: reader, docs: newDocumentInbox(), now: now, inboxPoll: inboxPollDefault, inboxPageLimit: inboxPageLimit}
}

// Serve sets what the collection depends on beside Lark: the language of what it writes for people (nil: English), and
// the app of Persona's own bot, whose messages are not new ones (nil: only the login's own app).
func (c *Collector) Serve(lang, ownBotAppID func(context.Context) string) {
	c.language, c.ownBotAppID = lang, ownBotAppID
}

// SetGuard sets what makes a message's text safe inside the host's own context blocks. Without it whoever takes the
// items does that.
func (c *Collector) SetGuard(guard func(string) string) { c.escape = guard }

// SetPageLimit bounds the pages of one round. Zero is the default.
func (c *Collector) SetPageLimit(pages int) {
	if pages <= 0 {
		pages = inboxPageLimit
	}
	c.inboxPageLimit = min(pages, inboxPageLimitMax)
}

func (c *Collector) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *Collector) lang(ctx context.Context) string {
	if c.language != nil {
		return c.language(ctx)
	}
	return "en"
}

func (c *Collector) guard(text string) string {
	if c.escape != nil {
		return c.escape(text)
	}
	return text
}

// SetStateStore attaches the store. Without one the bounded state stays in memory for the collector's lifetime.
func (c *Collector) SetStateStore(store StateStore) {
	c.inboxMu.Lock()
	c.inboxStore = store
	c.inboxStateLoaded = false
	c.inboxMu.Unlock()
}

// Interval is the wait between two polls.
func (c *Collector) Interval() time.Duration {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.inboxPoll
}

// SignedOut ends what the collection knew under a login that is gone, without waiting for the next poll to notice. A poll
// that began under that login does not bring it back.
func (c *Collector) SignedOut() {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	c.inboxCollecting = false
	c.inboxLogin++
}

// Known are the running collection's chat threads. There are none while another source has the Inbox or nobody is signed
// in: what is left then is of the past, and proves nothing about a message.
func (c *Collector) Known() map[string]larkwire.KnownThing {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	if !c.inboxCollecting {
		return nil
	}
	out := make(map[string]larkwire.KnownThing, len(c.inboxThings))
	for thread, thing := range c.inboxThings {
		out[thread] = larkwire.KnownThing{ConnectorInboxThing: thing, Excluded: c.replyThingExcludedLocked(thing)}
	}
	return out
}

// MissingScopes are the scopes the login lacks for the watched documents.
func (c *Collector) MissingScopes() []string { return c.docs.scopesMissing() }

// Warning names the watched documents that cannot be read.
func (c *Collector) Warning(ctx context.Context) string { return c.docs.warning(c.lang(ctx)) }
