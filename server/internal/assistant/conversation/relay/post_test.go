package relay

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
)

// mail is the saved state of every receiver: its queue, and what the feature still has to say, by key.
type mail struct {
	queues  Lines[note]
	entries map[string]string
}

func filled[M any](queues map[string][]M) (l Lines[M]) { l.store(queues); return l }

func (m mail) clone() mail {
	out := mail{queues: Lines[note]{}, entries: maps.Clone(m.entries)}
	for to, queue := range m.queues {
		out.queues[to] = Line[note]{slices.Clone(queue.queue)}
	}
	return out
}

func (m mail) String() string {
	var out []string
	for _, to := range slices.Sorted(maps.Keys(m.queues)) {
		for _, n := range m.queues[to].queue {
			line := to + ":" + n.id + "(" + n.says + ")"
			if n.struck {
				line += "!"
			}
			out = append(out, line)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(m.entries)) {
		out = append(out, key+"="+m.entries[key])
	}
	return strings.Join(out, " ")
}

// post is one process with the mail in its memory over disk, as Queues, Record and Stock. A process that is gone writes
// nothing any more.
type post struct {
	disk    *mail
	now     mail
	loaded  bool
	fault   string // of the next save
	unread  bool
	stopped bool
	locked  bool
	saves   int
	later   int // saves asked for later
	sending map[string]bool
	held    map[string]bool
	left    []string
	going   *Occupancy // whose heads are being sent, beside sending
}

func newPost(disk *mail) *post {
	return &post{disk: disk, sending: map[string]bool{}, held: map[string]bool{}}
}

func (p *post) Lock() {
	if p.locked {
		panic("locked twice")
	}
	p.locked = true
}
func (p *post) Unlock() { p.locked = false }

func (p *post) Load(context.Context) bool {
	if !p.locked {
		panic("read without the lock")
	}
	if !p.loaded && !p.unread {
		p.now, p.loaded = p.disk.clone(), true
	}
	return p.loaded
}
func (p *post) Loaded() bool                   { return p.loaded }
func (p *post) Lines() *Lines[note]            { return &p.now.queues }
func (p *post) Entries() map[string]string     { return p.now.entries }
func (p *post) SetEntries(e map[string]string) { p.now.entries = e }
func (p *post) Sending(to string) bool         { return p.sending[to] || p.going != nil && p.going.Sending(to) }
func (p *post) Held(to string) bool            { return p.Sending(to) || p.held[to] }
func (p *post) Unsure(n note) bool             { return n.unsure || n.struck }
func (p *post) Tried(n note) bool              { return n.tried || n.unsure || n.struck }
func (p *post) Left(to string, gone ...note)   { p.left = append(p.left, to+":"+ids(gone)) }

func (p *post) save(state mail) error {
	if !p.locked {
		panic("wrote without the lock")
	}
	fault := p.fault
	p.fault = ""
	p.stopped = p.stopped || fault == gone
	if p.stopped || fault == refused {
		return errWrite
	}
	p.saves++
	*p.disk = state.clone()
	p.stopped = fault == after
	if p.stopped || fault == unheard {
		return errWrite
	}
	return nil
}
func (p *post) Save() error { return p.save(p.now) }
func (p *post) SaveWithin(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return p.Save()
}
func (p *post) SaveSoon() error {
	err := p.Save()
	if err != nil {
		p.later++
	}
	return err
}

func (p *post) outbox() Outbox[note, string] {
	return NewOutbox(p, Queues[note](p), &Attempts[note]{}, Record[string](p))
}

// box is one receiver of post, as Book and Stock.
type box struct {
	*manager
	p  *post
	to string
}

func (b box) Load(ctx context.Context) bool    { return b.p.Load(ctx) }
func (b box) Lines() *Lines[note]              { return b.p.Lines() }
func (b box) To() string                       { return b.to }
func (b box) Sending() bool                    { return b.p.sending[b.to] }
func (b box) Save() error                      { return b.p.Save() }
func (b box) LinesIn(st *mail) *Lines[note]    { return &st.queues }
func (b box) Keep(change func(*mail), _ error) { change(&b.p.now); b.p.later++ }

// Admit makes change on a copy first, as a store does that another writer may have been faster in.
func (b box) Admit(change func(*mail), _ bool) error {
	next := b.p.now.clone()
	change(&next)
	next = b.p.now.clone()
	change(&next)
	err := b.p.save(next)
	if err == nil {
		b.p.now = next
	}
	return err
}

func (p *post) receiver(to string) (Receiver[note], box) {
	b := box{manager: &manager{}, p: p, to: to}
	return NewReceiver(p, Book[note](b)), b
}

// arriving is a note that joins the last one that waits and says something of the same word, and settles its entry.
type arriving note

func (a arriving) Message() note { return note(a) }
func (a arriving) Join(queue []note, n note, sending bool) (int, note, bool) {
	defer spoil(queue)
	for i, waits := range queue {
		if (i > 0 || !sending) && !waits.tried && a.says != "" && waits.says == a.says {
			waits.id += "+" + n.id
			return i, waits, true
		}
	}
	return 0, n, false
}
func (a arriving) Apart(queue []note, n note) note {
	defer spoil(queue)
	if slices.ContainsFunc(queue, func(q note) bool { return q.id == n.id }) {
		n.id += "'"
	}
	return n
}
func (a arriving) Admitted(st *mail, n note) { delete(st.entries, n.says) }

// restarted is what the next process finds.
func (p *post) restarted() *post { return newPost(p.disk) }

func (p *post) want(t *testing.T, memory, disk string) {
	t.Helper()
	if got := p.now.String(); got != memory {
		t.Errorf("in memory %q, want %q", got, memory)
	}
	if got := p.disk.String(); got != disk {
		t.Errorf("stored %q, want %q", got, disk)
	}
}
