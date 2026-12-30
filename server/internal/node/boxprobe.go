package node

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/inputbox"
)

// boxProbeHost is a host that can pin one terminal for the probe: orcaHost, whose screens have no colors, and herdrHost,
// for a message into a box whose colors cannot be read or say nothing (holdsSuggestion).
type boxProbeHost interface {
	PinBox(ctx context.Context, pane host.PaneRef) (inputbox.Pinned, error)
}

// probeClaudeBox tells what the text in Claude's box on a plain screen is, before a message or a command is typed
// into it. probed is false when the pane's host cannot probe (botmux, herdr-core: then any text counts as typed). err
// is why the terminal could not be pinned for the probe (no agent in front, a permission dialog…; v is inputbox.Unclear),
// nothing typed.
func (n *Node) probeClaudeBox(ctx context.Context, pane, text string) (v inputbox.Verdict, probed bool, err error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return inputbox.Unclear(), false, nil
	}
	p, ok := h.(boxProbeHost)
	if !ok {
		return inputbox.Draft(), false, nil
	}
	if n.boxDrafts.Seen(pane, text) {
		return inputbox.Draft(), true, nil
	}
	b, err := p.PinBox(ctx, ref)
	if errors.Is(err, errBoxUnfenced) {
		return inputbox.Draft(), false, nil
	}
	if err != nil {
		n.logf("box probe in %s: not run: %v", pane, err)
		return inputbox.Unclear(), true, err
	}
	v, why := inputbox.Probe(ctx, b, text)
	switch v {
	case inputbox.Draft():
		n.boxDrafts.Note(pane, text)
	case inputbox.Unclear():
		// Never the box's text: only what stopped the probe.
		n.logf("box probe in %s: cannot tell: %s", pane, why)
	}
	return v, true, nil
}

// clearClaudeBox clears draft, the one-row text Claude's box on a plain screen shows, for a send whose user chose to
// clear it (clear_draft), and confirms the box is free after (inputbox.Clear): the draft memory is not trusted here, the
// box is probed again. The result is the box's state after, as claudeBox gives it; err as probeClaudeBox's.
func (n *Node) clearClaudeBox(ctx context.Context, pane, draft string) (boxState, error) {
	h, ref, err := n.paneHost(pane)
	if err != nil {
		return boxState{text: draft, draft: true, unclear: true}, nil
	}
	p, ok := h.(boxProbeHost)
	if !ok {
		return boxState{text: draft, draft: true, plain: true}, nil
	}
	b, err := p.PinBox(ctx, ref)
	if errors.Is(err, errBoxUnfenced) {
		return boxState{text: draft, draft: true, plain: true}, nil
	}
	if err != nil {
		n.logf("box clear in %s: not run: %v", pane, err)
		return boxState{text: draft, draft: true, unclear: true}, err
	}
	v, left, why := inputbox.Clear(ctx, b, draft)
	switch v {
	case inputbox.Suggestion():
		n.boxDrafts.Forget(pane)
		n.logf("box clear in %s: the box is free", pane)
		return boxState{}, nil
	case inputbox.Draft():
		n.logf("box clear in %s: text is left in the box", pane)
		n.boxDrafts.Note(pane, left)
		return boxState{text: left, draft: true}, nil
	}
	n.logf("box clear in %s: cannot tell: %s", pane, why)
	return boxState{text: left, draft: true, unclear: true}, nil
}

// herdrBox is one herdr pane held for the box probe. No process fences the keys: the box has just been read twice.
type herdrBox struct {
	h    *herdrHost
	pane host.PaneRef
}

func (h *herdrHost) PinBox(_ context.Context, pane host.PaneRef) (inputbox.Pinned, error) {
	return herdrBox{h: h, pane: pane}, nil
}

// Read is the visible screen, or its bottom rows, where the box is, when herdr cuts a bigger answer (bottomRead).
func (b herdrBox) Read(ctx context.Context) (s string, err error) {
	for _, lines := range []int{60, 24, 12} {
		if s, err = b.h.Read(ctx, b.pane, host.ReadOpts{Source: "visible", Lines: lines}); !errors.Is(err, herdr.ErrTruncated) {
			break
		}
	}
	return s, err
}

func (b herdrBox) Type(ctx context.Context, text string) error {
	return b.h.SendText(ctx, b.pane, text)
}

// holdsSuggestion asks the box itself whether the text it shows is Claude's suggestion, which a message typed over it
// replaces (#46483): for a box whose colors cannot tell. False when the text is typed, or may be, and with nothing typed
// for a check that is not a message's: one that retries in the background would type into a box its owner may be using.
func (n *Node) holdsSuggestion(ctx context.Context, pane string, opts sendOpts) bool {
	h, ref, _ := n.paneHost(pane)
	p, ok := h.(boxProbeHost)
	if !ok || opts.lockedSession == "" {
		return false
	}
	if b, err := p.PinBox(ctx, ref); err == nil {
		if text, ok := inputbox.ReadText(ctx, b); ok && !inputbox.Empty(text) {
			box, _ := n.probedBox(ctx, pane, text)
			return !box.draft
		}
	}
	return false
}
