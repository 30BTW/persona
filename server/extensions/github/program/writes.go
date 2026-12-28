package program

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const doneMost = 256

// ErrActionConflict reports that a write or recall request_id was reused with
// a different action name or different canonicalized parameters.
var ErrActionConflict = errors.New("request_id already used with a different action or arguments")

type write[T any] struct {
	fingerprint string
	done        chan struct{}
	res         T
	err         error
}

// The host owns approval and the durable sent ledger. During a single session,
// concurrent deliveries of a request share even an unknown outcome while
// respecting each waiter's context cancellation. Running writes stay pinned;
// completed results use a bounded 256-entry LRU keyed by request_id and bound
// to the action and canonicalized arguments.
type writes[T any] struct {
	mu      sync.Mutex
	running map[string]*write[T]
	done    map[string]*write[T]
	order   []string // completed request ids, least recently used first
}

func (w *writes[T]) do(id string, run func() (T, error)) (T, error) {
	return w.doContextKeep(context.Background(), id, "", run, alwaysKeep[T])
}

func (w *writes[T]) doContext(ctx context.Context, id, fingerprint string, run func() (T, error)) (T, error) {
	return w.doContextKeep(ctx, id, fingerprint, run, alwaysKeep[T])
}

func (w *writes[T]) doContextKeep(ctx context.Context, id, fingerprint string, run func() (T, error), keep func(T, error) bool) (T, error) {
	var zero T
	if strings.TrimSpace(id) == "" {
		return zero, ext.Unsupported("request_id required")
	}
	w.mu.Lock()
	if prev, ok := w.running[id]; ok {
		if prev.fingerprint != fingerprint {
			w.mu.Unlock()
			return zero, &ext.Error{Code: "conflict", Message: ErrActionConflict.Error()}
		}
		w.mu.Unlock()
		select {
		case <-prev.done:
			return prev.res, prev.err
		case <-ctx.Done():
			return zero, ctx.Err()
		}
	}
	if prev, ok := w.done[id]; ok {
		if prev.fingerprint != fingerprint {
			w.mu.Unlock()
			return zero, &ext.Error{Code: "conflict", Message: ErrActionConflict.Error()}
		}
		for i, cached := range w.order {
			if cached == id {
				copy(w.order[i:], w.order[i+1:])
				w.order[len(w.order)-1] = id
				break
			}
		}
		w.mu.Unlock()
		return prev.res, prev.err
	}
	if w.running == nil {
		w.running = map[string]*write[T]{}
	}
	cur := &write[T]{fingerprint: fingerprint, done: make(chan struct{})}
	w.running[id] = cur
	w.mu.Unlock()

	finished := false
	defer func() {
		if finished {
			return
		}
		w.mu.Lock()
		if w.running[id] == cur {
			delete(w.running, id)
		}
		cur.err = errors.New("write aborted")
		close(cur.done)
		w.mu.Unlock()
	}()

	res, err := run()
	finished = true
	w.mu.Lock()
	cur.res, cur.err = res, err
	if w.running[id] == cur {
		delete(w.running, id)
	}
	if keep(res, err) {
		if w.done == nil {
			w.done = map[string]*write[T]{}
		}
		w.done[id] = cur
		w.order = append(w.order, id)
		if len(w.order) > doneMost {
			oldest := w.order[0]
			w.order[0] = ""
			w.order = w.order[1:]
			delete(w.done, oldest)
			if cap(w.order) > doneMost*2 && len(w.order) <= doneMost {
				w.order = append([]string(nil), w.order...)
			}
		}
	}
	close(cur.done)
	w.mu.Unlock()
	return res, err
}

func alwaysKeep[T any](T, error) bool { return true }

// cacheRecallResult keeps only known-gone outcomes so explicit retries with
// the same stable request_id run again after transient recall failures.
func cacheRecallResult(result wire.ConnectorRecallDoResult, err error) bool {
	return err == nil && (result.Status == wire.ConnectorRecallOutcomeDone || result.Status == wire.ConnectorRecallOutcomeAlreadyRecalled)
}

func actionFingerprint(name string, args json.RawMessage) string {
	return writeFingerprint("action", name, canonicalJSON(args))
}

func recallFingerprint(action, messageRef string, target map[string]json.RawMessage) string {
	raw, _ := json.Marshal(target)
	return writeFingerprint("recall", action, messageRef, canonicalJSON(raw))
}

func canonicalJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(trimmed)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return string(trimmed)
	}
	canon, err := json.Marshal(v)
	if err != nil {
		return string(trimmed)
	}
	return string(canon)
}

func writeFingerprint(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(p), p)
	}
	return hex.EncodeToString(h.Sum(nil))
}
