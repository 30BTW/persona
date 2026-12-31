package claude

import "testing"

// Where a session already open elsewhere is reported, and the words that
// refuse a second writer. The hub translates `where`; this is the node's
// fallback wording and must keep naming no device.
func TestWhereOpenAndMessage(t *testing.T) {
	for _, c := range []struct {
		entrypoint, wantWhere, wantWord string
	}{
		{"claude-desktop", WhereDesktop, "Claude 桌面版"},
		{"claude-desktop-3p", WhereDesktop, "Claude 桌面版"},
		{"cli", WhereTerminal, "电脑上的一个终端"},
		{"sdk-daemon", WhereProgram, "电脑上的另一个程序"},
		{"other", WhereOther, "电脑上的另一个地方"},
	} {
		if got := WhereOpen(c.entrypoint); got != c.wantWhere {
			t.Errorf("WhereOpen(%q) = %q, want %q", c.entrypoint, got, c.wantWhere)
		}
		name := c.wantWord
		if name[0] < 0x80 {
			name = " " + name
		}
		want := "这个会话正在" + name + "里开着，Persona 不会再起一个 Claude 同时写它：在" + name +
			"里接着用，或者先在那边关掉它再发。这次没有发送。"
		if got := OpenElsewhereMessage(c.wantWhere); got != want {
			t.Errorf("OpenElsewhereMessage(%q) = %q, want %q", c.wantWhere, got, want)
		}
	}
}
