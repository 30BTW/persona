package source

import (
	"context"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const folderByUser = "user" // folder_by for a folder the user chose

// Post is what a conversation puts into the Inbox: a generic connector row of PostSource whose thread is the
// conversation.
type Post struct {
	machine, session, label string
	thing                   connector.InboxThing
	summary, body           string
	sourceLabel, folder     string
}

func NewPost(machine, session, label string, thing connector.InboxThing) Post {
	return Post{machine: machine, session: session, label: label, thing: thing}
}

// WithText gives the post its text, as written and in one plain line.
func (p Post) WithText(body, summary string) Post { p.body, p.summary = body, summary; return p }

// Filed gives the post the label and the folder its schedule names.
func (p Post) Filed(label, folder string) Post { p.sourceLabel, p.folder = label, folder; return p }

// Post stores the post. One within the window of the conversation's row updates that row, reopened when it was handled;
// any other makes a new one. The user's own policy for the source still applies. The candidate remains detached until its
// guarded commit succeeds: a reader of the live items must never see a post that admission can reject.
func (d *Desk) Post(ctx context.Context, p Post, window time.Duration) (id string, updated bool, err error) {
	thing := p.thing
	it := &record.InboxItem{ID: PostSource + ":" + thing.Last, Source: PostSource,
		Kind: thing.Kind, Account: PostSource, AccountName: p.label, StartedAt: thing.At, Count: 1}
	var live *record.InboxItem
	var before record.InboxItem
	published := false
	failed := d.book.SavePost(ctx, p.machine, p.session, it, func(s *ledger.Step, row *record.InboxItem) *record.InboxItem {
		// Saving is serialized before selecting the target, so concurrent posts
		// still coalesce into the latest committed row for this conversation.
		s.Kept(func(o *record.InboxItem) {
			if o.Source == PostSource && o.Connector != nil && o.Connector.Thread == thing.Thread && (live == nil || ledger.NewerItem(o, live)) {
				live = o
			}
		})
		if updated = live != nil && thing.At.Sub(live.UpdatedAt) <= window; updated {
			before = *live
			before.Chain = slices.Clone(live.Chain)
			*row = before
			row.Chain = slices.Clone(before.Chain)
		} else {
			live = nil
		}
		d.At(s).post(row, p)
		return row
	}, func(s *ledger.Step, failed map[string]bool) {
		if failed[it.ID] {
			return // nothing private entered the shared items; there is nothing to roll back
		}
		current := s.Item(it.ID)
		switch {
		case live == nil && current != nil, live != nil && current != live:
			return // a concurrent removal/replacement owns the live row now
		case live == nil:
			s.Publish(it)
		case *live.Timing() == *before.Timing() && reflect.DeepEqual(*live, before):
			// The identity check above keeps reflection out of distinct live timers.
			*live = *it // publish the exact committed snapshot when no concurrent edit needs rebasing
		default:
			d.At(s).rebasePost(live, it, before, p)
		}
		s.Touched(it.ID)
		published = true
	})
	if failed[it.ID] || !published {
		return "", false, ledger.ErrNotPersisted
	}
	return it.ID, updated, nil
}

func (b *Pass) post(row *record.InboxItem, p Post) {
	prev := SeenOf(row)
	FillConnector(row, p.thing)
	if p.sourceLabel != "" {
		row.SourceLabel = p.sourceLabel
	}
	if p.folder != "" {
		row.Folder, row.FolderBy, row.FolderOf = p.folder, folderByUser, ""
	}
	if row.DoneAt != nil {
		row.DetachTurn()
		row.RetireTurn(false)
	}
	row.ClearDoneMarker()
	row.Read = false
	// The chain's received entry says the post in plain words, not the context's Markdown lines.
	b.NoteReceived(row, prev, []assistantwire.InboxChainMessage{{Text: textfmt.Clip(p.summary, chainText)}})
	row.Summary, row.Body, row.TriagedBy, row.Urgent = p.summary, p.body, "rules", false
	b.NoteTier(row)
	b.ApplyPolicy(row)
}

// rebasePost puts the committed post it on the live item: notes added while it was stored keep their chain entries, and
// what the user changed meanwhile (for example Read or DoneAt) keeps its newer value.
func (b *Pass) rebasePost(live, it *record.InboxItem, before record.InboxItem, p Post) {
	latest := *live
	live.Chain = slices.Clone(live.Chain)
	b.post(live, p)
	live.ArrivedOf, live.ArrivedAt = it.ArrivedOf, it.ArrivedAt
	value, previous, current := reflect.ValueOf(live).Elem(), reflect.ValueOf(before), reflect.ValueOf(latest)
	for i := range value.NumField() {
		field := value.Type().Field(i)
		if !field.IsExported() {
			continue // reflect can neither read nor set it: RebaseRuntime does, below
		}
		if field.Name == "Chain" || field.Name == "ChainSeq" {
			continue // the post is appended to the chain that already holds the concurrent notes
		}
		if !reflect.DeepEqual(current.Field(i).Interface(), previous.Field(i).Interface()) {
			value.Field(i).Set(current.Field(i))
		}
	}
	live.RebaseRuntime(&before, &latest)
}
