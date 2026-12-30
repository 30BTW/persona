package node

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/sessionhistory"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/transcript"
)

func (n *Node) setCursorHistory(on bool) {
	c := &n.cursor
	if c.on.Swap(on) == on {
		return
	}
	if !on {
		c.history.Clear()
		c.wmu.Lock()
		for id, w := range c.watches {
			if w.stored { // a pane's watch is the pane's, even when its session id is cursor-cli-<uuid> (cursor_pane.go)
				w.cancel()
				delete(c.watches, id)
			}
		}
		c.wmu.Unlock()
	} else {
		n.ensureCursorHooksAsync()
	}
	n.notifySessionsSoon()
}

func (n *Node) cursorChats() []cursor.Chat {
	if !n.cursor.on.Load() {
		return nil
	}
	return n.cursor.history.Chats(n.home)
}

func (n *Node) cursorSnapshot(id string) (*cursor.Snapshot, error) {
	botmux, _ := n.botmuxSessionID(id) // asked at each look: botmux may take up a conversation that is being watched
	return n.cursor.history.StoredSnapshot(n.home, id, n.cursor.on.Load(), botmux)
}

func (n *Node) cursorOfflineRows(seen map[string]bool) []proto.Session {
	return cursor.OfflineRows(n.cursorChats(), seen, time.Now())
}

func (n *Node) cursorHistory(q historywire.Query, ownedOnly bool, runtimeIDs map[string]bool) []sessionhistory.Item[historywire.Row] {
	if ownedOnly {
		return nil
	}
	keep := n.listPolicy.KeepSnapshot()
	linked := n.cursorPanes.LinkedIDs()
	var out []sessionhistory.Item[historywire.Row]
	for _, ch := range n.cursorChats() {
		if runtimeIDs[ch.ID] || linked[ch.ID] || !q.In(ch.Modified) || !n.sessionScopeAllows(ch.Cwd) || n.restBlocked(ch.ID, ch.Cwd, keep) {
			continue
		}
		var r historywire.Row
		r.Session = cursor.Row(ch)
		r.Source = historySourceCursor
		r.ActiveAt = ch.Modified
		out = append(out, n.historyItem(r))
	}
	return sessionhistory.Sorted(out)
}

func (n *Node) cursorStored(method, id string) bool {
	if !strings.HasPrefix(method, "session.") || method == "session.start" || !n.cursor.on.Load() {
		return false
	}
	if _, live := n.agent(id); live {
		return false
	}
	return n.cursor.history.Handles(n.home, id)
}

func (n *Node) cursorOfflineCalls(ctx context.Context, method, id string, params json.RawMessage) (any, error) {
	snap := func() (*cursor.Snapshot, error) { return n.cursorSnapshot(id) }
	info := func() (any, error) { return n.cursor.history.InfoLookup(n.home, id, n.cursor.on.Load()) }
	if res, err, handled := n.cursorReadCalls(ctx, method, id, params, snap, info, true); handled {
		return res, err
	}
	return nil, errRuntimeUnsupported(cursor.Label, "这个操作（只读）")
}

func (n *Node) cursorReadCalls(ctx context.Context, method, id string, params json.RawMessage,
	snap func() (*cursor.Snapshot, error), info func() (any, error), stored bool) (any, error, bool) {
	read := func(q any) (json.RawMessage, error) { return cursor.ReadItems(snap, q) }
	var p cursor.ItemsParams
	_ = json.Unmarshal(params, &p)
	switch method {
	case "session.items":
		if p.UserInputs {
			if p.Highlights {
				res, err := n.runtimeUserInputsWithHighlights(ctx, id, p.BeforeSeq, p.MetaOnly, p.PendingToolUseIDs, p.StarredItemIDs, read)
				return res, err, true
			}
			res, err := n.runtimeUserInputs(ctx, id, p.BeforeSeq, p.MetaOnly, read)
			return res, err, true
		}
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		return cursor.ItemsOf(s, params), nil, true
	case proto.MethodSessionInputPreviews, proto.MethodSessionItemsWindow:
		res, err := serveSessionNavigation(ctx, runtimeNavigation{node: n, read: read}, method, params)
		return res, err, true
	case "session.item":
		s, err := snap()
		if err != nil {
			return nil, err, true
		}
		if it, ok := s.ItemByID(textfmt.FirstNonEmpty(p.ItemID, p.ID)); ok {
			return it, nil, true
		}
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.image", "session.visualization":
		return nil, &rpc.Error{Code: codeNotFound, Message: "no item"}, true
	case "session.info":
		res, err := info()
		return res, err, true
	case "session.watch":
		n.cursorWatchWith(rpc.ConnContext(ctx), id, snap, stored)
		return okResult(nil), nil, true
	case "session.unwatch":
		n.cursorUnwatch(id)
		return okResult(nil), nil, true
	case "session.seen":
		return okResult(nil), nil, true
	}
	return nil, nil, false
}

func (n *Node) cursorWatchWith(parent context.Context, id string, snap func() (*cursor.Snapshot, error), stored bool) {
	c := &n.cursor
	c.wmu.Lock()
	if c.watches == nil {
		c.watches = map[string]*cursorWatchHandle{}
	}
	if w, ok := c.watches[id]; ok {
		w.cancel()
	}
	ctx, cancel := context.WithCancel(parent)
	handle := &cursorWatchHandle{cancel: cancel, stored: stored}
	c.watches[id] = handle
	c.wmu.Unlock()
	before, _ := snap()
	every := cursor.WatchInterval()
	go func() {
		defer func() {
			c.wmu.Lock()
			if c.watches[id] == handle {
				delete(c.watches, id)
			}
			c.wmu.Unlock()
			cancel()
		}()
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			now, err := snap()
			if err != nil {
				if rpcCode(err) == codeNotFound && stored {
					return
				}
				continue
			}
			if now != before {
				n.pushCursorItems(id, before, now)
			}
			before = now
		}
	}()
}

func (n *Node) cursorUnwatch(id string) {
	c := &n.cursor
	c.wmu.Lock()
	if w, ok := c.watches[id]; ok {
		w.cancel()
		delete(c.watches, id)
	}
	c.wmu.Unlock()
}

func (n *Node) pushCursorItems(id string, before, now *cursor.Snapshot) {
	if n.peer == nil {
		return
	}
	items, fromSeq, toSeq, history, reset, changed := cursor.SnapshotDelta(before, now)
	if !changed {
		return
	}
	if reset {
		_ = n.peer.NotifyBulk(context.Background(), "session.items",
			withSpan(map[string]any{"session_id": id, "items": items}, transcript.Span{History: history, From: toSeq, To: toSeq}, true)) // zero-width: read again, not an empty conversation
		return
	}
	_ = n.peer.NotifyBulk(context.Background(), "session.items",
		withSpan(map[string]any{"session_id": id, "items": nonNil(items)}, transcript.Span{History: history, From: fromSeq, To: toSeq}, true))
}
