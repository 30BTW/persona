package orcarttest

import (
	"maps"
	"slices"
	"sync"
	"unicode/utf8"
)

// Journal is one chat's journal the way Orca keeps and answers it (agentSession.history and agentSession.item, checked
// against live chats of 1.4.322; the rows have had this shape since 1.4.277). Every write is an event with the next
// number. A row's sequence is the event that first wrote it: writing it again gives it a new revision and an event of
// its own, and moves neither the row nor its sequence. So:
//
//   - a tail or before page goes by the rows' sequences, and its limit counts the rows of the chat's own agent; those
//     its subagents wrote come on top, up to as many again;
//   - a page has fewer rows than asked for when they are long (Short);
//   - an after page reads events: each row they touched once, as it is now, in the order of the rows' sequences, the
//     ones first written before the cursor among them;
//   - a cursor of another epoch or past the last event is refused in either direction, and an after page also from an
//     event Orca has forgotten (reset);
//   - an output or a patch past 16 KiB is cut on a page (truncated, and the row shortened) and whole in
//     agentSession.item;
//   - the row of a message somebody sends can move again during delivery (journal_sent.go).
//
// A tool call and a file change are rows of their own (kind "tool-call", "diff"), never blocks of a message.
type Journal struct {
	mu     sync.Mutex
	epoch  string
	events []*journalRow // by number, less one; nil: an event that wrote no row a page has
	rows   []*journalRow // in the order they were first written
	forgot int           // the events up to this number are gone (Forget)
	most   int           // the most rows of a page, whatever its limit (Short); 0: its limit

	working bool // a turn runs (Work)
}

type journalRow struct {
	id       string
	sequence int
	revision int
	agent    string
	body     Params
	sent     *journalSent // of a message somebody sent (Submit)
}

const (
	journalStart = 1_793_850_000_000 // the first event's time (ms); each one after it is a second later
	journalCut   = 16 << 10          // the most of an output or a patch a page has
)

// NewJournal is an empty journal of an epoch.
func NewJournal(epoch string) *Journal { return &Journal{epoch: epoch} }

// Write writes a row, or writes the row of that id again, and is the event's number. body is the row's whole body.
func (j *Journal) Write(id string, body Params) int { return j.WriteAs("", id, body) }

// WriteAs is Write for a row a subagent of the chat wrote.
func (j *Journal) WriteAs(agent, id string, body Params) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	i := slices.IndexFunc(j.rows, func(r *journalRow) bool { return r.id == id })
	if i < 0 {
		i = len(j.rows)
		j.rows = append(j.rows, &journalRow{id: id, sequence: len(j.events) + 1, agent: agent})
	}
	row := j.rows[i]
	row.revision++
	row.body = body
	j.events = append(j.events, row)
	return len(j.events)
}

// Pass lets n events go by that wrote no row a page has.
func (j *Journal) Pass(n int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.events = append(j.events, make([]*journalRow, n)...)
}

// Short makes every page from now on have at most n rows, as Orca's have when the rows are long.
func (j *Journal) Short(n int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.most = n
}

// Forget drops the events so far, as Orca does after a day or 4,096 newer ones: the rows stay, and an after page from
// before now cannot be read any more.
func (j *Journal) Forget() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.forgot = len(j.events)
}

// Rewind puts the chat back to before a row, under a new epoch.
func (j *Journal) Rewind(id, epoch string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	i := slices.IndexFunc(j.rows, func(r *journalRow) bool { return r.id == id })
	j.events = j.events[:j.rows[i].sequence-1]
	j.rows, j.epoch, j.forgot = j.rows[:i], epoch, len(j.events)
}

// History is agentSession.history's answer to params.
func (j *Journal) History(params Params) Params {
	j.mu.Lock()
	defer j.mu.Unlock()
	limit := 200
	if n, ok := params["limit"].(float64); ok {
		limit = int(n)
	}
	if j.most > 0 {
		limit = min(limit, j.most)
	}
	cursor, _ := params["cursor"].(Params)
	sequence, _ := cursor["sequence"].(float64)
	at, end := int(sequence), len(j.events)+1
	if params["direction"] == "tail" {
		return Params{"ok": true, "page": j.backLocked(params, end, limit)}
	}
	reset := ""
	switch {
	case cursor["epoch"] != j.epoch:
		reset = "epoch_changed"
	case at >= end:
		reset = "cursor_ahead"
	case params["direction"] == "before":
		return Params{"ok": true, "page": j.backLocked(params, at, limit)}
	case at < j.forgot:
		reset = "cursor_compacted"
	default:
		return Params{"ok": true, "page": j.afterLocked(params, at, limit)}
	}
	return Params{"ok": false, "reset": reset, "page": j.backLocked(params, end, limit)}
}

func (j *Journal) backLocked(params Params, before, limit int) Params {
	end := len(j.rows)
	for end > 0 && j.rows[end-1].sequence >= before {
		end--
	}
	start, own, others := end, 0, 0
	for start > 0 && own < limit {
		if j.rows[start-1].agent == "" {
			own++
		} else if others++; others > limit {
			break
		}
		start--
	}
	next := before
	if start < end {
		next = j.rows[start].sequence
	}
	return j.pageLocked(params, j.rows[start:end], start > 0, false, next)
}

func (j *Journal) afterLocked(params Params, at, limit int) Params {
	var rows []*journalRow
	for ; at < len(j.events) && len(rows) < limit; at++ {
		if row := j.events[at]; row != nil && !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}
	slices.SortFunc(rows, func(a, b *journalRow) int { return a.sequence - b.sequence })
	return j.pageLocked(params, rows, len(j.rows) > len(rows), at < len(j.events), at)
}

func (j *Journal) pageLocked(params Params, rows []*journalRow, older, newer bool, next int) Params {
	items := make([]any, len(rows))
	for i, row := range rows {
		items[i] = row.wire(journalCut)
	}
	return Params{"sessionId": params["sessionId"], "epoch": j.epoch, "fence": 3, "working": j.working, "direction": params["direction"],
		"items": items, "removedItemIds": []any{}, "submissions": submissions(rows), "hasOlder": older, "hasNewer": newer,
		"window":     Params{"nextCursor": Params{"epoch": j.epoch, "sequence": next}},
		"liveCursor": Params{"epoch": j.epoch, "sequence": len(j.events)}}
}

// Item is agentSession.item's answer to params: the row whole, or none.
func (j *Journal) Item(params Params) Params {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, row := range j.rows {
		if row.id == params["itemId"] {
			return Params{"item": row.wire(0)}
		}
	}
	return Params{"item": nil}
}

// wire is the row as Orca sends it, its long texts cut to most bytes (0: whole).
func (r *journalRow) wire(most int) Params {
	out := Params{"itemId": r.id, "revision": r.revision, "sequence": r.sequence, "observedAt": journalStart + 1000*r.sequence}
	if r.agent != "" {
		out["agentId"] = r.agent
	}
	body := maps.Clone(r.body)
	for _, k := range []string{"output", "patch"} {
		text, _ := body[k].(string)
		if _, ok := body[k].(string); !ok {
			continue
		}
		head := text
		if most > 0 && len(text) > most {
			head = text[:most]
			for !utf8.ValidString(head) {
				head = head[:len(head)-1]
			}
			out["shortened"] = true
		}
		body[k] = Params{"head": head, "byteLength": len(text), "digest": "sha256:0", "truncated": len(head) < len(text)}
	}
	out["body"] = body
	return out
}

// SetJournal makes the runtime answer agentSession.history and agentSession.item of a session from its journal (unless a
// test handles them itself).
func (f *Fake) SetJournal(session string, j *Journal) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.journals == nil {
		f.journals = map[string]*Journal{}
	}
	f.journals[session] = j
}
