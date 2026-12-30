package knowledge

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/i18n"
)

// kbHistoryPoll is how often the import's loop looks for something to run.
const kbHistoryPoll = time.Minute

// kbHistoryShared is the import's part of the Service: what the loop is woken by. The standard
// extension chooses the sources for each round.
type kbHistoryShared struct {
	wake    chan struct{}
	jobWake chan string
}

// ---- the Service's side ----

func (c *Component) kbHistoryInit() {
	c.kb.history.jobWake = make(chan string, 64)
	c.kb.history.wake = make(chan struct{}, 1)
}

// HistoryWake has the loop look again now (a plan was approved, STOP removed).
func (c *Component) HistoryWake() {
	select {
	case c.kb.history.wake <- struct{}{}:
	default:
	}
}

// historyLoop runs the import while ctx lasts, looking every minute (at once when woken). Without the knowledge-history
// module there is no import and it returns at once.
func (c *Component) historyLoop(ctx context.Context) {
	if c.kb.dir == "" || c.dispatch == nil {
		return
	}
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.kb.history.wake:
		}
		c.guarded(ctx, func() { c.kbHistoryRound(ctx) })
		t.Reset(kbHistoryPoll)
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
	if c.historyHost == nil || ctx.Err() != nil {
		return
	}
	work, done, slot, err := c.historyHost(ctx)
	if errors.Is(err, extmgr.ErrNoProvider) {
		return
	}
	if err != nil {
		var reason *i18n.Message
		if errors.As(err, &reason) {
			err = c.dispatch(ctx, nil, err)
		}
	} else {
		defer done()
		err = c.dispatch(work, slot, nil)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		c.host.Logf("kb history: %v", err)
	}
}
