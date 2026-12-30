package channels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
)

type payload struct {
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
	Message    channel.Message
	Action     string
	// OwnerGeneration is assistantwire.ChannelReceive's: an answer in the message counts only from that owner.
	OwnerGeneration int64 `json:"owner_generation,omitempty"`
}

// Admission is a message taken, waiting for its turn in its thread.
type Admission struct {
	b           *Book
	store       AdmissionStore
	seq         int64
	reservation channelpace.Reservation
}

// admitting is the book as channelpace's admission orchestration works on it, and the build phase one admission
// carries across Insert and Commit while the lock is held for all of it. channelpace owns the decisions and order.
type admitting struct {
	b     *Book
	st    AdmissionStore
	prefs map[string]*prefs
	state state
	from  int64 // the owner generation the message came under
}

var (
	_ channelpace.AdmitHost    = (*admitting)(nil)
	_ channelpace.RecoveryHost = (*admitting)(nil)
)

// Admit commits the receipt of a message, its queue payload and any changed aliases together. nil without an error is
// a message taken before. from is the owner generation it came under, 0 where the channel cannot change hands.
func (b *Book) Admit(ctx context.Context, id string, m channel.Message, action string, from int64) (*Admission, error) {
	st, ok := b.admissionStore()
	if !ok {
		return nil, channelpace.ErrStateUnread
	}
	ticket, err := channelpace.Admit(ctx, &admitting{b: b, st: st, from: from}, id, m, action)
	if err != nil || !ticket.Accepted() {
		return nil, err
	}
	return &Admission{b: b, store: st, seq: ticket.Seq(), reservation: ticket.Reservation()}, nil
}

func (h *admitting) Lock()                           { h.b.mu.Lock() }
func (h *admitting) Unlock()                         { h.b.mu.Unlock() }
func (h *admitting) Logf(format string, args ...any) { h.b.host.Logf(format, args...) }
func (h *admitting) Prepare(ctx context.Context, id string) (channel.View, error) {
	return h.b.host.AdmittedChannel(ctx, id)
}
func (h *admitting) EnsureStateLoaded(ctx context.Context) error {
	h.b.loadStateLocked(ctx)
	if !h.b.stLoaded {
		return channelpace.ErrStateUnread
	}
	return nil
}
func (h *admitting) SeenIDs(id string) []string { return h.b.st.Seen[id] }
func (h *admitting) HasAdmission(ctx context.Context, id, messageID string) (bool, error) {
	return h.st.HasChannelAdmission(ctx, id, messageID)
}
func (h *admitting) ResolveBinding(ctx context.Context, id string, m channel.Message, v channel.View) (channelpace.Binding, error) {
	var staged map[string]*prefs
	r, err := h.b.resolveLocked(ctx, id, m, v, func(id string, next prefs) error {
		staged = h.b.prefsWithLocked(id, next)
		return nil
	})
	if err != nil {
		return channelpace.Binding{}, err
	}
	if r.IsThread() && staged == nil {
		// The generated identity must survive even when no new alias was added.
		if p := h.b.prefsOfLocked(id); p.legacyTopics {
			staged = h.b.prefsWithLocked(id, p)
		}
	}
	h.prefs = staged
	return r, nil
}
func (h *admitting) Insert(ctx context.Context, id string, m channel.Message, action string, nextSeen []string, r channelpace.Binding) (int64, channelpace.Reservation, error) {
	raw, err := json.Marshal(payload{Message: m, Action: action, AcceptedAt: time.Now().UTC(), OwnerGeneration: h.from})
	if err != nil {
		return 0, channelpace.Reservation{}, err
	}
	h.state = h.b.st
	h.state.Seen = maps.Clone(h.state.Seen)
	h.state.Seen[id] = nextSeen
	values := map[string]any{StateKey: h.state}
	if h.prefs != nil {
		values[Key] = h.prefs
	}
	reservation := h.b.bindings.Reserve(channelpace.NewBindingKey(id, topicID(r.Topic()), r.ChannelGeneration()))
	seq, err := h.st.InsertChannelAdmission(ctx, db.ChannelAdmission{
		ChannelAdmissionRef: db.ChannelAdmissionRef{Channel: id, Topic: r.Topic()},
		MessageID:           m.ID, Generation: r.Generation(), IdleTTL: r.IdleTTL(), Payload: raw, Hold: botport.ChannelHold(id, h.from),
	}, values)
	return seq, reservation, err
}
func (h *admitting) Reread(ctx context.Context, seq int64) (channelpace.RereadRow, error) {
	row, err := h.st.ChannelAdmission(ctx, seq)
	return channelpace.NewRereadRow(row.Channel, row.MessageID), err
}
func (h *admitting) Abort(r channelpace.Reservation) {
	// A marshal failure returns before reserve, so the reservation has no done channel.
	if r.Done() == nil {
		return
	}
	h.b.bindings.Rollback(r)
	// The connection can drop after COMMIT. Re-read the queue and preferences
	// before another admission can overtake a receipt whose reply was lost.
	h.b.admissionsLoaded = false
	h.b.loaded = false
}
func (h *admitting) Commit(seq int64) {
	if h.prefs != nil {
		h.b.prefs = h.prefs
	}
	h.b.st = h.state
	h.b.admissions[seq] = struct{}{}
}
func (h *admitting) AdmissionsLoaded() bool { return h.b.admissionsLoaded }
func (h *admitting) PendingRows(ctx context.Context) ([]channelpace.PendingRow, error) {
	rows, err := h.st.PendingChannelAdmissions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]channelpace.PendingRow, 0, len(rows))
	for _, row := range rows {
		out = append(out, channelpace.NewPendingRow(row.Seq, row.Channel, row.Topic, 0))
	}
	return out, nil
}
func (h *admitting) AdmissionActive(seq int64) bool {
	_, active := h.b.admissions[seq]
	return active
}
func (h *admitting) LaunchPending(row channelpace.PendingRow) {
	key := channelpace.NewBindingKey(row.Channel(), topicID(row.Topic()), h.b.bindings.Generation(row.Channel()))
	a := &Admission{b: h.b, store: h.st, seq: row.Seq(), reservation: h.b.bindings.Reserve(key)}
	h.b.admissions[row.Seq()] = struct{}{}
	go a.Deliver()
}
func (h *admitting) MarkAdmissionsLoaded() { h.b.admissionsLoaded = true }
func (h *admitting) SweepTryLock() bool    { return h.b.noticeSweep.TryLock() }
func (h *admitting) SweepUnlock()          { h.b.noticeSweep.Unlock() }
func (h *admitting) NoticeRows(ctx context.Context) ([]channelpace.Notice, error) {
	rows, err := h.st.ChannelAdmissionNotices(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]channelpace.Notice, 0, len(rows))
	for _, n := range rows {
		out = append(out, channelpace.NewNotice(n.Seq, n.Channel, n.ReplyTo, n.Text))
	}
	return out, nil
}
func (h *admitting) SendNotice(ctx context.Context, n channelpace.Notice) error {
	if err := h.b.host.SendNotice(ctx, n.Channel(), fmt.Sprintf("admission:%d", n.Seq()), n.Text(), n.ReplyTo()); err != nil {
		return err
	}
	return h.st.ClearChannelAdmissionNotice(ctx, n.Seq())
}

// Recover takes up the messages an earlier manager took and did not deliver, and sends the notices still due.
func (b *Book) Recover(ctx context.Context) {
	if st, ok := b.admissionStore(); ok {
		b.recovery.Recover(ctx, &admitting{b: b, st: st})
	}
}

// NodeRecovered has the messages waiting for a machine by one of its names tried again at once.
func (b *Book) NodeRecovered(machines ...string) { b.recovery.NodeRecovered(machines...) }

// Deliver delivers the message once those before it in its thread are, trying again until it is done or the manager
// ends. It blocks, so it runs on its own goroutine.
func (a *Admission) Deliver() {
	b := a.b
	defer func() {
		b.mu.Lock()
		delete(b.admissions, a.seq)
		b.bindings.Release(a.reservation)
		b.mu.Unlock()
	}()
	d := &Delivery{loop: b.recovery.NewDeliveryLoop(), store: a.store, sequence: a.seq, key: a.reservation.Key()}
	d.loop.Run(b.host.RunCtx(), a.reservation.Prev(),
		func(ctx context.Context) error { return b.deliver(ctx, d) },
		func(err error) bool { return errors.Is(err, channelpace.ErrAdmissionChanged) },
		func(err error) { b.host.Logf("channels: deliver admission %d: %v", a.seq, err) },
	)
}
