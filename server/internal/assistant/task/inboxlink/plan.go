package inboxlink

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ErrClaimed: the item belongs to another task.
var ErrClaimed = errors.New("Inbox item belongs to another task")

// Plan is what a planned task says of the item it is for.
type Plan struct {
	item, handoff string
	match         string   // the version of the items an inferred item was chosen from, "" for one that was named
	candidates    []string // the items the task may be about
	text          string   // what the task is about, in its words
	own           []string // the to-dos that are this task already
}

func NewPlan(item, handoff, match string, candidates []string, text string, own ...string) Plan {
	return Plan{item: item, handoff: handoff, match: match, candidates: candidates, text: text, own: own}
}

func (p Plan) Item() string         { return p.item }
func (p Plan) Handoff() string      { return p.handoff }
func (p Plan) Version() string      { return p.match }
func (p Plan) Candidates() []string { return p.candidates }

// claimed says whether the item belongs to a task that is not this one.
func (p Plan) claimed(it *record.InboxItem) bool {
	todo := taskOf(it)
	return todo != "" && !slices.Contains(p.own, todo)
}

// Named checks an item the caller named: handed to this conversation, it is good for the task. The plan it returns
// carries the handoff, also with an error of the check.
func (l *Linker) Named(machine, conversation string, p Plan) (out Plan, err error) {
	out = p
	l.book.Step(func(b *ledger.Step) {
		it := b.Item(p.item)
		if it == nil {
			err = fmt.Errorf("inbox_item %q does not exist in this manager", p.item)
			return
		}
		h := inboxreconcile.HandoffTo(it.Handoffs, conversation)
		if h == nil || h.MachineID != machine || h.Op == "" {
			err = fmt.Errorf("inbox_item %q was not handed to this conversation", p.item)
			return
		}
		out.handoff = h.Op
		err = check(b, conversation, out)
	})
	return out, err
}

// Check rechecks the exact recorded handoff at admission, not a newer item or conversation.
func (l *Linker) Check(conversation string, p Plan) (err error) {
	l.book.Step(func(b *ledger.Step) { err = check(b, conversation, p) })
	return err
}

func check(b *ledger.Step, conversation string, p Plan) error {
	it := b.Item(p.item)
	if it == nil || !it.Open() || !it.TaskLinkEligible() {
		return fmt.Errorf("inbox_item %q is missing, filed or excluded from task links", p.item)
	}
	if p.match != "" {
		if p.claimed(it) {
			return fmt.Errorf("inbox_item %q already belongs to another task", p.item)
		}
		return checkInferred(b, p, time.Now(), func(it *record.InboxItem) bool { return it.VisibilityExcluded })
	}
	h := inboxreconcile.HandoffByOp(it.Handoffs, p.handoff)
	if p.handoff == "" || h == nil || h.SessionID != conversation {
		return fmt.Errorf("inbox_item %q no longer has this plan's handoff", p.item)
	}
	return nil
}

// Checked is Check with what the task's link says of the item.
func (l *Linker) Checked(conversation string, p Plan) (ref Ref, err error) {
	l.book.Step(func(b *ledger.Step) {
		if err = check(b, conversation, p); err == nil {
			ref = RefOf(b.Item(p.item))
		}
	})
	return ref, err
}

// Link links the planned item to its new task, and relates the other items an inferred one was chosen from: both
// sources and their reply routes stay, only the existing Related navigation shows them.
func (l *Linker) Link(conversation string, p Plan, todo string) (writes []*ledger.Write, err error) {
	l.book.Step(func(b *ledger.Step) {
		if err = check(b, conversation, p); err != nil {
			return
		}
		it := b.Item(p.item)
		w := ledger.BeginWrite(it)
		link(it, todo)
		writes = append(writes, w)
		if p.match != "" {
			for _, id := range p.candidates {
				other := b.Item(id)
				if other == nil || other == it {
					continue
				}
				if rw := ledger.BeginWrite(other); record.Relate(it, other) {
					b.Settle(rw)
					writes = append(writes, rw)
				}
			}
		}
		b.Settle(w)
	})
	return writes, err
}

// Holds says whether the item is linked to the task.
func (l *Linker) Holds(id, todo string) (ok bool) {
	l.book.Step(func(b *ledger.Step) {
		it := b.Item(id)
		ok = it != nil && it.Agent != nil && it.Agent.TodoID == todo
	})
	return ok
}

// Free is Checked for a task that exists already: the item must be no other task's. again: it was free when the
// caller looked before.
func (l *Linker) Free(conversation string, p Plan, todo string, again bool) (ref Ref, err error) {
	l.book.Step(func(b *ledger.Step) {
		if err = free(b, conversation, p, todo, again); err == nil {
			ref = RefOf(b.Item(p.item))
		}
	})
	return ref, err
}

func free(b *ledger.Step, conversation string, p Plan, todo string, again bool) error {
	if err := check(b, conversation, p); err != nil {
		return err
	}
	switch other := taskOf(b.Item(p.item)); {
	case other == "" || other == todo:
		return nil
	case again:
		return fmt.Errorf("%w: inbox_item %q was linked to another task meanwhile", ErrClaimed, p.item)
	default:
		return fmt.Errorf("%w: inbox_item %q already links to task %s; continue that task instead", ErrClaimed, p.item, other)
	}
}

// Join links the item to a task that exists already, titled title, and names the Agents that work on it in the item's
// history. It returns nil when the item says all that already.
func (l *Linker) Join(conversation string, p Plan, todo, title string, agents []assistantwire.SessionRef) (w *ledger.Write, err error) {
	l.book.Step(func(b *ledger.Step) {
		if err = free(b, conversation, p, todo, true); err != nil {
			return
		}
		it := b.Item(p.item)
		begun := ledger.BeginWrite(it)
		changed := it.Agent == nil || it.Agent.TodoID != todo || it.Agent.TaskMatchOf != "" || it.Agent.TaskMatchHigh
		link(it, todo)
		for _, ref := range agents {
			seen := false
			for _, entry := range it.Chain {
				if entry.LinksTo(ref.MachineID, ref.SessionID) {
					if entry.Kind == record.ChainAgent {
						seen = true
					} else if entry.Kind == record.ChainAgentStopped {
						seen = false
					}
				}
			}
			if !seen {
				b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainAgent, At: time.Now().UTC(),
					Text: i18n.T(b.UserLang(), "assistant-inbox_chain.agent", i18n.Args{"title": line(title, 40)}),
					Link: &record.InboxChainLink{Type: record.LinkSession, MachineID: ref.MachineID, SessionID: ref.SessionID}})
				changed = true
			}
		}
		if changed {
			b.Settle(begun)
			w = begun
		}
	})
	return w, err
}
