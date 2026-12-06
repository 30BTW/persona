package views

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type InlineViewStore interface {
	RegisterAssistantViewBlock(context.Context, db.AssistantViewBlockRow) (bool, error)
	AssistantViewBlockKeys(context.Context, string) ([]string, error)
	RecordAssistantViewErrors(context.Context, string, string, string, []string, time.Time) error
}

const inlineFullCacheMax = 2048

type inlineFullKey struct {
	machine      string
	conversation string
	itemID       string
	fullSize     int
}

// inlineFullBook remembers truncated assistant replies (FullSize > 0) whose full text was already fetched via
// session.item and processed without store errors, avoiding repeated node round trips across recent-turn scans.
type inlineFullBook struct {
	mu    sync.Mutex
	seen  map[inlineFullKey]struct{}
	order []inlineFullKey
	next  int
}

func (b *inlineFullBook) has(k inlineFullKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.seen[k]
	return ok
}

func (b *inlineFullBook) mark(k inlineFullKey) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		b.seen = make(map[inlineFullKey]struct{})
	}
	if _, exists := b.seen[k]; exists {
		return
	}
	if len(b.order) < inlineFullCacheMax {
		b.order = append(b.order, k)
	} else {
		delete(b.seen, b.order[b.next])
		b.order[b.next] = k
		b.next = (b.next + 1) % inlineFullCacheMax
	}
	b.seen[k] = struct{}{}
}

func (c *Component) RegisterInlineViews(parent context.Context, p assistantwire.SessionItems) {
	st, ok := c.host.Store().(InlineViewStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	if session, known := c.host.Session(ctx, p.MachineID, p.SessionID); !known || !session.Assistant {
		return
	}
	c.registerInlineViewItems(ctx, st, p, true, nil)
}

func (c *Component) registerInlineViewItems(ctx context.Context, st InlineViewStore, p assistantwire.SessionItems, reportErrors bool, knownKeys map[string]struct{}) {
	// Walk newest-first so the latest reply always gets first claim on the 15s context budget (especially when
	// older turns have FullSize > 0 and require session.item round trips), and newer valid replies advance the
	// pass watermark before older turns are scanned.
	for i := len(p.Items) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return
		}
		it := p.Items[i]
		if it.ID == "" || it.Role != "assistant" || it.Kind != proto.KindText {
			continue
		}
		var fullKey inlineFullKey
		if it.FullSize > 0 {
			fullKey = inlineFullKey{machine: p.MachineID, conversation: p.SessionID, itemID: it.ID, fullSize: it.FullSize}
			// The cache records completed feedback scans. Repairs can read a fresher native item and leave feedback alone.
			if reportErrors && c.inlineFull.has(fullKey) {
				continue
			}
			var full proto.Item
			if err := c.host.Call(ctx, p.MachineID, "session.item", map[string]any{"session_id": p.SessionID, "item_id": it.ID}, &full); err != nil || full.ID != it.ID || full.Role != "assistant" || full.Kind != proto.KindText || full.FullSize > 0 {
				continue
			}
			it = full
		}
		if !wire.HasAssistantView(it.Text) {
			if reportErrors && fullKey.fullSize > 0 {
				c.inlineFull.mark(fullKey)
			}
			continue
		}
		at := it.TS
		if at.IsZero() {
			at = time.Now().UTC()
		}
		var problems []string
		valid := 0 // complete views that passed and are registered
		scanOK := true
		for _, b := range wire.AssistantViewBlocks(it.Text) {
			if b.Language != "persona-view" {
				continue
			}
			if !reportErrors && !b.Complete {
				continue
			}
			key := wire.AssistantBlockKey(it.ID, b.Index)
			if _, known := knownKeys[key]; known {
				continue
			}
			v, err := b.Parse()
			if err != nil {
				if reportErrors {
					problems = append(problems, c.host.ScrubViewError(scrubViewNames(fmt.Sprintf("persona-view block %d: %v", b.Index, err), b.Raw)))
				}
				continue
			}
			raw, err := json.Marshal(v)
			if err != nil {
				scanOK = false
				continue
			}
			row := db.AssistantViewBlockRow{Conversation: p.SessionID, Key: key, MachineID: p.MachineID, ItemID: it.ID, Index: b.Index, View: raw, CreatedAt: at}
			created, err := st.RegisterAssistantViewBlock(ctx, row)
			if err != nil {
				scanOK = false
				c.host.Logf("assistant inline view registration failed: %v", err)
				continue
			}
			valid++
			if created {
				c.host.Event(ctx, map[string]any{"type": "assistant_view_block", "conversation": p.SessionID, "key": row.Key})
			}
		}
		if !reportErrors {
			continue // reading history must not change the feedback sent to the assistant
		}
		if len(problems) == 0 {
			if valid == 0 {
				if fullKey.fullSize > 0 && scanOK {
					c.inlineFull.mark(fullKey)
				}
				continue // no card at all (only talks about one): it neither fails nor redoes anything
			}
			at = it.TS // a passing reply clears earlier problems only by when it was really written, not when it was replayed
		}
		if err := st.RecordAssistantViewErrors(ctx, p.SessionID, p.MachineID, it.ID, problems, at); err != nil {
			scanOK = false
			c.host.Logf("assistant view errors could not be recorded: %v", err)
		}
		if fullKey.fullSize > 0 && scanOK {
			c.inlineFull.mark(fullKey)
		}
	}
}

// InlineViewTurns is the bounded recent-turn window scanned by RegisterInlineTurn / RegisterInlineTurnSettled.
// Scanning more than one turn ensures a reply whose native transcript flushes after TurnEnded (replacing temporary
// live item ids with final persisted ids) — or whose TurnEnded edge was coalesced by an immediate background wake —
// still registers its final persona-view blocks when a background task, reminder, relay, or quick follow-up starts
// another turn before settle. All node and runtime session.items implementations cap turns at 10 (and items at 2000),
// and RegisterInlineViews is idempotent on already-registered blocks and timestamp-watermarked view errors.
const InlineViewTurns = 5

type WorkingInlineUpdate struct {
	Ref assistantwire.SessionRef `json:"-"`
	Agy bool                     `json:"-"`
}

// inlineReconcileState coalesces concurrent inline-view reconciles per session (working-session ticks,
// active-turn settle scans, and bounded +4s/+20s Antigravity retries) and deduplicates armed retry timers
// so rapid Rev/LastText ticks during queued turns never pile up or overlap.
type inlineReconcileState struct {
	mu           sync.Mutex
	running      map[assistantwire.SessionRef]bool
	dirty        map[assistantwire.SessionRef]bool
	delayedEarly map[assistantwire.SessionRef]bool
	delayedLate  map[assistantwire.SessionRef]bool
}

func IsAntigravityInlineSession(sid string, sess proto.Session) bool {
	return strings.HasPrefix(sid, "agy-") || sess.Agent == "agy" || sess.Launcher == "agy"
}

func isInlineViewActiveStatus(status string) bool {
	return status == proto.StatusWorking || status == proto.StatusBlocked
}

func isInlineViewCandidate(it proto.Item) bool {
	return it.ID != "" && it.Role == "assistant" && it.Kind == proto.KindText && (it.FullSize > 0 || wire.HasAssistantView(it.Text))
}

func hasInlineViewCandidates(items []proto.Item) bool {
	for _, it := range items {
		if isInlineViewCandidate(it) {
			return true
		}
	}
	return false
}

func hasAnyUnregisteredInlineCard(items []proto.Item, knownKeys map[string]struct{}) bool {
	for _, it := range items {
		if !isInlineViewCandidate(it) {
			continue
		}
		if it.FullSize > 0 {
			return true
		}
		for _, b := range wire.AssistantViewBlocks(it.Text) {
			if b.Language != "persona-view" || !b.Complete {
				continue
			}
			if _, known := knownKeys[wire.AssistantBlockKey(it.ID, b.Index)]; !known {
				return true
			}
		}
	}
	return false
}

func loadKnownInlineViewKeys(ctx context.Context, st InlineViewStore, conversation string) map[string]struct{} {
	// Repeated page reads and reconciles skip immutable blocks already in the feed. A lookup failure still allows repair.
	keys, err := st.AssistantViewBlockKeys(ctx, conversation)
	if err != nil || len(keys) == 0 {
		return nil
	}
	known := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		known[key] = struct{}{}
	}
	return known
}

// RegisterInlineTurn also registers cards when no app was watching the conversation during its reply.
func (c *Component) RegisterInlineTurn(parent context.Context, r assistantwire.SessionRef) {
	c.registerInlineTurnRun(parent, r, false)
}

// Antigravity can expose its completed reply under a provisional ID until native export catches up. The
// interim and exported session rows can have the same revision and preview, so a list change is not guaranteed.
type InlineViewSourceKey struct{}

func (c *Component) RegisterInlineTurnSettled(ctx context.Context, machine, sid string) {
	c.registerInlineTurnRun(ctx, assistantwire.SessionRef{MachineID: machine, SessionID: sid}, true)
}

func (c *Component) registerInlineTurnRun(parent context.Context, r assistantwire.SessionRef, scheduleAgyRetries bool) {
	st, ok := c.host.Store().(InlineViewStore)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if c.host.ConversationAvailable(ctx, r.MachineID, r.SessionID) != nil {
		return
	}
	session, known := c.host.Session(ctx, r.MachineID, r.SessionID)
	if !known || !session.Assistant {
		return
	}
	// Include the preceding turns in case a quick follow-up pushed the exported reply out of the latest turn.
	// Retry within and beyond the runtime's normal export polling window even if no app is watching.
	if scheduleAgyRetries && IsAntigravityInlineSession(r.SessionID, session) {
		c.scheduleInlineReconcileRetries(parent, r)
	}
	if isInlineViewActiveStatus(session.Status) {
		// Another queued turn is already running: reconcile only provably settled prior turns through the
		// per-session singleflight coalescer and never report errors against the open streaming turn.
		c.runCoalescedInlineReconcile(parent, r, false)
		return
	}
	var result struct {
		Items []proto.Item `json:"items"`
	}
	if err := c.host.Call(ctx, r.MachineID, assistantwire.DeviceSessionItems, map[string]any{"session_id": r.SessionID, "turns": InlineViewTurns, "lazy_images": true}, &result); err != nil {
		return
	}
	c.registerInlineViewItems(ctx, st, assistantwire.SessionItems{MachineID: r.MachineID, SessionID: r.SessionID, Items: result.Items}, true, nil)
}

func (c *Component) scheduleInlineReconcileRetries(ctx context.Context, r assistantwire.SessionRef) {
	if ctx.Err() != nil {
		return
	}
	if _, ok := c.host.Store().(InlineViewStore); !ok {
		return
	}
	ir := &c.inlineReconcile
	ir.mu.Lock()
	if ir.delayedEarly == nil {
		ir.delayedEarly = map[assistantwire.SessionRef]bool{}
		ir.delayedLate = map[assistantwire.SessionRef]bool{}
	}
	scheduleEarly := !ir.delayedEarly[r]
	if scheduleEarly {
		ir.delayedEarly[r] = true
	}
	scheduleLate := !ir.delayedLate[r]
	if scheduleLate {
		ir.delayedLate[r] = true
	}
	ir.mu.Unlock()

	if scheduleEarly {
		time.AfterFunc(4*time.Second, func() {
			ir.mu.Lock()
			delete(ir.delayedEarly, r)
			ir.mu.Unlock()
			c.runCoalescedInlineReconcile(ctx, r, false)
		})
	}
	if scheduleLate {
		time.AfterFunc(20*time.Second, func() {
			ir.mu.Lock()
			delete(ir.delayedLate, r)
			ir.mu.Unlock()
			c.runCoalescedInlineReconcile(ctx, r, false)
		})
	}
}

func (c *Component) ReconcileWorkingInlineTurn(ctx context.Context, r assistantwire.SessionRef, agy bool) {
	if _, ok := c.host.Store().(InlineViewStore); !ok {
		return
	}
	if agy {
		c.scheduleInlineReconcileRetries(ctx, r)
	}
	c.runCoalescedInlineReconcile(ctx, r, true)
}

func (c *Component) runCoalescedInlineReconcile(ctx context.Context, r assistantwire.SessionRef, async bool) {
	if ctx.Err() != nil {
		return
	}
	ir := &c.inlineReconcile
	ir.mu.Lock()
	if ir.running == nil {
		ir.running = map[assistantwire.SessionRef]bool{}
		ir.dirty = map[assistantwire.SessionRef]bool{}
	}
	if ir.running[r] {
		ir.dirty[r] = true
		ir.mu.Unlock()
		return
	}
	ir.running[r] = true
	ir.mu.Unlock()

	run := func() {
		for {
			c.ReconcileInlineTurn(ctx, r)
			ir.mu.Lock()
			if !ir.dirty[r] || ctx.Err() != nil {
				delete(ir.running, r)
				delete(ir.dirty, r)
				ir.mu.Unlock()
				return
			}
			delete(ir.dirty, r)
			ir.mu.Unlock()
		}
	}
	if async {
		go run()
		return
	}
	run()
}

func (c *Component) ReconcileInlineTurn(parent context.Context, r assistantwire.SessionRef) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	st, activeTurn, ok := c.inlineViewRepairStore(ctx, r)
	if !ok {
		return
	}
	c.reconcileInlineTurnWithStore(ctx, st, r, activeTurn)
}

func (c *Component) reconcileInlineTurnWithStore(ctx context.Context, st InlineViewStore, r assistantwire.SessionRef, activeTurn bool) {
	ctx = context.WithValue(ctx, InlineViewSourceKey{}, true)
	var result struct {
		Items []proto.Item `json:"items"`
	}
	params := map[string]any{"session_id": r.SessionID, "turns": InlineViewTurns, "lazy_images": true}
	if err := c.host.Call(ctx, r.MachineID, assistantwire.DeviceSessionItems, params, &result); err != nil {
		return
	}
	items := result.Items
	if activeTurn {
		items = transcript.SettledTurnItems(items)
	}
	if !hasInlineViewCandidates(items) {
		return
	}
	knownKeys := loadKnownInlineViewKeys(ctx, st, r.SessionID)
	c.registerInlineViewItems(ctx, st, assistantwire.SessionItems{MachineID: r.MachineID, SessionID: r.SessionID, Items: items}, false, knownKeys)
}

func (c *Component) activeInlineTurnBoundary(ctx context.Context, r assistantwire.SessionRef, wantHistory string) (beforeSeq int, throughSeq int, ok bool) {
	ctx = context.WithValue(ctx, InlineViewSourceKey{}, true)
	var tail struct {
		Items   []proto.Item `json:"items"`
		History string       `json:"history"`
	}
	params := map[string]any{"session_id": r.SessionID, "turns": 1, "lazy_images": true}
	if err := c.host.Call(ctx, r.MachineID, assistantwire.DeviceSessionItems, params, &tail); err != nil {
		return 0, 0, false
	}
	if wantHistory != "" && tail.History != wantHistory {
		return 0, 0, false
	}
	return transcript.ActiveTurnStartSeq(tail.Items)
}

func (c *Component) RepairInlineViewPage(parent context.Context, p assistantwire.SessionItems) {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	st, activeTurn, ok := c.inlineViewRepairStore(ctx, assistantwire.SessionRef{MachineID: p.MachineID, SessionID: p.SessionID})
	if !ok {
		return
	}
	if !activeTurn {
		if !hasInlineViewCandidates(p.Items) {
			return
		}
		knownKeys := loadKnownInlineViewKeys(ctx, st, p.SessionID)
		c.registerInlineViewItems(ctx, st, p, false, knownKeys)
		return
	}
	settledMask := transcript.SettledTurnMask(p.Items)
	settledPrefix := min(max(p.SettledCount, 0), len(p.Items))
	var settled, trailing []proto.Item
	for i, it := range p.Items {
		if !isInlineViewCandidate(it) {
			continue
		}
		if i < settledPrefix || settledMask[i] {
			settled = append(settled, it)
		} else if p.HasNewer && it.Seq > 0 {
			trailing = append(trailing, it)
		}
	}
	if len(settled) == 0 && len(trailing) == 0 {
		return
	}
	knownKeys := loadKnownInlineViewKeys(ctx, st, p.SessionID)
	if len(trailing) > 0 && hasAnyUnregisteredInlineCard(trailing, knownKeys) {
		if beforeSeq, throughSeq, ok := c.activeInlineTurnBoundary(ctx, assistantwire.SessionRef{MachineID: p.MachineID, SessionID: p.SessionID}, p.History); ok {
			for _, it := range trailing {
				if (throughSeq > 0 && it.Seq <= throughSeq) || (beforeSeq > 0 && it.Seq < beforeSeq) {
					settled = append(settled, it)
				}
			}
		}
	}
	if len(settled) == 0 {
		return
	}
	c.registerInlineViewItems(ctx, st, assistantwire.SessionItems{MachineID: p.MachineID, SessionID: p.SessionID, Items: settled}, false, knownKeys)
}

func (c *Component) inlineViewRepairStore(ctx context.Context, r assistantwire.SessionRef) (InlineViewStore, bool, bool) {
	st, ok := c.host.Store().(InlineViewStore)
	if !ok || c.host.ConversationAvailable(ctx, r.MachineID, r.SessionID) != nil {
		return nil, false, false
	}
	sess, known := c.host.Session(ctx, r.MachineID, r.SessionID)
	if !known || !sess.Assistant {
		return nil, false, false
	}
	switch sess.Status {
	case proto.StatusDone, proto.StatusIdle, proto.StatusOffline, proto.StatusInterrupted:
		return st, false, true
	case proto.StatusWorking, proto.StatusBlocked:
		return st, true, true
	}
	return nil, false, false
}

func (c *Component) ConversationViewBlockKeys(ctx context.Context, conversation string) ([]string, error) {
	st, ok := c.host.Store().(InlineViewStore)
	if !ok {
		return []string{}, nil
	}
	return st.AssistantViewBlockKeys(ctx, conversation)
}

// viewName is a page name or action id that can be said back to the model as it is.
var viewName = lazyre.New(`^[A-Za-z0-9_\-]{1,40}$`)

// scrubViewNames replaces the page names and action ids of a failed view (raw) in a check's message with "…", unless
// they are short plain names: the checks write them unquoted ("pages.<name>: …", "action.<id>: …"), and a name can
// be anything the model wrote, a long sentence or markup included. The reason after them is kept.
func scrubViewNames(msg string, raw json.RawMessage) string {
	var doc any
	if json.Unmarshal(raw, &doc) != nil {
		return msg // not JSON: the check's message has no names in it
	}
	var names []string
	var walk func(v any, pages bool)
	walk = func(v any, pages bool) {
		switch v := v.(type) {
		case map[string]any:
			for k, child := range v {
				if pages {
					names = append(names, k)
				}
				if id, ok := child.(string); ok && k == "id" {
					names = append(names, id)
				}
				walk(child, k == "pages" && !pages)
			}
		case []any:
			for _, child := range v {
				walk(child, false)
			}
		}
	}
	walk(doc, false)
	sort.Slice(names, func(i, j int) bool { return len(names[i]) > len(names[j]) }) // a name inside a longer one
	for _, n := range names {
		if n != "" && !viewName.MatchString(n) {
			for _, at := range []string{"pages.", "action.", "action "} { // where the checks name them
				msg = strings.ReplaceAll(msg, at+n, at+"…")
			}
		}
	}
	return msg
}
