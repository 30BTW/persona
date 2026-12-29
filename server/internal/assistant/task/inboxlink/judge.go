package inboxlink

import (
	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Judging is an item a model is asked about: which task it belongs to.
type Judging struct {
	it          *record.InboxItem
	prior, last string
	ref         Ref
}

func (j Judging) Prior() string { return j.prior }
func (j Judging) Ref() Ref      { return j.ref }

// Judging starts the question; false for an item that takes no judged task.
func (l *Linker) Judging(it *record.InboxItem) (j Judging, ok bool) {
	l.book.Step(func(*ledger.Step) {
		if it.Agent == nil || it.ExternallyRouted() || !it.TaskLinkEligible() {
			return
		}
		j, ok = Judging{it: it, prior: it.Agent.TodoID, last: it.Last, ref: RefOf(it)}, true
	})
	return j, ok
}

func (j Judging) stands(b *ledger.Step) bool {
	it := j.it
	return b.Item(it.ID) == it && it.Open() && it.Last == j.last && it.Agent != nil &&
		it.Agent.TodoID == j.prior && !it.ExternallyRouted() && it.TaskLinkEligible()
}

// Judges says whether the item is still what was asked about.
func (l *Linker) Judges(j Judging) (ok bool) {
	l.book.Step(func(b *ledger.Step) { ok = j.stands(b) })
	return ok
}

// Judged takes the answer: the task, when its link was confirmed before (preserved). One that is only judged stays in
// the task's links and never becomes the item's. w is the item's write not saved yet (nil: none): the link joins it while
// the item still holds it. false: the item moved meanwhile.
func (l *Linker) Judged(j Judging, todo string, preserved bool, w *ledger.Write) (ok bool) {
	l.book.Step(func(b *ledger.Step) {
		if ok = j.stands(b); !ok {
			return
		}
		b.Relist(j.it.ID)
		if preserved {
			held := w != nil && b.Holds(w)
			link(j.it, todo)
			if held {
				b.Settle(w)
			}
		}
	})
	return ok
}

// What a recheck found of an item's task (Recheck.Status), as the apps are told; "" while it goes on.
const (
	RecheckClosed    = "closed"
	RecheckExcluded  = "excluded"
	RecheckCleared   = "cleared"
	RecheckExisting  = "existing"
	RecheckChanged   = "changed"
	RecheckSuggested = "suggested"
	RecheckLinked    = "linked"
)

// Recheck is one item whose task the user asks for again.
type Recheck struct {
	it     *record.InboxItem
	snap   record.InboxItem
	listed record.InboxItem
	status string
	write  *ledger.Write
}

func (r Recheck) Status() string           { return r.status }
func (r Recheck) Listed() record.InboxItem { return r.listed }
func (r Recheck) Snap() *record.InboxItem  { return &r.snap }
func (r Recheck) Item() *record.InboxItem  { return r.it }
func (r Recheck) Write() *ledger.Write     { return r.write }

// Recheck starts one: an item that has a task keeps it, and one that may have none (a bulk notification) loses it, with
// the write to save (RecheckCleared).
func (l *Linker) Recheck(id string) (r Recheck, err error) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Item(id)
		if it == nil {
			err = ledger.ErrNoItem
			return
		}
		r = Recheck{it: it, snap: inboxread.Clone(*it), listed: it.Listed()}
		switch {
		case !it.Open():
			r.status = RecheckClosed
		case !it.TaskLinkEligible():
			r.status = RecheckExcluded
			if taskOf(it) != "" {
				r.status, r.write = RecheckCleared, ledger.BeginWrite(it)
				it.Agent.TodoID = ""
				b.Settle(r.write)
			}
		case taskOf(it) != "":
			r.status = RecheckExisting
		}
	})
	return r, err
}

// Relisted is the recheck with the item as it is listed now, if the Inbox still has it.
func (l *Linker) Relisted(r Recheck) Recheck {
	l.book.Step(func(b *ledger.Step) {
		if b.Item(r.snap.ID) == r.it {
			r.listed = r.it.Listed()
		}
	})
	return r
}

func (r Recheck) goesOn(b *ledger.Step) (Recheck, bool) {
	it := r.it
	switch {
	case b.Item(r.snap.ID) != it || it.Last != r.snap.Last || !it.Open() || !it.TaskLinkEligible():
		r.status = RecheckChanged
	case taskOf(it) != "":
		r.status, r.listed = RecheckExisting, it.Listed()
	default:
		return r, true
	}
	return r, false
}

// Resume looks at the item again before its link is stored: its status is empty while the recheck may go on.
func (l *Linker) Resume(r Recheck) Recheck {
	l.book.Step(func(b *ledger.Step) { r, _ = r.goesOn(b) })
	return r
}

// Settle ends the recheck with the task that was found: confirmed it becomes the item's, with the write to save, and
// one a model only suggests is listed. told is what to tell the apps then.
func (l *Linker) Settle(r Recheck, todo string, confirmed bool) (out Recheck, told []assistantwire.InboxChangedItem) {
	l.book.Step(func(b *ledger.Step) {
		var ok bool
		if out, ok = r.goesOn(b); !ok {
			return
		}
		it := r.it
		if !confirmed {
			b.Relist(it.ID)
			told = []assistantwire.InboxChangedItem{changedItem(it)}
			out.status, out.listed = RecheckSuggested, it.Listed()
			return
		}
		out.status, out.write = RecheckLinked, ledger.BeginWrite(it)
		link(it, todo)
		b.Settle(out.write)
	})
	return out, told
}
