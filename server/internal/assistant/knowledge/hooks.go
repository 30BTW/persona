package knowledge

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// What the root package's integration tests reach inside the knowledge base with: the kb_*_test.go files that still
// run it through the whole Service (the bus, the iMessage and recording modules, the history import's tools) set and
// read its state through these. The component's own tests do not use them. Each goes when the tests that use it move
// into this package (#22547); none is for production code.

// RunRound does what a round of the loop starts, every lane once, one after another on this goroutine (the loop runs
// each in its own).
func (c *Component) RunRound(ctx context.Context, e *kb.Engine) {
	lanes := c.LaneSet(&Rounds{})
	if !c.kbPrepare(ctx, e) {
		return
	}
	for _, l := range lanes.lanes {
		c.RunLane(ctx, e, l)
	}
}

// RunLaneNamed runs the lane called name once, as a round does (RunLane); false when there is no such lane.
func (c *Component) RunLaneNamed(ctx context.Context, e *kb.Engine, name string) bool {
	for _, l := range c.LaneSet(&Rounds{}).lanes {
		if l.name == name {
			c.RunLane(ctx, e, l)
			return true
		}
	}
	return false
}

// RunLaneSteps runs the steps of the lanes called names (every lane's when none) once each, without a round's
// bookkeeping.
func (c *Component) RunLaneSteps(ctx context.Context, e *kb.Engine, names ...string) {
	for _, l := range c.LaneSet(&Rounds{}).lanes {
		if len(names) == 0 || slices.Contains(names, l.name) {
			l.run(ctx, e)
		}
	}
}

// SetArchivedAt records connector's archive as last asked at at: the zero time makes it due at the next round.
func (c *Component) SetArchivedAt(connector string, at time.Time) {
	c.kb.mu.Lock()
	defer c.kb.mu.Unlock()
	if c.kb.archivedAt == nil {
		c.kb.archivedAt = map[string]time.Time{}
	}
	c.kb.archivedAt[connector] = at
}

// QueueWaiting has turns wait for the knowledge base to open, as AgentTurn queues them while it cannot.
func (c *Component) QueueWaiting(turns ...assistantwire.KBAgentTurn) {
	c.kb.mu.Lock()
	defer c.kb.mu.Unlock()
	c.kb.waiting = turns
}

// Kicked: a kick is waiting for the loop.
func (c *Component) Kicked() bool { return len(c.kb.kick) > 0 }

// UseOpened has e be the open knowledge base, opened with set, without opening it.
func (c *Component) UseOpened(e *kb.Engine, set assistantwire.KBSettings) {
	c.kb.cur.Store(&Opened{eng: e, set: set})
}

// ForgetSelection drops the choice of what is brought in read last, and the last failed read: the next one reads
// the database again.
func (c *Component) ForgetSelection() {
	c.kb.selection.cur.Store(nil)
	c.kb.selection.failedAt.Store(0)
}

// RetrySelection forgets the last failed read of the choice of what is brought in: the next one may read again.
func (c *Component) RetrySelection() { c.kb.selection.failedAt.Store(0) }

// AgeSelection makes the choice read last d older than it is.
func (c *Component) AgeSelection(d time.Duration) {
	if cur := c.kb.selection.cur.Load(); cur != nil {
		c.kb.selection.cur.Store(&SelectionCached{sel: cur.sel, at: cur.at.Add(-d)})
	}
}

// SourceReadErrors are what a read of connector id's chats, of their media and of its items through the hub return
// before asking it: kb.ErrReadOnly each while the knowledge base is read-only.
func (c *Component) SourceReadErrors(ctx context.Context, id string) (changes, media, items error) {
	b := BusArchive{s: c, id: id}
	_, _, _, changes = b.Changes(ctx, "", 1)
	_, media = busArchiveMedia{b}.ArchiveMedia(ctx, "")
	_, items = BusItems{s: c, id: id}.Items(ctx)
	return changes, media, items
}

// NewConnectorSource is connector's chats as Ingest takes them, from its archive source id (the connector's own id
// when it has one source), without attachments.
func NewConnectorSource(id, connector string) ConnectorSource {
	return ConnectorSource{id: id, connector: connector}
}

// ForgetLark has the Lark minutes import due at the next round, its interval not waited out.
func (r *Rounds) ForgetLark() { r.lark = time.Time{} }
