// Persona: layer application

package approvaldurable

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// pause preserves the remaining decision time and publishes the actual
// cumulative-pause deadline. Repeated questions while paused change neither.
// Callers must pass the active FleetTx from ClarifyPort.WithFleet.
func (f ClarifyFlow) pause(p ClarifyPort, _ FleetTx, card ClarifyCard) bool {
	budget := p.PauseBudget()
	a := card.Prepared()
	expiry, ok := a.PauseLocked(card.IxPtr().ExpiresAt, time.Now(), budget)
	if !ok {
		return false
	}
	card.IxPtr().ExpiresAt = expiry
	f.armPauseBudget(p, card, budget)
	return true
}

func (f ClarifyFlow) armPauseBudget(p ClarifyPort, card ClarifyCard, budget time.Duration) {
	card.Prepared().ArmPauseBudgetLocked(budget, func() {
		p.EndPreparedIf(card, "expired", "", "", func(a *Prepared) bool {
			return a.Paused && a.PausedTotal+max(0, time.Since(a.PauseStarted)) >= budget
		})
	})
}

// resume is called when the turn covering every accepted question has
// committed its answer (and every required channel run has finished). A stale
// timer callback cannot resume a new pause. The returned card tells clients the
// resumed decision deadline without another arrival or push. Callers must pass
// the active FleetTx from ClarifyPort.WithFleet.
func (f ClarifyFlow) resume(p ClarifyPort, tx FleetTx, card ClarifyCard) (proto.Interaction, bool) {
	if card.Claimed() || !tx.CardCurrent(card) {
		return proto.Interaction{}, false
	}
	deadline, ok := card.Prepared().ResumeLocked(time.Now(), func(gen uint64) {
		f.ExpirePreparedGen(p, card, gen)
	})
	if !ok {
		return proto.Interaction{}, false
	}
	card.IxPtr().ExpiresAt = deadline
	return *card.IxPtr(), true
}
