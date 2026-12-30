package httpauth

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"
)

// linkOpenRatePerMinute bounds native open requests per signed-in device and target machine. The endpoint launches a
// process on another computer, so it is rate-limited independently of the broader API traffic.
const linkOpenRatePerMinute = 30

// linkOpenLimiter is a small per-key sliding-window limiter kept in process memory. A restart resets it, which is
// acceptable for a burst guard; the node also dedupes request ids for a short TTL.
type linkOpenLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func newLinkOpenLimiter() *linkOpenLimiter {
	return &linkOpenLimiter{hits: map[string][]time.Time{}}
}

func (l *linkOpenLimiter) allow(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-time.Minute)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= linkOpenRatePerMinute {
		l.hits[key] = kept
		return false
	}
	kept = append(kept, now)
	l.hits[key] = kept
	if len(l.hits) > 4096 {
		oldest := ""
		var oldestAt time.Time
		for k, ts := range l.hits {
			if len(ts) == 0 {
				delete(l.hits, k)
				continue
			}
			if oldest == "" || ts[0].Before(oldestAt) {
				oldest, oldestAt = k, ts[0]
			}
		}
		if oldest != "" {
			delete(l.hits, oldest)
		}
	}
	return true
}

type linkRoutingDeps struct {
	withMachine func(fn func(http.ResponseWriter, *http.Request, LinkMachine)) http.HandlerFunc
	ownDevice   func(r *http.Request) bool
	openKey     func(r *http.Request, machineID string) string
	auditRaw    func(r *http.Request, machineID, action string, raw []byte)
	callErr     func(w http.ResponseWriter, r *http.Request, err error)
	limiter     *linkOpenLimiter
}

// MachineAdapter adapts a concrete machine to LinkMachine with function values supplied by the hub root.
func MachineAdapter(callFn func(context.Context, string, any, any) error, announcesFn func(string) bool) LinkMachine {
	return machineAdapter{call: callFn, announces: announcesFn}
}

type machineAdapter struct {
	call      func(context.Context, string, any, any) error
	announces func(string) bool
}

func (m machineAdapter) Call(ctx context.Context, method string, params any, out any) error {
	return m.call(ctx, method, params, out)
}

func (m machineAdapter) Announces(capability string) bool {
	return m.announces(capability)
}

// NewLinkRouting builds the LinkRouting implementation from hub-root capability functions. Function arguments keep
// the application package free of exported-field records and of any import cycle into the hub root.
func NewLinkRouting(
	withMachine func(fn func(http.ResponseWriter, *http.Request, LinkMachine)) http.HandlerFunc,
	ownDevice func(r *http.Request) bool,
	openKey func(r *http.Request, machineID string) string,
	auditRaw func(r *http.Request, machineID, action string, raw []byte),
	callErr func(w http.ResponseWriter, r *http.Request, err error),
) LinkRouting {
	return &linkRoutingDeps{
		withMachine: withMachine,
		ownDevice:   ownDevice,
		openKey:     openKey,
		auditRaw:    auditRaw,
		callErr:     callErr,
		limiter:     newLinkOpenLimiter(),
	}
}

func (d *linkRoutingDeps) WithMachine(fn func(http.ResponseWriter, *http.Request, LinkMachine)) http.HandlerFunc {
	return d.withMachine(fn)
}

func (d *linkRoutingDeps) OwnDevice(r *http.Request) bool {
	return d.ownDevice(r)
}

func (d *linkRoutingDeps) OpenAllowed(r *http.Request, machineID string) bool {
	return d.limiter.allow(d.openKey(r, machineID), time.Now())
}

func (d *linkRoutingDeps) Audit(r *http.Request, machineID, action string, detail map[string]any) {
	raw, err := json.Marshal(detail)
	if err != nil {
		return
	}
	d.auditRaw(r, machineID, action, raw)
}

func (d *linkRoutingDeps) CallErr(w http.ResponseWriter, r *http.Request, err error) {
	d.callErr(w, r, err)
}
