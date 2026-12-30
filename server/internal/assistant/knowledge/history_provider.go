package knowledge

import (
	"context"

	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/knowledgeuihost"
)

// HistoryProvider resolves the verified installation serving this manager.
type HistoryProvider interface {
	BuiltinInstallation(context.Context, string) (extmgr.Installation, error)
}

// BindHistory supplies one process-bound lease per user request or import.
// The archive and checkpoint readers do not need an installation.
func (c *Component) BindHistory(bind func(context.Context) (context.Context, context.CancelFunc, knowledgeuihost.Installation, error)) {
	c.historyHost = bind
}

func (c *Component) bindImporter(h HistoryProvider) {
	if h == nil || c.controls == nil {
		c.historyHost = nil
		return
	}
	c.BindHistory(func(ctx context.Context) (context.Context, context.CancelFunc, knowledgeuihost.Installation, error) {
		const id = knowledgeuihost.ModuleID
		slot, err := h.BuiltinInstallation(ctx, id)
		if err != nil {
			return nil, nil, nil, err
		}
		work, done, err := slot.BindAPI(ctx, id)
		return work, done, slot, err
	})
}

func (c *Component) HistoryAvailable(ctx context.Context) bool {
	_, done, _, ok := c.historyRun(ctx)
	if ok {
		done()
	}
	return ok
}

func (c *Component) historyRun(ctx context.Context) (context.Context, context.CancelFunc, knowledgeuihost.Installation, bool) {
	if c.historyHost == nil || ctx.Err() != nil {
		return nil, nil, nil, false
	}
	work, done, slot, err := c.historyHost(ctx)
	return work, done, slot, err == nil
}
