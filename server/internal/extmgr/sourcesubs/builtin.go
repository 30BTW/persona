package sourcesubs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/subscriptions"
	"github.com/nwverse/persona/server/internal/subscriptionsui"
)

// kbArchiveDefault is how often the knowledge base asks a connector whose manifest names no Poll (the assistant's
// kbConnectorPoll), for the pages to say.
const kbArchiveDefault = 10 * time.Minute

// Reads are the Inbox's latest reads of each source since the manager started (memory only), by connector id
// and by "mail:<account id>": when, and the code of a failure.
type Reads struct {
	mu sync.Mutex
	m  map[string]subscriptionsui.Read
}

// Note records a read of key at at; code "" is one that worked.
func (r *Reads) Note(key string, at time.Time, code string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.m == nil {
		r.m = map[string]subscriptionsui.Read{}
	}
	read := r.m[key]
	read.At, read.Error = at, code
	if code == "" {
		ok := at
		read.OK = &ok
	}
	r.m[key] = read
}

// Get is the latest read of key; nil before the first.
func (r *Reads) Get(key string) *subscriptionsui.Read {
	r.mu.Lock()
	defer r.mu.Unlock()
	read, ok := r.m[key]
	if !ok {
		return nil
	}
	return &read
}

// Builtin are the built-in sources as the pages read and change them.
func (h Sources) Builtin() subscriptionsui.BuiltinSources { return builtinSources{h} }

// builtinSources answers the pages for the manager.
type builtinSources struct{ h Sources }

// builtinIcons are the hub's own sources' icons on the pages; a plugin's connector is a chat or the plugin icon.
var builtinIcons = map[string]string{"mail": "mail", "github": "code", "imessage": "chat", "larkcli": "chat", "lark": "chat",
	"telegram": "chat", "wechat": "chat"}

// listed says a connector is one of the pages' sources: it brings things into the Inbox or the knowledge base, and it
// was set up (one never configured is no source of the user's yet).
func (b builtinSources) listed(ctx context.Context, c connector.Connector) (bool, connectorwire.Status) {
	m := c.Manifest()
	_, inbox := connector.As[connector.Inbox](c)
	if !(m.Has(connector.CapInbox) && inbox) && !m.Has(connector.CapArchive) && c.ID() != "mail" {
		return false, connectorwire.Status{}
	}
	status := connector.StatusOf(ctx, c)
	return status.State != connector.StateNotConfigured || len(status.SyncHealth) != 0, status
}

func (b builtinSources) List(ctx context.Context) []subscriptionsui.Builtin {
	h := b.h
	if h.host.Registry() == nil {
		return nil
	}
	var out []subscriptionsui.Builtin
	for _, c := range h.host.Registry().All() {
		ok, status := b.listed(ctx, c)
		if !ok {
			continue
		}
		id, m := c.ID(), c.Manifest()
		src := subscriptionsui.Builtin{ID: id, Name: connector.DisplayName(ctx, c), Icon: builtinIcons[id], Status: status.State, SyncHealth: status.SyncHealth,
			Extension: h.host.ExtensionOf(c), Read: h.host.Reads().Get(id)}
		if !h.host.Registry().Enabled(id) {
			src.Status = connector.StateDisabled
		}
		if _, inbox := connector.As[connector.Inbox](c); inbox && m.Has(connector.CapInbox) {
			on := h.host.Registry().Feeds(id, connector.FeedInbox)
			src.Inbox, src.InboxEvery, src.Mutable = &on, int(h.host.InboxEvery()/time.Second), true
		}
		if m.Has(connector.CapArchive) {
			on := h.host.Registry().Feeds(id, connector.FeedArchive)
			src.Archive, src.ArchiveEvery = &on, int(kbArchiveDefault/time.Second)
			if m.Poll > 0 {
				src.ArchiveEvery = int(m.Poll / time.Second)
			}
		}
		h.host.Describe(ctx, &src)
		b.via(ctx, &src)
		out = append(out, src)
	}
	return append(out, b.assistant(ctx))
}

// AssistantSource is the id of the assistant's own source (#6430): the rows it puts into the Inbox itself (inbox_post,
// a scheduled task's "put it in the Inbox when done"). It has no connector: its one switch is the assistant's.
const AssistantSource = "assistant"

// assistant is that source's row: Add to Inbox is the assistant's switch (on unless turned off). While the assistant
// cannot be reached the switch shows on, its default, and a change is refused by SetFeed.
func (b builtinSources) assistant(ctx context.Context) subscriptionsui.Builtin {
	on := true
	params := assistantwire.InboxPostParams{On: assistantwire.InboxPostLeftOut}
	if res, err := buswire.Call(ctx, b.h.host, assistantwire.InboxPostMethod, params); err == nil {
		on = res.On
	}
	return subscriptionsui.Builtin{ID: AssistantSource, Name: i18n.T(b.h.host.Lang(), "extmgr-inbox_sources.assistant"), Icon: "robot",
		Status: connector.StateOK, Inbox: &on, InboxEvery: 0}
}

// Migrations are the built-in sources whose Inbox feed can be read through a default subscription (#6345, the M steps
// of docs/design/proposals/inbox-sources-migration.md), by connector: what each subscription reads.
var Migrations = map[string]subscriptions.Migration{
	// iMessage's rows as its Collect makes them, ready-made (#6317).
	"imessage": {Connector: "imessage", Source: "imessage", Icon: "chat", Recipe: inboxRows(wire.ConnectorSubscriptionKindSubMessage)},
	// GitHub's rows as its Collect makes them, through the generic inbox_things (#6381, #6404).
	"github": {Connector: "github", Source: "github", Icon: "code", Recipe: inboxRows(wire.ConnectorSubscriptionKindSubNotice)},
	// Lark's rows as its extension's Collect makes them, through the generic inbox_things (#13672): chats, documents
	// and moments of several accounts, a conversation's batch of new messages beside its events' state (#13637).
	"lark": {Connector: "lark", Source: "lark", Icon: "chat", Recipe: inboxRows(wire.ConnectorSubscriptionKindSubMessage)},
}

// Withheld are the sources whose default subscription is not offered yet: the owner says when (decision 6 of the
// migration), each after the source before it has had its week there. GitHub's is offered since iMessage's week
// (#13599); Lark's waits for GitHub's (#13672). One already switched still shows its switch, to switch back.
var Withheld = map[string]bool{"lark": true}

// inboxRows is a default subscription's recipe: the source's own Inbox rows, ready-made (inbox_things), a row
// without a kind of its own being kind.
func inboxRows(kind string) subscriptions.Recipe {
	return subscriptions.Recipe{Mode: wire.ConnectorSubscriptionModeThings, Tool: subscriptions.InboxThingsTool, ItemsPath: "$.things",
		Kind: kind, GroupBy: wire.ConnectorSubscriptionGroupThread}
}

// via is a built-in source's default subscription, for its page's switch: none when it has no migration.
func (b builtinSources) via(ctx context.Context, src *subscriptionsui.Builtin) {
	if _, ok := Migrations[src.ID]; !ok || !b.h.subs.Running() {
		return
	}
	via := &subscriptionsui.Via{}
	if s, _, err := b.h.subs.Service().Get(ctx, subscriptions.MigrationID(src.ID)); err == nil {
		via.On, via.Subscription = s.Migrated != nil, s.ID
		if via.On {
			src.Read = subscriptionRead(s) // the Inbox round no longer reads it (#11762)
			if health := s.SyncHealth(); health != nil {
				src.SyncHealth = append(src.SyncHealth, *health)
			}
		}
	}
	if Withheld[src.ID] && !via.On {
		return // not offered yet
	}
	src.Via = via
}

// subscriptionRead is a switched source's latest read as its default subscription's runs keep it, as Reads
// would: the latest attempt, the latest that worked, and why the latest failed while it did. Stored, so a restart
// keeps it. None before its first run.
func subscriptionRead(s subscriptions.Subscription) *subscriptionsui.Read {
	if s.LastRunAt == nil {
		return nil
	}
	r := &subscriptionsui.Read{At: *s.LastRunAt, OK: s.LastOKAt}
	if s.Error != nil {
		r.Error = s.Error.Code
		if r.Error == "" {
			r.Error = assistantwire.ReadFailed
		}
	}
	return r
}

// SetMigrated reads source id's Inbox feed through its default subscription (on) or as before, named as the source.
func (b builtinSources) SetMigrated(ctx context.Context, id string, on bool, by subscriptions.Actor) error {
	m, ok := Migrations[id]
	c := b.h.host.Registry().Get(id)
	if !ok || c == nil || !b.h.subs.Running() {
		return fmt.Errorf("no default subscription for %q", id)
	}
	if on && Withheld[id] {
		return fmt.Errorf("%q's default subscription is not offered yet", id)
	}
	m.Label, m.SourceName = connector.DisplayName(ctx, c), c.Name()
	_, err := b.h.subs.Service().Migrate(ctx, m, on, by)
	return err
}

// SetFeed turns a source's Inbox or knowledge-base feed on or off: the assistant's own switch, or the connector's.
func (b builtinSources) SetFeed(ctx context.Context, id string, inbox, on bool, _ subscriptions.Actor) error {
	if id == AssistantSource {
		if !inbox {
			return fmt.Errorf("%q has no knowledge-base feed", id)
		}
		post := assistantwire.InboxPostOff
		if on {
			post = assistantwire.InboxPostOn
		}
		_, err := buswire.Call(ctx, b.h.host, assistantwire.InboxPostMethod, assistantwire.InboxPostParams{On: post})
		return err
	}
	f := connector.FeedArchive
	if inbox {
		f = connector.FeedInbox
	}
	return b.h.host.SetFeed(ctx, id, f, on)
}

func (b builtinSources) SetRules(ctx context.Context, id, rules string, _ subscriptions.Actor) error {
	return b.h.host.SetRules(ctx, id, rules)
}

// ErrInboxAway: the assistant could not say what is muted (away, or its stored mutes unreadable).
var ErrInboxAway = errors.New("the inbox is not available")

func (b builtinSources) Mutes(ctx context.Context, source string) ([]subscriptionsui.Mute, error) {
	res, err := buswire.Call(ctx, b.h.host, assistantwire.InboxMutesMethod,
		assistantwire.InboxMutesParams{Source: source})
	if err != nil {
		return nil, errors.Join(ErrInboxAway, err)
	}
	out := []subscriptionsui.Mute{}
	for _, m := range res.Mutes {
		out = append(out, subscriptionsui.Mute{ID: m.ID, Source: m.Source, Tag: m.Tag, Name: m.Name, At: m.CreatedAt})
	}
	return out, nil
}

func (b builtinSources) Unmute(ctx context.Context, id string) error {
	_, err := buswire.Call(ctx, b.h.host, assistantwire.InboxUnmuteMethod,
		assistantwire.InboxUnmuteParams{ID: assistantwire.InboxMuteID(id)})
	return err
}

// Native is the built-in source that reads a catalog service: the mail account on its domain (the mail source), or
// the switched-on connector whose links live on its host.
func (b builtinSources) Native(service string) (string, string) {
	h := b.h
	kind, domain, ok := strings.Cut(strings.ToLower(service), ":")
	if !ok || domain == "" {
		return "", ""
	}
	if kind == "mail" {
		if source, account := h.host.AccountOn(domain); source != "" {
			return source, account
		}
	}
	for _, c := range h.host.Registry().All() {
		if !h.host.Registry().Enabled(c.ID()) {
			continue
		}
		for _, host := range c.Manifest().Hosts {
			if host = strings.ToLower(host); host == domain || strings.HasSuffix(host, "."+domain) {
				return c.ID(), h.subscriptionConnectorName(c.ID())
			}
		}
	}
	return "", ""
}

// TriagePreview has the assistant's triage model try a preview's items (the pages' Try Triage with the Model): one
// verdict each, nothing kept.
func (h Sources) TriagePreview(ctx context.Context, tp subscriptions.TriagePreview) ([]subscriptionsui.Verdict, error) {
	in := assistantwire.InboxTriagePreview{Source: tp.Source, Name: tp.Name, Kinds: tp.Kinds, Things: tp.Things}
	res, err := buswire.Call(ctx, h.host, assistantwire.InboxTriagePreviewMethod, in)
	if err != nil {
		return nil, err
	}
	out := make([]subscriptionsui.Verdict, 0, len(res.Verdicts))
	for _, v := range res.Verdicts {
		out = append(out, subscriptionsui.Verdict{Tier: v.Tier, Summary: v.Summary, Reason: v.Reason, Urgent: v.Urgent,
			State: v.State, Why: v.Why})
	}
	return out, nil
}
