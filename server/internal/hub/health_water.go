package hub

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"

	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (h *Hub) notifyHealthWater(owner string, n assistantwire.Notification) (*pushOutcome, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	defaultOwner, err := h.defaultOwnerOrErr(ctx)
	if err != nil {
		return nil, err
	}
	if owner != defaultOwner {
		return nil, errors.New("only the default manager may send a water reminder")
	}
	if err := pushburst.ValidateHealthWater(n); err != nil {
		return nil, err
	}
	// Only a hello publishing the modules marker makes the switch authoritative; without it (older manager or no
	// hello yet) the handshake rule treats modules as on, so legacy reminders still deliver.
	if s := h.defaultModuleState(); s.SwitchKnown() && !s.SwitchAllowed("health", assistantwire.CapabilityPhoneHealth) {
		return &pushOutcome{dropped: pushburst.DropReasonModuleDisabled}, nil
	}
	build := func(i18n.Lang) map[string]any { return pushburst.HealthWaterPayload(n) }
	// Match /notify: input preferences, muted managers and phone/desktop presence; no quiet hours.
	wants := alertWanted((pushWants{Kind: "input"}).fn(), h.desktopOnline())
	policy := pushPolicy{kind: assistantwire.NotifyHealthWater, level: assistantwire.LevelP1, manager: owner, notificationID: n.ID, title: n.Title, body: n.Body, gateClass: assistantwire.PushGateSubscribed}
	selected, reachable, held, tracker, burstRes := h.push.sendFromPolicyTracked(owner, policy, build, pushburst.HealthWaterCollapse, wants, quietNone, nil, nil, true, h.pushZeroAccepted)
	out := h.finishNotify(owner, kindAlert, build, wants, quietNone, selected, reachable, held, tracker, burstRes, pushapp.CardLog{}, alertScope{})
	return &out, nil
}
