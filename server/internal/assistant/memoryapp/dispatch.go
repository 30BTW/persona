package memoryapp

import (
	"context"
	"crypto/rand"
	"maps"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Dispatch holds one launch's memory separately through prompt decoration,
// backend admission, retries and deferred first messages. Only the wire copy
// gets the selected text. A random slot cannot match user-supplied task text.
type Dispatch struct {
	slot, full, local       string
	recheck                 func(context.Context) bool
	entries, fallback, sent []proto.AssistantEntry
}

func NewDispatch(entries, fallback []proto.AssistantEntry, lang string, recheck func(context.Context) bool) *Dispatch {
	if len(entries) == 0 {
		return nil
	}
	d := &Dispatch{entries: entries, full: RenderEntries(entries, lang), recheck: recheck}
	if recheck != nil {
		d.slot = rand.Text()
		d.local = RenderEntries(fallback, lang)
		d.fallback = fallback
	}
	return d
}

func (d *Dispatch) Slot() string {
	if d == nil {
		return ""
	}
	if d.slot == "" {
		return d.full
	}
	return d.slot
}

// Inspect includes the full candidate text in the host's taint analysis.
func (d *Dispatch) Inspect(text string) string {
	if d == nil || d.slot == "" {
		return text
	}
	return strings.ReplaceAll(text, d.slot, d.full)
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

// ResolveDispatch runs after launch locks and immediately before encoding.
// Each attempt starts from the same template, including a Companion send.
func ResolveDispatch(ctx context.Context, params any) any {
	d, _ := ctx.Value(dispatchKey{}).(*Dispatch)
	p, ok := params.(map[string]any)
	if d == nil || !ok {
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
			block, d.sent = d.local, d.fallback
			if d.recheck(ctx) {
				block, d.sent = d.full, d.entries
			}
		}
		wire[key] = strings.ReplaceAll(text, d.slot, block)
	}
	if wire == nil {
		return params
	}
	return wire
}
