package codexask

import (
	"encoding/json"
	"maps"
	"slices"
	"sync"
)

// AskTurn is the turn a request of the app-server's own names, "" for one that belongs to no turn.
func AskTurn(params json.RawMessage) string {
	var r struct {
		TurnID string `json:"turnId"`
	}
	if json.Unmarshal(params, &r) != nil {
		return ""
	}
	return r.TurnID
}

// Ledger keeps every request of an app-server's own, as the caller describes it, from the moment it is read
// until an answer was written or its turn ended. The zero value is ready to use.
type Ledger[A any] struct {
	mu   sync.Mutex
	asks map[string]ledgerAsk[A] // by the request's raw id
}

type ledgerAsk[A any] struct {
	turn string
	ask  A
}

// Asked notes a request that was read.
func (l *Ledger[A]) Asked(id string, params json.RawMessage, ask A) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.asks == nil {
		l.asks = map[string]ledgerAsk[A]{}
	}
	l.asks[id] = ledgerAsk[A]{turn: AskTurn(params), ask: ask}
}

// answers is the request a line written to the app-server answers (an id, no method), "" for any other line.
func answers(line []byte) string {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	if json.Unmarshal(line, &m) != nil || m.Method != "" {
		return ""
	}
	return string(m.ID)
}

// Stale says whether line answers a request nobody waits for any more: its turn ended, or it was answered.
func (l *Ledger[A]) Stale(line []byte) bool {
	id := answers(line)
	return id != "" && !l.Open(id)
}

// Wrote notes a line written to the app-server: an answer settles its request.
func (l *Ledger[A]) Wrote(line []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.asks, answers(line))
}

// Open says whether the request still waits for an answer.
func (l *Ledger[A]) Open(id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.asks[id]
	return ok
}

// TurnCompleted drops the requests of the turn a turn/completed notification ends, whichever way it ended: the
// app-server no longer waits for them, and a handover must not ask them again. It returns their ids.
func (l *Ledger[A]) TurnCompleted(params json.RawMessage) (ids []string) {
	var p struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if json.Unmarshal(params, &p) != nil || p.Turn.ID == "" {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for id, a := range l.asks {
		if a.turn == p.Turn.ID {
			delete(l.asks, id)
			ids = append(ids, id)
		}
	}
	return ids
}

// Pending is every unanswered request, ordered by id.
func (l *Ledger[A]) Pending() []A {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]A, 0, len(l.asks))
	for _, k := range slices.Sorted(maps.Keys(l.asks)) {
		out = append(out, l.asks[k].ask)
	}
	return out
}
