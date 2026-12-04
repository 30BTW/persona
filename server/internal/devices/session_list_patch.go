package devices

import (
	"encoding/json"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// listBase is what a node's sessions.patch applies to (nodeproto.SessionListPatch, #18637): the rows of the last list
// the node wrote, as it wrote them, by id and in order, and the patches applied since that list came whole. A patch
// rebuilds the whole list, which onEvent then takes as the node's sessions.changed: the hub, the assistant and the
// apps get whole lists as before. The zero value knows no list.
type listBase struct {
	mu      sync.Mutex
	ids     []string
	raws    []string // raws[i] is ids[i]'s row: the decoder's own strings (proto.SessionListDecoder)
	patches int
	known   bool
	asked   bool // a sessions.resync went and no whole list came since: patches meanwhile are dropped unasked
}

// take makes list, decoded from raws in order, the base; patched: it was rebuilt from the base by a patch.
func (b *listBase) take(list []proto.Session, raws []string, patched bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if raws == nil || len(raws) != len(list) { // a list json.Unmarshal decoded whole: no rows to patch
		b.known, b.ids, b.raws = false, b.ids[:0], nil
		return
	}
	b.ids = b.ids[:0]
	for i := range list {
		b.ids = append(b.ids, list[i].SessionID)
	}
	b.raws, b.known = raws, true
	if patched {
		b.patches++
		return
	}
	b.patches, b.asked = 0, false
}

// forget: the last list did not decode; no patch applies until a whole list comes.
func (b *listBase) forget() {
	b.mu.Lock()
	b.known = false
	b.mu.Unlock()
}

// apply rebuilds the whole list's sessions.changed params from a sessions.patch. nil when the patch does not apply:
// no base, a base it did not count, a row it does not have, an id given twice or a row given for an id it does not
// list; ask is then true the first time, when the node should be asked for its whole list (sessions.resync).
func (b *listBase) apply(params json.RawMessage) (full []byte, ask bool) {
	var p struct {
		Base  *int                       `json:"base"`
		Rows  map[string]json.RawMessage `json:"rows"`
		Order *[]string                  `json:"order"`
	}
	err := json.Unmarshal(params, &p)
	b.mu.Lock()
	defer b.mu.Unlock()
	fail := func() ([]byte, bool) {
		ask, b.asked = !b.asked, true
		return nil, ask
	}
	if err != nil || p.Base == nil || !b.known || *p.Base != b.patches {
		return fail()
	}
	at := make(map[string]int, len(b.ids))
	size := len(`{"sessions":[]}`)
	for i, id := range b.ids {
		if _, twice := at[id]; twice {
			return fail()
		}
		at[id] = i
		size += len(b.raws[i]) + 1
	}
	order := b.ids
	if p.Order != nil {
		order = *p.Order
	}
	for _, row := range p.Rows {
		size += len(row)
	}
	full = append(make([]byte, 0, size), `{"sessions":[`...)
	seen := make(map[string]bool, len(order))
	used := 0
	for i, id := range order {
		if seen[id] {
			return fail()
		}
		seen[id] = true
		if i > 0 {
			full = append(full, ',')
		}
		if row, ok := p.Rows[id]; ok {
			full, used = append(full, row...), used+1
			continue
		}
		j, ok := at[id]
		if !ok {
			return fail()
		}
		full = append(full, b.raws[j]...)
	}
	if used != len(p.Rows) {
		return fail()
	}
	return append(full, "]}"...), false
}
