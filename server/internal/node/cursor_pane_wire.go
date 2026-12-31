package node

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func (n *Node) noteCursorLaunch(pane, cwd string, at time.Time) {
	n.cursorPanes.NoteLaunch(pane, cwd, at)
}

// cursorHookKind handles a cursor.hook request: what the pane's Cursor or a pane-less ACP worker said.
// Pane events require a non-empty pane; preCompact may arrive without a pane and routes by conversation_id.
func (n *Node) cursorHookKind(req sockRequest) map[string]any {
	h, ok := cursor.ParseHookInput(req.Input)
	if !ok {
		return map[string]any{"ok": false}
	}
	now := time.Now()
	if h.IsPreCompact() {
		n.cursor.preCompact.Record(n.cursorPreCompactPath(), h.Conversation(), h.PreCompactReport(), now, n.activeCursorACPBridge())
		return map[string]any{"ok": true}
	}
	if req.Pane == "" {
		return map[string]any{"ok": false}
	}
	tp := cursor.SanitizeHookTranscriptPath(n.home, h.Conversation(), h.TranscriptPath())
	pane := n.ownPane(req.Pane)
	changed, ignore := n.cursorPanes.ApplyHook(pane, h, tp, now)
	if !ignore && changed {
		if sig, ok := n.watcherSignal(host.ParsePane(pane).Kind); ok {
			sig.Poke(false)
		}
		n.notifySessionsSoon()
	}
	return map[string]any{"ok": true}
}

func (n *Node) cursorTranscriptOf(native string) string {
	return n.cursorPanes.TranscriptOf(n.home, native)
}

func (n *Node) cursorPaneSessionID(a host.Agent, bound string) string {
	if r, ok := n.cursorPanes.Report(a.PaneID); ok {
		return cursor.IDPrefix + r.Conversation()
	}
	taken := n.cursorPanes.ClaimedElsewhere(a.PaneID)
	if native := n.cursorPanes.ProcessConversation(n.home, a.PaneID, a.ForegroundPID); native != "" && !taken[native] {
		return cursor.IDPrefix + native
	}
	if native, ok := cursor.ECursorNativeID(bound); ok && !n.cursorPanes.HasLaunch(a.PaneID) && !taken[native] {
		return cursor.IDPrefix + native
	}
	if native := n.cursorGuess(otherSession(a), a); native != "" {
		return cursor.IDPrefix + native
	}
	return ""
}

func (n *Node) cursorPaneLink(id string, a host.Agent) (native, path string, ok bool) {
	if r, ok := n.cursorPanes.Report(a.PaneID); ok && !cursor.IsBotmux(a) {
		path := r.Path()
		if path == "" {
			path = n.cursorTranscriptOf(r.Conversation())
		}
		return r.Conversation(), path, true
	}
	if native, ok := cursor.ECursorNativeID(id); ok {
		return native, n.cursorTranscriptOf(native), true
	}
	if native := n.cursorPanes.ProcessConversation(n.home, a.PaneID, a.ForegroundPID); native != "" && !n.cursorPanes.ClaimedElsewhere(a.PaneID)[native] {
		return native, n.cursorTranscriptOf(native), true
	}
	if native = n.cursorGuess(id, a); native == "" {
		return "", "", false
	}
	return native, n.cursorTranscriptOf(native), true
}

func (n *Node) cursorStartOf(id string, a host.Agent) (cursor.Launch, bool) {
	if l, ok := n.cursorPanes.LaunchOf(a.PaneID); ok {
		return l, true
	}
	if n.state == nil {
		return cursor.Launch{}, false
	}
	for _, key := range []string{id, otherSession(a)} {
		if key == "" {
			continue
		}
		st, ok := n.state.Get(key)
		if ok && !st.StartedAt().IsZero() && (st.Pane() == "" || st.Pane() == a.PaneID) {
			return cursor.NewLaunch(st.Cwd(), st.StartedAt().Add(-cursor.LaunchSlack)), true
		}
	}
	return cursor.Launch{}, false
}

func (n *Node) cursorGuess(id string, a host.Agent) string {
	return n.cursorPanes.Guess(n.home, a.PaneID, a.Title, a.Cwd, func() (cursor.Launch, bool) {
		return n.cursorStartOf(id, a)
	})
}

func (n *Node) cursorPaneSnapshot(id string, a host.Agent) (*cursor.Snapshot, error) {
	native, path, ok := n.cursorPaneLink(id, a)
	if !ok || path == "" {
		return nil, &rpc.Error{Code: codeNotFound, Message: "Cursor CLI conversation not linked yet"}
	}
	return n.cursor.history.PaneSnapshot(a.PaneID, id, cursor.IDPrefix+native, path)
}

func (n *Node) cursorPaneCall(ctx context.Context, method, id string, a host.Agent, params json.RawMessage) (any, error, bool) {
	snap := func() (*cursor.Snapshot, error) {
		cur, ok := n.agent(id)
		if !ok {
			cur = a
		}
		return n.cursorPaneSnapshot(id, cur)
	}
	info := func() (any, error) {
		native, path, _ := n.cursorPaneLink(id, a)
		res := map[string]any{"session_id": id, "agent": cursorAgent, "cwd": a.Cwd, "transcript_path": path,
			"context_tokens": 0, "output_tokens": 0, "compactions": 0, "turns": 0, "usage_unknown": true}
		if native != "" {
			res["native_session_id"] = native
		}
		return res, nil
	}
	if _, err := snap(); err != nil && method == "session.items" {
		var p cursor.ItemsParams
		_ = json.Unmarshal(params, &p)
		notice := i18n.T(i18n.From(ctx), "node-cursor.pane_unlinked")
		items := cursor.UnlinkedPaneItems(cursorAgent, notice, time.Now(), p.UserInputs)
		return map[string]any{"items": items, "has_more": false, "history": cursor.UnlinkedPaneHistory(cursorAgent, id), "to_seq": 1}, nil, true
	}
	return n.cursorReadCalls(ctx, method, id, params, snap, info, false)
}

// decorateCursorPane completes s, the row of pane a, from its conversation, and answers the id Cursor's history lists
// that under ("" while not linked).
func (n *Node) decorateCursorPane(s *proto.Session, id string, a host.Agent) string {
	native, path, ok := n.cursorPaneLink(id, a)
	if !ok {
		return ""
	}
	listed := cursor.IDPrefix + native
	n.cursorPanes.DecoratePane(s, &n.cursor.history, a.PaneID, id, listed, path, snippet)
	return listed
}

func (c cursorCLI) status(id string, a host.Agent, now time.Time, _ *listRound) string {
	n := c.n
	return n.cursorPanes.Status(a, n.workAgentStatus(a, now), now, n.cursorTranscriptOf, func() string {
		if _, path, ok := n.cursorPaneLink(id, a); ok {
			return path
		}
		return ""
	})
}

// cursorCLI is Cursor's CLI, whose pane Herdr drives.
type cursorCLI struct{ plainCLI }

func (cursorCLI) live(r *listedPane) liveRow { return cursorPaneRow{r} }

type cursorPaneRow struct{ *listedPane }

func (r cursorPaneRow) merge() {
	r.drivenByHost()
	r.covers = r.n.decorateCursorPane(&r.s, r.id, r.a) // its linked conversation (cursor_pane.go)
}

// linkedCursorPanes is, by the id Cursor's history lists a conversation under, the pane row running it.
func linkedCursorPanes(rows []*listedPane) map[string]string {
	linked := map[string]string{}
	for _, r := range rows {
		if _, ok := r.steps.(cursorPaneRow); ok && r.covers != "" {
			linked[r.covers] = r.id
		}
	}
	return linked
}
