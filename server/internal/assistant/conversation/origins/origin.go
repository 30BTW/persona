package origins

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
)

// Who noted an origin: the start itself, or the backfill (which a redo may judge again).
const (
	byStart    = "start"
	byBackfill = "backfill"
)

// record is one origin as stored.
type record struct {
	MachineID string    `json:"machine_id"`
	Origin    string    `json:"origin"`
	Ref       string    `json:"ref,omitempty"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`
	// Ext is the extension whose token opened it (SessionView.OpenedBy): noted by the start only, never backfilled, so
	// one opened before it was noted has none.
	Ext string `json:"ext,omitempty"`
	// Visitor: someone else holds it; DM: whose private-DM visitor's tree it is (StartParams). Noted by the start, for good.
	Visitor bool   `json:"visitor,omitempty"`
	DM      string `json:"dm,omitempty"`
}

// Origin is a copy of where one conversation comes from. The zero Origin is none: the book has no record of it.
type Origin struct {
	rec   record
	noted bool
}

// New is the origin a start notes: the kind (empty for the user's own), what it was opened for, and the computer.
func New(machine, kind, ref string) Origin {
	if kind == "" {
		kind = conversationhistory.OriginUser
	}
	return Origin{rec: record{MachineID: machine, Origin: kind, Ref: ref}, noted: true}
}

// OpenedBy is o opened with extension ext's token ("" for none).
func (o Origin) OpenedBy(ext string) Origin {
	o.rec.Ext = ext
	return o
}

// HeldBy is o of a conversation someone else holds (visitor), in the tree of private-DM visitor dm ("" for none).
func (o Origin) HeldBy(visitor bool, dm string) Origin {
	o.rec.Visitor, o.rec.DM = visitor, dm
	return o
}

func originOf(r *record) Origin {
	if r == nil {
		return Origin{}
	}
	return Origin{rec: *r, noted: true}
}

// Noted reports whether there is a record at all.
func (o Origin) Noted() bool { return o.noted }

// Kind is what opened the conversation (conversationhistory.OriginUser and the others), "" for none.
func (o Origin) Kind() string { return o.rec.Origin }

// Is reports whether the conversation was opened as kind.
func (o Origin) Is(kind string) bool { return o.noted && o.rec.Origin == kind }

// Ref names what it was opened for: an item, a task, a channel or a conversation.
func (o Origin) Ref() string { return o.rec.Ref }

// Machine is the computer recorded when it was opened, "" when unknown.
func (o Origin) Machine() string { return o.rec.MachineID }

// Extension is the extension whose token opened it.
func (o Origin) Extension() string { return o.rec.Ext }

// Visitor reports whether someone other than the owner holds it.
func (o Origin) Visitor() bool { return o.rec.Visitor }

// VisitorTree is the private-DM visitor whose tree it belongs to, "" for none.
func (o Origin) VisitorTree() string { return o.rec.DM }

// Since is when it was noted.
func (o Origin) Since() time.Time { return o.rec.At }

// ByStart reports whether the start noted it, so this manager opened the conversation; a backfill is a guess.
func (o Origin) ByStart() bool { return o.noted && o.rec.By == byStart }

// NotedBy is who noted it: the start or the backfill.
func (o Origin) NotedBy() string { return o.rec.By }

// Moved is o of a conversation that opened on machine.
func (o Origin) Moved(machine string) Origin {
	o.rec.MachineID = machine
	return o
}

// Names reports whether it is noted on machine itself, whatever other names that computer has, or without a computer.
func (o Origin) Names(machine string) bool {
	return o.noted && (o.rec.MachineID == "" || o.rec.MachineID == machine)
}

// OnMachine reports whether it may be on machine: it is noted there, or without a computer.
func (o Origin) OnMachine(machine string, same func(a, b string) bool) bool {
	return o.noted && (o.rec.MachineID == "" || same(machine, o.rec.MachineID))
}

// InboxOn reports whether it is an Inbox processing conversation that may be on machine.
func (o Origin) InboxOn(machine string, same func(a, b string) bool) bool {
	return o.Is(conversationhistory.OriginInbox) && o.OnMachine(machine, same)
}

func (o Origin) startedOn(machine string, same func(a, b string) bool) bool {
	return o.ByStart() && same(machine, o.rec.MachineID)
}
