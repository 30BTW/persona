package source

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// The events of a conversation: which of them a batch may join, and how a plan of what goes where is written.

const (
	GroupOpenMax      = 10                 // open events a batch may join, independently of done events
	GroupDoneMax      = 6                  // recent done events it may, independently of open events
	GroupDoneFor      = 3 * 24 * time.Hour // how long a done event is still listed; keep whole days so DoneDays matches
	GroupDoneCountMax = 50                 // 50 is a starting value with no supporting measurements; done non-direct-chat events at or above it are not candidates; direct-chat done events are exempt
	groupDMJoinWithin = 2 * time.Hour      // 2 hours is a starting value with no supporting measurements

	kindDM = "dm" // a person wrote to me

	titleByModel = "model" // the grouping model
	titleByRules = "rules" // the connector's fallback grouping
)

// GroupPlan is which messages go to which event, and what each event is: the model's, or the connector's fallback.
type GroupPlan struct {
	model      bool
	candidates []string // the exact candidate ids supplied to group.fallback; empty on a model plan
	events     []Planned
}

// ModelPlan is what the model answered, and RulePlan what the connector did, of the candidates it was given.
func ModelPlan(events ...Planned) *GroupPlan { return &GroupPlan{model: true, events: events} }
func RulePlan(candidates []string, events ...Planned) *GroupPlan {
	return &GroupPlan{candidates: candidates, events: events}
}

func (p *GroupPlan) Events() []Planned { return p.events }

// Planned is one event a batch touches: an existing one or a new one (which may continue a done one).
type Planned struct {
	existing   string // the event's id; "" a new one
	messages   []string
	continues  string
	reopen     *bool // nil means true for a done event; ignored for open and new events
	dmJoined   bool  // at least one fallback-new entry was rewritten into this existing event
	dmAssigned bool  // an ordinary assignment to the same target also contributes the appended thing's rule floor
	// The highest explicit rule tier among those rewritten entries. ruleFloorDefault records that at least one had no
	// explicit tier and still needs Put's fallback-new default; dmJoined distinguishes them from an ordinary append.
	ruleFloor        string
	ruleFloorDefault bool
	// The model's words for it; under the fallback only a new one's title and rule tier (the connector's).
	title, summary, tier, reason string
	responseTier                 assistantwire.InboxResponseTier
	urgent                       bool
	settled                      string // the model says this batch closed the open event: SettledReplied or SettledOver
}

// Plan puts messages into the event id, or into a new one for "".
func Plan(id string, messages ...string) Planned { return Planned{existing: id, messages: messages} }

// Worded gives the event its words, and Ranked its tier.
func (e Planned) Worded(title, summary, reason string) Planned {
	e.title, e.summary, e.reason = title, summary, reason
	return e
}

func (e Planned) Ranked(tier string, response assistantwire.InboxResponseTier, urgent bool) Planned {
	e.tier, e.responseTier, e.urgent = tier, response, urgent
	return e
}

// Continuing has a new event continue the done event id, Reopening says whether a done one opens again, and Settling
// how the batch closed an open one.
func (e Planned) Continuing(id string) Planned   { e.continues = id; return e }
func (e Planned) Reopening(reopen *bool) Planned { e.reopen = reopen; return e }
func (e Planned) Settling(how string) Planned    { e.settled = how; return e }

// With adds a message to the event.
func (e Planned) With(message string) Planned {
	e.messages = append(e.messages, message)
	return e
}

func (e Planned) Event() string      { return e.existing }
func (e Planned) Messages() []string { return e.messages }
func (e Planned) Reopens() *bool     { return e.reopen }

// inConversation says whether the item is an event of the connector's conversation, a topic of it included.
func inConversation(it *record.InboxItem, connectorID, thread string) bool {
	return it.Group != nil && it.Group.Connector == connectorID && inboxreconcile.SameConversation(it.Group.Thread, thread)
}

// GroupEvents are the events of a conversation as the events tool answers: at most GroupOpenMax open ones, then at
// most GroupDoneMax done ones within GroupDoneFor that are not noise. Non-direct-chat done events also have fewer than
// GroupDoneCountMax messages; direct-chat done events have no message-count cap. Each group is newest first and has its
// own quota; query keeps those whose title, summary or meta has it before either cap. Hidden members of merged rows are
// never candidates, nor are quarantined rows and those visibility leaves out: the fresh configuration that let a batch
// be read before its admission.
func (d *Desk) GroupEvents(connectorID, thread, query string, visibility *assistantwire.InboxVisibilityConfig) (out []record.InboxItem) {
	d.aside(func(b *Pass) {
		selected := inboxreconcile.SelectGroupEventCandidates(b.Rows(), query, time.Now().Add(-GroupDoneFor), record.TierNoise, kindDM, GroupDoneCountMax, GroupOpenMax, GroupDoneMax,
			func(it *record.InboxItem) (bool, *time.Time, string, string, int, string) {
				ok := inConversation(it, connectorID, thread) && it.MergedInto == "" && !b.Excluded(it, visibility)
				return ok, it.DoneAt, it.Tier, it.Kind, it.Count, it.Title + "\n" + it.Summary + "\n" + string(it.Meta)
			}, ledger.NewerItem)
		for _, it := range selected {
			out = append(out, it.SourceCopy())
		}
	})
	return out
}

// Grouping is one batch being written: each event of its plan in turn, with whatever the connector is asked in between.
type Grouping struct {
	d       *Desk
	c       assistantwire.InboxSource
	batch   connector.InboxThing
	plan    *GroupPlan
	twinOff bool // the AI twin's switch as the write began
	// waiting are new events whose route is still being decided. They are local to this write, independent of a
	// concurrent source round.
	waiting map[string]ledger.Ref
	saved   []ledger.Ref
}

func (d *Desk) Grouping(c assistantwire.InboxSource, batch connector.InboxThing, plan *GroupPlan, twinOff bool) *Grouping {
	return &Grouping{d: d, c: c, batch: batch, plan: plan, twinOff: twinOff, waiting: map[string]ledger.Ref{}}
}

// Shape fits the plan to the conversation as it is now: what a direct chat continues, and one event for its noise.
func (g *Grouping) Shape() {
	g.d.aside(func(b *Pass) {
		b.joinDMFallback(g.c.ID, g.batch, g.plan)
		b.foldNoise(g.c.ID, g.batch.Thread, g.plan)
	})
}

// joinDMFallback rewrites fallback-new entries in a direct chat into the most recently active supplied candidate.
// UpdatedAt is the latest message activity, never the handling clock. Before foldNoise.
func (b *Pass) joinDMFallback(connectorID string, t connector.InboxThing, plan *GroupPlan) {
	if plan.model || len(plan.candidates) == 0 || !slices.ContainsFunc(plan.events, func(e Planned) bool { return e.existing == "" }) {
		return
	}
	target, ok := inboxreconcile.PickDMFallbackTarget(plan.candidates, nil, t.Kind == kindDM, time.Now().Add(-groupDMJoinWithin),
		func(id string) (*record.InboxItem, bool, bool, time.Time) {
			it := b.Item(id)
			if it == nil {
				return nil, false, false, time.Time{}
			}
			return it, inConversation(it, connectorID, t.Thread), it.Kind == kindDM, it.UpdatedAt
		}, ledger.NewerItem)
	if !ok {
		return
	}
	plan.events = inboxreconcile.JoinDMFallbackEvents(plan.events, target.ID,
		func(e *Planned) string { return e.existing },
		func(e *Planned, id string) { e.existing = id },
		func(dst, src *Planned) { dst.messages = append(dst.messages, src.messages...) },
		func(dst, src *Planned) {
			if src.tier == "" {
				dst.ruleFloorDefault = true
			} else {
				dst.ruleFloor = higherTier(dst.ruleFloor, src.tier)
			}
		},
		func(dst *Planned) { dst.dmAssigned = true },
		func(dst *Planned) {
			dst.continues, dst.reopen = "", nil
			dst.title, dst.summary, dst.tier, dst.reason, dst.responseTier, dst.urgent, dst.dmJoined = "", "", "", "", "", false, true
		})
}

func (b *Pass) foldNoise(connectorID, thread string, plan *GroupPlan) {
	openID := ""
	var open *record.InboxItem
	b.Kept(func(it *record.InboxItem) {
		if it.Group != nil && it.Group.Connector == connectorID && it.Group.Thread == thread && it.Open() && it.Tier == record.TierNoise &&
			(open == nil || ledger.NewerItem(it, open)) {
			open, openID = it, it.ID
		}
	})
	plan.events = inboxreconcile.FoldNoiseEvents(plan.events, openID, record.TierNoise,
		func(e *Planned) string { return e.existing },
		func(e *Planned, id string) { e.existing = id },
		func(e *Planned) { e.continues = "" },
		func(e *Planned) string { return e.tier },
		func(e *Planned) (string, bool) {
			if e.existing != "" {
				if it := b.Item(e.existing); it != nil {
					if e.dmJoined || !it.Open() || e.settled != "" {
						return "", true
					}
					return it.Tier, false
				}
			}
			return "", false
		},
		func(dst, src *Planned) { dst.messages = append(dst.messages, src.messages...) })
}

func higherTier(a, b string) string { return inboxreconcile.HigherTier(a, b, inboxview.TierRank) }

// Append is how the connector is asked to write e. An existing event takes the append with its current meta whether it
// is open or done; only one that no longer exists gets a new event that continues it instead.
func (g *Grouping) Append(e Planned) connector.GroupAppend {
	a := connector.GroupAppend{Thread: g.batch.Thread, Messages: e.messages, Continues: e.continues}
	if e.existing != "" {
		g.d.aside(func(b *Pass) {
			if cur := b.Item(e.existing); cur != nil {
				a.Event, a.Meta = cur.ID, cur.Meta
			} else {
				a.Continues = e.existing
			}
		})
	}
	return a
}

// Compose is one event of the plan as the hub writes it for a connector that groups but keeps no meta: from the batch,
// with no call to the connector and no meta. A new one gets an id of its own, stable for it (the connector, the
// conversation, its first message), and the text of its messages; an existing one keeps its id and title and takes its
// new messages' text after what it had. Thread, kind, label, sender, preview, last, rules and extra come from the
// batch; title, summary and tier are set by Put (the model's, or the rules').
func (g *Grouping) Compose(a connector.GroupAppend) connector.InboxThing {
	t, thing := g.batch, g.batch
	thing.Group, thing.Meta = nil, nil
	thing.LastText, thing.Mentioned = "", false // the batch's newest message may be another event's (group.new has no order): match the preview
	if a.Event == "" {
		thing.ID = g.c.ID + ":" + t.Thread + "#" + a.Messages[0]
		thing.Context = inboxview.EventText(t.Context, t.Group.New, a.Messages, true)
		return thing
	}
	g.d.aside(func(b *Pass) {
		if cur := b.Item(a.Event); cur != nil {
			thing.ID, thing.Title = cur.ID, cur.Title
			thing.Context = strings.TrimSpace(cur.Context + "\n" + inboxview.EventText(t.Context, t.Group.New, a.Messages, false))
		}
	})
	return thing
}

// End closes the batch: merged items follow their members, and what the batch says ended outside ends here too. It
// returns what is to be saved. Nothing is rolled back when that fails (#4366): the batch is spent once its events are
// written (a connector with meta stops sending what group.append took, and a repeated batch is related once), so an
// undone event would never come back and an existing one would hand the connector stale meta. Memory keeps the events;
// the row catches up at their next save.
func (g *Grouping) End(states EntityStates) []ledger.Ref {
	g.d.aside(func(b *Pass) {
		now := time.Now()
		saved := b.FollowMerged(itemsOf(b, g.saved), now)
		ids := make(map[string]bool, len(saved))
		for _, it := range saved {
			ids[it.ID] = true
		}
		saved = b.EndEntitiesOf(saved, ids, now, false, states)
		if !states.Known() {
			g.saved = refsOf(b, saved)
			return
		}
		ti := ThingItem(g.c.ID, g.batch)
		if ti.Lark == nil {
			for _, it := range saved {
				if it.Lark != nil {
					ti.Lark = it.Lark
					break
				}
			}
		}
		SetPath(ti, g.c.Via, g.batch)
		if ref, st, ok := inboxview.ExtractTerminalEntityState(ti.ExternalPath, g.batch.ThreadState, g.batch.Tags); ok &&
			states.Admits(g.c.ID, ti) && b.Muted(ti) == nil {
			extra, _ := b.EndEntity(ids, ref, st, now, false, states, nil)
			for _, x := range extra {
				if !slices.Contains(saved, x) {
					saved = append(saved, x)
				}
			}
		}
		g.saved = refsOf(b, saved)
	})
	return g.saved
}

// Publish lists the events that waited for their route, those a running round started meanwhile excepted.
func (g *Grouping) Publish() {
	g.d.aside(func(b *Pass) {
		for id, r := range g.waiting {
			if !b.Has(id) {
				if it := b.Of(r); it != nil {
					b.Publish(it)
				}
			}
		}
	})
}
