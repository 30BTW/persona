package claude

import (
	"reflect"
	"strings"
	"testing"
)

// TestTrustKeys covers Claude Code's folder/repository trust prompt key choice. The 2026-12 "Trust this
// repository?" wording opens with the cursor on "No, exit" (the first row), so the answer must walk down to the
// explicit Yes row before Enter; an unlocatable cursor or a missing Yes choice returns nil (fail closed).
func TestTrustKeys(t *testing.T) {
	screen := func(lines ...string) string { return strings.Join(lines, "\n") }
	for _, tc := range []struct {
		name   string
		screen string
		want   []string
	}{
		{"cursor already on yes", screen(
			"Do you trust this folder?",
			"  > Yes, I trust this folder",
			"    No, exit",
		), []string{"enter"}},
		// "❯" sits on the Yes line here, so no movement is needed.
		{"numbered cursor on yes", screen(
			"Do you trust this folder?",
			"  ❯ 1. Yes, proceed",
			"    2. No, exit",
		), []string{"enter"}},
		{"cursor on no moves up", screen(
			"Do you trust this folder?",
			"   1. Yes, I trust this folder",
			"  ❯ 2. No, exit",
		), []string{"up", "enter"}},
		{"multi-step cursor", screen(
			"So, do you trust this folder?",
			"   1. Yes, I trust this folder",
			"   2. No, exit",
			"   3. Something else",
			"  ❯ 4. Another choice",
		), []string{"up", "up", "up", "enter"}},
		// Real 2026-12 capture shape: title capitalized, checkout path and the
		// "Opened from" parent line, cursor on the first row "No, exit".
		{"repository prompt, cursor on no moves down", screen(
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"Opened from /home/alice/work/parent-checkout",
			"",
			"Files here can run code without asking. Learn more: https://example.invalid/permissions",
			"",
			"❯ No, exit",
			"  Yes, I trust this repository",
			"enter to confirm · esc to cancel",
		), []string{"down", "enter"}},
		{"repository prompt, cursor already on yes", screen(
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"",
			"  No, exit",
			"❯ Yes, I trust this repository",
			"enter to confirm · esc to cancel",
		), []string{"enter"}},
		{"repository prompt, numbered, cursor on no", screen(
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"",
			"❯ 1. No, exit",
			"  2. Yes, I trust this repository",
		), []string{"down", "enter"}},
		{"repository prompt, numbered, cursor on yes", screen(
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"",
			"  1. No, exit",
			"❯ 2. Yes, I trust this repository",
		), []string{"enter"}},
		{"repository prompt, no cursor marker yet", screen(
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"",
			"  No, exit",
			"  Yes, I trust this repository",
		), nil},
		// A bare shell prompt left above a half-drawn dialog must not be read as
		// the option cursor: the dialog's own cursor has not rendered yet, so the
		// answer stays nil (fail closed) instead of walking from the shell line.
		{"half-rendered prompt with bare shell prompt above", screen(
			">",
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"",
			"  No, exit",
			"  Yes, I trust this repository",
		), nil},
		{"half-rendered prompt with bare '> ' shell prompt above", screen(
			"> ",
			"Do you trust this folder?",
			"  No, exit",
			"  Yes, I trust this folder",
		), nil},
		// A real dialog cursor below the shell line still wins (last marker).
		{"bare shell prompt above real repository cursor", screen(
			">",
			"Trust this repository?",
			"❯ No, exit",
			"  Yes, I trust this repository",
		), []string{"down", "enter"}},
		// The legacy "> " option cursor (with its label) is still recognized.
		{"legacy option cursor with label after bare shell prompt", screen(
			"$ ls",
			">",
			"Do you trust this folder?",
			"  > Yes, I trust this folder",
			"    No, exit",
		), []string{"enter"}},
		{"repository prompt, yes option missing", screen(
			"Trust this repository?",
			"/home/alice/work/my-repo",
			"",
			"❯ No, exit",
			"  Learn more",
		), nil},
		{"no dialog: empty screen", "", nil},
		{"no dialog: ready prompt", "⏺ Hello\n> \n  ? for shortcuts", nil},
		{"no dialog: no yes option rendered yet", "Do you trust this folder?", nil},
		{"no dialog: repository question without choices yet", "Trust this repository?", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TrustKeys(tc.screen); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("screen %q: got %#v, want %#v", tc.screen, got, tc.want)
			}
		})
	}
}

// TestTrustDialogShown pins the recognition predicate shared by the start-dialog table and the terminal permission
// classifier: all three question wordings are known, unrelated screens are not.
func TestTrustDialogShown(t *testing.T) {
	for _, s := range []string{
		"Do you trust this folder?",
		"Trust this folder?",
		"Trust this repository?",
		"trust this repository?\n/path",
	} {
		if !TrustDialogShown(s) {
			t.Errorf("TrustDialogShown(%q) = false, want true", s)
		}
	}
	for _, s := range []string{
		"",
		"⏺ Hello\n> \n  ? for shortcuts",
		"Choose the text style that looks best with your terminal",
		"Trust the process and keep going",
	} {
		if TrustDialogShown(s) {
			t.Errorf("TrustDialogShown(%q) = true, want false", s)
		}
	}
}
