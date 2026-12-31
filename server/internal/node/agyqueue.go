package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// Antigravity CLI (agy) buffers follow-up prompts typed while busy in TUI memory and draws them above the prompt as
// `<preview>... (alt+m to send immediately)` without writing USER_INPUT to transcript.jsonl until consumed (#14871).
// Node.agyQueues (agy.QueueBook) owns the pane queue map, mutex, tracked prompts, screen snapshots, and background
// polling state machine; this file only binds the node host capabilities (screen read, transcript watch, notify).

// Consumed implements agy.QueueWatch for transcript-backed delivery watches.
func (w *agySendWatch) Consumed() bool {
	return w != nil && (w.lost || w.took() || w.lost)
}

type agyQueueHost struct{ n *Node }

func (h agyQueueHost) ReadQueuedLines(ctx context.Context, pane string) ([]string, error) {
	screen, err := h.n.readPane(ctx, pane, "visible", 80)
	if err != nil {
		return nil, err
	}
	return nodekit.ParseAgyQueuedLines(screen), nil
}

func (h agyQueueHost) OpenWatch(id, pane, text string, at time.Time) agy.QueueWatch {
	w := h.n.watchAgySend(id, pane, text, at)
	if w == nil {
		return nil
	}
	w.off, w.info, w.rest = 0, nil, nil
	w.requireTime = true
	return w
}

func (h agyQueueHost) Notify() { _ = h.n.notifySessionsSoon() }

// recordAgyQueued records a prompt accepted into agy's TUI queue while busy.
func (n *Node) recordAgyQueued(id, pane, text string, watch *agySendWatch, screenLines []string) {
	if pane == "" {
		return
	}
	var qw agy.QueueWatch
	if watch != nil {
		qw = watch
	}
	n.agyQueues.Record(pane, id, n.agyConversation(id, pane), text, qw, screenLines)
}

// agyQueuedFor returns the currently queued messages for a busy agy pane, pruning any tracked prompts already consumed
// in transcript.jsonl and polling the pane screen in the background without blocking sessionListIn.
func (n *Node) agyQueuedFor(id, pane string) []string {
	if pane == "" {
		return nil
	}
	return n.agyQueues.ItemsFor(agyQueueHost{n}, pane, id, n.agyConversation(id, pane))
}

func (c agyCLI) stillQueued(id, pane string) bool {
	conv := ""
	if id != "" && pane != "" {
		conv = c.n.agyConversation(id, pane)
	}
	return c.n.agyQueues.Has(id, pane, conv)
}

func (c agyCLI) queueSent(id, pane string) { c.n.agyQueues.Clear(id, pane) }

func (n *Node) forgetAgyQueues(live map[string]bool) {
	n.agyQueues.Forget(live)
}
