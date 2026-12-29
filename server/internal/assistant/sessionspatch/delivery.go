package sessionspatch

import (
	"github.com/nwverse/persona/server/internal/assistant/archiveread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Readiness classifies how much of a machine's physical session list the
// current connection has supplied. The zero value is SourceUnready().
type Readiness struct {
	listed   bool
	complete bool
}

// SourceUnready means the current connection has not yet supplied a live
// session snapshot (offline, in warm/reload grace, or awaiting its first list).
func SourceUnready() Readiness { return Readiness{} }

// SourcePartial means the current live connection has supplied a real snapshot
// whose completeness is still false (for example, an unlisted external runtime
// or unavailable Codex home).
func SourcePartial() Readiness { return Readiness{listed: true} }

// SourceComplete means the current live connection has supplied a complete
// snapshot eligible for full convergence and incremental patches.
func SourceComplete() Readiness { return Readiness{listed: true, complete: true} }

// SourceReadiness constructs a Readiness from its live-listed and full-complete
// flags. Complete implies listed so (unlisted, complete) is unrepresentable.
func SourceReadiness(listed, complete bool) Readiness {
	if complete {
		return SourceComplete()
	}
	if listed {
		return SourcePartial()
	}
	return SourceUnready()
}

type source struct {
	generation *byte
	segments   map[string]*byte
	complete   bool
	incomplete bool
}

// Delivery is a single snapshot on the manager's current node connection.
// The caller serializes history access through the final write to the Hub.
type Delivery struct {
	history *History
	machine string
	next    source
	refresh bool
}

// Delivery rejects unready snapshots on a replacement connection so retained
// pre-reconnect rows never clear the Hub's unknown states. When allowIncomplete
// is true (the Hub advertised IncompleteSessions), a live partial snapshot
// still delivers as a non-pruning whole list so healthy runtimes and new
// sessions keep syncing, while leaving full convergence pending until a
// complete snapshot arrives. When allowIncomplete is false (an older Hub that
// replaces its whole list on EventFleetSessions and prunes omitted IDs on
// EventFleetSessionsPatch), any live partial snapshot (reconnect, same-generation
// degradation, or post-reset) is rejected fail-closed and Incomplete is never sent.
func (h *History) Delivery(machine string, generation *byte, readiness Readiness, segments map[string]*byte, allowIncomplete bool) (Delivery, bool) {
	prior, published := h.sources[machine]
	changed := published && prior.generation != generation
	if changed && !readiness.listed {
		return Delivery{}, false
	}
	if !allowIncomplete && readiness.listed && !readiness.complete {
		return Delivery{}, false
	}
	// Logical roots can remain on the same connection (or have none)
	// while one of their contributing machines reconnects. A partial or
	// offline contributor must not prevent other sources from publishing.
	refresh := changed || published && readiness.complete && !prior.complete
	for id, version := range segments {
		if last, ok := prior.segments[id]; !ok || last != version {
			refresh = true
			break
		}
	}
	var nextComplete, nextIncomplete bool
	if allowIncomplete {
		nextComplete = readiness.complete
		nextIncomplete = readiness.listed && !readiness.complete
		if !changed && published && !readiness.listed {
			// Same connection became unready/offline: retain its last wire
			// completeness so an unchanged retained snapshot stays suppressed
			// instead of overwriting Hub's unknown states.
			nextComplete = prior.complete
			nextIncomplete = prior.incomplete
		}
	} else {
		nextComplete = readiness.complete || prior.complete
	}
	next := source{
		generation: generation,
		complete:   nextComplete,
		incomplete: nextIncomplete,
		segments:   segments,
	}
	return Delivery{history: h, machine: machine, next: next, refresh: refresh}, true
}

// DeliveryState is Delivery with raw listed/complete flags from a snapshot read.
func (h *History) DeliveryState(machine string, generation *byte, listed, complete bool, segments map[string]*byte, allowIncomplete bool) (Delivery, bool) {
	return h.Delivery(machine, generation, SourceReadiness(listed, complete), segments, allowIncomplete)
}

// Incomplete reports whether this delivery must be sent with Incomplete: true
// so the Hub merges listed rows without evicting previously known sessions.
func (d Delivery) Incomplete() bool { return d.next.incomplete }

// Prepare attaches this delivery's wire completeness and prepares the next
// fleet.sessions or fleet.sessions_patch payload.
func (d Delivery) Prepare(msg assistantwire.FleetSessions, patches bool) (string, rpc.Marshaled) {
	msg.Incomplete = d.next.incomplete
	return d.history.Prepare(msg, patches)
}

// PrepareDirty attaches this delivery's wire completeness and prepares a
// fleet.sessions_patch by encoding only dirty and newly added rows when safe.
func (d Delivery) PrepareDirty(msg assistantwire.FleetSessions, patches bool, dirty map[string]struct{}) (string, rpc.Marshaled) {
	msg.Incomplete = d.next.incomplete
	return d.history.PrepareDirty(msg, patches, dirty)
}

// TellArchived sends this delivery's fleet.archived snapshot carrying its wire
// completeness flag.
func (d Delivery) TellArchived(part archiveread.Part, hide map[[2]string]bool, attach func(string, []proto.Session), tell func(string, any) error) bool {
	return d.TellArchivedPatch(part, hide, false, attach, tell)
}

// TellArchivedPatch sends this delivery's archived rows, using incremental
// EventFleetArchivedPatch when patch is true and the delivery is complete.
func (d Delivery) TellArchivedPatch(part archiveread.Part, hide map[[2]string]bool, patch bool, attach func(string, []proto.Session), tell func(string, any) error) bool {
	return d.history.tellArchived(d.machine, part, hide, d.next.incomplete, patch, attach, tell)
}

// Begin rejects a snapshot crossing connections without consuming the refresh.
func (d Delivery) Begin(current *byte) bool {
	if d.next.generation != current {
		return false
	}
	if d.refresh {
		d.forget()
	}
	return true
}

func (d Delivery) forget() {
	d.history.Forget(d.machine)
	delete(d.history.archived, d.machine)
}

// Finish commits the source only after the archive and primary sends
// succeed. If either failed, retry both with a complete snapshot.
func (d Delivery) Finish(ok bool) {
	if !ok {
		d.forget()
		return
	}
	if d.history.sources == nil {
		d.history.sources = make(map[string]source)
	}
	d.history.sources[d.machine] = d.next
}
