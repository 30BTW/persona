package memoryapp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Dispatch holds one launch's memory separately through prompt decoration,
// backend admission, retries and deferred first messages. Only the wire copy
// gets the selected text. A random slot cannot match user-supplied task text.
type Dispatch struct {
	slot                    string
	lang                    string
	recheck                 func(context.Context) bool
	todoCheck               bool
	todoState               func(context.Context, string) int
	entries, fallback, sent []proto.AssistantEntry
}

func NewDispatch(entries, fallback []proto.AssistantEntry, lang string, recheck func(context.Context) bool) *Dispatch {
	if len(entries) == 0 {
		return nil
	}
	d := &Dispatch{entries: entries, lang: lang, recheck: recheck}
	if recheck != nil {
		d.slot = rand.Text()
		d.fallback = fallback
	}
	return d
}

// WithTodoState rechecks to-do conditions at delivery against the then-current
// store state. It is called only when applicability checks are on.
func (d *Dispatch) WithTodoState(todoState func(context.Context, string) int) *Dispatch {
	if d == nil {
		return nil
	}
	d.todoCheck, d.todoState = true, todoState
	if d.slot == "" && (hasTodoClosed(d.entries) || hasTodoClosed(d.fallback)) {
		d.slot = rand.Text()
	}
	return d
}

// WithTodoStateIf installs the to-do recheck only while applicability checks
// are on.
func (d *Dispatch) WithTodoStateIf(enabled bool, todoState func(context.Context, string) int) *Dispatch {
	if !enabled {
		return d
	}
	return d.WithTodoState(todoState)
}

func (d *Dispatch) Slot() string {
	if d == nil {
		return ""
	}
	if d.slot == "" {
		return RenderEntries(d.entries, d.lang)
	}
	return d.slot
}

// Inspect includes the full candidate text in the host's taint analysis.
func (d *Dispatch) Inspect(text string) string {
	if d == nil || d.slot == "" {
		return text
	}
	return replaceSlot(text, d.slot, RenderEntries(d.entries, d.lang))
}

func (d *Dispatch) Delivered() []proto.AssistantEntry {
	if d == nil {
		return nil
	}
	if d.slot == "" {
		return d.entries
	}
	return d.sent
}

type dispatchKey struct{}

func (d *Dispatch) Bind(ctx context.Context) context.Context {
	if d == nil || d.slot == "" {
		return ctx
	}
	return context.WithValue(ctx, dispatchKey{}, d)
}

// QueuedDispatch carries unrendered to-do-bound memory candidates across
// durable queue persistence so replay evaluates live to-do state before delivery.
type QueuedDispatch struct {
	slot      string
	lang      string
	todoCheck bool
	entries   []proto.AssistantEntry
	templates map[string]string
}

type queuedDispatchWire struct {
	Slot      string                 `json:"slot"`
	Lang      string                 `json:"lang,omitempty"`
	TodoCheck bool                   `json:"todo_check,omitempty"`
	Entries   []proto.AssistantEntry `json:"entries,omitempty"`
	Templates map[string]string      `json:"templates,omitempty"`
}

func (q QueuedDispatch) MarshalJSON() ([]byte, error) {
	return json.Marshal(queuedDispatchWire{
		Slot:      q.slot,
		Lang:      q.lang,
		TodoCheck: q.todoCheck,
		Entries:   q.entries,
		Templates: q.templates,
	})
}

func (q *QueuedDispatch) UnmarshalJSON(data []byte) error {
	var w queuedDispatchWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	q.slot, q.lang, q.todoCheck, q.entries, q.templates = w.Slot, w.Lang, w.TodoCheck, w.Entries, w.Templates
	return nil
}

// PrepareQueuedDispatch prepares logical input params for a receipt hash or
// durable queue record without freezing dynamic to-do-filtered memory.
// For receipts (forReceipt=true), it substitutes only state-independent static
// entries so retrying one client_msg_id across to-do state changes keeps a
// stable identity. For durable queue records (forReceipt=false), it stores a
// clean preview in params and returns a QueuedDispatch so queue replay
// re-evaluates live to-do state before delivery.
func PrepareQueuedDispatch(ctx context.Context, params map[string]any, forReceipt bool) (map[string]any, *QueuedDispatch) {
	d, _ := ctx.Value(dispatchKey{}).(*Dispatch)
	if d == nil || d.slot == "" || params == nil {
		return params, nil
	}
	var matched []string
	for _, key := range []string{"prompt", "text"} {
		if text, _ := params[key].(string); strings.Contains(text, d.slot) {
			matched = append(matched, key)
		}
	}
	if len(matched) == 0 {
		return params, nil
	}
	wire := maps.Clone(params)
	if forReceipt {
		block := RenderEntries(d.stableEntries(), d.lang)
		for _, key := range matched {
			wire[key] = replaceSlot(params[key].(string), d.slot, block)
		}
		return wire, nil
	}
	selected := d.entries
	if d.recheck != nil && !d.recheck(ctx) {
		selected = d.fallback
	}
	if !d.todoCheck || !hasTodoClosed(selected) {
		block := RenderEntries(selected, d.lang)
		for _, key := range matched {
			wire[key] = replaceSlot(params[key].(string), d.slot, block)
		}
		return wire, nil
	}
	templates := make(map[string]string, len(matched))
	preview := RenderEntries(nonTodoEntries(selected), d.lang)
	for _, key := range matched {
		orig := params[key].(string)
		templates[key] = orig
		wire[key] = replaceSlot(orig, d.slot, preview)
	}
	return wire, &QueuedDispatch{
		slot:      d.slot,
		lang:      d.lang,
		todoCheck: true,
		entries:   slices.Clone(selected),
		templates: templates,
	}
}

// Restore reattaches a persisted QueuedDispatch template onto queued params and
// binds a live Dispatch using todoState so replay evaluates current to-do state
// before delivery.
func (q *QueuedDispatch) Restore(ctx context.Context, params map[string]any, todoState func(context.Context, string) int) context.Context {
	if q == nil || q.slot == "" || params == nil {
		return ctx
	}
	restored := false
	for _, key := range []string{"prompt", "text"} {
		if tmpl, ok := q.templates[key]; ok && strings.Contains(tmpl, q.slot) {
			params[key] = tmpl
			restored = true
		}
	}
	if !restored {
		return ctx
	}
	d := &Dispatch{
		slot:      q.slot,
		lang:      q.lang,
		entries:   slices.Clone(q.entries),
		todoCheck: q.todoCheck,
		todoState: todoState,
	}
	return d.Bind(ctx)
}

// ResolveDispatch runs after launch locks and immediately before encoding.
// Each attempt starts from the same template, including a Companion send.
func ResolveDispatch(ctx context.Context, params any) any {
	d, _ := ctx.Value(dispatchKey{}).(*Dispatch)
	return d.resolve(ctx, params, true)
}

func (d *Dispatch) resolve(ctx context.Context, params any, record bool) any {
	p, ok := params.(map[string]any)
	if d == nil || !ok || d.slot == "" {
		return params
	}
	var wire map[string]any
	var block string
	for _, key := range []string{"prompt", "text"} {
		text, _ := p[key].(string)
		if !strings.Contains(text, d.slot) {
			continue
		}
		if wire == nil {
			wire = maps.Clone(p)
			selected := d.entries
			if d.recheck != nil && !d.recheck(ctx) {
				selected = d.fallback
			}
			selected = d.todoAllowed(ctx, selected)
			block = RenderEntries(selected, d.lang)
			if record {
				d.sent = selected
				if st, _ := ctx.Value(deferredKey{}).(*deferredDispatch); st != nil && st.d == d {
					st.block, st.resolved = block, true
				}
			}
		}
		wire[key] = replaceSlot(text, d.slot, block)
	}
	if wire == nil {
		return params
	}
	return wire
}

// replaceSlot substitutes slot with block. When block is empty, it strips slot
// together with the "\n\n" separator that joined it into the prompt so emptying
// all dynamic memory yields the exact same text as having no dispatch at all.
func replaceSlot(text, slot, block string) string {
	if slot == "" || !strings.Contains(text, slot) {
		return text
	}
	if block != "" {
		return strings.ReplaceAll(text, slot, block)
	}
	var b strings.Builder
	b.Grow(len(text))
	for {
		idx := strings.Index(text, slot)
		if idx < 0 {
			b.WriteString(text)
			return b.String()
		}
		before := text[:idx]
		after := text[idx+len(slot):]
		switch {
		case strings.HasSuffix(before, "\n\n"):
			before = before[:len(before)-2]
		case b.Len() == 0 && before == "" && strings.HasPrefix(after, "\n\n"):
			after = after[2:]
		}
		b.WriteString(before)
		text = after
	}
}

func (d *Dispatch) todoAllowed(ctx context.Context, entries []proto.AssistantEntry) []proto.AssistantEntry {
	if !d.todoCheck || !hasTodoClosed(entries) {
		return entries
	}
	var state func(string) int
	if d.todoState != nil {
		state = func(ref string) int { return d.todoState(ctx, ref) }
	}
	out := make([]proto.AssistantEntry, 0, len(entries))
	for _, e := range entries {
		if todoWhenAllows(e.When, state) {
			out = append(out, e)
		}
	}
	return out
}

func (d *Dispatch) stableEntries() []proto.AssistantEntry {
	base := d.entries
	if d.recheck != nil {
		base = d.fallback
	}
	if !d.todoCheck {
		return base
	}
	return nonTodoEntries(base)
}

func nonTodoEntries(entries []proto.AssistantEntry) []proto.AssistantEntry {
	if !hasTodoClosed(entries) {
		return entries
	}
	out := make([]proto.AssistantEntry, 0, len(entries))
	for _, e := range entries {
		if !hasTodoClosedEntry(e) {
			out = append(out, e)
		}
	}
	return out
}

func hasTodoClosedEntry(e proto.AssistantEntry) bool {
	return e.When != nil && e.When.End != nil && e.When.End.Event == "todo_closed"
}

func hasTodoClosed(entries []proto.AssistantEntry) bool {
	for _, e := range entries {
		if hasTodoClosedEntry(e) {
			return true
		}
	}
	return false
}

type deferredDispatch struct {
	d        *Dispatch
	block    string
	resolved bool
}

type deferredKey struct{}

// DeferDispatch keeps the unrendered template until the device boundary resolves
// it after any switching queue wait and before each actual send attempt.
func DeferDispatch(ctx context.Context) context.Context {
	d, _ := ctx.Value(dispatchKey{}).(*Dispatch)
	if d == nil || d.slot == "" {
		return ctx
	}
	if st, _ := ctx.Value(deferredKey{}).(*deferredDispatch); st != nil && st.d == d {
		return ctx
	}
	st := &deferredDispatch{d: d}
	ctx = context.WithValue(ctx, deferredKey{}, st)
	return devicewire.WithNodeParamsResolver(ctx, st.resolve)
}

func (s *deferredDispatch) resolve(ctx context.Context, _ string, raw json.RawMessage) (json.RawMessage, error) {
	var p map[string]any
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	hasSlot := false
	for _, key := range []string{"prompt", "text"} {
		if text, _ := p[key].(string); strings.Contains(text, s.d.slot) {
			hasSlot = true
			break
		}
	}
	if !hasSlot {
		return raw, nil
	}
	wire, ok := ResolveDispatch(ctx, p).(map[string]any)
	if !ok {
		return raw, nil
	}
	return json.Marshal(wire)
}

// DeferDispatchOrResolve defers node parameter resolution for hubs that resolve
// at the device boundary; otherwise it renders now as before.
func DeferDispatchOrResolve(ctx context.Context, params any, deferred bool) (context.Context, any) {
	if deferred {
		return DeferDispatch(ctx), params
	}
	return ctx, ResolveDispatch(ctx, params)
}

// SyncDispatch replaces the template slot in the caller's parameters with the
// block that was actually resolved for the send. While no send has carried the
// slot yet, the template stays unrendered for the send that will.
func SyncDispatch(ctx context.Context, params any) any {
	st, _ := ctx.Value(deferredKey{}).(*deferredDispatch)
	p, ok := params.(map[string]any)
	if st == nil || !st.resolved || !ok {
		return params
	}
	var wire map[string]any
	for _, key := range []string{"prompt", "text"} {
		text, _ := p[key].(string)
		if !strings.Contains(text, st.d.slot) {
			continue
		}
		if wire == nil {
			wire = maps.Clone(p)
		}
		wire[key] = replaceSlot(text, st.d.slot, st.block)
	}
	if wire == nil {
		return params
	}
	return wire
}
