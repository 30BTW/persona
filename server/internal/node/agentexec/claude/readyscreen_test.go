package claude

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func screenFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "screen", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Relocated from server/internal/node/node_test.go.
func TestInputBoxVisible(t *testing.T) {
	visible := []string{
		"⏺ done\n\n> \n  ? for shortcuts",
		"  shift+tab to cycle",
		"mode: bypass permissions",
		"esc to interrupt",
		"────\n❯ \n────\n  ⏸ manual mode on · ← for agents", // 2.1.206, default permission mode
	}
	for _, s := range visible {
		if !InputBoxVisible(s) {
			t.Fatalf("should be visible: %q", s)
		}
	}
	for _, s := range []string{"", "Compiling…", "⏺ Reading file", "Downloading"} {
		if InputBoxVisible(s) {
			t.Fatalf("should not be visible: %q", s)
		}
	}
}

// Relocated from server/internal/node/node_test.go:
// A machine whose Claude Code has never run shows the first-run theme picker with the cursor already on the first
// choice, so accepting it is one Enter (2.1.318, "Choose the text style that looks best with your terminal").
func TestThemePickerAcceptKeys(t *testing.T) {
	screen := strings.Join([]string{
		"╭──────────────────────────────────────────────╮",
		"│ Choose the text style that looks best with   │",
		"│ your terminal                                │",
		"│                                              │",
		"│ ❯ 1. Dark mode                               │",
		"│   2. Light mode                              │",
		"│   3. Dark mode (colorblind-friendly)         │",
		"│   4. Auto (match terminal)                   │",
		"╰──────────────────────────────────────────────╯",
	}, "\n")
	if got := ThemePickerKeys(screen); !reflect.DeepEqual(got, []string{"enter"}) {
		t.Fatalf("got %v", got)
	}

	// The cursor on a later choice walks back up to the first one.
	onLight := strings.Join([]string{
		"Choose the text style that looks best with your terminal",
		"  1. Dark mode",
		"❯ 2. Light mode",
		"  3. Auto (match terminal)",
	}, "\n")
	if got := ThemePickerKeys(onLight); !reflect.DeepEqual(got, []string{"up", "enter"}) {
		t.Fatalf("got %v", got)
	}
}

// Relocated from server/internal/node/node_test.go:
// Claude Code 2.1.318 on a fresh machine draws its choices without numbers, "Auto (match terminal)" first and the cursor
// on the default (screen fixture captured 2026-11-07). The numbered match never fired on it and the start timed out on
// this screen; Enter takes the highlighted choice.
func TestThemePickerUnnumberedChoices(t *testing.T) {
	picker := screenFixture(t, "claude-2.1.318-theme-picker-120.txt")
	if got := ThemePickerKeys(picker); !reflect.DeepEqual(got, []string{"enter"}) {
		t.Fatalf("2.1.318 picker: got %v", got)
	}
	if got := firstRunKeys(picker); !reflect.DeepEqual(got, []string{"enter"}) {
		t.Fatalf("firstRunKeys on the picker: got %v", got)
	}
	// The list is drawn but not its cursor yet; the ❯ above the question is the shell prompt that ran claude.
	noCursor := strings.Join([]string{
		"❯ claude --settings /tmp/s.json",
		"Choose the text style that looks best with your terminal",
		"To change this later, run /theme",
		"",
		"    Auto (match terminal)",
		"    Dark mode",
	}, "\n")
	if got := ThemePickerKeys(noCursor); got != nil {
		t.Fatalf("no cursor in the list yet: got %v", got)
	}
}

// Relocated from server/internal/node/node_test.go:
// After the style picker a fresh 2.1.318 shows its security notes, which wait only for Enter.
func TestSecurityNotesKeys(t *testing.T) {
	notes := screenFixture(t, "claude-2.1.318-security-notes-120.txt")
	if got := firstRunKeys(notes); !reflect.DeepEqual(got, []string{"enter"}) {
		t.Fatalf("security notes: got %v", got)
	}
	for _, screen := range []string{"", "⏺ done\n\n> \n  ? for shortcuts", "Press Enter to continue…", "Security notes: see below",
		screenFixture(t, "claude-2.1.318-theme-picker-120.txt")} {
		if got := SecurityNotesKeys(screen); got != nil {
			t.Fatalf("screen %q produced %v", screen, got)
		}
	}
}

// Relocated from server/internal/node/node_test.go:
// Anything that is not the theme picker produces no keys, so waitReady keeps polling instead of pressing Enter into
// a prompt that would send it as the first message.
func TestThemePickerNotShown(t *testing.T) {
	for _, screen := range []string{
		"",
		"⏺ done\n\n> \n  ? for shortcuts",
		"Do you trust this folder?",
		"Choose the text style…", // a truncated render, before the question completes
		"Select login method:",
	} {
		if got := ThemePickerKeys(screen); got != nil {
			t.Fatalf("screen %q produced %v", screen, got)
		}
	}
}

// Relocated from server/internal/node/node_test.go:
// A first-run screen the node cannot complete by itself is named at once rather than after the whole timeout.
func TestFirstRunScreenAwaitingThePerson(t *testing.T) {
	bypass := "WARNING: Claude Code running in Bypass Permissions mode\n❯ No, exit\n  Yes, I accept\nEnter to confirm · Esc to cancel"
	if got := firstRunScreen(bypass); !strings.Contains(got, "Bypass Permissions") || !strings.Contains(got, "default") {
		t.Fatalf("bypass confirmation must name the cause and the normal-mode remedy: %q", got)
	}
	if keys := firstRunKeys(bypass); keys != nil {
		t.Fatalf("bypass permission must not be accepted automatically: %v", keys)
	}
	login := strings.Join([]string{
		"Welcome to Claude Code",
		"Select login method:",
		"❯ 1. Claude account with subscription",
		"  2. Anthropic Console account",
	}, "\n")
	if got := firstRunScreen(login); !strings.Contains(got, "sign-in screen") {
		t.Fatalf("login screen: %q", got)
	}
	if got := firstRunScreen("Choose the text style that looks best with your terminal"); got != "" {
		t.Fatalf("the theme picker is handled, not reported: %q", got)
	}
	if got := firstRunScreen("⏺ done\n\n> \n  ? for shortcuts"); got != "" {
		t.Fatalf("a ready screen is not a first-run screen: %q", got)
	}
}

// Relocated from server/internal/node/bypassconfirm_test.go:
// Only Claude Code's Bypass Permissions confirmation gets keys, and they choose "Yes, I accept" wherever the cursor
// is. A permission, the trust dialog (whose other choice is "No, exit" too), a picker or a bare "Yes, I accept"
// without the warning get none.
func TestBypassConfirmKeys(t *testing.T) {
	confirm := screenFixture(t, "claude-2.1.322-bypass-confirm-160.txt")
	if got := BypassConfirmKeys(confirm); !slices.Equal(got, []string{"down", "enter"}) {
		t.Errorf("cursor on No: %v", got)
	}
	onYes := strings.Replace(strings.Replace(confirm, "❯ No, exit", "  No, exit", 1), "    Yes, I accept", "  ❯ Yes, I accept", 1)
	if got := BypassConfirmKeys(onYes); !slices.Equal(got, []string{"enter"}) {
		t.Errorf("cursor on Yes: %v", got)
	}
	for _, name := range []string{"claude-2.1.312-trust-162.txt", "claude-2.1.316-danger-placeholder-100.txt",
		"claude-2.1.312-model-picker-162.txt", "claude-2.1.312-empty-162.txt"} {
		if got := BypassConfirmKeys(screenFixture(t, name)); got != nil {
			t.Errorf("%s: %v", name, got)
		}
	}
	if got := BypassConfirmKeys("Do you want to proceed?\n❯ No, exit\n  Yes, I accept\nEnter to confirm · Esc to cancel"); got != nil {
		t.Errorf("no warning: %v", got)
	}
}

// Claude Code 2.1.358's Bypass Permissions confirmation in a 53-column pane wraps the warning's first sentence onto
// two adjacent rows while the choices and the cursor stay on their own rows. The warning is rejoined only to locate
// it, and the last wrapped row is where the choices are read from; the choices and cursor are still matched as
// whole rows, so a half-drawn box, a missing cursor, the warning split across non-adjacent rows, or prose that only
// mentions the sentence presses nothing.
func TestBypassConfirmKeysNarrow(t *testing.T) {
	confirm := screenFixture(t, "claude-2.1.358-bypass-confirm-53.txt")
	if got := BypassConfirmKeys(confirm); !slices.Equal(got, []string{"down", "enter"}) {
		t.Errorf("cursor on No: %v", got)
	}
	onYes := strings.Replace(strings.Replace(confirm, "❯ No, exit", "  No, exit", 1), "    Yes, I accept", "  ❯ Yes, I accept", 1)
	if got := BypassConfirmKeys(onYes); !slices.Equal(got, []string{"enter"}) {
		t.Errorf("cursor on Yes: %v", got)
	}

	rows := func(lines ...string) string { return strings.Join(lines, "\n") }
	// The Yes choice has not been drawn yet below the wrapped warning.
	if got := BypassConfirmKeys(rows(
		"  WARNING: Claude Code running in Bypass Permissions",
		"  mode",
		"",
		"  ❯ No, exit",
	)); got != nil {
		t.Errorf("yes choice missing: %v", got)
	}
	// Both choices are drawn but neither row carries the cursor.
	if got := BypassConfirmKeys(rows(
		"  WARNING: Claude Code running in Bypass Permissions",
		"  mode",
		"",
		"    No, exit",
		"    Yes, I accept",
	)); got != nil {
		t.Errorf("cursor missing: %v", got)
	}
	// The warning's words continue only after a blank row: not one wrapped sentence.
	if got := BypassConfirmKeys(rows(
		"  WARNING: Claude Code running in Bypass Permissions",
		"",
		"  mode",
		"  ❯ No, exit",
		"    Yes, I accept",
	)); got != nil {
		t.Errorf("warning split across non-adjacent rows: %v", got)
	}
	// The sentence is only prose above the choices; a wrapped paragraph is not the warning block.
	if got := BypassConfirmKeys(rows(
		"⏺ Earlier run said Claude Code running in Bypass",
		"  Permissions mode. Be careful.",
		"  ❯ No, exit",
		"    Yes, I accept",
	)); got != nil {
		t.Errorf("prose mentions the sentence: %v", got)
	}
	// A help line containing "Yes, I accept" while the real Yes row has not drawn is not the choice: substring
	// matching would walk the cursor onto the prose row and press Enter.
	if got := BypassConfirmKeys(rows(
		"  WARNING: Claude Code running in Bypass Permissions",
		"  mode",
		"",
		"  ❯ No, exit",
		"  Choose Yes, I accept to continue, or No, exit to leave.",
	)); got != nil {
		t.Errorf("yes choice only mentioned in prose: %v", got)
	}
}

func TestStartupErrorRecognisesFatalLines(t *testing.T) {
	for _, message := range []string{
		"There's an issue with the selected model (missing-model).",
		"Warning: Unknown --effort value 'ultra' — ignoring it and using the default effort.",
		"Error: No conversation found with session ID example",
	} {
		if got := StartupError("│ " + message + " │\n  ? for shortcuts"); got != message {
			t.Fatalf("StartupError = %q, want %q", got, message)
		}
	}
	if got := StartupError("⏺ done\n\n> \n  ? for shortcuts"); got != "" {
		t.Fatalf("normal ready screen returned error %q", got)
	}
}
