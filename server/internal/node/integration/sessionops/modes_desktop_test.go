package sessionops_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// An Antigravity Desktop conversation switches between its own approval and Turbo (bypassPermissions) alone: its row
// lists the two beside modes false, so the apps show neither Claude Code's modes nor an effort, and a row that says it
// cannot switch lists none. A conversation dispatched read-only is never switched.
func TestDesktopRowsListTheirPermissionModes(t *testing.T) {
	const (
		desktop  = "antigravity-desktop"
		able     = "desktop-agy-11111111-2222-4333-8444-555555555551"
		unable   = "desktop-agy-11111111-2222-4333-8444-555555555552"
		readonly = "desktop-agy-11111111-2222-4333-8444-555555555553"
	)
	saved := map[string]any{readonly: map[string]any{"launcher": desktop, "cwd": "/w", "dispatch_readonly": true}}
	eachModeWith(t, saved, func(t *testing.T, n *testNode) {
		both := []string{proto.ModeDefault, proto.ModeBypass}
		c := n.connect(plugin{id: desktop, caps: map[string]bool{"send": true, "modes": true}})
		row := func(id string, capabilities map[string]any) map[string]any {
			return map[string]any{"session_id": id, "agent": desktop, "status": proto.StatusIdle, "cwd": "/w", "capabilities": capabilities}
		}
		c.tell("runtime.sessions", map[string]any{"sessions": []map[string]any{
			row(able, map[string]any{"permission_modes": both}),
			row(unable, map[string]any{"modes": false}),
			row(readonly, map[string]any{"permission_modes": both}),
		}})
		for id, want := range map[string][]string{able: both, unable: nil, readonly: both} {
			n.untilRow(id+" with its modes", id, func(s proto.Session) bool {
				got := s.Capabilities
				return got != nil && got.Modes != nil && !*got.Modes && got.PermissionModes == proto.PermissionModeSetOf(want...)
			})
		}
		turbo := map[string]any{"permission_mode": proto.ModeBypass}
		if have := n.ask("session.modes", able, turbo); have.code != "" {
			t.Errorf("switching to Turbo: the manager read %+v", have)
		}
		if have := n.ask("session.modes", readonly, turbo); have.code == "" {
			t.Errorf("a conversation dispatched read-only was switched: %+v", have)
		}
		if asked := c.asked("session.modes"); len(asked) != 1 {
			t.Errorf("Desktop was asked %d times, want once: %q", len(asked), asked)
		}
	})
}
