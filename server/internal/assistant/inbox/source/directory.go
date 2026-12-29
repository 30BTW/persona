package source

import (
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kb"
)

// Directory is what the rounds and the hub's settings said of the sources: which are a plugin's and which the hub's own,
// what they are called and how they describe their kinds. It has its own lock, taken after the ledger's. Memory only:
// every round says it again before any item of it is handled.
type Directory struct {
	mu         sync.RWMutex
	extensions map[string]bool
	builtin    map[string]bool
	kinds      map[string]string // "<connector>/<kind>" → words
	names      map[string]string
	via        map[string]Subscription // by the subscription's id (#6222)
	grouped    map[string]bool         // connectors last seen with the group capability
	ungrouped  map[string]bool         // connectors known to lack it
}

func NewDirectory() *Directory {
	return &Directory{extensions: map[string]bool{}, builtin: map[string]bool{}, kinds: map[string]string{}, names: map[string]string{}, via: map[string]Subscription{},
		grouped: map[string]bool{}, ungrouped: map[string]bool{}}
}

// Subscription is what a subscription reads (the connector's id and the source's name), and the knowledge-base chat of
// each of its rows' threads while its knowledge base is on (#6222).
type Subscription struct {
	connector, source string
	chats             map[string]string
}

// Connector is the id of the connector it reads, and Source what it calls the source.
func (v Subscription) Connector() string { return v.connector }
func (v Subscription) Source() string    { return v.source }

// Read takes what a round says of the sources.
func (d *Directory) Read(r assistantwire.InboxRound) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for id, name := range r.Names {
		d.names[id] = name
	}
	for _, src := range r.Sources {
		d.names[src.ID], d.builtin[src.ID] = src.Name, !src.Extension
		if src.Extension {
			d.extensions[src.ID] = true
		}
		for kind, words := range src.Kinds {
			d.kinds[src.ID+"/"+kind] = words
		}
		if src.Via != "" {
			d.via[src.ID] = Subscription{connector: src.Via, source: src.ViaSource, chats: src.Chats}
		}
		if r.Replay || src.Off || src.ReadError != "" {
			continue
		}
		if !src.Group {
			delete(d.grouped, src.ID)
			d.ungrouped[src.ID] = true
		} else if !d.grouped[src.ID] {
			d.grouped[src.ID] = true
			delete(d.ungrouped, src.ID)
		}
	}
}

// Extends takes the plugins' connectors the hub's settings name (InboxConfig.Extensions): they are known from the start.
func (d *Directory) Extends(ids []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range ids {
		d.extensions[id] = true
	}
}

// Extension says whether a connector (an item's source) is a plugin's: its new items are triaged before they enter.
func (d *Directory) Extension(source string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.extensions[source]
}

// Builtin says whether a connector is one of the hub's own, as a round said. A connector's item from a source neither a
// round nor the settings named (the manager just started) has no fallback tier: never noise by default.
func (d *Directory) Builtin(source string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.builtin[source] && !d.extensions[source]
}

// KindWords is how a plugin's connector describes one of its kinds of things ("" when it does not).
func (d *Directory) KindWords(source, kind string) string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.kinds[source+"/"+kind]
}

// Said is a source's name as the hub last said it, "" when it did not.
func (d *Directory) Said(source string) string {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.names[source]
}

// Name is a source for people: Lark (Feishu), mail, a connector's name as the hub last said it.
func (d *Directory) Name(lang i18n.Lang, source string) string {
	return inboxcontext.CleanSourceName(lang, source, d.Said(source))
}

// Subscription is what the subscription reads; false when the source is none.
func (d *Directory) Subscription(source string) (Subscription, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	v, ok := d.via[source]
	return v, ok
}

// Groups reports whether a connector may be asked about the messages around one: false once it is known to lack that,
// which Ungrouped notes until a round says it gained it.
func (d *Directory) Groups(source string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return !d.ungrouped[source]
}

func (d *Directory) Ungrouped(source string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.ungrouped[source] = true
}

// KBChat is the knowledge base's chat of an item: Feishu, mail, subscription archive, or connector chat.
func (d *Directory) KBChat(it *record.InboxItem) string {
	switch {
	case it.Lark != nil:
		return kb.ChatID("lark", it.Lark.FeedID)
	case it.Mail != nil:
		return kb.ChatID("mail", it.Mail.AccountID+"-"+strings.ToLower(it.Mail.From.Email))
	case it.Connector != nil:
		v, ok := d.Subscription(it.Source)
		return inboxview.ConnectorKBChat(it.Source, it.Connector.Thread, it.Connector.Tags, v.chats[it.Connector.Thread], ok)
	}
	return ""
}
