package views

import (
	"time"

	"github.com/nwverse/persona/server/internal/wireids"
)

// The views' test hooks (#23800): what only the root's integration tests take of the views' state, which they seed
// and read through the Service. Each goes when the last test that uses it moves into the component.

// SetTimelineImportanceChat makes the timeline's importance judge ask m instead of its purpose's model (nil: the
// purpose's again; timeline_importance.go).
func (c *Component) SetTimelineImportanceChat(m timelineImportanceChatModel) {
	c.timelineImportanceChat = m
}

// WaitTimelineImportance waits until the importance judge's jobs have finished.
func (c *Component) WaitTimelineImportance() { c.timelineImportanceWorkers.wg.Wait() }

// TimelineImportanceInCooldown: the importance judge holds (machine, session) back at now after a failed call.
func (c *Component) TimelineImportanceInCooldown(machine wireids.MachineID, session wireids.SessionID, now time.Time) bool {
	return c.timelineImportanceWorkers.inCooldown(machine, session, now)
}

// PageEventWaiting is whether ui's invalidation waits to be told, and when ui was last told (pages_events.go).
func (c *Component) PageEventWaiting(ui string) (waiting bool, last time.Time) {
	e := &c.pages.events
	e.mu.Lock()
	defer e.mu.Unlock()
	_, waiting = e.queue.pending[ui]
	return waiting, e.queue.last[ui]
}

// PageRefreshOf is page id's refresh while one runs (pages_watch_ui.go): its state, when its routine started, and
// whether its turn is watched.
func (c *Component) PageRefreshOf(id string) (state string, startAt time.Time, watching, ok bool) {
	rs := &c.pages.events.refresh
	rs.mu.Lock()
	defer rs.mu.Unlock()
	e := rs.active[id]
	if e == nil {
		return "", time.Time{}, false, false
	}
	return e.state, e.startAt, e.watching, true
}

// PagesPreempted counts the tap deliveries that would have interrupted a turn (pages_actions.go: it must stay 0).
func (c *Component) PagesPreempted() int64 { return c.pages.preempted.Load() }

// ViewEventsWaiting counts the card notifications waiting to be coalesced (views.go).
func (c *Component) ViewEventsWaiting() int {
	c.viewEvents.mu.Lock()
	defer c.viewEvents.mu.Unlock()
	return len(c.viewEvents.pending)
}

// ViewMemoConversations counts the conversations whose cards the feed snapshot's memo holds (views.go).
func (c *Component) ViewMemoConversations() int {
	c.viewMemo.mu.Lock()
	defer c.viewMemo.mu.Unlock()
	return len(c.viewMemo.index)
}

// ViewActionWaits are the card actions' retry waits (view_actions.go): the tick, which the root's wake-up test
// lengthens so only a wake-up retries, and the give-up age, which its expiry tests date their actions past.
func ViewActionWaits() (tick, giveUp *time.Duration) { return &viewActionTick, &viewActionGiveUp }
