package devices

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/telemetry"
)

// The spans a node keeps for its manager (docs/server/server.md "Operations", telemetry's nodespans.go): its part of
// a send the manager handed it, which then leaves in the same trace as the hub's message.send although the computer
// has no OTLP Collector of its own. While this manager exports traces it runs a round every nodeSpansEvery across each
// computer it manages itself whose node announces telemetry_relay (proto.MethodTelemetrySpans): always while the
// machine has at least one active handed trace within nodeTraceKeep, never while idle for a node that announces
// telemetry_relay_on_demand (it arms its relay on a valid sampled traceparent), and at most once per
// nodeSpansIdleKeepAlive while idle for an older telemetry_relay-only node so its 1-minute relayArmed window stays
// alive across rolling upgrades. A full answer is followed at once by another call, nodeSpansCalls a round at most, and
// a failed one waits for the next round. Every call counts in persona.relay.pulls by what it got (pullOutcome), and a
// failed one is told in the log, at once for a computer's first and then at most every nodeSpansLogEvery with how many
// failed since. A node nobody asks keeps nothing. A span is taken only when it continues a trace this manager handed
// that computer in the last nodeTraceKeep (callNode notes each), and only within nodeSpansPerMinute for the computer
// and nodeSpansAllPerMinute for all of them; telemetry checks the rest. Nothing is asked of a computer reached through
// a member hub (its own manager asks it), and the hub may not ask (callNode refuses the method): the spans are this
// manager's to export.
const (
	nodeSpansEvery         = 10 * time.Second
	nodeSpansIdleKeepAlive = 45 * time.Second // < relayArmed (1m) for older nodes without telemetry_relay_on_demand
	nodeSpansWait          = 5 * time.Second  // one call's
	nodeSpansCalls         = 5
	nodeSpansPerMinute     = 600
	nodeSpansAllPerMinute  = 3000
	nodeTraceKeep          = 10 * time.Minute
	nodeTracesMost         = 256 // traces a computer has at once; past it the one that expires first goes
	// nodeSpansLogEvery: a computer's spans are told in the log at most this often, and only when there were any; so are
	// its failed pulls
	nodeSpansLogEvery = 10 * time.Minute
	// nodeMachineKeyInfo is what the key persona.node.machine is an HMAC under is for (secretkey.Box.Derive)
	nodeMachineKeyInfo = "persona node telemetry machine v1"
)

var errReservedTelemetrySpans = &rpc.Error{Code: "forbidden", Message: "only the manager asks a node for its spans"}

// nodeSpanRelay is what the manager keeps to take its nodes' spans: the traces it handed each computer lately, the
// spans it took this minute, what became of each computer's since the log last said, and the key their tags are made
// with.
type nodeSpanRelay struct {
	mu       sync.Mutex
	now      func() time.Time                // nil: time.Now
	traces   map[string]map[string]time.Time // by machine: each trace handed to it, and when it stops counting
	lastPull map[string]lastSpanPull         // by machine: last successful pull (for legacy idle keep-alive)
	minute   time.Time
	taken    map[string]int // by machine, this minute
	all      int            // all of them, this minute
	told     map[string]*nodeSpansTally
	failed   map[string]*pullFailures // by machine: its failed pulls since the log last said

	keyOnce sync.Once
	key     []byte // nil: no key, the spans leave untagged
}

// lastSpanPull records the peer and start time of a machine's last successful span pull so older nodes without
// telemetry_relay_on_demand keep their 1-minute relayArmed window refreshed on reconnect and across idle periods.
type lastSpanPull struct {
	peer *rpc.Peer
	at   time.Time
}

// nodeSpansTally is what became of one computer's spans since its log line: exported, refused by telemetry's rules,
// continuing no trace handed to it (or without a parent), over the limits, dropped on the node itself.
type nodeSpansTally struct {
	since                                        time.Time
	exported, broke, unhanded, throttled, onNode int
}

// pullFailures is one computer's failed pulls since the log last said: when it did, and how many failed since.
type pullFailures struct {
	told  time.Time
	count int
}

func (t nodeSpansTally) any() bool {
	return t.exported+t.broke+t.unhanded+t.throttled+t.onNode > 0
}

// handedTrace notes that a call to machine carries traceparent (rpc.CallerTrace; "" for none): its node may relay spans
// of that trace until nodeTraceKeep from now. Only while this manager exports traces.
func (d *Devices) handedTrace(machine, traceparent string) {
	if traceparent != "" && telemetry.TraceRatio() > 0 {
		d.nodeSpans.handed(machine, traceparent, d.nodeSpans.clock())
	}
}

func (r *nodeSpanRelay) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// hasActiveTraces reports whether machine has at least one trace handed within nodeTraceKeep at now, pruning any
// expired entries for machine consistently with take.
func (r *nodeSpanRelay) hasActiveTraces(machine string, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hasActiveTracesLocked(machine, now)
}

func (r *nodeSpanRelay) hasActiveTracesLocked(machine string, now time.Time) bool {
	ts := r.traces[machine]
	if len(ts) == 0 {
		return false
	}
	for t, until := range ts {
		if !now.Before(until) {
			delete(ts, t)
		}
	}
	if len(ts) == 0 {
		delete(r.traces, machine)
		return false
	}
	return true
}

// shouldPull reports whether pullNodeSpans should poll machine on peer at now: always when machine has at least one
// active handed trace, never while idle for a node announcing telemetry_relay_on_demand, and on first pull / reconnect
// or after nodeSpansIdleKeepAlive for an older telemetry_relay-only node.
func (r *nodeSpanRelay) shouldPull(machine string, peer *rpc.Peer, onDemand bool, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasActiveTracesLocked(machine, now) {
		return true
	}
	if onDemand {
		delete(r.lastPull, machine)
		return false
	}
	last, ok := r.lastPull[machine]
	return !ok || last.peer != peer || now.Sub(last.at) >= nodeSpansIdleKeepAlive
}

// notePulled records a successful pull for machine on peer anchored at the RPC start time.
func (r *nodeSpanRelay) notePulled(machine string, peer *rpc.Peer, at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lastPull == nil {
		r.lastPull = map[string]lastSpanPull{}
	}
	r.lastPull[machine] = lastSpanPull{peer: peer, at: at}
}

// handed notes traceparent's trace as handed to machine at now.
func (r *nodeSpanRelay) handed(machine, traceparent string, now time.Time) {
	if len(traceparent) != 55 || traceparent[:3] != "00-" { // rpc hands over only such W3C traceparents
		return
	}
	id := traceparent[3:35]
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.traces == nil {
		r.traces = map[string]map[string]time.Time{}
	}
	ts := r.traces[machine]
	if ts == nil {
		ts = map[string]time.Time{}
		r.traces[machine] = ts
	}
	first, firstAt := "", time.Time{}
	for t, until := range ts {
		switch {
		case !now.Before(until):
			delete(ts, t)
		case first == "" || until.Before(firstAt):
			first, firstAt = t, until
		}
	}
	if _, ok := ts[id]; !ok && len(ts) >= nodeTracesMost {
		delete(ts, first)
	}
	ts[id] = now.Add(nodeTraceKeep)
}

// take is those of spans, pulled from machine's node at now, that continue a trace handed to it and have a parent, as
// far as this minute's limits allow; unhanded and throttled are how many it left out for each reason.
func (r *nodeSpanRelay) take(machine string, spans []proto.RelaySpan, now time.Time) (kept []proto.RelaySpan, unhanded, throttled int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range spans {
		if until, ok := r.traces[machine][string(s.TraceID)]; ok && now.Before(until) && s.ParentID != "" {
			kept = append(kept, s)
		}
	}
	if minute := now.Truncate(time.Minute); !minute.Equal(r.minute) {
		r.minute, r.taken, r.all = minute, map[string]int{}, 0
	}
	n := max(0, min(len(kept), nodeSpansPerMinute-r.taken[machine], nodeSpansAllPerMinute-r.all))
	r.taken[machine] += n
	r.all += n
	return kept[:n], len(spans) - len(kept), len(kept) - n
}

// tell adds t to what became of machine's spans, and says whether to log it now and what: at most every
// nodeSpansLogEvery, and only when there was any.
func (r *nodeSpanRelay) tell(machine string, t nodeSpansTally, now time.Time) (nodeSpansTally, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.told == nil {
		r.told = map[string]*nodeSpansTally{}
	}
	sum := r.told[machine]
	if sum == nil {
		sum = &nodeSpansTally{since: now}
		r.told[machine] = sum
	}
	sum.exported += t.exported
	sum.broke += t.broke
	sum.unhanded += t.unhanded
	sum.throttled += t.throttled
	sum.onNode += t.onNode
	if now.Sub(sum.since) < nodeSpansLogEvery {
		return nodeSpansTally{}, false
	}
	out := *sum
	*sum = nodeSpansTally{since: now}
	return out, out.any()
}

// pullFailed notes a failed pull of machine's spans at now, and says how many failed since the log last said and
// whether to say it now: at once for the first, then at most every nodeSpansLogEvery.
func (r *nodeSpanRelay) pullFailed(machine string, now time.Time) (int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.failed == nil {
		r.failed = map[string]*pullFailures{}
	}
	f := r.failed[machine]
	if f == nil {
		f = &pullFailures{}
		r.failed[machine] = f
	}
	f.count++
	if !f.told.IsZero() && now.Sub(f.told) < nodeSpansLogEvery {
		return 0, false
	}
	n := f.count
	f.told, f.count = now, 0
	return n, true
}

// pullOutcome is what one pull of a node's spans got (persona.relay.outcome): spans (ok), none (empty), the node's
// answer that it would not (refused: an rpc.Error), or no answer (error: a timeout, the connection gone).
func pullOutcome(spans int, err error) string {
	var re *rpc.Error
	switch {
	case errors.As(err, &re):
		return "refused"
	case err != nil:
		return "error"
	case spans == 0:
		return "empty"
	}
	return "ok"
}

// nodeSpansLoop asks the nodes for their spans every nodeSpansEvery while this manager exports traces.
func (d *Devices) nodeSpansLoop(ctx context.Context) {
	tick := time.NewTicker(nodeSpansEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if telemetry.TraceRatio() > 0 {
			d.pullNodeSpans(ctx)
		}
	}
}

// pullNodeSpans is one round: every computer whose node keeps spans for this manager and needs a pull now is asked at
// once, and the round ends when each has answered or given up.
func (d *Devices) pullNodeSpans(ctx context.Context) {
	now := d.nodeSpans.clock()
	var wg sync.WaitGroup
	for _, m := range d.machinesNow() {
		if peer, version, onDemand, ok := m.relaysSpans(); ok && d.nodeSpans.shouldPull(m.cfg.ID, peer, onDemand, now) {
			wg.Go(func() { d.pullNodeSpansFrom(ctx, m, peer, version) })
		}
	}
	wg.Wait()
}

// relaysSpans is the connection to ask m's node for its spans on, the version the node reported, and whether the node
// announces telemetry_relay_on_demand; ok is false when m is not this manager's own computer (one reached through a
// member hub), is being let go, is not connected, or its node keeps no spans for its manager (it does not announce
// telemetry_relay).
func (m *Machine) relaysSpans() (*rpc.Peer, string, bool, bool) {
	if m.cfg.Kind == kindHub || m.stopped() {
		return nil, "", false, false
	}
	m.mu.Lock()
	peer, info, derived := m.peer, m.info, m.derived
	m.mu.Unlock()
	if derived || peer == nil || !nodeHas(info, nodeproto.TelemetryRelay) {
		return nil, "", false, false
	}
	select {
	case <-peer.Done():
		return nil, "", false, false
	default:
	}
	return peer, info.Version, nodeHas(info, nodeproto.TelemetryRelayOnDemand), true
}

// pullNodeSpansFrom asks m's node on peer for its spans, again at once after a full answer, nodeSpansCalls times at
// most, and sends those it takes on to telemetry. An answer holding more than one may is cut to its first
// proto.RelaySpansMost; the rest count as dropped on the node.
func (d *Devices) pullNodeSpansFrom(ctx context.Context, m *Machine, peer *rpc.Peer, version string) {
	tag := d.nodeMachine(m.cfg.ID)
	for range nodeSpansCalls {
		callStart := d.nodeSpans.clock()
		cctx, cancel := context.WithTimeout(ctx, nodeSpansWait)
		var got proto.RelaySpans
		err := peer.Call(cctx, proto.MethodTelemetrySpans, struct{}{}, &got)
		cancel()
		outcome := pullOutcome(len(got.Spans), err)
		telemetry.RelayPull(outcome)
		if err != nil {
			if n, say := d.nodeSpans.pullFailed(m.cfg.ID, d.nodeSpans.clock()); say {
				// WARN: a failed pull is no error report of its own (errreport goes by the stated level)
				d.logf("WARN [%s] node spans: the pull got %s: %v (%d failed since this was last said)", m.cfg.ID, outcome, err, n)
			}
			return // asked again next round
		}
		d.nodeSpans.notePulled(m.cfg.ID, peer, callStart)
		spans, over := got.Spans, 0
		if len(spans) > proto.RelaySpansMost {
			spans, over = spans[:proto.RelaySpansMost], len(spans)-proto.RelaySpansMost
		}
		now := d.nodeSpans.clock()
		kept, unhanded, throttled := d.nodeSpans.take(m.cfg.ID, spans, now)
		exported := telemetry.NodeSpans(kept, version, tag)
		t := nodeSpansTally{exported: exported, broke: len(kept) - exported, unhanded: unhanded, throttled: throttled,
			onNode: max(0, got.Dropped) + over}
		if sum, ok := d.nodeSpans.tell(m.cfg.ID, t, now); ok {
			d.logf("[%s] node spans in the last %s: %d exported, %d broke the rules, %d of no trace handed to it, "+
				"%d over the limits, %d dropped on the node", m.cfg.ID, now.Sub(sum.since).Round(time.Second), sum.exported,
				sum.broke, sum.unhanded, sum.throttled, sum.onNode)
		}
		if len(got.Spans) < proto.RelaySpansMost {
			return
		}
	}
}

// nodeMachine is machine's tag on the spans pulled from it (telemetry.NodeMachine): an HMAC under a key derived from
// this manager's own secret.key for that alone (nodeMachineKeyInfo), kept only in memory, never stored, sent or
// logged. A new secret.key (a rotation) gives every computer a new tag. Without a key the spans leave untagged.
func (d *Devices) nodeMachine(machine string) telemetry.NodeMachine {
	r := &d.nodeSpans
	r.keyOnce.Do(func() {
		key, err := d.shareSecretBox().Derive(nodeMachineKeyInfo, 32)
		if err != nil {
			d.logf("node spans: no key to tag their computers with, they leave untagged: %v", err)
			return
		}
		r.key = key
	})
	return telemetry.NodeMachineOf(r.key, machine)
}
