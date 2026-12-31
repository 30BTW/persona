package classic

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/xtermkeys"
)

// classic.KeyBytes delegates to the shared xtermkeys encoder with identical sequences and unknown-key behavior.
func TestClassicKeyBytesParity(t *testing.T) {
	want := map[string]string{
		"enter": "\r", "return": "\r", "shift+enter": "\x1b\r", "alt+enter": "\x1b\r", "ctrl+enter": "\x1b[13;5u",
		"esc": "\x1b", "tab": "\t", "shift+tab": "\x1b[Z", "backtab": "\x1b[Z", "alt+tab": "\x1b\t",
		"backspace": "\x7f", "alt+backspace": "\x1b\x7f", "ctrl+backspace": "\x08",
		"space": " ", "ctrl+space": "\x00", "alt+space": "\x1b ",
		"y": "y", "Y": "Y", "1": "1", "shift+a": "A", "alt+b": "\x1bb", "ctrl+a": "\x01", "ctrl+c": "\x03",
		"up": "\x1b[A", "down": "\x1b[B", "home": "\x1b[H", "end": "\x1b[F",
		"shift+home": "\x1b[1;2H", "alt+left": "\x1b[1;3D", "option+left": "\x1b[1;3D",
		"ctrl+left": "\x1b[1;5D", "ctrl+end": "\x1b[1;5F", "ctrl+shift+alt+up": "\x1b[1;8A",
		"insert": "\x1b[2~", "delete": "\x1b[3~", "pageup": "\x1b[5~", "pagedown": "\x1b[6~",
		"f1": "\x1bOP", "shift+f1": "\x1b[1;2P", "f5": "\x1b[15~", "f12": "\x1b[24~", "alt+f12": "\x1b[24;3~",
	}
	for k, expected := range want {
		got, ok := KeyBytes(k)
		shared, sharedOK := xtermkeys.KeyBytes(k)
		if !ok || got != expected || ok != sharedOK || got != shared {
			t.Errorf("KeyBytes(%q) = (%q, %v), shared = (%q, %v), want (%q, true)", k, got, ok, shared, sharedOK, expected)
		}
	}
	for _, k := range []string{"", "hyper+q", "f0", "f13", "ctrl+tab", "ctrl+1", "alt+shift+enter"} {
		got, ok := KeyBytes(k)
		shared, sharedOK := xtermkeys.KeyBytes(k)
		if ok || sharedOK || got != shared {
			t.Errorf("KeyBytes(%q) = (%q, %v), shared = (%q, %v), want (\"\", false)", k, got, ok, shared, sharedOK)
		}
	}
}

// herdr 0.9 answers invalid_key for home, end, page up and page down (#4537), and herdr 0.8.0 types a plain tab for
// shift+tab: those go as their xterm bytes through pane.send_text, in order among the keys herdr is given by name.
func TestHerdrSendKeysWritesKeysHerdrCannotPress(t *testing.T) {
	f := newFakeHerdr(t)
	h := NewHost(&herdr.Client{Socket: f.sock}, nil)
	pane := host.PaneRef{Kind: host.Herdr, ID: "w1:p1"}
	if err := h.SendKeys(context.Background(), pane, "ctrl+x", "ctrl+s"); err != nil {
		t.Fatal(err)
	}
	if err := h.SendKeys(context.Background(), pane, "ctrl+end"); err != nil {
		t.Fatal(err)
	}
	if err := h.SendKeys(context.Background(), pane, "up", "pageup", "shift+home", "tab", "shift+tab", "backtab", "enter"); err != nil {
		t.Fatal(err)
	}
	assertTrace(t, f.trace("pane.send_keys", "pane.send_text"), []string{
		call("pane.send_keys", map[string]any{"pane_id": "w1:p1", "keys": []string{"ctrl+x", "ctrl+s"}}),
		call("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "\x1b[1;5F"}),
		call("pane.send_keys", map[string]any{"pane_id": "w1:p1", "keys": []string{"up"}}),
		call("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "\x1b[5~"}),
		call("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "\x1b[1;2H"}),
		call("pane.send_keys", map[string]any{"pane_id": "w1:p1", "keys": []string{"tab"}}),
		call("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "\x1b[Z"}),
		call("pane.send_text", map[string]any{"pane_id": "w1:p1", "text": "\x1b[Z"}),
		call("pane.send_keys", map[string]any{"pane_id": "w1:p1", "keys": []string{"enter"}}),
	})
}
