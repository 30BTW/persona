package convswitch

import "context"

// Start is the production entry for an owner-confirmed bulk switch. Unlike the integration-only ExecuteSwitches
// hook, migration and other production callers use this narrow method; the durable batch and before-images are the
// same native ones used by the HTTP route.
func (c *Component) Start(ctx context.Context, a ConversationsSwitchArgs, resolve Resolver) (ConversationSwitchReport, error) {
	if err := a.validate(false); err != nil {
		return ConversationSwitchReport{}, err
	}
	if err := c.normalizeMachines(ctx, &a); err != nil {
		return ConversationSwitchReport{}, err
	}
	report, _, err := c.executeConversationSwitches(ctx, a, "", resolve, nil)
	return report, err
}

// Preview plans a switch without submitting or advancing a durable batch.
func (c *Component) Preview(ctx context.Context, a ConversationsSwitchArgs, resolve Resolver) (ConversationSwitchReport, error) {
	a.Preview = true
	if err := a.validate(false); err != nil {
		return ConversationSwitchReport{}, err
	}
	if err := c.normalizeMachines(ctx, &a); err != nil {
		return ConversationSwitchReport{}, err
	}
	return c.previewConversationSwitches(ctx, a, resolve)
}

// Restore submits the native reverse batch for one original switch batch. The caller persists the original id before
// invoking it and may retry through the same native restore path.
func (c *Component) Restore(ctx context.Context, batchID string, resolve Resolver) (ConversationSwitchReport, error) {
	a := ConversationsSwitchArgs{RestoreBatchID: batchID}
	if err := a.validate(false); err != nil {
		return ConversationSwitchReport{}, err
	}
	report, _, err := c.executeConversationSwitches(ctx, a, "", resolve, nil)
	return report, err
}

// Status reconciles one native batch, advancing its queued work through the same production book as the HTTP status
// route. It is not used by read-only preflight.
func (c *Component) Status(ctx context.Context, batchID string) (ConversationSwitchReport, error) {
	return c.conversationSwitchStatus(ctx, batchID, nil)
}
