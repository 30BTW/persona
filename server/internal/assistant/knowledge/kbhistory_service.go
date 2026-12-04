package knowledge

import (
	"context"
	"errors"
	"time"
)

// kbHistoryPoll is how often the import's loop looks for something to run (the module's kbhistory.Poll).
const kbHistoryPoll = time.Minute

// kbHistoryShared is the import's part of the Service: what the loop is woken by. The import itself is the
// knowledge-history module's (knowledge_ui.go).
type kbHistoryShared struct {
	wake chan struct{}
}

// ---- the Service's side ----

func (c *Component) kbHistoryInit() {
	c.kb.history.wake = make(chan struct{}, 1)
}

// HistoryWake has the loop look again now (a plan was approved, STOP removed).
func (c *Component) HistoryWake() {
	select {
	case c.kb.history.wake <- struct{}{}:
	default:
	}
}

// HistoryLoop runs the import while ctx lasts, looking every minute (at once when woken). Without the knowledge-history
// module there is no import and it returns at once.
func (c *Component) HistoryLoop(ctx context.Context) {
	if c.kb.dir == "" || c.host.UI() == nil {
		return
	}
	t := time.NewTicker(kbHistoryPoll)
	defer t.Stop()
	for {
		c.guarded(ctx, func() { c.kbHistoryRound(ctx) })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.kb.history.wake:
		}
	}
}

// kbHistoryRound runs what is runnable now, if anything: only while connected, not a mesh member's standby, the
// knowledge base writable and kb.history enabled.
func (c *Component) kbHistoryRound(ctx context.Context) {
	if !c.Connected() || c.host.Hello(ctx).Assistant.Standby || !c.Writable(ctx) {
		return
	}
	if set := c.Settings(ctx); set == nil || !set.History.On() {
		return
	}
	e, err := c.Get(ctx)
	if err != nil || e.Store.ReadOnly() {
		return
	}
	if err := c.host.UI().RunOnce(ctx, e.Store.Dir); err != nil && !errors.Is(err, context.Canceled) {
		c.host.Logf("kb history: %v", err)
	}
}
