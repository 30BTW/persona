// Package channels owns what the chat channels (docs/extensions/channels.md) are set to and wait for: each channel's
// settings, routes and recent conversations, the messages taken and queued, the runs that will be answered with their
// live progress, and the asks waiting in text. It holds the rules of those changes, their locks, and their load, save
// and recovery after a lost write. The assistant asks the hub and the computers, runs the turns and sends the words.
//
//persona:layer application
package channels

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/convtags"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The settings keys: Key holds each channel's settings and the conversations its messages went to lately, StateKey the
// runs, the asks waiting in text and the messages taken. The hub kept the same keys before.
const (
	Key      = "channels"
	StateKey = "channels.state"
)

// Store reads and writes the channels' settings and state.
type Store interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
	PutSetting(ctx context.Context, key string, value any) error
}

// AdmissionStore is the manager's store when it also keeps the messages taken and not delivered yet.
type AdmissionStore interface {
	platform.Store
	HasChannelAdmission(context.Context, string, string) (bool, error)
	InsertChannelAdmission(context.Context, db.ChannelAdmission, map[string]any) (int64, error)
	PendingChannelAdmissions(context.Context) ([]db.ChannelAdmissionRef, error)
	ChannelAdmission(context.Context, int64) (db.ChannelAdmission, error)
	UpdateChannelAdmission(context.Context, db.ChannelAdmission, map[string]any, map[string]int64) (bool, error)
	CancelChannelAdmissions(context.Context, string, map[string]any) error
	ChannelAdmissionNotices(context.Context) ([]db.ChannelAdmissionNotice, error)
	ClearChannelAdmissionNotice(context.Context, int64) error
}

// Host is what the book asks of the assistant.
type Host interface {
	ChannelStore() Store // nil without a store; asked for on every use
	Logf(format string, args ...any)
	BotLang(ctx context.Context) i18n.Lang
	Canonical(machine string) string
	// RunCtx ends with the manager.
	RunCtx() context.Context
	// AdmittedChannel is plugin channel id as the hub lists it now, once the settings can be read.
	AdmittedChannel(ctx context.Context, id string) (channel.View, error)
	// LegacyRuns are the waiting turns an older hub kept in the Feishu bot's state.
	LegacyRuns(ctx context.Context) []*channel.Run
	// Watch follows run t until it is answered; it is called on its own goroutine.
	Watch(t *Turn)
	// Follow is told that t is waited for now, in place of folded, before Watch.
	Follow(t *Turn, folded []Folded)
	// Execute sends what d holds into its conversation and returns the run to wait for, nil for none.
	Execute(ctx context.Context, r channelpace.Binding, d *Delivery) (*channel.Run, error)
	SendNotice(ctx context.Context, id, ref, text, replyTo string) error
	// DefaultTags are the conversations' tags, changed with a delivery that starts one.
	DefaultTags() Tags
	// Changed is told that what the hub shows of the channels changed, RepliesChanged that a conversation can reply to
	// other chats now, or no more, and Tagged that a delivery changed the tags.
	Changed()
	RepliesChanged()
	Tagged(ctx context.Context)
}

// Tags writes a new conversation's default tags in the transaction of its delivery. It is locked after the channels'
// settings and before their state.
type Tags interface {
	sync.Locker
	CommitDefaults(ctx context.Context, st AdmissionStore, run *channel.Run, tags []string, save func(map[string]int64, convtags.Records) (bool, error)) error
}

type prefs struct {
	Target          *channel.Target    `json:"target,omitempty"`
	ThreadMode      channel.ThreadMode `json:"thread_mode,omitempty"`
	ThreadIdleHours int                `json:"thread_idle_hours,omitempty"`
	// PrivatePolicy, GroupPolicy and GroupOverrides are the additive orthogonal routing config. When all are empty
	// ThreadMode drives routing exactly as before; see channelroute.ForSaved.
	PrivatePolicy  channel.PrivatePolicy   `json:"private_policy,omitzero"`
	GroupPolicy    channel.GroupPolicy     `json:"group_policy,omitzero"`
	GroupOverrides []channel.GroupOverride `json:"group_overrides,omitempty"`
	Features       map[string]bool         `json:"features,omitempty"`
	// RoutingVersion advances on every accepted settings PUT, including a no-op.
	RoutingVersion uint64 `json:"routing_version,omitempty"`
	// Recent are the conversations its messages went to lately (newest first, a few).
	Recent []channel.Conversation `json:"recent,omitempty"`
	// Threads is the legacy storage format and the projection for older managers.
	Threads map[string]*assistantwire.ChannelThreadBinding `json:"threads,omitempty"`
	// ThreadTopics owns topic identities, alias indexes and their current conversation bindings.
	ThreadTopics *assistantwire.ChannelTopics `json:"thread_topics,omitempty"`
	legacyTopics bool
}

func (p prefs) routing(v channel.View) channelroute.Routing {
	return channelroute.ForSaved(v, p.ThreadMode, p.PrivatePolicy, p.GroupPolicy, p.GroupOverrides)
}

const recentKeep = 5

type state struct {
	WorkReceipts channelpace.WorkReceipts `json:"work_receipts,omitempty"`
	Runs         []*channel.Run           `json:"runs,omitempty"`
	Asks         []*channel.Ask           `json:"asks,omitempty"`
	// Seen are, by channel, the ids of the latest messages taken (the chat apps deliver some again).
	Seen          map[string][]string  `json:"seen,omitempty"`
	ChannelAnchor channelroute.Anchors `json:"channel_anchor,omitempty"`
}

// Book is the channels' settings and state in memory.
type Book struct {
	host Host
	now  func() time.Time
	// routing serializes channel settings snapshots and writes, including calls to the transport manager.
	// It is taken before mu, which transport callbacks and channel bookkeeping can acquire independently.
	routing  sync.Mutex
	mu       sync.Mutex
	bindings channelpace.BindingQueue
	recovery channelpace.Recovery
	// Pending receipts are loaded before new traffic is admitted, so alias joins and pruning
	// see the same queues after a restart.
	admissionsLoaded bool
	admissions       map[int64]struct{}
	noticeSweep      sync.Mutex
	loaded           bool
	prefs            map[string]*prefs
	// st is what the runs wait on, loaded apart from prefs.
	st         state
	stLoaded   bool
	settlement *settlement      // unresolved receipt transaction; neither whole-row projection is writable
	live       map[string]*live // run id -> its live progress (not persisted)
	// folding are the runs folded into a later one whose progress was not stopped yet.
	folding map[string]*channel.Run
	// A topic tool can arrive before the node acknowledges the message that prompted it.
	topicStarting map[string]chan struct{}
	// marks are the in-memory answer, push, follow and occurrence marks, handed over to the next manager.
	marks channelpace.Ledger
	// list is the hub's list of the channels, kept a moment (the runs look at it every second).
	list   []channel.View
	listAt time.Time
}

// New is the book over host's store, read on first use. now is the clock.
func New(host Host, now func() time.Time) *Book {
	return &Book{host: host, now: now, prefs: map[string]*prefs{}, admissions: map[int64]struct{}{}, live: map[string]*live{}, folding: map[string]*channel.Run{}, topicStarting: map[string]chan struct{}{}}
}

// Now is the time of the channels.
func (b *Book) Now() time.Time { return b.now() }

// ErrSettingsWrite is a change of a channel's settings that could not be saved.
var ErrSettingsWrite = errors.New("channel settings could not be saved")

// A delivered transaction writes the state and any channel binding together. Until that transaction ends, neither the
// old books nor the dispatch proposal is safe to write back. Only runs that might have folded are taken out of
// circulation; all other live pointers stay put.
type settlement struct {
	before int64               // pre-write state revision, or -1 for a legacy store
	owners map[string]struct{} // the new run and any runs it would replace
	dirty  bool                // an unrelated live run or ask needs saving after reconciliation
}

func (b *Book) admissionStore() (AdmissionStore, bool) {
	st, ok := b.host.ChannelStore().(AdmissionStore)
	return st, ok
}

func (b *Book) settleLocked(ctx context.Context) bool {
	f := b.settlement
	if f == nil {
		return true
	}
	st, ok := b.admissionStore()
	if !ok {
		return false
	}
	if f.before >= 0 {
		if err := settings.WaitForWrite(ctx, st, StateKey, f.before); err != nil {
			return false
		}
	}
	read, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Read the committed owners and reply refs. After WaitForWrite, only a
	// rolled-back first insert can leave the zero value as the durable state.
	var stored state
	if found, err := st.Setting(read, StateKey, &stored); err != nil || (!found && f.before != 0) {
		return false
	}
	for _, r := range stored.Runs {
		if _, affected := f.owners[r.ID]; affected {
			b.st.Runs = append(b.st.Runs, r)
			go b.host.Watch(b.turnOf(r))
		}
	}
	// The next admission persists the whole state. Recover reply destinations from the
	// same committed row as their owners before allowing any of those writes.
	newConversation := len(stored.ChannelAnchor) > len(b.st.ChannelAnchor)
	b.st.ChannelAnchor = stored.ChannelAnchor
	b.settlement, b.stLoaded = nil, true
	if newConversation {
		b.host.RepliesChanged()
	}
	if f.dirty {
		_ = b.saveStateLocked()
	}
	b.host.Changed()
	return true
}

func (b *Book) loadPrefsLocked(ctx context.Context) {
	if !b.settleLocked(ctx) || b.loaded {
		return
	}
	all := map[string]*prefs{}
	b.prefs = all
	if st := b.host.ChannelStore(); st != nil {
		if _, err := st.Setting(ctx, Key, &all); err != nil {
			b.host.Logf("channels: load: %v", err)
			b.prefs = all
			return // not marked loaded: the next look tries again
		}
	}
	if all == nil {
		all = map[string]*prefs{}
	}
	for _, p := range all {
		if p != nil && p.ThreadTopics == nil && len(p.Threads) > 0 {
			p.ThreadTopics = channelroute.RestoreTopics(p.Threads, newTopicID())
			p.legacyTopics = true
		}
	}
	b.prefs, b.loaded = all, true
}

// savePrefsLocked stages one channel's replacement and restores its previous entry on a failed write. Callers copy any
// map or slice they edit before passing the replacement here.
func (b *Book) savePrefsLocked(id string, next prefs) error {
	if !b.loaded {
		return channelpace.ErrStateUnread
	}
	previous := b.prefs
	b.prefs = b.prefsWithLocked(id, next)
	st := b.host.ChannelStore()
	if st == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, Key, b.prefs); err != nil {
		b.prefs = previous
		b.host.Logf("channels: save: %v", err)
		return fmt.Errorf("%w: %w", ErrSettingsWrite, err)
	}
	return nil
}

func (b *Book) prefsOfLocked(id string) prefs {
	if p := b.prefs[id]; p != nil {
		return *p
	}
	return prefs{}
}

func (b *Book) prefsWithLocked(id string, next prefs) map[string]*prefs {
	all := make(map[string]*prefs, len(b.prefs)+1)
	maps.Copy(all, b.prefs)
	next.Threads = channelroute.LegacyBindings(next.ThreadTopics)
	next.legacyTopics = false
	all[id] = &next
	return all
}

// loadStateLocked reads the runs once; the runs an older hub kept in the Feishu bot's state come over the first time.
//
// The state is decoded into a fresh value, never into b.st: runs and asks started while it could not be read are
// already in b.st, and their watchers hold them. Decoding in place would reuse those pointers and write the stored
// runs' fields over them. They are kept next to what was stored instead.
func (b *Book) loadStateLocked(ctx context.Context) {
	if !b.settleLocked(ctx) || b.stLoaded {
		return
	}
	var stored state
	if st := b.host.ChannelStore(); st != nil {
		if _, err := st.Setting(ctx, StateKey, &stored); err != nil {
			b.host.Logf("channels: load state: %v", err)
			return
		}
	}
	if stored.Seen == nil {
		stored.Seen = map[string][]string{}
	}
	var kept, asks int
	stored.Runs, kept = channelroute.RestoreRuns(stored.Runs, b.st.Runs)
	stored.Asks, asks = channelroute.RestoreAsks(stored.Asks, b.st.Asks)
	b.st, b.stLoaded = stored, true
	if kept+asks > 0 {
		_ = b.saveStateLocked()
		b.host.Logf("channels: %d runs and %d asks started while the state was unreadable kept", kept, asks)
	}
	if old := b.host.LegacyRuns(ctx); len(old) > 0 {
		b.st.Runs = append(b.st.Runs, old...)
		_ = b.saveStateLocked()
		b.host.Logf("channels: %d waiting turns of the Feishu bot moved to the channels' runs", len(old))
	}
}

// saveStateLocked writes the runs, asks and seen messages, once they were read (the same as the settings).
func (b *Book) saveStateLocked() error {
	if b.settlement != nil {
		b.settlement.dirty = true
		return channelpace.ErrStateUnread
	}
	st := b.host.ChannelStore()
	if st == nil || !b.stLoaded {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := st.PutSetting(ctx, StateKey, b.st); err != nil {
		b.host.Logf("channels: save state: %v", err)
		return err
	}
	return nil
}

// NoteConversation remembers that channel id's message went to a conversation (the detail's recent list, the
// conversation's source marks).
func (b *Book) NoteConversation(id, machine, session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadPrefsLocked(context.Background())
	p := b.prefsOfLocked(id)
	p.Recent = slices.DeleteFunc(slices.Clone(p.Recent), func(x channel.Conversation) bool { return x.MachineID == machine && x.SessionID == session })
	p.Recent = append([]channel.Conversation{{MachineID: machine, SessionID: session, At: time.Now().UTC()}}, p.Recent...)
	if len(p.Recent) > recentKeep {
		p.Recent = p.Recent[:recentKeep]
	}
	_ = b.savePrefsLocked(id, p) // Recent is bookkeeping for a message that already went through.
}

// Report is what the hub shows of the channels: those each conversation's messages came from, and the conversations a
// channel's turn is followed in or was answered in within the hour; nil while the state can't be read.
func (b *Book) Report() *assistantwire.ChannelsReport {
	b.mu.Lock()
	defer b.mu.Unlock()
	ctx := context.Background()
	b.loadPrefsLocked(ctx)
	b.loadStateLocked(ctx)
	if !b.loaded || !b.stLoaded {
		return nil
	}
	recent := make(map[string][]channel.Conversation, len(b.prefs))
	for id, p := range b.prefs {
		recent[id] = p.Recent
	}
	return channelpace.BuildChannelsReport(recent, b.st.Runs, b.marks.AnsweredRecent(b.now()))
}

// Listed is the hub's list of the channels as asked for in the last few seconds; false when it has to be asked again.
func (b *Book) Listed() ([]channel.View, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.list, b.list != nil && time.Since(b.listAt) < 3*time.Second
}

// KeepList keeps the hub's list asked for at asked, unless it was forgotten or a newer one came since.
func (b *Book) KeepList(list []channel.View, asked time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.listAt.After(asked) {
		b.list, b.listAt = list, time.Now()
	}
}

// ForgetList has the next look ask the hub again: a switch or binding changed.
func (b *Book) ForgetList() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forgetListLocked()
}

func (b *Book) forgetListLocked() { b.list, b.listAt = nil, time.Now() }

// Anchors are where each conversation can reply to; an error: they could not be read.
func (b *Book) Anchors(ctx context.Context) (channelroute.Anchors, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.loadStateLocked(ctx)
	if !b.stLoaded {
		return nil, channelpace.ErrStateUnread
	}
	return maps.Clone(b.st.ChannelAnchor), nil
}

// AnchorHolds reports whether anchor id of a conversation is still the one read before.
func (b *Book) AnchorHolds(machine, session, id string, read assistantwire.ChannelAnchor) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now, ok := b.st.ChannelAnchor.Resolve(machine, session, id)
	return b.stLoaded && ok && now == read
}
