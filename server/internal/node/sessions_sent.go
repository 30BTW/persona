package node

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// sentList is what the manager holds of this node's session list, as far as the node can tell: the params of the
// last sessions.changed it wrote, or what the sessions.patch written since made of them. A list with exactly those
// bytes is not written again (#2439): a Codex app-server that keeps failing made notifySessions send the same 67 KB
// list every 5 s, which the manager decoded and dropped.
//
// Whatever may leave the manager holding something else makes it forget: a sessions.list answer (most callers take it
// as the list, the hub's relay does not: unknown either way), an engine switch (its list is pushed once, as before),
// another connection (another peer), a failed write and a sessions.resync. The next list after any of them goes out
// whole, as it always did. A sessions.revs (the manager moves revs in its copy) only makes the next list go even when
// its bytes are the last ones.
//
// With a manager that knows sessions.patch (nodeproto.SessionListPatch, #18637), a list the manager does not hold goes
// as the rows that changed since the last one written, not whole, as long as the manager holds that one.
type sentList struct {
	mu   sync.Mutex // held while encoding and writing: the wire has the lists in the order last was set
	peer *rpc.Peer  // the connection last went to
	last []byte     // nil: not known
	at   uint64     // epoch when last was written
	// revs: a sessions.revs went since last, so the manager's copy has revs last does not have. The next list goes
	// even with last's bytes; last stays what a patch is made against, since a patch carries the moved revs' rows.
	revs bool
	// scratch is where the next list is encoded to be compared with last; a list that goes swaps the two, so a list
	// the manager holds already is encoded and dropped without allocating (#2826).
	scratch []byte

	// What a patch is made against, with a manager that knows them: last's rows (slices of last) by id, its ids in
	// order, and the patches written since last went whole. rows is nil when there is nothing to patch: last went
	// before the manager said it knows patches, or a list with an id empty or given twice.
	rows    map[string][]byte
	order   []string
	patches int
	// offs are the bounds of scratch's rows, as encoded; next and nextOrder its rows by id and its ids, read once
	// it is known the manager takes patches; patch the patch encoded last. All kept for the next list.
	offs      []int
	next      map[string][]byte
	nextOrder []string
	patch     []byte

	// epoch moves after anything written outside mu that the manager applies to its list (an answer, a switch);
	// pending counts the sessions.list answers being built or not yet written: no list is taken as held meanwhile.
	epoch   atomic.Uint64
	pending atomic.Int32
}

// sendSessions writes list as sessions.changed unless the manager holds these very bytes already, or as the
// sessions.patch that makes the manager's copy list. The wire bytes of a whole list are the ones Notify always wrote
// for {"sessions": list}.
func (n *Node) sendSessions(list []proto.Session) {
	n.sendSessionsChecked(list, false, 0)
}

func (n *Node) sendSessionsChecked(list []proto.Session, checkGen bool, gen uint64) {
	peer := n.peer
	if peer == nil {
		return
	}
	s := &n.sent
	s.mu.Lock()
	defer s.mu.Unlock()
	if checkGen && n.outsideListGen.Load() != gen {
		return
	}
	b, offs, err := appendSessionsRows(s.scratch[:0], s.offs[:0], list)
	if err != nil { // nothing goes, as from Notify
		s.unknown()
		return
	}
	s.scratch, s.offs = b, offs // kept for the next list, unless this one goes and becomes last
	// pending before epoch, never the other way round: the skip is decided as of the pending read. An answer that
	// starts after it lists the sessions later than list was built, so the manager may well take it. One that ends
	// between the two reads has moved the epoch read below. Read epoch first and an answer could start and end in
	// between unseen, with list skipped behind it on the wire.
	idle := s.pending.Load() == 0
	epoch := s.epoch.Load()
	held := s.last != nil && s.peer == peer && s.at == epoch && idle
	if held && !s.revs && bytes.Equal(s.last, b) {
		return
	}
	indexed := n.managerListPatch.Load() && s.index(list, b, offs)
	if held && indexed && s.rows != nil {
		if p := s.encodePatch(len(b)); p != nil {
			if err := peer.Notify(nodeproto.EventSessionsPatch, rpc.Marshaled(p)); err != nil {
				s.unknown()
				return
			}
			s.patches++
			s.wrote(peer, epoch, b, true)
			return
		}
	}
	if err := peer.Notify("sessions.changed", rpc.Marshaled(b)); err != nil { // json.Marshal's bytes (appendSessionsParams)
		s.unknown()
		return
	}
	s.patches = 0
	s.wrote(peer, epoch, b, indexed)
}

// wrote makes b, just written to peer as of epoch, last; indexed: next and nextOrder are b's rows, the base of the
// next patch. Notify has copied b onto the wire by now, so it is ours to keep; the old last becomes the next list's
// scratch. Kept as of epoch: an answer still pending blocks the skip until it ends, and then the epoch has moved, as
// it has for an answer or a switch that went while this was written (it may be after it on the wire).
func (s *sentList) wrote(peer *rpc.Peer, epoch uint64, b []byte, indexed bool) {
	s.peer, s.at, s.revs = peer, epoch, false
	s.last, s.scratch = b, s.last[:0]
	if cap(s.scratch) > 1<<20 { // a rare huge list's buffer is not kept twice
		s.scratch = nil
	}
	if !indexed {
		s.rows = nil
		return
	}
	s.rows, s.next = s.next, s.rows // the old rows are slices of the buffer that becomes scratch: cleared by index
	s.order, s.nextOrder = s.nextOrder, s.order
}

// unknown: what the manager holds is not known; the next list goes whole.
func (s *sentList) unknown() {
	s.last, s.rows = nil, nil
}

// index reads list's rows, encoded in b at offs, into next by id and nextOrder; false when that cannot be patched: b
// is not one row after another (a list json.Marshal encoded whole) or an id is empty or given twice.
func (s *sentList) index(list []proto.Session, b []byte, offs []int) bool {
	if offs == nil || len(offs) != 2*len(list) {
		return false
	}
	if s.next == nil {
		s.next = make(map[string][]byte, len(list))
	}
	clear(s.next)
	s.nextOrder = s.nextOrder[:0]
	for i := range list {
		id := list[i].SessionID
		if _, twice := s.next[id]; twice || id == "" {
			return false
		}
		s.next[id] = b[offs[2*i]:offs[2*i+1]]
		s.nextOrder = append(s.nextOrder, id)
	}
	return true
}

// encodePatch encodes into s.patch the sessions.patch params that turn last into next (a list of size bytes whole):
// the rows whose bytes changed or that are new, and the ids in order when they differ from last's. nil when the whole
// list should go instead: nothing changed (last's bytes after a sessions.revs: the manager gets them whole, as
// before), or the patch is half the list or more.
func (s *sentList) encodePatch(size int) []byte {
	p := append(s.patch[:0], `{"base":`...)
	p = strconv.AppendInt(p, int64(s.patches), 10)
	p = append(p, `,"rows":{`...)
	changed := 0
	for _, id := range s.nextOrder {
		row := s.next[id]
		if old, ok := s.rows[id]; ok && bytes.Equal(old, row) {
			continue
		}
		if changed > 0 {
			p = append(p, ',')
		}
		changed++
		p = append(appendJSONString(p, id), ':')
		p = append(p, row...)
		if 2*len(p) >= size {
			s.patch = p
			return nil
		}
	}
	p = append(p, '}')
	reordered := !slices.Equal(s.order, s.nextOrder)
	if reordered {
		p = append(p, `,"order":[`...)
		for i, id := range s.nextOrder {
			if i > 0 {
				p = append(p, ',')
			}
			p = appendJSONString(p, id)
		}
		p = append(p, ']')
	}
	p = append(p, '}')
	s.patch = p
	if changed == 0 && !reordered || 2*len(p) >= size {
		return nil
	}
	return p
}

// appendJSONString appends s as a JSON string: as it is between quotes when that is how json.Marshal writes it (the
// session ids nodes list), else json.Marshal's bytes.
func appendJSONString(b []byte, s string) []byte {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c >= 0x7f || c == '"' || c == '\\' || c == '<' || c == '>' || c == '&' {
			q, _ := json.Marshal(s) // a string always encodes
			return append(b, q...)
		}
	}
	b = append(b, '"')
	b = append(b, s...)
	return append(b, '"')
}

// appendSessionsParams appends to b what json.Marshal gives for {"sessions": list}: each session written by
// proto.AppendSession, a nil list as null. A session AppendSession leaves to encoding/json has the whole list encoded
// by json.Marshal, its bytes and its error both.
func appendSessionsParams(b []byte, list []proto.Session) ([]byte, error) {
	b, _, err := appendSessionsRows(b, nil, list)
	return b, err
}

// appendSessionsRows is appendSessionsParams that also appends to offs where each row starts and ends in b (two
// offsets a row); offs is nil for a nil list and for a list json.Marshal encoded whole.
func appendSessionsRows(b []byte, offs []int, list []proto.Session) ([]byte, []int, error) {
	if list == nil {
		return append(b, `{"sessions":null}`...), nil, nil
	}
	b = append(b, `{"sessions":[`...)
	if offs == nil {
		offs = make([]int, 0, 2*len(list))
	}
	for i := range list {
		if i > 0 {
			b = append(b, ',')
		}
		start := len(b)
		var ok bool
		if b, ok = proto.AppendSession(b, &list[i]); !ok {
			whole, err := json.Marshal(map[string]any{"sessions": list})
			return whole, nil, err
		}
		offs = append(offs, start, len(b))
	}
	return append(b, "]}"...), offs, nil
}

// sendRevs writes revs as sessions.revs; the manager's list is not the last one written any more.
func (n *Node) sendRevs(revs map[string]int64) {
	if n.peer == nil {
		return
	}
	s := &n.sent
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revs = true
	_ = n.peer.Notify("sessions.revs", map[string]any{"revs": revs})
}

// forget: the next list goes out whatever the last one was (an engine switch).
func (s *sentList) forget() { s.epoch.Add(1) }

// answering marks a sessions.list answer of the request ctx until it is written: rpc ends a request's ctx after its
// answer is on the wire (Peer.handle), or when the request or the connection is cancelled, when the manager takes no
// answer. A ctx that never ends (tests calling handle directly) keeps every later list going out, as before.
func (s *sentList) answering(ctx context.Context) {
	s.pending.Add(1)
	context.AfterFunc(ctx, func() {
		s.epoch.Add(1) // before the count drops: a list compared after it sees the new epoch
		s.pending.Add(-1)
	})
}

// onSessionsResync takes the manager's sessions.resync: a patch did not apply to its copy, so the whole list goes
// now.
func (n *Node) onSessionsResync(event string) bool {
	if event != nodeproto.EventSessionsResync {
		return false
	}
	n.sent.mu.Lock()
	n.sent.unknown()
	n.sent.mu.Unlock()
	n.notifySessionsSoon()
	return true
}
