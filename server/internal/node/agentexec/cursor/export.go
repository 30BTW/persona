package cursor

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

type (
	ACPBridge   = cursorACPBridge
	Chat        = cursorChat
	Snapshot    = cursorSnapshot
	PaneReport  = cursorPaneReport
	Launch      = cursorLaunch
	ItemsParams = cursorItemsParams
)

var (
	ACPPermissionModes = cursorACPPermissionModes
	ACPBridgeRestart   = cursorACPBridgeRestart
)

const (
	ACPRuntimeID           = cursorACPRuntimeID
	ApprovalPrefix         = cursorApprovalPrefix
	CodeACPAuthRequired    = codeCursorACPAuthRequired
	CodeACPHandshakeFailed = codeCursorACPHandshakeFailed
	CodeACPUnavailable     = codeCursorACPUnavailable
	IDPrefix               = cursorIDPrefix
	Label                  = cursorLabel
	LaunchSlack            = cursorLaunchSlack
)

func HooksState(path string, want map[string]json.RawMessage) (string, error) {
	return cursorHooksState(path, want)
}
func EditHooks(path string, want map[string]json.RawMessage) (bool, error) {
	return editCursorHooks(path, want)
}
func HooksWanted(bin, dir, home string) map[string]json.RawMessage {
	return cursorHooksWanted(bin, dir, home)
}

func Root(home string) string              { return cursorRoot(home) }
func WorkspaceDir(root, cwd string) string { return cursorWorkspaceDir(root, cwd) }
func FindAgentExecutable() string          { return findCursorAgentExecutable() }

func NewACPBridge(home string, conn io.ReadWriteCloser, logf func(string, ...any)) *ACPBridge {
	return newCursorACPBridge(home, conn, logf)
}

func ItemsOf(s *Snapshot, raw json.RawMessage) agentjson.Object { return cursorItemsOf(s, raw) }
func Row(ch Chat) proto.Session                                 { return cursorRow(ch) }

// Botmux is s as a conversation botmux runs: its user lines carry who wrote them (proto.Item.Botmux), read back from
// botmux's wrapper. Only for a conversation known to be botmux's. The same s gives the same snapshot, so a watcher
// still tells an unchanged transcript by its pointer. The history is another one than s's: whoever has read s reads the
// conversation again, now with the senders.
func (s *Snapshot) Botmux() *Snapshot {
	s.botmuxOnce.Do(func() {
		s.botmux = &Snapshot{info: s.info, path: s.path, mtime: s.mtime, size: s.size, length: s.length, digest: s.digest,
			history: s.history + "-botmux", toSeq: s.toSeq, items: transcript.DecorateBotmux(s.items)}
	})
	return s.botmux
}

func (s *Snapshot) Items() []proto.Item { return s.items }
func (s *Snapshot) ToSeq() int          { return s.toSeq }
func (s *Snapshot) History() string     { return s.history }

func (b *ACPBridge) SetDefaultMode(m string) { b.setDefaultMode(m) }
func (b *ACPBridge) InstanceID() string      { return b.instance }
func (b *ACPBridge) RunContext(ctx context.Context, version string) error {
	return b.run(ctx, version)
}

func NewLaunch(cwd string, at time.Time) Launch {
	return cursorLaunch{cwd: cwd, at: at}
}

func (r PaneReport) Conversation() string { return r.conversation }
func (r PaneReport) Path() string         { return r.path }
