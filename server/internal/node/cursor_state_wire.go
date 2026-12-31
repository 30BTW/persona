package node

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

type cursorState struct {
	on atomic.Bool

	history cursor.HistoryStore

	wmu     sync.Mutex
	watches map[string]*cursorWatchHandle

	hooksMu    sync.Mutex
	hooksWait  sync.WaitGroup
	preCompact cursor.PreCompactStore
	roots      cursor.AssistantRootStore
}

type cursorACPBridgeState struct {
	mu          sync.Mutex
	cancel      context.CancelFunc
	done        chan struct{}
	instance    string
	defaultMode string
	active      *cursor.ACPBridge
}

type cursorWatchHandle struct {
	cancel context.CancelFunc
	stored bool
}

// cursorRuntime is Cursor CLI behind a connection.
type cursorRuntime struct{ plainRuntime }

// compose: a session whose row names no model goes on with the one the node last knew.
func (cursorRuntime) compose(n *Node, h *runtimeConn, session, _ string, req *agentexec.SendRequest) {
	if row, _ := h.row(session); n.state == nil || strings.TrimSpace(row.Model) != "" {
		return
	}
	if st, ok := n.state.Get(session); ok && strings.TrimSpace(st.Model()) != "" {
		req.FallbackModel, req.FallbackEffort = strings.TrimSpace(st.Model()), strings.TrimSpace(st.ModelEffort())
	}
}

func (cursorRuntime) describe(n *Node, _ *runtimeConn, _ string, row *proto.Session, _, _ string, _ *proto.SwarmSummary, info map[string]any) {
	if row == nil {
		return
	}
	pc := cursor.LookupPreCompactSessionInfo(row, n.cursorPreCompactPath(), &n.cursor.preCompact)
	if pc.ContextTokens() > 0 {
		info["context_tokens"] = pc.ContextTokens()
	}
	if pc.Compactions() > 0 {
		info["compactions"] = pc.Compactions()
	}
	if pc.ClearUsageUnknown() {
		delete(info, "usage_unknown")
	}
	if last := pc.LastCompaction(); last != nil {
		info["last_compaction"] = last
	}
}

func (cursorRuntime) refusedAuto(err error) bool {
	return runtimeextras.IsCursorAutoModeUnavailableErr(err)
}
