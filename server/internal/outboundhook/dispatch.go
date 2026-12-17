package outboundhook

import (
	"context"
	"log"
	"sync"
	"time"
)

// Default bounded budgets. A hook runs on the send path, so each budget is
// deliberately short and is enforced independently per provider.
const (
	// DefaultEnforceTimeout bounds a prepare call whose candidate is eligible
	// for adoption on the authoritative send path.
	DefaultEnforceTimeout = 4 * time.Second
	// DefaultShadowTimeout bounds a prepare call that only observes or compares
	// a candidate and must never delay the enforced path.
	DefaultShadowTimeout = 2 * time.Second
	// DefaultObserveTimeout bounds a best-effort delivery observation.
	DefaultObserveTimeout = 5 * time.Second
)

// Logf is the logging sink used for provider faults. Implementations must not
// include request text: the dispatcher itself logs only the provider identity
// and the fault.
type Logf func(format string, args ...any)

// Option configures a Dispatcher.
type Option func(*Dispatcher)

// WithEnforceTimeout overrides the enforced prepare budget.
func WithEnforceTimeout(d time.Duration) Option {
	return func(x *Dispatcher) { x.enforceTimeout = d }
}

// WithShadowTimeout overrides the shadow prepare budget.
func WithShadowTimeout(d time.Duration) Option {
	return func(x *Dispatcher) { x.shadowTimeout = d }
}

// WithObserveTimeout overrides the observe budget.
func WithObserveTimeout(d time.Duration) Option {
	return func(x *Dispatcher) { x.observeTimeout = d }
}

// WithLogf replaces the fault logger. The default writes through the standard
// logger. Tests inject a quiet or capturing sink.
func WithLogf(logf Logf) Option {
	return func(x *Dispatcher) {
		if logf != nil {
			x.logf = logf
		}
	}
}

// Dispatcher fans a request out to registered Providers and isolates every
// provider from the send path.
//
// The core invariant is that a hook can never block or break a send: each
// provider gets its own timeout, and a timeout, error or panic is logged and
// bypassed without touching the other providers or returning an error to the
// caller. Prepare results are candidates only; adoption and validation remain
// the caller's responsibility through the visible-write airlock.
//
// A Dispatcher is safe for concurrent use. Providers are invoked in
// registration order for Prepare so candidate ordering is deterministic.
type Dispatcher struct {
	mu             sync.RWMutex
	providers      []Provider
	enforceTimeout time.Duration
	shadowTimeout  time.Duration
	observeTimeout time.Duration
	logf           Logf
}

// NewDispatcher builds a Dispatcher with the default budgets.
func NewDispatcher(opts ...Option) *Dispatcher {
	d := &Dispatcher{
		enforceTimeout: DefaultEnforceTimeout,
		shadowTimeout:  DefaultShadowTimeout,
		observeTimeout: DefaultObserveTimeout,
		logf:           log.Printf,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	if d.logf == nil {
		d.logf = func(string, ...any) {}
	}
	return d
}

// Register adds a provider. Providers are kept in registration order.
func (d *Dispatcher) Register(p Provider) {
	if p == nil {
		return
	}
	d.mu.Lock()
	d.providers = append(d.providers, p)
	d.mu.Unlock()
}

// Providers returns a copy of the registered providers in order.
func (d *Dispatcher) Providers() []Provider {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make([]Provider, len(d.providers))
	copy(out, d.providers)
	return out
}

// Prepare runs every provider under the enforced budget and returns their
// successful candidates in registration order. A provider that times out,
// errors or panics is skipped; the returned slice never includes an error and
// never blocks beyond the per-provider budget.
func (d *Dispatcher) Prepare(ctx context.Context, req PrepareRequest) []PrepareResult {
	return d.prepare(contextOrBackground(ctx), req, d.enforceTimeout)
}

// PrepareShadow runs every provider under the shorter shadow budget. It has the
// same fail-open semantics as Prepare; its results are for comparison or
// observation and are not adopted by the caller.
func (d *Dispatcher) PrepareShadow(ctx context.Context, req PrepareRequest) []PrepareResult {
	return d.prepare(contextOrBackground(ctx), req, d.shadowTimeout)
}

func (d *Dispatcher) prepare(parent context.Context, req PrepareRequest, timeout time.Duration) []PrepareResult {
	providers := d.Providers()
	results := make([]PrepareResult, 0, len(providers))
	for _, p := range providers {
		if parent.Err() != nil {
			// The send path went away; do not start more providers.
			break
		}
		res, ok := d.callPrepare(parent, p, req, timeout)
		if ok {
			results = append(results, res)
		}
	}
	return results
}

// prepareOutcome carries one provider call's result across the worker boundary.
type prepareOutcome struct {
	res      PrepareResult
	err      error
	panicked bool
}

// callPrepare invokes one provider under an independent hard budget. The call
// runs in a worker so a provider that ignores its context still cannot hold
// the send path past the timeout. The worker's own panic is recovered here.
func (d *Dispatcher) callPrepare(parent context.Context, p Provider, req PrepareRequest, timeout time.Duration) (PrepareResult, bool) {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	outcomeCh := make(chan prepareOutcome, 1)
	go func() {
		var id string
		defer func() {
			if r := recover(); r != nil {
				d.logf("outboundhook: provider %q prepare panicked: %v", id, r)
				outcomeCh <- prepareOutcome{panicked: true}
			}
		}()
		id = p.ID()
		res, err := p.Prepare(ctx, req)
		if err == nil && res.ProviderID == "" {
			res.ProviderID = ProviderID(id)
		}
		outcomeCh <- prepareOutcome{res: res, err: err}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case out := <-outcomeCh:
		if out.panicked {
			return PrepareResult{}, false
		}
		if out.err != nil {
			d.logf("outboundhook: provider %q prepare failed: %v", providerLabel(p), out.err)
			return PrepareResult{}, false
		}
		return out.res, true
	case <-timer.C:
		d.logf("outboundhook: provider %q prepare timed out after %s", providerLabel(p), timeout)
		return PrepareResult{}, false
	case <-parent.Done():
		return PrepareResult{}, false
	}
}

// Observe dispatches a delivery event asynchronously and best effort. It returns
// immediately: observation must never delay or fail the send. Each provider is
// isolated with its own budget and recovery; a faulty observer does not affect
// the others.
func (d *Dispatcher) Observe(ctx context.Context, ev ObserveEvent) {
	providers := d.Providers()
	if len(providers) == 0 {
		return
	}
	// Detach from the request's cancellation: the event is recorded after the
	// send, when the request context may already be done. Preserve values while
	// dropping the deadline, then bound each observer with its own timeout.
	detached := context.WithoutCancel(contextOrBackground(ctx))
	go d.observeAll(detached, providers, ev)
}

func (d *Dispatcher) observeAll(parent context.Context, providers []Provider, ev ObserveEvent) {
	var wg sync.WaitGroup
	for _, p := range providers {
		wg.Add(1)
		go func(p Provider) {
			defer wg.Done()
			d.callObserve(parent, p, ev)
		}(p)
	}
	wg.Wait()
}

func (d *Dispatcher) callObserve(parent context.Context, p Provider, ev ObserveEvent) {
	ctx, cancel := context.WithTimeout(parent, d.observeTimeout)
	defer cancel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		var id string
		defer func() {
			if r := recover(); r != nil {
				d.logf("outboundhook: provider %q observe panicked: %v", id, r)
			}
		}()
		id = p.ID()
		if err := p.Observe(ctx, ev); err != nil {
			d.logf("outboundhook: provider %q observe failed: %v", id, err)
		}
	}()

	timer := time.NewTimer(d.observeTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		d.logf("outboundhook: provider %q observe timed out after %s", providerLabel(p), d.observeTimeout)
	case <-parent.Done():
	}
}

// providerLabel best-effort names a provider for logging when the identity is
// not available (for example because ID itself panicked).
func providerLabel(p Provider) (id string) {
	if p == nil {
		return "<nil>"
	}
	defer func() {
		if r := recover(); r != nil {
			id = "<panicked>"
		}
	}()
	return p.ID()
}

// contextOrBackground returns ctx when non-nil, otherwise Background.
func contextOrBackground(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}
