package claude

import (
	"strings"
)

// Where a Claude session is already open outside the panes Persona drives. The
// hub translates the refusal data's `where`; the words here are the node's own
// Chinese fallback and name no device.
const (
	WhereDesktop    = "desktop"
	WhereTerminal   = "terminal"
	WhereProgram    = "program"
	WhereOther      = "other"
	WhereAgentsList = "agents_list"
)

var whereNames = map[string]string{
	WhereDesktop:  "Claude 桌面版",
	WhereTerminal: "电脑上的一个终端",
	WhereProgram:  "电脑上的另一个程序",
	WhereOther:    "电脑上的另一个地方",
}

// WhereOpen reports where a Claude runs from its sessions-file entrypoint. The
// desktop app writes "claude-desktop" and, in some builds, a suffix
// ("claude-desktop-3p"); all of them are the desktop app.
func WhereOpen(entrypoint string) string {
	switch {
	case IsDesktopEntrypoint(entrypoint):
		return WhereDesktop
	case entrypoint == "cli":
		return WhereTerminal
	case strings.HasPrefix(entrypoint, "sdk"):
		return WhereProgram
	default:
		return WhereOther
	}
}

// OpenElsewhere finds the live Claude process that has id open outside the
// node's own process tree. excludePids holds the tracked identities of a warm
// start or assistant TUI; a record written by those processes, their process
// group or their descendants is the node's own and does not block a retry.
// The unfiltered post-stop guard passes no exclusions. The returned where is
// the refusal's location key.
func OpenElsewhere(procs []BgProc, id string, excludePids ...int) (pid int, where string, ok bool) {
	if id == "" {
		return 0, "", false
	}
	owned := make(map[int]struct{}, len(excludePids))
	for _, exclude := range excludePids {
		if exclude > 0 {
			owned[exclude] = struct{}{}
		}
	}
	for _, c := range procs {
		if c.sessionID != id || SessionPIDOwned(c.pid, owned) {
			continue
		}
		return c.pid, WhereOpen(c.entrypoint), true
	}
	return 0, "", false
}

// OpenElsewhereMessage words the refusal of a start, resume or send that would
// open the same transcript a running Claude already writes. An unknown where
// keeps the historical empty name; callers only pass values WhereOpen returned.
func OpenElsewhereMessage(where string) string {
	w := whereNames[where]
	if w != "" && w[0] < 0x80 {
		w = " " + w // "in the Claude desktop app": a space between Chinese and a Latin word
	}
	return "这个会话正在" + w + "里开着，Persona 不会再起一个 Claude 同时写它：在" + w +
		"里接着用，或者先在那边关掉它再发。这次没有发送。"
}
