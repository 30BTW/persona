// Package sourcesubs is the extension manager's side of the source subscriptions (#2038,
// docs/extensions/subscriptions.md): their routes, pages and assistant tools, the approvals of a change, the default
// subscriptions of the built-in sources, and what the Inbox, the knowledge base and the status pages read of them. The
// subscriptions themselves are internal/subscriptions; the manager reaches them only through here (#44694) and wires
// the two in extmgr/subscriptions.go.
//
//persona:layer application
package sourcesubs

import (
	"context"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/subscriptions"
	"github.com/nwverse/persona/server/internal/subscriptionsui"
)

// Entry is the subscriptions as the manager keeps them. The zero Entry is not running, which every method takes: the
// connectors' events and the Inbox's rounds start before the subscriptions do.
type Entry struct {
	service atomic.Pointer[subscriptions.Service]
}

// Use makes s the running service.
func (e *Entry) Use(s *subscriptions.Service) { e.service.Store(s) }

// Service is the running service; nil before Use.
func (e *Entry) Service() *subscriptions.Service { return e.service.Load() }

// Running says whether there is a service yet.
func (e *Entry) Running() bool { return e.Service() != nil }

// Shown says whether the manager's report tells the apps about subscriptions: once they deliver.
func (e *Entry) Shown() bool {
	s := e.Service()
	return s != nil && s.Features().Deliver
}

// ConnectorChanged runs the subscriptions that read connector id.
func (e *Entry) ConnectorChanged(ctx context.Context, id string) {
	if s := e.Service(); s != nil {
		s.ConnectorChanged(ctx, id)
	}
}

// Migrated are the connectors whose Inbox feed is read through their default subscription.
func (e *Entry) Migrated(ctx context.Context) (map[string]bool, error) {
	if s := e.Service(); s != nil {
		return s.Migrated(ctx)
	}
	return map[string]bool{}, nil
}

// Archives are the subscriptions the knowledge base reads.
func (e *Entry) Archives(ctx context.Context) ([]string, error) {
	if s := e.Service(); s != nil {
		return s.Archives(ctx)
	}
	return nil, nil
}

// Archive is subscription id as the knowledge base reads a connector's archive; false when id is no subscription.
func (e *Entry) Archive(ctx context.Context, id string) (connector.Archive, bool) {
	s := e.Service()
	if s == nil || !s.IsSubscription(ctx, id) {
		return nil, false
	}
	return subscriptionArchive{s, id}, true
}

// Owns says whether an Inbox item's thread is a subscription's: by the thread's own form, also when the subscription is
// gone, or because id is a subscription.
func (e *Entry) Owns(ctx context.Context, id, thread string) bool {
	if subscriptions.OwnsThread(id, thread) {
		return true
	}
	s := e.Service()
	return s != nil && s.IsSubscription(ctx, id)
}

// ReplyTarget is the connector that answers row of subscription id, and the thread it knows the row's item by.
// Ask it only while Running.
func (e *Entry) ReplyTarget(ctx context.Context, id, row, last string) (connector.Inbox, string, error) {
	return e.Service().ReplyTarget(ctx, id, row, last)
}

// Host is what the subscriptions use of the extension manager.
type Host interface {
	// Call asks the assistant in this process.
	Call(ctx context.Context, method string, params, out any) error
	Logf(format string, args ...any)
	Lang() i18n.Lang
	// ContextLang is the language of what ctx is doing for people: its request's, else the user's.
	ContextLang(ctx context.Context) i18n.Lang
	Location() *time.Location

	// Caller is who makes a request: as the audit names them, whether it is a paired device, and whether it may change
	// things (full access).
	Caller(ctx context.Context) (by subscriptions.Actor, device, full bool)
	// ReadPage reads a page request's body into v, or writes why it cannot.
	ReadPage(w http.ResponseWriter, r *http.Request, v any) bool
	// Unsupported are the component types of raw the pages know, which the app says it cannot draw.
	Unsupported(raw []string) []string

	// Confirm shows the owner a card and applies op on their approval.
	Confirm(ctx context.Context, ix proto.Interaction, op approval.Operation) (approval.Outcome, error)
	// Cwd is the directory of a machine's conversation.
	Cwd(machine, session string) string

	// Registry is the manager's connectors.
	Registry() *connector.Registry
	// ExtensionOf is the extension that brings c; "" for the hub's own.
	ExtensionOf(c connector.Connector) string
	// Blocked says that the owner keeps source id from the Inbox.
	Blocked(id string) bool
	// Allowed says that the owner lets subscription id be read through its connector.
	Allowed(id, connector string) bool
	// Archiving says that the knowledge base takes new things.
	Archiving() bool

	BuiltinHost
}

// BuiltinHost is what the manager keeps of its built-in sources: the switches, rules and reads the connectors' own
// settings and the Inbox change too.
type BuiltinHost interface {
	// Reads are the Inbox's latest reads of each source.
	Reads() *Reads
	// InboxEvery is how often the Inbox reads the connectors.
	InboxEvery() time.Duration
	// Describe adds to src, whose switches are set, its sync health, accounts and triage rules.
	Describe(ctx context.Context, src *subscriptionsui.Builtin)
	// SourceEntry is connector id as an Inbox round names it, with what the Inbox does with its things.
	SourceEntry(ctx context.Context, id string) (entry assistantwire.InboxSource, ok bool)
	// SetFeed turns a connector's feed on or off.
	SetFeed(ctx context.Context, id string, feed connector.Feed, on bool) error
	// SetRules sets a connector's own triage rules.
	SetRules(ctx context.Context, id, rules string) error
	// AccountOn is the account the hub reads on a service's domain itself, and its source; "" when none.
	AccountOn(domain string) (source, account string)
}

// Sources are the subscriptions of an Entry together with the manager they work for.
type Sources struct {
	subs *Entry
	host Host
}

// New joins e to its manager.
func New(e *Entry, host Host) Sources { return Sources{e, host} }

// asker is the conversation a tool call comes from, which its card belongs to.
type asker struct{ machine, session string }
