package federation

import (
	"context"
	"time"
)

// CredsHandoverRetryEvery bounds how often a member retries handing its device
// credentials to a center that just became reachable; tests shorten it.
var CredsHandoverRetryEvery = 30 * time.Second

// HandOverCredentials hands this member's device credentials to the reachable
// center once per group term. The decision, generation guard and retry timer
// are owned here; the token store comes from the hub core.
func (h *peer) HandOverCredentials() {
	if h.drQuarantined() {
		return
	}
	cs := h.centerStore()
	if cs == nil {
		return
	}
	g, parent, running := h.HandoverTarget()
	if !running || parent == nil || parent.Err() != nil || g.Center == "" ||
		g.Center == h.hubID() || !h.Host.View().Reachable(g.Center) {
		return
	}

	h.handoverMu.Lock()
	if h.handedTo == g {
		h.handoverMu.Unlock()
		return
	}
	h.handedTo = g
	gen := h.handoverGen
	h.stopHandoverRetryLocked()
	h.handoverMu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(parent, 20*time.Second)
		defer cancel()
		list, err := cs.AppTokens(ctx)
		if err == nil && len(list) > 0 {
			var res struct {
				Added int `json:"added"`
			}
			err = h.MeshCall(ctx, g.Center, "creds.import", map[string]any{"tokens": list}, &res)
			if err == nil {
				h.logf("mesh: handed %d device credentials to the center (%d new there)", len(list), res.Added)
			}
		}
		if err != nil {
			h.handoverMu.Lock()
			if h.handedTo == g {
				h.handedTo = Group{}
				if stillRunning := h.Running(); stillRunning && h.handoverGen == gen && parent.Err() == nil {
					h.handoverRetry = time.AfterFunc(CredsHandoverRetryEvery, h.HandOverCredentials)
				}
			}
			h.handoverMu.Unlock()
			h.logf("mesh: hand the device credentials to the center: %v", err)
		}
	}()
}

func (h *peer) stopHandoverRetry() {
	h.handoverMu.Lock()
	defer h.handoverMu.Unlock()
	h.stopHandoverRetryLocked()
}

func (h *peer) stopHandoverRetryLocked() {
	if h.handoverRetry != nil {
		h.handoverRetry.Stop()
		h.handoverRetry = nil
	}
}

// OnGroupChanged applies the center-change flow: host app/device effects,
// reset of the credential handover, identity and topology publish/rebuild.
func (h *peer) OnGroupChanged(oldCenter, newCenter string) {
	h.Host.CenterChangedEffects(oldCenter, newCenter)

	h.handoverMu.Lock()
	h.handedTo = Group{}
	h.stopHandoverRetryLocked()
	h.handoverMu.Unlock()

	h.ForgetIdentities()
	h.MeshPublish(true)
	h.Host.MeshRebuild()
	h.Host.SendLinkEndpoints()
	h.Host.AssistantUpdated()
}

func (h *peer) drQuarantined() bool {
	return h.dr != nil && h.dr.Quarantined()
}
