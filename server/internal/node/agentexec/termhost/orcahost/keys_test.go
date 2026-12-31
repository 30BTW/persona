package orcahost

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/xtermkeys"
)

// Keys become xterm bytes, modifiers included; keys that only move or interrupt do not count as typing.
func TestOrcaKeyBytes(t *testing.T) {
	for k, want := range map[string]string{
		"enter": "\r", "backspace": "\x7f", "ctrl+c": "\x03", "tab": "\t", "1": "1", "y": "y", "Y": "Y", "down": "\x1b[B",
		"space": " ", "ctrl+space": "\x00", "alt+b": "\x1bb", "alt+left": "\x1b[1;3D", "option+left": "\x1b[1;3D", "ctrl+left": "\x1b[1;5D",
		"shift+right": "\x1b[1;2C", "ctrl+up": "\x1b[1;5A", "ctrl+end": "\x1b[1;5F", "ctrl+shift+alt+up": "\x1b[1;8A",
		"f1": "\x1bOP", "f5": "\x1b[15~", "f12": "\x1b[24~", "alt+f12": "\x1b[24;3~",
		"shift+f1": "\x1b[1;2P", "delete": "\x1b[3~", "insert": "\x1b[2~", "pageup": "\x1b[5~", "pagedown": "\x1b[6~",
		"home": "\x1b[H", "end": "\x1b[F", "shift+home": "\x1b[1;2H", "shift+tab": "\x1b[Z", "backtab": "\x1b[Z",
		"alt+backspace": "\x1b\x7f", "alt+space": "\x1b ", "alt+tab": "\x1b\t", "shift+a": "A", "alt+2": "\x1b2",
		"shift+enter": "\x1b\r", "ctrl+enter": "\x1b[13;5u", "ctrl+a": "\x01", "esc": "\x1b", "ctrl+backspace": "\x08",
	} {
		got, ok := KeyBytes(k)
		shared, sharedOK := xtermkeys.KeyBytes(k)
		if !ok || got != want || ok != sharedOK || got != shared {
			t.Errorf("%s = (%q, %v), shared = (%q, %v), want (%q, true)", k, got, ok, shared, sharedOK, want)
		}
	}
	for _, k := range []string{"hyper+q", "f0", "f13", "ctrl+tab", "ctrl+1", "alt+shift+enter", ""} {
		b, ok := KeyBytes(k)
		shared, sharedOK := xtermkeys.KeyBytes(k)
		if ok || sharedOK || b != shared {
			t.Errorf("%q has bytes (%q, %v), shared (%q, %v)", k, b, ok, shared, sharedOK)
		}
	}
	for b, typing := range map[string]bool{"\r": false, "\x1b": false, "\x1b[1;3D": false, "\x1bOP": false, "\x03": false,
		"y": true, " ": true, "\x1bb": true, "\x1b[15~": false, "\x1b[Z": false, "": false, "\x7f": false} {
		got := orcaTypes(b)
		shared := xtermkeys.IsTypingKey(b)
		if got != typing || got != shared {
			t.Errorf("orcaTypes(%q) = %v, shared = %v, want %v", b, got, shared, typing)
		}
	}
}

// Pressing keys stops between keys when the caller gives up.
func TestOrcaKeysHonourContext(t *testing.T) {
	o, h, _ := plainHost(t)
	if _, _, err := h.terminals(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := h.SendKeys(ctx, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "esc", "esc", "esc")
	if err == nil || len(o.Writes()) > 1 {
		t.Errorf("keys after cancel: %v, %d writes", err, len(o.Writes()))
	}
}
