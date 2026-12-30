package inboxlink

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inbox/source"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
)

// Forward is an item on its way to a task, as it was when it was picked.
type Forward struct {
	it   *record.InboxItem
	snap record.InboxItem
}

func (f Forward) Item() record.InboxItem { return f.snap }

// Forwards are the items pick accepts for a task: ones that may go to one, muted ones included, and that owner, the user, did
// not write. pick knows the tasks; it runs while the items are held.
func (l *Linker) Forwards(owner string, pick func(Subject) bool) (out []Forward) {
	l.book.Step(func(b *ledger.Step) {
		var own []string
		b.Kept(func(it *record.InboxItem) {
			if it.Mail != nil && strings.Contains(it.AccountName, "@") && !slices.Contains(own, it.AccountName) {
				own = append(own, it.AccountName)
			}
		})
		b.Kept(func(it *record.InboxItem) {
			if filedCI(it) {
				return // the PR status claim that filed it delivers it
			}
			if it.VisibilityExcluded || !it.Open() && it.NowKey() != record.NowDoneMuted || it.ExternallyRouted() || it.CommandFYI() || source.OwnWriting(it, owner, own) || !pick(SubjectOf(it)) {
				return
			}
			out = append(out, Forward{it: it, snap: inboxread.Clone(*it)})
		})
	})
	return out
}

// Stands says whether the item is still what was picked. A muted one goes only to a task that waits for it.
func (l *Linker) Stands(f Forward, waited bool) (ok bool) {
	l.book.Step(func(b *ledger.Step) {
		it := f.it
		ok = b.Item(f.snap.ID) == it && it.Last == f.snap.Last && !it.ExternallyRouted() && !it.CommandFYI() &&
			!it.VisibilityExcluded && (f.snap.Open() && it.Open() || waited && f.snap.NowKey() == record.NowDoneMuted && it.NowKey() == record.NowDoneMuted)
	})
	return ok
}

// Reached records the supervisor cursor after a forward was already delivered (to the bound Agent, or already to the
// supervisor fallback) but its record could not be saved: the supervisor route must not send the same message again,
// while the forward record itself is retried.
func (l *Linker) Reached(f Forward, todoID string) {
	l.book.Step(func(b *ledger.Step) {
		it := f.it
		if b.Item(f.snap.ID) == it && it.Last == f.snap.Last && it.Agent != nil && it.Agent.TodoID == todoID {
			it.Agent.SignalUpTo(it.Count, it.Last)
		}
	})
}

// Forwarded records on the item where it went. committed: it arrived, and exact: by a link rather than a judgement.
// It returns nil when the item is gone, or failed again as before.
func (l *Linker) Forwarded(f Forward, to record.InboxTodoForward, committed, exact, failed bool) (w *ledger.Write) {
	l.book.Step(func(b *ledger.Step) {
		it := f.it
		if b.Item(f.snap.ID) != it {
			return
		}
		if was := it.TodoForward; !committed && was != nil && was.TodoID == to.TodoID && was.Status == to.Status && was.Reason == to.Reason && was.Last == to.Last {
			return
		}
		w = ledger.BeginWrite(it)
		it.TodoForward = &to
		if it.Agent == nil {
			it.Agent = &record.InboxAgent{State: record.AgentSkipped}
		}
		if it.Agent.TodoID == "" || committed && it.Agent.TaskMatchOf != "" && exact {
			link(it, to.TodoID)
		}
		if failed {
			it.Tier = record.TierAction
		}
		// Avoid duplicate supervision signal if assistant.inbox_signals is also enabled for this committed delivery.
		if committed && it.Agent.TodoID == to.TodoID && to.Last != "" {
			it.Agent.SignalUpTo(it.Count, to.Last)
		}
		b.Settle(w)
	})
	return w
}
