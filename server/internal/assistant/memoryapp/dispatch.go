package memoryapp

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"maps"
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
	if d.slot == "" && hasTodoClosed(d.entries) {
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
	return strings.ReplaceAll(text, d.slot, RenderEntries(d.entries, d.lang))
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

// ResolveDispatchPreview renders a copy for a receipt or durable queue record
// without marking a send or its delivered entries.
func ResolveDispatchPreview(ctx context.Context, params any) any {
	d, _ := ctx.Value(dispatchKey{}).(*Dispatch)
	return d.resolve(ctx, params, false)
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
		wire[key] = strings.ReplaceAll(text, d.slot, block)
	}
	if wire == nil {
		return params
	}
	return wire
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

func hasTodoClosed(entries []proto.AssistantEntry) bool {
	for _, e := range entries {
		if e.When != nil && e.When.End != nil && e.When.End.Event == "todo_closed" {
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
		wire[key] = strings.ReplaceAll(text, st.d.slot, st.block)
	}
	if wire == nil {
		return params
	}
	return wire
}
