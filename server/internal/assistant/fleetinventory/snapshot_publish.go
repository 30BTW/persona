package fleetinventory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// IndexSessionViews indexes a snapshot's SessionView slice by SessionID.
func IndexSessionViews(sessions []assistantwire.SessionView) map[string]assistantwire.SessionView {
	views := make(map[string]assistantwire.SessionView, len(sessions))
	for _, v := range sessions {
		views[v.SessionID] = v
	}
	return views
}

// AppendUniqueStrings appends each item in extra to dst if not already present.
func AppendUniqueStrings(dst []string, extra ...string) []string {
	for _, s := range extra {
		if !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}

// SlimSnapshot projects snap down to the fields Hub's keepSnapshot reads when
// slim is true (Hub advertised Hello.SlimSnapshot). When slim is false, snap is
// returned unchanged for N/N-1 compatibility with older Hubs.
func SlimSnapshot(snap assistantwire.Snapshot, slim bool) assistantwire.Snapshot {
	if !slim {
		return snap
	}
	out := assistantwire.Snapshot{
		Epoch:       snap.Epoch,
		Seq:         snap.Seq,
		At:          snap.At,
		Partial:     snap.Partial,
		TasksKernel: snap.TasksKernel,
		Profile:     snap.Profile,
	}
	if snap.Todos != nil {
		links := slices.Clone(snap.Todos.Links)
		slices.SortFunc(links, compareTodoLink)
		out.Todos = &assistantwire.TodoReport{Links: links}
	}
	if len(snap.Sessions) > 0 {
		sessions := make([]assistantwire.SessionView, len(snap.Sessions))
		for i, v := range snap.Sessions {
			sessions[i] = assistantwire.SessionView{
				MachineID: v.MachineID,
				SessionID: v.SessionID,
				OpenedBy:  v.OpenedBy,
			}
		}
		slices.SortFunc(sessions, compareSessionView)
		out.Sessions = sessions
	}
	return out
}

// SnapshotDigest returns a canonical SHA-256 digest of snap's semantic payload,
// excluding monotonically advancing envelope fields (Epoch, Seq, At).
func SnapshotDigest(snap assistantwire.Snapshot) ([sha256.Size]byte, bool) {
	canonical := snap
	canonical.Epoch = ""
	canonical.Seq = 0
	canonical.At = time.Time{}
	if len(snap.Sessions) > 1 {
		sessions := slices.Clone(snap.Sessions)
		slices.SortFunc(sessions, compareSessionView)
		canonical.Sessions = sessions
	}
	if snap.Todos != nil && len(snap.Todos.Links) > 1 {
		todosCopy := *snap.Todos
		todosCopy.Links = slices.Clone(snap.Todos.Links)
		slices.SortFunc(todosCopy.Links, compareTodoLink)
		canonical.Todos = &todosCopy
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		return [sha256.Size]byte{}, false
	}
	return sha256.Sum256(raw), true
}

func compareSessionView(a, b assistantwire.SessionView) int {
	if c := cmp.Compare(a.SessionID, b.SessionID); c != 0 {
		return c
	}
	return cmp.Compare(a.MachineID, b.MachineID)
}

func compareTodoLink(a, b assistantwire.TodoLink) int {
	if c := cmp.Compare(a.MachineID, b.MachineID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.SessionID, b.SessionID); c != 0 {
		return c
	}
	return cmp.Compare(a.TodoID, b.TodoID)
}

// SnapshotTicket reserves a strictly ordered delivery slot for one snapshot
// built under the service's build/publish locks. Deliver runs outside those
// locks so slow network RPCs never stall FleetUp, card reconciliation, or
// subsequent snapshot builds.
type SnapshotTicket struct {
	snap      assistantwire.Snapshot
	digest    [sha256.Size]byte
	hasDigest bool
	force     bool
	turn      chan struct{}
}

// SnapshotPublisher serializes manager.snapshot RPCs outside Service.pubMu
// while guaranteeing monotonic (Epoch, Seq) delivery and canonical SHA-256
// deduplication for non-forced publishes. Its zero value is ready to use.
type SnapshotPublisher struct {
	mu             sync.Mutex
	inFlight       bool
	queue          []*SnapshotTicket
	latestEpoch    string
	latestSeq      uint64
	lastSentEpoch  string
	lastSentSeq    uint64
	lastSentDigest [sha256.Size]byte
	hasLastSent    bool
}

// Reset clears the deduplication baseline so the next snapshot sends even if
// its payload matches a previously delivered snapshot.
func (p *SnapshotPublisher) Reset() {
	p.mu.Lock()
	p.hasLastSent = false
	p.mu.Unlock()
}

// Enqueue reserves the next ordered send turn for snap. Callers that assign
// snap.Seq under a lock should call Enqueue before releasing that lock so
// queued turns follow exact Seq order.
func (p *SnapshotPublisher) Enqueue(snap assistantwire.Snapshot, force bool) *SnapshotTicket {
	digest, hasDigest := SnapshotDigest(snap)
	t := &SnapshotTicket{
		snap:      snap,
		digest:    digest,
		hasDigest: hasDigest,
		force:     force,
		turn:      make(chan struct{}),
	}
	p.mu.Lock()
	if snap.Epoch != p.latestEpoch {
		p.latestEpoch = snap.Epoch
		p.latestSeq = snap.Seq
	} else if snap.Seq > p.latestSeq {
		p.latestSeq = snap.Seq
	}
	if !p.inFlight {
		p.inFlight = true
		close(t.turn)
	} else {
		p.queue = append(p.queue, t)
	}
	p.mu.Unlock()
	return t
}

// Send enqueues snap and delivers it in order through send.
func (p *SnapshotPublisher) Send(ctx context.Context, snap assistantwire.Snapshot, force bool, send func(context.Context, assistantwire.Snapshot) error) error {
	return p.Deliver(ctx, p.Enqueue(snap, force), send)
}

// Deliver waits for ticket's ordered turn, drops stale or superseded/duplicate
// snapshots without calling send, invokes send outside any internal lock, and
// hands the turn to the next queued snapshot.
func (p *SnapshotPublisher) Deliver(ctx context.Context, ticket *SnapshotTicket, send func(context.Context, assistantwire.Snapshot) error) error {
	if ticket == nil {
		return nil
	}
	select {
	case <-ticket.turn:
	case <-ctx.Done():
		p.mu.Lock()
		if idx := slices.Index(p.queue, ticket); idx >= 0 {
			p.queue = slices.Delete(p.queue, idx, idx+1)
			p.mu.Unlock()
			return ctx.Err()
		}
		p.mu.Unlock()
		// Turn was already granted to this ticket; pass it on so later waiters do not stall.
		<-ticket.turn
		p.releaseTurn()
		return ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		p.releaseTurn()
		return err
	}

	p.mu.Lock()
	snap := ticket.snap
	if p.lastSentEpoch == snap.Epoch && snap.Seq <= p.lastSentSeq {
		p.releaseTurnLocked()
		p.mu.Unlock()
		return assistantwire.ErrStaleSnapshot
	}
	if !ticket.force && p.latestEpoch == snap.Epoch && snap.Seq < p.latestSeq {
		p.releaseTurnLocked()
		p.mu.Unlock()
		return nil
	}
	if !ticket.force && ticket.hasDigest && p.hasLastSent && p.lastSentEpoch == snap.Epoch && p.lastSentDigest == ticket.digest {
		p.releaseTurnLocked()
		p.mu.Unlock()
		return nil
	}
	p.mu.Unlock()

	err := send(ctx, snap)

	p.mu.Lock()
	if err == nil {
		if snap.Epoch != p.lastSentEpoch || snap.Seq > p.lastSentSeq {
			p.lastSentEpoch = snap.Epoch
			p.lastSentSeq = snap.Seq
		}
		if ticket.hasDigest {
			p.lastSentDigest = ticket.digest
			p.hasLastSent = true
		} else {
			p.hasLastSent = false
		}
	} else if !errors.Is(err, assistantwire.ErrStaleSnapshot) {
		p.hasLastSent = false
	}
	p.releaseTurnLocked()
	p.mu.Unlock()
	return err
}

func (p *SnapshotPublisher) releaseTurn() {
	p.mu.Lock()
	p.releaseTurnLocked()
	p.mu.Unlock()
}

func (p *SnapshotPublisher) releaseTurnLocked() {
	if len(p.queue) == 0 {
		p.inFlight = false
		return
	}
	next := p.queue[0]
	p.queue[0] = nil
	p.queue = p.queue[1:]
	close(next.turn)
}
