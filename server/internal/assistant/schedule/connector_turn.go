package schedule

import "context"

// InteractiveConnectorTurn requires a fresh owner attestation even when the
// conversation already has an interactive turn cached for card placement.
// A cached refusal still applies to this call.
func (c *Component) InteractiveConnectorTurn(ctx context.Context, machine, session string) bool {
	if kept, ok := ctx.Value(latestTurnCtxKey{}).(keptLatestTurn); ok && kept.machine == machine && kept.session == session && kept.turn.prov != TurnInteractive {
		return false
	}
	scheduled, err := c.scheduledSession(ctx, session)
	return err == nil && !scheduled && c.VerifiedOwnerTurn(ctx, machine, session)
}
