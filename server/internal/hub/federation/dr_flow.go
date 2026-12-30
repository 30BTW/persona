package federation

import (
	"context"
)

// DRBook is the disaster-recovery state the federation flow reads and mutates.
// The hub gateway owns the concrete book (admin DR HTTP endpoints share it);
// federation only drives its named operations.
type DRBook interface {
	SelfFenced() bool
	Quarantined() bool
	Instance() string
	KnownInstance(hubID string) string
	RememberInstance(hubID, instance string)
	EnterSelfFence(ctx context.Context, store any, localTerm, observedTerm int64, observedFrom, reason string, logf func(string, ...any)) bool
}

// drSelfFenced reports the persistent STONITH self-fence state owned by this
// component. A nil book (tests that construct a bare peer) reads as false.
func (h *peer) drSelfFenced() bool {
	return h.dr != nil && h.dr.SelfFenced()
}

// DRInstance returns the local DR instance id.
func (h *peer) DRInstance() string { return h.drInstance() }

func (h *peer) drInstance() string {
	if h.dr == nil {
		return ""
	}
	return h.dr.Instance()
}

// DRCenterInstance is this hub's own instance when it is the center; otherwise
// the center's instance from its newest record or the remembered hello.
func (h *peer) DRCenterInstance() string {
	if h.isCenter() {
		return h.drInstance()
	}
	center := h.CenterID()
	if rec := h.RecordOf(center); rec != nil && rec.Instance != "" {
		return rec.Instance
	}
	if h.dr == nil {
		return ""
	}
	return h.dr.KnownInstance(center)
}

func (h *peer) rememberDRCenterInstance(hubID, instance string) {
	if h.dr != nil {
		h.dr.RememberInstance(hubID, instance)
	}
}

// enterDRSelfFence persists the fence, closes peer links and runs the host's
// process-wide effects. The order is the one the root flow had before the
// state moved in: state persist, link fence, then host effects.
func (h *peer) enterDRSelfFence(ctx context.Context, localTerm, observedTerm int64, observedFrom, reason string) {
	if h.dr == nil || !h.dr.EnterSelfFence(ctx, h.Host.RawStore(), localTerm, observedTerm, observedFrom, reason, h.logf) {
		return
	}
	h.FencePeerLinks()
	h.Host.OnSelfFenced()
}

// CheckDRPeerHello evaluates a hello from a peer while this hub is not yet
// fenced. A self-fence decision is acted on immediately and returned as
// ErrDRSelfFenced so the link is refused.
func (h *peer) CheckDRPeerHello(peerHubID string, hello Hello) error {
	if h.drSelfFenced() {
		return ErrDRSelfFenced
	}
	res := EvaluateDRFence(h.hubID(), h.drInstance(), h.Group(), false, peerHubID, string(hello.Center), hello.Term, hello.Instance)
	if res.Action() == DRFenceSelfFence {
		h.enterDRSelfFence(context.Background(), res.LocalTerm(), res.ObservedTerm(), res.ObservedFrom(), res.Reason())
		return ErrDRSelfFenced
	}
	return nil
}

// ApplyDRPeerHello evaluates and applies a peer hello: self-fence, clean
// demotion or same-instance term adoption.
func (h *peer) ApplyDRPeerHello(l *Link) error {
	if h.drSelfFenced() {
		return ErrDRSelfFenced
	}
	if l == nil {
		return nil
	}
	if l.Info.Center != "" && l.Info.Instance != "" {
		h.rememberDRCenterInstance(string(l.Info.Center), l.Info.Instance)
	}
	res := EvaluateDRFence(h.hubID(), h.drInstance(), h.Group(), h.drSelfFenced(), l.HubID, string(l.Info.Center), l.Info.Term, l.Info.Instance)
	switch res.Action() {
	case DRFenceSelfFence:
		h.enterDRSelfFence(context.Background(), res.LocalTerm(), res.ObservedTerm(), res.ObservedFrom(), res.Reason())
		return ErrDRSelfFenced
	case DRFenceDemote, DRFenceAdopt:
		h.AdoptPeerGroupInstance(l, Group{Center: string(l.Info.Center), Term: l.Info.Term}, l.Info.Instance, "peer hello from "+shortID(l.HubID))
	}
	return nil
}
