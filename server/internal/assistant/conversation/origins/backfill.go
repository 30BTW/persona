package origins

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/proto"
)

// InboxItem is an Inbox item whose AI twin has a conversation.
type InboxItem struct {
	id, title string
	started   *time.Time
}

// NewInboxItem is item id with its title and when its twin started, nil when that is unknown.
func NewInboxItem(id, title string, started *time.Time) InboxItem {
	return InboxItem{id: id, title: title, started: started}
}

// Evidence is what the hub still knows about the conversations it started before origins were noted.
type Evidence struct {
	inbox map[string]InboxItem // the AI twin's conversations, by session id
	tasks map[string]string    // a task's own conversations → the task's id
}

// NewEvidence is the Inbox's twins and the tasks' own conversations, both by session id.
func NewEvidence(inbox map[string]InboxItem, tasks map[string]string) Evidence {
	return Evidence{inbox: inbox, tasks: tasks}
}

func (ev Evidence) guess(id, title, by string) (origin, ref string) {
	it, ok := ev.inbox[id]
	return conversationhistory.GuessOrigin(title, by, it.id, ev.tasks[id], ok)
}

// InboxConversation is a twin's conversation the backfill found, and what its title is made of.
type InboxConversation struct {
	machine, id, topic string
	started            time.Time
}

// Visit tells v the computer, the conversation, its item's title and when it started.
func (c InboxConversation) Visit(v func(machine, id, topic string, started time.Time)) {
	v(c.machine, c.id, c.topic, c.started)
}

type guess struct {
	c           proto.Session
	origin, ref string
}

func (ev Evidence) inboxConversations(gs []guess) []InboxConversation {
	var out []InboxConversation
	for _, g := range gs {
		it, ok := ev.inbox[g.c.SessionID]
		if g.origin != conversationhistory.OriginInbox || !ok {
			continue
		}
		started := g.c.UpdatedAt
		if it.started != nil {
			started = *it.started
		}
		out = append(out, InboxConversation{machine: g.c.MachineID, id: g.c.SessionID, topic: it.title, started: started})
	}
	return out
}

func (b *Book) prunable(o *record, machine string, c proto.Session) bool {
	return o != nil && o.By == byBackfill && o.Origin != conversationhistory.OriginSubagent && c.IsAgentIntroduced() &&
		conversationhistory.OriginOnMachine(o.MachineID, cmp.Or(c.MachineID, machine), b.host.SameMachine)
}

// plan is what one backfill has to look at, taken under the lock before anything is read.
type plan struct {
	todo, prune []proto.Session
	offline     map[string]string // a redo's: backfilled user conversations missing from the list, and their computers
}

func (b *Book) planLocked(machine string, list []proto.Session, redo bool) plan {
	var p plan
	seen := make(map[string]bool, len(list))
	for _, c := range list {
		if c.SessionID == "" {
			continue
		}
		o := b.m[c.SessionID]
		on := cmp.Or(c.MachineID, machine)
		if o != nil && !conversationhistory.OriginOnMachine(o.MachineID, on, b.host.SameMachine) {
			continue
		}
		seen[c.SessionID] = true
		if !b.host.AssistantRow(c) {
			if b.prunable(o, machine, c) {
				p.prune = append(p.prune, c)
			}
			continue
		}
		if o != nil && (o.By != byBackfill || !redo) || o == nil && (!redo && b.checked[c.SessionID] || b.host.SideStarting(on)) {
			continue
		}
		p.todo = append(p.todo, c)
	}
	if redo {
		p.offline = map[string]string{}
		for id, o := range b.m {
			if !seen[id] && o != nil && o.By == byBackfill && o.Origin == conversationhistory.OriginUser {
				p.offline[id] = cmp.Or(o.MachineID, machine)
			}
		}
	}
	return p
}

// guesses judges the conversations of p, reading a transcript where the title cannot tell. b.mu is not held.
func (b *Book) guesses(ctx context.Context, machine, main string, p plan, ev Evidence) []guess {
	out := make([]guess, 0, len(p.todo))
	for _, c := range p.todo {
		by := b.host.TitledBy(c.SessionID)
		origin, ref := ev.guess(c.SessionID, c.Title, by)
		if c.SessionID == main {
			origin, ref = conversationhistory.OriginUser, ""
		} else if origin == conversationhistory.OriginUser && (conversationhistory.HubStarted(by) || (by == "" && strings.TrimSpace(c.Title) == "")) {
			// A title can omit the opening context or notice. An unreadable transcript can be tried on the next list.
			first, subagent, ok := b.host.FirstMessage(ctx, cmp.Or(c.MachineID, machine), c.SessionID)
			if !ok {
				continue
			}
			if subagent {
				origin, ref = conversationhistory.OriginSubagent, ""
			} else if first != "" {
				origin, ref = ev.guess(c.SessionID, first, by)
			}
		}
		out = append(out, guess{c, origin, ref})
	}
	return out
}

// Backfill notes an origin for every assistant conversation of the list that has none (redo: and judges the
// backfill's own again). It never replaces one the start noted, and leaves a new one to a side start in flight
// (#35008). It returns how many it checked and how many it filled of each kind.
func (b *Book) Backfill(ctx context.Context, machine string, list []proto.Session, redo bool) (checked int, filled map[string]int, err error) {
	filled = map[string]int{}
	b.mu.Lock()
	if !b.loadLocked(ctx) {
		b.mu.Unlock()
		return 0, filled, errors.New("conversation origins could not be read")
	}
	p := b.planLocked(machine, list, redo)
	b.mu.Unlock()
	if len(p.todo) == 0 && len(p.prune) == 0 && len(p.offline) == 0 {
		return 0, filled, nil
	}

	var ev Evidence
	if len(p.todo) > 0 {
		ev = b.host.Evidence(ctx)
	}
	main := b.host.MainConversation(ctx)
	guesses := b.guesses(ctx, machine, main, p, ev)
	subagents := conversationhistory.FindOfflineSubagents(ctx, main, p.offline,
		func(id string) bool { return b.host.TitledBy(id) != "" },
		func(ctx context.Context, machine, id string) bool {
			_, subagent, ok := b.host.FirstMessage(ctx, machine, id)
			return ok && subagent
		})

	b.mu.Lock()
	checked, changed, err := b.applyLocked(ctx, machine, redo, p, guesses, subagents, filled)
	b.mu.Unlock()
	if err != nil || !changed {
		return checked, filled, err
	}
	b.host.Logf("conversation origins: backfilled %d on %s %v", checked, machine, filled)
	b.host.Backfilled(ctx, ev.inboxConversations(guesses))
	return checked, filled, nil
}

// applyLocked changes the book only after rechecking anything the transcript reads may have raced with, and puts it
// back when the save fails.
func (b *Book) applyLocked(ctx context.Context, machine string, redo bool, p plan, guesses []guess, subagents []string, filled map[string]int) (checked int, changed bool, err error) {
	var undos []conversationhistory.OriginUndo[*record]
	remember := func(id string) {
		undos = append(undos, conversationhistory.RememberOrigin(b.m, b.checked, id))
		b.checked[id] = true
	}
	for _, c := range p.prune {
		if !b.prunable(b.m[c.SessionID], machine, c) {
			continue
		}
		remember(c.SessionID)
		delete(b.m, c.SessionID)
		changed = true
	}
	now := time.Now().UTC()
	for _, g := range guesses {
		id, on := g.c.SessionID, cmp.Or(g.c.MachineID, machine)
		o := b.m[id]
		if o != nil && !conversationhistory.OriginOnMachine(o.MachineID, on, b.host.SameMachine) {
			continue
		}
		remember(id)
		checked++
		if o != nil && (o.By != byBackfill || !redo) { // the start noted it meanwhile
			continue
		}
		// A redo never takes a backfilled origin back to the user's: the lists the hub decorates have the
		// assistant's titles over the first messages the first backfill read.
		if o != nil && (o.Origin == g.origin && o.Ref == g.ref || g.origin == conversationhistory.OriginUser) {
			continue
		}
		b.m[id] = &record{MachineID: on, Origin: g.origin, Ref: g.ref, By: byBackfill, At: now}
		if g.origin != conversationhistory.OriginSubagent {
			filled[g.origin]++
		}
		changed = true
	}
	for _, id := range subagents {
		o := b.m[id]
		if o == nil || o.By != byBackfill || o.Origin != conversationhistory.OriginUser || !conversationhistory.OriginOnMachine(o.MachineID, p.offline[id], b.host.SameMachine) {
			continue
		}
		remember(id)
		b.m[id] = &record{MachineID: p.offline[id], Origin: conversationhistory.OriginSubagent, By: byBackfill, At: now}
		changed = true
	}
	if changed {
		if err = b.saveLocked(ctx); err != nil {
			conversationhistory.RestoreOrigins(b.m, b.checked, undos)
		}
	}
	return checked, changed, err
}

// Changed runs the backfill in the background for a machine's new list, one at a time: the latest list of each other
// machine waits.
func (b *Book) Changed(machine string, list []proto.Session) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(context.Background()) {
		return
	}
	need := slices.ContainsFunc(list, func(c proto.Session) bool {
		if c.SessionID == "" {
			return false
		}
		o := b.m[c.SessionID]
		return o == nil && !b.checked[c.SessionID] && b.host.AssistantRow(c) || b.prunable(o, machine, c)
	})
	if !need {
		delete(b.pending, machine)
		return
	}
	list = slices.Clone(list)
	if b.running {
		if b.pending == nil {
			b.pending = map[string][]proto.Session{}
		}
		b.pending[machine] = list
		return
	}
	b.running = true
	go b.backfillLoop(machine, list)
}

func (b *Book) backfillLoop(machine string, list []proto.Session) {
	finished := false
	defer func() {
		if !finished {
			b.mu.Lock()
			b.running = false
			b.mu.Unlock()
		}
	}()
	for {
		// The first run after an upgrade may read the first message of many conversations, one at a time.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		_, _, err := b.Backfill(ctx, machine, list, false)
		cancel()
		if err != nil {
			b.host.Logf("conversation origins: backfill on %s: %v", machine, err)
		}
		b.mu.Lock()
		if len(b.pending) == 0 {
			b.running, finished = false, true
			b.mu.Unlock()
			return
		}
		for nextMachine, nextList := range b.pending {
			machine, list = nextMachine, nextList
			delete(b.pending, nextMachine)
			break
		}
		b.mu.Unlock()
	}
}
