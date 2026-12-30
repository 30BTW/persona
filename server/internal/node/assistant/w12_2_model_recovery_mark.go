package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// W122ModelSession is the portable projection of sessionState the model
// recovery marker and return decisions read. It has no exported fields: the
// root adapter builds it and the accessors expose the values.
type W122ModelSession struct {
	found             bool
	launcher          string
	modelFromRecovery bool
	recovery          *proto.ModelRecovery
}

// W122NewModelSession builds a session projection.
func W122NewModelSession(found bool, launcher string, modelFromRecovery bool, recovery *proto.ModelRecovery) W122ModelSession {
	return W122ModelSession{
		found:             found,
		launcher:          launcher,
		modelFromRecovery: modelFromRecovery,
		recovery:          recovery,
	}
}

func (s W122ModelSession) Found() bool                    { return s.found }
func (s W122ModelSession) Launcher() string               { return s.launcher }
func (s W122ModelSession) ModelFromRecovery() bool        { return s.modelFromRecovery }
func (s W122ModelSession) Recovery() *proto.ModelRecovery { return s.recovery }

// w122RecoveryChoice projects the execution identity stored in a recovery
// marker's choice record.
func w122RecoveryChoice(e modelswitch.Execution, launcher string) *proto.ModelRecoveryChoice {
	return &proto.ModelRecoveryChoice{
		Effort: e.Effort, UseEffort: e.UseEffort, Fingerprint: e.Fingerprint, Launcher: launcher,
	}
}

// w122SwitchDeps is the root state recordRecoverySwitch reads and writes.
type w122SwitchDeps interface {
	W122Protected(id string) bool
	W122ModelRecovery(id string) *proto.ModelRecovery
	W122RecoveryFrom(id string) (modelswitch.Execution, bool)
	W122Put(id string, r *proto.ModelRecovery)
	W122Notify()
}

// W122RecordSwitch builds and stores the switch marker, accumulating the
// chain's models and first failure reason.
func W122RecordSwitch(d w122SwitchDeps, id, launcher, from, probeFrom, to, reason string, resets *time.Time, tried []string, original modelswitch.Execution, hasOriginal bool) {
	if !d.W122Protected(id) {
		return
	}
	prev := d.W122ModelRecovery(id)
	var choice *proto.ModelRecoveryChoice
	if hasOriginal {
		choice = w122RecoveryChoice(original, launcher)
	} else if e, ok := d.W122RecoveryFrom(id); ok {
		choice = w122RecoveryChoice(e, launcher)
	}
	r := assistantrecovery.BuildSwitch(prev, from, probeFrom, to, reason, resets, tried, choice, launcher, time.Now().UTC())
	d.W122Put(id, r)
	d.W122Notify()
}

// w122ExhaustedDeps is the root state recordRecoveryExhausted reads and writes.
type w122ExhaustedDeps interface {
	W122Protected(id string) bool
	W122ModelRecovery(id string) *proto.ModelRecovery
	W122Put(id string, r *proto.ModelRecovery)
	W122Notify()
}

// W122RecordExhausted stores the exhausted marker for a chain whose models all
// failed.
func W122RecordExhausted(d w122ExhaustedDeps, id, reason string, resets *time.Time, tried []string) {
	if !d.W122Protected(id) {
		return
	}
	prev := d.W122ModelRecovery(id)
	r := assistantrecovery.BuildExhausted(prev, reason, resets, tried, time.Now().UTC())
	d.W122Put(id, r)
	d.W122Notify()
}

// w122ClearMarkerDeps is the root state clearModelRecovery reads and writes.
type w122ClearMarkerDeps interface {
	W122ModelRecovery(id string) *proto.ModelRecovery
	W122Put(id string, r *proto.ModelRecovery)
	W122Notify()
}

// W122ClearMarker ends the marker once it is gone.
func W122ClearMarker(d w122ClearMarkerDeps, id string) {
	if d.W122ModelRecovery(id) == nil {
		return
	}
	d.W122Put(id, nil)
	d.W122Notify()
}

// w122ReleaseLockedDeps is the n.mu-held half of releaseModelRecovery.
type w122ReleaseLockedDeps interface {
	W122RecoveryMark(id string) *proto.ModelRecovery
	W122Session(id string) W122ModelSession
	W122ServedAgain(id, launcher, configured string, marker *proto.ModelRecovery)
	W122PutLocked(id string, r *proto.ModelRecovery)
}

// W122ReleaseLocked drops the hold, unavailable keys and marker for a return
// to the configured model. Caller holds n.mu. It reports whether a marker was
// dropped.
func W122ReleaseLocked(d w122ReleaseLockedDeps, id, configured string) bool {
	marker := d.W122RecoveryMark(id)
	if marker == nil {
		if st := d.W122Session(id); st.Found() {
			marker = st.Recovery()
		}
	}
	launcher := ""
	if marker != nil && marker.Choice != nil {
		launcher = marker.Choice.Launcher
	}
	if launcher == "" {
		if st := d.W122Session(id); st.Found() {
			launcher = st.Launcher()
		}
	}
	d.W122ServedAgain(id, launcher, configured, marker)
	if marker == nil {
		return false
	}
	d.W122PutLocked(id, nil)
	return true
}

// w122ReturnDeps is the root state applyModelRecoveryReturn reads and mutates.
type w122ReturnDeps interface {
	w122ClearMarkerDeps
	w122ConfiguredDeps
	W122Protected(id string) bool
	W122Release(id, configured string)
}

// W122ApplyReturn applies the protected conversation's temporary recovery to
// the next ordinary send. It mutates the embedded execution identity in place.
func W122ApplyReturn(d w122ReturnDeps, ctx context.Context, id, askedModel string, e *modelswitch.Execution, holdExpired bool) {
	if e.NewModelChoice {
		// An explicit choice wins even when it names marker.To. Its old marker and hold are committed only after delivery.
		return
	}
	marker := d.W122ModelRecovery(id)
	if !assistantrecovery.Switched(marker) || !d.W122Protected(id) {
		return
	}
	if askedModel != marker.From && askedModel != marker.To {
		// Compatibility for callers that do not carry full-choice provenance. End the old marker without rewriting the request.
		W122ClearMarker(d, id)
		return
	}
	now := time.Now()
	natural := assistantrecovery.NaturalExpiry(askedModel, e.Model, marker.From, holdExpired, marker.At, now, assistantrecovery.RefusalSticky)
	confirmed := assistantrecovery.ConfirmedReturn(marker.Returning, marker.ResetsAt, now)
	probeAvailable := false
	if !confirmed && !natural {
		probeAvailable = W122ReturnToConfigured(d, ctx, id, now)
	}
	// The two-hour sticky record must still skip a wasted same-model retry. A confirmed recovery/reset releases all
	// recovery bookkeeping; the pure branch order lives in assistantrecovery.DecideReturn.
	dec := assistantrecovery.DecideReturn(askedModel, e.Model, marker.From, marker.To, holdExpired, probeAvailable,
		marker.At, now, assistantrecovery.RefusalSticky, marker.Returning, marker.ResetsAt)
	switch {
	case dec.Restore():
		// Confirmed recovery is stronger than simultaneous natural expiry: release the hold and unavailable record too.
		e.Model = marker.From
		d.W122Release(id, marker.From)
	case dec.Expire():
		e.Model = marker.From
		W122ClearMarker(d, id)
	case dec.ColdSwitch():
		// A cold restart has no hold, but the persisted fallback still applies.
		e.Model = marker.To
		e.PersistedModel = false
		e.FromRecovery = true
	}
}

// w122ConfiguredDeps is the root state configuredModelAvailable reads.
type w122ConfiguredDeps interface {
	W122ModelRecovery(id string) *proto.ModelRecovery
	W122Session(id string) W122ModelSession
	W122Probe(ctx context.Context, launcher, model string) bool
}

// W122ConfiguredAvailable probes the concrete configured model, never session
// state's Model (a recovery send overwrites it with the fallback).
func W122ConfiguredAvailable(d w122ConfiguredDeps, ctx context.Context, id string) bool {
	r := d.W122ModelRecovery(id)
	st := d.W122Session(id)
	probeFrom := assistantrecovery.ProbeFrom(r)
	if !assistantrecovery.Switched(r) || probeFrom == "" || !st.Found() || st.Launcher() == "" {
		return false
	}
	return d.W122Probe(ctx, st.Launcher(), probeFrom)
}

// w122DecorateDeps is the root marker read decorateModelRecovery uses.
type w122DecorateDeps interface {
	W122ModelRecovery(id string) *proto.ModelRecovery
}

// W122Decorate projects the node-owned marker onto the session's fallback
// projection. The runtime's own ModelFallback always wins.
func W122Decorate(d w122DecorateDeps, s *proto.Session) {
	if s == nil || s.ModelFallback != nil {
		return
	}
	r := d.W122ModelRecovery(s.SessionID)
	f := assistantrecovery.DecorateMarker(r)
	if f == nil {
		return
	}
	s.ModelFallback = f
}

// W122ResolvedModel returns the concrete gateway identity of an alias for the
// launcher, or the model itself when the catalog does not resolve it.
func W122ResolvedModel(list proto.LauncherModels, model string) string {
	if r := assistantrecovery.ResolvedDefault(list, model); r != "" {
		return r
	}
	for _, m := range list.Models {
		if m.ID == model && m.Resolved != "" {
			return m.Resolved
		}
	}
	return model
}

// W122RunProbeLoop ticks the recovery probe until ctx is done.
func W122RunProbeLoop(ctx context.Context, every time.Duration, probe func(context.Context)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			probe(ctx)
		}
	}
}

// w122ModelReadDeps reads the live marker map and hydrated session state.
type w122ModelReadDeps interface {
	W122Lock()
	W122Unlock()
	W122RecoveryMark(id string) *proto.ModelRecovery
	W122StateRecovery(id string) *proto.ModelRecovery
}

// W122ModelRecoveryRead returns the live marker, or the persisted one after a
// restart when the map entry is absent.
func W122ModelRecoveryRead(d w122ModelReadDeps, id string) *proto.ModelRecovery {
	d.W122Lock()
	r := d.W122RecoveryMark(id)
	d.W122Unlock()
	if r != nil {
		return r
	}
	return d.W122StateRecovery(id)
}

// w122ReturnDeps is the state returnToConfiguredAt reads.
type w122ReturnConfigDeps interface {
	w122ConfiguredDeps
}

// W122ReturnToConfigured decides whether the next request must run on the
// configured model again.
func W122ReturnToConfigured(d w122ReturnConfigDeps, ctx context.Context, id string, at time.Time) bool {
	r := d.W122ModelRecovery(id)
	if !assistantrecovery.Switched(r) {
		return true
	}
	if r.ResetsAt != nil && at.After(*r.ResetsAt) {
		return true
	}
	if r.Returning {
		return true
	}
	return W122ConfiguredAvailable(d, ctx, id)
}
