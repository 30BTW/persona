package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
)

const connectorID = "devto"
const pageUI = "articles"

type app struct {
	mu         sync.RWMutex
	gen        uint64
	nextReqSeq uint64
	statusSeq  uint64
	lastOKSeq  uint64
	client     *client
	cfg        config
	lastOK     time.Time
	lastErr    error
	clock      func() time.Time
}

func newApp() *app { return &app{client: newClient(apiBase)} }

func (a *app) now() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// snapshot returns the endpoint client and its generation under a single read
// lock. A request captures both, and record only writes state for the same
// generation, so a late response from a pre-init request cannot overwrite the
// lifecycle reset that init performed.
func (a *app) snapshot() (*client, uint64) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.client, a.gen
}

// begin captures the endpoint client, generation, and a monotonic per-generation
// request sequence so concurrent responses cannot overwrite newer health state.
func (a *app) begin() (*client, uint64, uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.nextReqSeq++
	return a.client, a.gen, a.nextReqSeq
}

// nextSeq allocates a new request sequence within gen for a subsequent
// dependent network call (such as reading comments after an article).
func (a *app) nextSeq(gen uint64) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen {
		return 0
	}
	a.nextReqSeq++
	return a.nextReqSeq
}

func (a *app) init(_ context.Context, in *ext.Init, _ *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("missing initialization parameters")
	}
	var cfg config
	if err := in.Config(&cfg); err != nil {
		return nil, fmt.Errorf("configuration: %w", err)
	}
	for _, tag := range cfg.Tags {
		if !validFreeText(tag, maxTagChars) {
			return nil, errors.New("invalid configured tag")
		}
	}
	if cfg.MinReactions < 0 {
		cfg.MinReactions = 0
	}
	var old *client
	a.mu.Lock()
	old = a.client
	a.gen++
	a.nextReqSeq, a.statusSeq, a.lastOKSeq = 0, 0, 0
	a.cfg = cfg
	// A new configuration starts a fresh lifecycle: drop stale status from the
	// previous one rather than carrying a transient failure forward.
	a.lastOK, a.lastErr = time.Time{}, nil
	a.mu.Unlock()
	// Drain the previous generation's idle pooled connections; in-flight
	// requests finish on their own and their late writes are ignored by gen.
	if old != nil && old.http != nil {
		old.http.CloseIdleConnections()
	}
	return nil, nil
}

func (a *app) config() config {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.cfg
}

// record applies a result only when it belongs to the current generation. A
// request started before init carries the older gen and is dropped even if it
// returns after init reset the status.
func (a *app) record(gen uint64, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen {
		return
	}
	a.nextReqSeq++
	a.recordLocked(a.nextReqSeq, err)
}

// recordSeq applies a result only when it belongs to the current generation
// and has not been superseded by a newer request sequence. Success timestamps
// (lastOKSeq) are tracked independently of statusSeq so an out-of-order success
// still records last_sync without clearing a newer error.
func (a *app) recordSeq(gen, seq uint64, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gen != gen || seq == 0 {
		return
	}
	a.recordLocked(seq, err)
}

func (a *app) recordLocked(seq uint64, err error) {
	if err == nil {
		if seq >= a.lastOKSeq {
			a.lastOKSeq = seq
			if now := a.now(); a.lastOK.IsZero() || now.After(a.lastOK) {
				a.lastOK = now
			}
		}
		if seq >= a.statusSeq {
			a.statusSeq = seq
			a.lastErr = nil
		}
		return
	}
	var ie inputError
	if errors.Is(err, context.Canceled) || errors.Is(err, errNotFound) || errors.As(err, &ie) {
		return
	}
	if seq >= a.statusSeq {
		a.statusSeq = seq
		a.lastErr = err
	}
}

func (a *app) status() map[string]any {
	a.mu.RLock()
	defer a.mu.RUnlock()
	out := map[string]any{"state": "ok", "account": "DEV Community 公开内容，不用 token"}
	if a.lastErr != nil {
		out["state"] = "error"
		out["error"] = clipText(redactSecrets(a.lastErr.Error()), 200)
	}
	if !a.lastOK.IsZero() {
		out["last_sync"] = a.lastOK
	}
	return out
}

func (a *app) connector(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(raw) > maxConnectorParamBytes {
		return nil, &ext.Error{Code: "invalid", Message: "connector parameters exceed limit"}
	}
	var in struct {
		Contribution string          `json:"contribution"`
		Name         string          `json:"name"`
		Args         json.RawMessage `json:"args"`
	}
	if err := decodeConnectorObject(raw, &in); err != nil {
		return nil, &ext.Error{Code: "invalid", Message: "invalid connector parameters"}
	}
	if in.Contribution != "" && in.Contribution != connectorID {
		return nil, ext.NoContribution(in.Contribution)
	}
	switch method {
	case "status":
		return a.status(), nil
	case "tools.list":
		return map[string]any{"tools": readTools}, nil
	case "tools.call":
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		text, err := a.callTool(ctx, in.Name, in.Args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"text": text}, nil
	}
	return nil, ext.UnknownMethod("connector." + method)
}

func main() {
	log.SetFlags(0)
	ext.Main(program(newApp()))
}

var about = func() (out struct{ ID, Version string }) {
	if err := json.Unmarshal(manifest, &out); err != nil {
		panic(err)
	}
	return out
}()

func program(a *app) ext.Program {
	return ext.Program{ID: about.ID, Version: about.Version, Manifest: manifest, Init: a.init,
		UI:         map[string]ext.Page{pageUI: {Render: a.render, Action: a.action}},
		Namespaces: map[string]ext.Handler{"connector": a.connector}}
}
