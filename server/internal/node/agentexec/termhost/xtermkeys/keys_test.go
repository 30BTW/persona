package xtermkeys

import "testing"

func TestKeyBytes(t *testing.T) {
	want := map[string]string{
		// Plain keys and legacy overrides.
		"enter":          "\r",
		"return":         "\r",
		"shift+enter":    "\x1b\r",
		"alt+enter":      "\x1b\r",
		"ctrl+enter":     "\x1b[13;5u",
		"ctrl+j":         "\n",
		"esc":            "\x1b",
		"escape":         "\x1b",
		"alt+esc":        "\x1b\x1b",
		"tab":            "\t",
		"shift+tab":      "\x1b[Z",
		"backtab":        "\x1b[Z",
		"alt+tab":        "\x1b\t",
		"backspace":      "\x7f",
		"alt+backspace":  "\x1b\x7f",
		"ctrl+backspace": "\x08",
		"space":          " ",
		"ctrl+space":     "\x00",
		"alt+space":      "\x1b ",

		// Single printable characters preserve case.
		"1": "1",
		"y": "y",
		"Y": "Y",
		"a": "a",
		"A": "A",
		" ": " ",

		// Whitespace trimming and case-insensitive key names.
		"  Shift+Tab  ": "\x1b[Z",
		"CTRL+END":      "\x1b[1;5F",
		"Return":        "\r",

		// Cursor keys (CSI <c> / CSI 1;<mod><c>).
		"up":                "\x1b[A",
		"down":              "\x1b[B",
		"right":             "\x1b[C",
		"left":              "\x1b[D",
		"home":              "\x1b[H",
		"end":               "\x1b[F",
		"shift+home":        "\x1b[1;2H",
		"shift+right":       "\x1b[1;2C",
		"alt+left":          "\x1b[1;3D",
		"option+left":       "\x1b[1;3D",
		"meta+left":         "\x1b[1;3D",
		"ctrl+up":           "\x1b[1;5A",
		"ctrl+left":         "\x1b[1;5D",
		"control+right":     "\x1b[1;5C",
		"ctrl+end":          "\x1b[1;5F",
		"ctrl+shift+alt+up": "\x1b[1;8A",

		// Tilde keys (CSI <n> ~ / CSI <n>;<mod> ~).
		"insert":       "\x1b[2~",
		"delete":       "\x1b[3~",
		"pageup":       "\x1b[5~",
		"pagedown":     "\x1b[6~",
		"f5":           "\x1b[15~",
		"f6":           "\x1b[17~",
		"f7":           "\x1b[18~",
		"f8":           "\x1b[19~",
		"f9":           "\x1b[20~",
		"f10":          "\x1b[21~",
		"f11":          "\x1b[23~",
		"f12":          "\x1b[24~",
		"ctrl+delete":  "\x1b[3;5~",
		"shift+pageup": "\x1b[5;2~",
		"alt+f12":      "\x1b[24;3~",

		// SS3 function keys F1-F4 (SS3 P-S / CSI 1;<mod> P-S).
		"f1":            "\x1bOP",
		"f2":            "\x1bOQ",
		"f3":            "\x1bOR",
		"f4":            "\x1bOS",
		"shift+f1":      "\x1b[1;2P",
		"alt+f2":        "\x1b[1;3Q",
		"ctrl+f3":       "\x1b[1;5R",
		"ctrl+shift+f4": "\x1b[1;6S",

		// Alt fallback for plain key aliases.
		"alt+return":  "\x1b\r",
		"alt+escape":  "\x1b\x1b",
		"alt+backtab": "\x1b\x1b[Z",

		// Character modifiers.
		"shift+a":    "A",
		"alt+b":      "\x1bb",
		"alt+2":      "\x1b2",
		"ctrl+a":     "\x01",
		"ctrl+c":     "\x03",
		"ctrl+z":     "\x1a",
		"ctrl+[":     "\x1b",
		"ctrl+\\":    "\x1c",
		"ctrl+]":     "\x1d",
		"ctrl+^":     "\x1e",
		"ctrl+_":     "\x1f",
		"ctrl+@":     "\x00",
		"ctrl+2":     "\x00",
		"alt+ctrl+c": "\x1b\x03",
	}
	for k, expected := range want {
		got, ok := KeyBytes(k)
		if !ok || got != expected {
			t.Errorf("KeyBytes(%q) = (%q, %v), want (%q, true)", k, got, ok, expected)
		}
	}

	unknown := []string{
		"",
		"   ",
		"hyper+q",
		"f0",
		"f13",
		"ctrl+tab",
		"ctrl+1",
		"shift+",
		"alt+shift+enter",
		"ctrl+enter+x",
		"unknownkey",
		"\x01",
		"\x7f",
	}
	for _, k := range unknown {
		if b, ok := KeyBytes(k); ok {
			t.Errorf("KeyBytes(%q) = (%q, true), want (\"\", false)", k, b)
		}
	}
}

func TestIsTypingKey(t *testing.T) {
	cases := map[string]bool{
		"":          false,
		"\r":        false,
		"\n":        false,
		"\t":        false,
		"\x00":      false,
		"\x03":      false,
		"\x1b":      false,
		"\x1b\x1b":  false,
		"\x7f":      false,
		"\x1b[A":    false,
		"\x1b[1;3D": false,
		"\x1b[15~":  false,
		"\x1b[Z":    false,
		"\x1bOP":    false,
		"y":         true,
		"A":         true,
		" ":         true,
		"\x1bb":     true,
		"\x1b ":     true,
		"\x1b2":     true,
		"\x1b[":     true, // literal '[' after alt's ESC, not a CSI sequence
		"\x1bO":     true, // literal 'O' after alt's ESC, not an SS3 sequence
	}
	for b, want := range cases {
		if got := IsTypingKey(b); got != want {
			t.Errorf("IsTypingKey(%q) = %v, want %v", b, got, want)
		}
	}
}
