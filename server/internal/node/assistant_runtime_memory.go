package node

import (
	"context"
	"encoding/json"
	"os"

	"github.com/nwverse/persona/server/internal/localpath"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	toolMemoryRead  = nodeassistant.MemoryReadTool
	toolMemoryWrite = nodeassistant.MemoryWriteTool
)

func isMemoryTool(name string) bool {
	return nodeassistant.IsMemoryTool(name)
}

// recordedRuntimeSessionCwd keeps the session/runtime lookup on the node side:
// the projected state and runtime rows are owned by the root stores.
func (n *Node) recordedRuntimeSessionCwd(session string) string {
	if n == nil || session == "" {
		return ""
	}
	if n.state != nil {
		if st, ok := n.state.Get(session); ok && st.Cwd() != "" {
			return st.Cwd()
		}
	}
	if n.runtimes != nil {
		if row, _, ok := n.runtimes.rowOf(session); ok && row.Cwd != "" {
			return row.Cwd
		}
	}
	return ""
}

func (n *Node) sessionAllowsMemoryTools(session string) (string, bool) {
	if n == nil || session == "" {
		return "", false
	}
	return nodeassistant.SessionAllowsMemoryTools(w123MemoryDeps{n}, session)
}

// localMemoryOff applies the owner's assistant.auto_memory switch.
func (n *Node) localMemoryOff(ctx context.Context, cwd string) bool {
	return oneMemory(cwd) && n.sharedMemoryOff(ctx)
}

func (n *Node) sharedMemoryOff(ctx context.Context) bool {
	return n.assistantLark(ctx).AutoMemoryOff
}

func (n *Node) primaryMemoryWriter(ctx context.Context) bool {
	return n.assistantLark(ctx).PrimaryMemoryWriter
}

func (n *Node) memoryTools() []proto.Tool {
	return nodeassistant.MemoryTools()
}

func (n *Node) assistantMemoryTool(_ context.Context, tool, session string, raw json.RawMessage) proto.ToolResult {
	if n == nil || session == "" {
		return proto.TextResult("Memory tools require an assistant session", true)
	}
	return nodeassistant.AssistantMemoryTool(w123MemoryDeps{n}, tool, session, raw)
}

// w123MemoryDeps adapts the node stores and memory mutex to the
// node/assistant MemoryDeps port.
type w123MemoryDeps struct{ n *Node }

func (d w123MemoryDeps) OriginInbox(session string) bool {
	return d.n.assistantOrigin(session) == originInbox
}

func (d w123MemoryDeps) IsVisitor(session string) bool {
	return d.n.isVisitorSession(session)
}

func (d w123MemoryDeps) IsGuest(session string) bool {
	isGuest, _, _, _, _ := d.n.guestSessionInfo(session, "")
	return isGuest
}

func (d w123MemoryDeps) RecordedCwd(session string) string {
	return d.n.recordedRuntimeSessionCwd(session)
}

func (d w123MemoryDeps) AutoMemoryOff() bool {
	return d.n.sharedMemoryOff(context.Background())
}

func (d w123MemoryDeps) Mode(session string) string {
	mode, _ := d.n.modesOf(session)
	return mode
}

func (d w123MemoryDeps) LockMemory()   { d.n.memoryMu.Lock() }
func (d w123MemoryDeps) UnlockMemory() { d.n.memoryMu.Unlock() }

func (d w123MemoryDeps) MergedMemoryDir(cwd string) string {
	return d.n.mergedMemoryDir(cwd)
}

func (d w123MemoryDeps) OpenFile(root *os.Root, name string) (*os.File, error) {
	return localpath.OpenNoBlockInRoot(root, name)
}

func (d w123MemoryDeps) ValidName(name string) bool {
	return memoryNameRe.MatchString(name)
}

func (d w123MemoryDeps) InboxWriteRefusal() string {
	return inboxMemoryWriteRefusal
}
