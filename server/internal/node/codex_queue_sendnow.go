package node

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// codexQueueEntry is one entry of a Codex app-server thread's persistent queue
// (`thread/queue/list`). Only the fields the Send-now reconciliation uses are decoded.
type codexQueueEntry struct {
	ID    string `json:"id"`
	Input []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"input"`
}

// Text returns the entry's concatenated text input. Codex stores one text item for an
// owner follow-up; joining every text item keeps matching honest if that shape changes.
func (e codexQueueEntry) Text() string {
	out := ""
	for _, in := range e.Input {
		if in.Type == "text" && in.Text != "" {
			if out != "" {
				out += "\n"
			}
			out += in.Text
		}
	}
	return out
}

// TextOnly reports whether every decoded input item is text. A submission that also carries an
// image, skill mention or another typed item is not safe to steer as text and then delete whole.
func (e codexQueueEntry) TextOnly() bool {
	if len(e.Input) == 0 {
		return false
	}
	for _, in := range e.Input {
		if in.Type != "text" {
			return false
		}
	}
	return true
}

func (e codexQueueEntry) HasID() bool { return e.ID != "" }

// codexQueueListPage is one `thread/queue/list` result page.
type codexQueueListPage struct {
	Data       []codexQueueEntry `json:"data"`
	NextCursor string            `json:"nextCursor"`
}

// codexQueueMaxPages bounds how many queue pages a Send-now reconcile scans. A personal Codex
// queue is short; the bound only stops a misbehaving cursor loop from making unbounded calls.
// Reaching it is a refusal, never a guess about uniqueness.
const codexQueueMaxPages = 32

// sendCodexQueuedNow delivers one queued Codex follow-up into the running turn without
// interrupting it (`turn/steer` at the next tool boundary) and removes the same submission from
// Codex's persistent app-server queue so the Agent does not receive it again when the turn ends
// (#21867).
//
// Codex has no atomic "send this queued item now" RPC and `thread/queue/start` is refused while a
// turn is active, so this is a reconcile with strict ordering:
//
//  1. Pin ONE ready app-server owner/wire/thread and its ACTIVE turn. A queue Send now only makes
//     sense while that turn runs; if it just ended, refuse instead of falling through to
//     turn/start, which would open a new turn and could double-deliver once Codex drains itself.
//  2. Read EVERY queue page before deciding uniqueness: a same-text entry on a later page turns
//     an apparent unique first-page match into an ambiguous refusal (deployment review).
//  3. Steer the matched entry's exact text on the pinned wire/turn, then delete its submission and
//     re-list every page to confirm removal. A failed or unconfirmed removal after the steer is
//     the one uncertain-delivery outcome.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()

	// Pin the owner for the whole reconcile. The generic sendCodexInterjection re-resolves the
	// owner and may turn/start when the turn has just ended, so it is intentionally not used here.
	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		if rpcCode(err) == codeRouteUnavailable {
			return err
		}
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	if c == nil || c.wire == nil || t.id == "" {
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	want := ""
	if cached, fresh := n.codexCachedQueue(t.id); fresh {
		if len(cached) > 0 {
			want = cached[0]
		}
	} else if row, ok := n.lastCodexRow(id); ok && len(row.Queued) > 0 {
		want = row.Queued[0]
	}
	turnID := n.codexActiveTurnForSendNow(ctx, c, t)
	if turnID == "" {
		return refusal("send_now_unsupported", "The Codex turn just ended, so Send now cannot steer into it without starting a new turn.", nil)
	}

	page, entries, err := codexQueueListAll(ctx, c, t.id)
	if err != nil {
		return refusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if want == "" && len(entries) > 0 {
		// The session snapshot may be stale right after a queue push; the persistent list is authoritative.
		want = entries[0].Text()
	}
	entry, perr := nodekit.PlanCodexQueuedNow(want, entries)
	if perr != nil {
		return refusal(perr.Code, perr.Message, nil)
	}

	if err := c.wire.call(ctx, "turn/steer", map[string]any{
		"threadId":       t.id,
		"expectedTurnId": turnID,
		"input":          codexSteerInput(entry.Text()),
	}, nil); err != nil {
		return err
	}

	if err := c.wire.call(ctx, "thread/queue/delete", map[string]any{
		"threadId":           t.id,
		"queuedSubmissionId": entry.ID,
	}, nil); err != nil {
		return codexQueueRemovalUncertain(entry.ID, err)
	}
	// Confirm over EVERY page, not just the first: the deleted id can only be proven gone once the
	// whole cursor chain has been read.
	_, after, lerr := codexQueueListAll(ctx, c, t.id)
	if lerr != nil {
		return codexQueueRemovalUncertain(entry.ID, lerr)
	}
	for _, e := range after {
		if e.ID == entry.ID {
			return codexQueueRemovalUncertain(entry.ID, nil)
		}
	}
	// The steer consumed the entry: drop the projected row at once instead of waiting for
	// thread/queue/changed or the cache TTL.
	texts := make([]string, 0, len(after))
	for _, e := range after {
		if tx := e.Text(); tx != "" {
			texts = append(texts, tx)
		}
	}
	n.rememberCodexQueueTexts(t.id, texts)
	_ = page
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

// codexActiveTurnForSendNow returns the turn to steer on the pinned owner. It prefers the turn the
// registry already tracks as live, then asks that same wire (activeTurn) when the snapshot lacks
// it. It never starts or resumes a turn.
func (n *Node) codexActiveTurnForSendNow(ctx context.Context, c *codexRemote, t remoteThread) string {
	c.mu.Lock()
	status, turn, ended := t.status, t.turn, t.ended
	if live, ok := c.threads[t.id]; ok {
		status, turn, ended = live.status, live.turn, live.ended
	}
	c.mu.Unlock()
	if turn != "" && turn != ended && (status == proto.StatusWorking || status == proto.StatusBlocked || status == "") {
		return turn
	}
	if id := c.activeTurn(ctx, t.id); id != "" && id != ended {
		return id
	}
	return ""
}

// codexSteerInput builds the single text input turn/steer expects.
func codexSteerInput(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text, "text_elements": []any{}}}
}

func codexQueueList(ctx context.Context, c *codexRemote, threadID, cursor string) (codexQueueListPage, error) {
	params := map[string]any{"threadId": threadID}
	if cursor != "" {
		params["cursor"] = cursor
	}
	var page codexQueueListPage
	err := c.wire.call(ctx, "thread/queue/list", params, &page)
	return page, err
}

// codexQueueListAll follows nextCursor until the queue is exhausted and returns every entry. It
// refuses past codexQueueMaxPages instead of truncating, because a truncated list cannot prove
// match uniqueness.
func codexQueueListAll(ctx context.Context, c *codexRemote, threadID string) (codexQueueListPage, []codexQueueEntry, error) {
	var all []codexQueueEntry
	cursor := ""
	var first codexQueueListPage
	for pageIndex := 0; pageIndex < codexQueueMaxPages; pageIndex++ {
		page, err := codexQueueList(ctx, c, threadID, cursor)
		if err != nil {
			return codexQueueListPage{}, nil, err
		}
		if pageIndex == 0 {
			first = page
		}
		all = append(all, page.Data...)
		if page.NextCursor == "" {
			return first, all, nil
		}
		cursor = page.NextCursor
	}
	return first, all, refusal("send_now_unrecognized", "Codex's queue has too many pages to check for a unique message.", nil)
}

// codexQueueRemovalUncertain reports that the text was steered but its persistent entry could not
// be confirmed removed: it may be delivered again at turn end. It mirrors the Claude send-now
// in-doubt outcome and never triggers a retry of the steer.
func codexQueueRemovalUncertain(id string, cause error) error {
	msg := "the Codex message was sent into the running turn but could not be removed from its queue"
	if cause != nil {
		msg += ": " + cause.Error()
	}
	_ = id
	return &rpc.Error{Code: "send_now_in_doubt", Message: msg, Data: json.RawMessage(`{"delivered":"unknown"}`)}
}
