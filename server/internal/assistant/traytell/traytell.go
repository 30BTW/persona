// Package traytell keeps what the manager told the apps of each conversation's tray (#25810, docs/protocol/protocol.md
// "Conversation tray"): this run's epoch, each conversation's rev and its last entries. Each live round it sorts the
// trays of the conversations that have tasks (assistant/tray) from the to-dos as the list last read them, the round's
// sessions and pending cards, and the plans the to-dos name, and answers the trays whose entries changed, for the
// manager to send. The feed answer reads a conversation's last tray from it.
//
//persona:layer application
package traytell

import (
	"crypto/rand"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/tray"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// kept is a conversation's last tray and its entries as JSON, to tell a new tray from a repeat, and whether it was
// empty. A conversation stays kept for the run, so its rev only goes up.
type kept struct {
	tray    assistantwire.ConversationTray
	entries []byte
	empty   bool
}

// Teller keeps this run's trays. The zero Teller is ready: it draws its epoch at its first round.
type Teller struct {
	mu       sync.Mutex
	epoch    assistantwire.ConversationTrayEpoch
	known    bool // a round has sorted the trays since the manager started
	gen      uint64
	todos    []assistantwire.TrayTodo
	plans    map[string]assistantwire.TrayPlan
	analysis *tray.Analysis
	trays    map[wireids.ConversationID]*kept
}

// Round sorts this round's trays and answers those whose entries changed, each a rev up, as the messages that tell
// them. gen is the to-do list the rows were read from, rows lazily encodes the complete list rows (nil before the
// manager first read its list: the round sorts nothing); rows is called only for a new generation. plans loads the
// plans the to-dos name, by id, as JSON, and is called only for a new list. in carries the round's main conversation,
// background supervisor, cards and moment (its conversation, to-dos and plans are the teller's); sessions are the
// round's agents, pointers into its own lists, only read; zone is the owner's.
func (t *Teller) Round(gen uint64, rows func() []byte, plans func([]string) []byte, in assistantwire.TrayInput, sessions []*proto.Session, zone *time.Location) []assistantwire.ConversationTrayEvent {
	t.mu.Lock()
	defer t.mu.Unlock()
	if rows == nil {
		return nil
	}
	if t.trays == nil {
		t.epoch, t.trays = assistantwire.ConversationTrayEpoch(rand.Text()), map[wireids.ConversationID]*kept{}
	}
	if !t.known || gen != t.gen {
		var todos []assistantwire.TrayTodo
		if err := json.Unmarshal(rows(), &todos); err != nil {
			return nil // a list this build cannot read: keep the trays told
		}
		t.todos, t.gen, t.plans = todos, gen, t.loadPlans(todos, plans)
		t.analysis = nil
	}
	t.known = true
	in.SideFold, in.Todos, in.Plans = true, t.todos, t.plans
	if !t.analysis.ValidAt(in.Now) {
		t.analysis = tray.Analyze(t.todos, in.Now)
	}
	var out []assistantwire.ConversationTrayEvent
	for _, c := range t.conversations(in.Main, in.Now) {
		in.Conversation = c
		entries := tray.SortWithAnalysis(in, sessions, zone, t.analysis)
		b, err := json.Marshal(entries)
		if err != nil {
			continue
		}
		k := t.trays[c]
		if k != nil && string(k.entries) == string(b) {
			continue
		}
		if k == nil {
			k = &kept{}
			t.trays[c] = k
		}
		k.tray = assistantwire.ConversationTray{Epoch: t.epoch, Rev: k.tray.Rev + 1, AsOf: in.Now.UnixMilli(), Entries: entries}
		k.entries, k.empty = b, emptyEntries(entries)
		out = append(out, assistantwire.ConversationTrayEvent{Type: assistantwire.ConversationTrayChanged, Conversation: c, Tray: k.tray})
	}
	return out
}

// Of is the conversation's last tray; false before a round sorted the trays. A conversation no round sorted has no
// task in it: its tray is empty, at rev 0.
func (t *Teller) Of(conversation wireids.ConversationID) (assistantwire.ConversationTray, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !t.known {
		return assistantwire.ConversationTray{}, false
	}
	if k := t.trays[conversation]; k != nil {
		return k.tray, true
	}
	empty := tray.Sort(assistantwire.TrayInput{Conversation: conversation}, time.UTC)
	return assistantwire.ConversationTray{Epoch: t.epoch, Entries: empty}, true
}

// RunningOf returns conversation's last sorted In progress tray entry, or nil when conversation is empty or before a
// round has sorted the trays (#23240, #25810 D6).
func (t *Teller) RunningOf(conversation string) *assistantwire.ConversationTrayEntry {
	if conversation == "" {
		return nil
	}
	tr, ok := t.Of(wireids.ConversationID(conversation))
	if !ok {
		return nil
	}
	return tr.Entries.Running
}

// liveFor is how long after it closed a to-do still keeps its conversation's tray sorted: Finished lists it for a day.
const liveFor = 25 * time.Hour

// conversations are the ones whose trays the round sorts, in a stable order: the main conversation, every
// conversation an open or lately closed to-do came from or is supervised by, and every one whose last tray had rows
// (its tasks may have gone).
func (t *Teller) conversations(main wireids.ConversationID, now time.Time) []wireids.ConversationID {
	seen := map[wireids.ConversationID]bool{}
	add := func(c wireids.ConversationID) {
		if c != "" {
			seen[c] = true
		}
	}
	add(main)
	for i := range t.todos {
		td := &t.todos[i]
		if !td.DoneAt.IsZero() && now.Sub(td.DoneAt) > liveFor {
			continue
		}
		add(wireids.ConversationID(td.Origin))
		if s := td.Supervision; s != nil {
			add(wireids.ConversationID(s.Supervisor))
		}
	}
	for c, k := range t.trays {
		if !k.empty {
			add(c)
		}
	}
	out := make([]wireids.ConversationID, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	slices.Sort(out)
	return out
}

// emptyEntries says no entry lists a row or draws a number.
func emptyEntries(e assistantwire.ConversationTrayEntries) bool {
	for _, x := range []*assistantwire.ConversationTrayEntry{e.Running, e.Verify, e.Parked, e.Review, e.Finished} {
		if x != nil && (x.N > 0 || len(x.Rows) > 0 || len(x.Shelved) > 0) {
			return false
		}
	}
	return true
}

// loadPlans loads the plans the to-dos name; none when the loader is absent or answers what this build cannot read.
func (t *Teller) loadPlans(todos []assistantwire.TrayTodo, load func([]string) []byte) map[string]assistantwire.TrayPlan {
	plans := map[string]assistantwire.TrayPlan{}
	if load == nil {
		return plans
	}
	var ids []string
	for i := range todos {
		if id := string(todos[i].PlanID); id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return plans
	}
	if err := json.Unmarshal(load(ids), &plans); err != nil {
		return map[string]assistantwire.TrayPlan{}
	}
	return plans
}
