package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

const bridgeVersion = 2
const frameLimit = 16 << 20

type answer struct {
	V      int             `json:"v"`
	Round  string          `json:"round"`
	Seq    int             `json:"seq"`
	Kind   string          `json:"kind"`
	Now    time.Time       `json:"now"`
	Result json.RawMessage `json:"result,omitempty"`
}

type operation struct {
	V     int    `json:"v"`
	Round string `json:"round"`
	Seq   int    `json:"seq"`
	Op    string `json:"op"`
	Args  any    `json:"args,omitempty"`
}

// A single engine stack lives across HTTP calls. Only the stack can issue
// operations. An abandoned result cannot be delivered to another run.
type exchange struct {
	ctx    context.Context
	cancel context.CancelFunc
	out    chan operation
	in     chan answer
	id     string
	seq    int
	now    time.Time
}

func (x *exchange) send(op string, args any) error {
	select {
	case x.out <- operation{bridgeVersion, x.id, x.seq, op, args}:
		return nil
	case <-x.ctx.Done():
		return x.ctx.Err()
	}
}

func (x *exchange) ask(op string, args, result any, budget time.Duration) error {
	if err := x.send(op, args); err != nil {
		return err
	}
	select {
	case <-time.After(budget + 10*time.Second):
		x.cancel()
		return context.DeadlineExceeded
	case <-x.ctx.Done():
		return x.ctx.Err()
	case a := <-x.in:
		x.seq, x.now = a.Seq, a.Now
		switch string(a.Result) {
		case `"read_changed"`:
			return history.ErrHistoryReadChanged
		case `"not_approved"`:
			return history.ErrHistoryNotApproved
		}
		dec := json.NewDecoder(bytes.NewReader(a.Result))
		dec.DisallowUnknownFields()
		return dec.Decode(result)
	}
}

type rounds struct {
	root    context.Context
	run     func(*exchange) error
	mu      sync.Mutex
	current *exchange
	next    int
}

func (r *rounds) advance(ctx context.Context, a answer) (operation, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	done := operation{V: bridgeVersion, Round: a.Round, Seq: a.Seq, Op: "done"}
	if a.V != bridgeVersion {
		return operation{}, http.StatusUpgradeRequired
	}
	if a.Round == "" || a.Seq < 0 || (a.Kind == "reply") != (len(a.Result) > 0) {
		return operation{}, http.StatusBadRequest
	}
	x := r.current
	if x != nil && x.ctx.Err() != nil {
		r.current = nil
		x = nil
	}
	switch a.Kind {
	case "probe":
		if a.Seq != 0 {
			return operation{}, http.StatusBadRequest
		}
		return done, http.StatusOK
	case "start":
		if x != nil || a.Seq != 0 {
			return operation{}, http.StatusConflict
		}
		lifetime, cancel := context.WithCancel(r.root)
		x = &exchange{ctx: lifetime, cancel: cancel, out: make(chan operation), in: make(chan answer), id: a.Round, now: a.Now}
		r.current = x
		go func() {
			defer cancel()
			if err := r.run(x); err != nil {
				_ = x.send("done", struct {
					Reason string `json:"reason"`
				}{"failed"})
				return
			}
			_ = x.send("done", nil)
		}()
	case "cancel", "reply":
		if x == nil || x.id != a.Round || r.next != a.Seq {
			return operation{}, http.StatusConflict
		}
		if a.Kind == "cancel" {
			x.cancel()
			r.current = nil
			return done, http.StatusOK
		}
		select {
		case x.in <- a:
		case <-ctx.Done():
			x.cancel()
			return operation{}, http.StatusRequestTimeout
		case <-x.ctx.Done():
			return operation{}, http.StatusConflict
		}
	default:
		return operation{}, http.StatusBadRequest
	}
	select {
	case op := <-x.out:
		r.next = a.Seq + 1
		if op.Op == "done" {
			r.current = nil
		}
		return op, http.StatusOK
	case <-ctx.Done():
		x.cancel()
		return operation{}, http.StatusRequestTimeout
	case <-x.ctx.Done():
		return operation{}, http.StatusConflict
	}
}

func (r *rounds) serve(w http.ResponseWriter, req *http.Request) {
	var a answer
	dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, frameLimit))
	if readAnswer(dec, &a) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	op, status := r.advance(ctx, a)
	if status != http.StatusOK {
		w.WriteHeader(status)
		return
	}
	raw, err := json.Marshal(op)
	if len(raw) > frameLimit {
		w.WriteHeader(http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// Only the outer envelope is shared across operations. Reject duplicate
// members and folded names before handing a reply to the waiting stack.
func readAnswer(dec *json.Decoder, a *answer) error {
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return errAnswer
	}
	fields := map[string]any{"v": &a.V, "round": &a.Round, "kind": &a.Kind, "seq": &a.Seq, "now": &a.Now, "result": &a.Result}
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] == nil || dec.Decode(fields[name]) != nil {
			return errAnswer
		}
		delete(fields, name)
	}
	if _, err := dec.Token(); err != nil || !errors.Is(dec.Decode(&struct{}{}), io.EOF) {
		return errAnswer
	}
	return nil
}
