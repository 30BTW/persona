//go:build windows

package codexstart_test

import (
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

// TestRapidWindowsCommandLineUnitsMatchesXSysWindows verifies that the
// platform-independent UTF-16 budget counter matches golang.org/x/sys/windows
// ComposeCommandLine + UTF16FromString bit-for-bit on Windows.
func TestRapidWindowsCommandLineUnitsMatchesXSysWindows(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(t, "argc")
		argv := make([]string, n)
		for i := range argv {
			argv[i] = genWindowsArg(t, "arg")
		}
		got, err := codexstart.WindowsCommandLineUTF16Units(argv)
		wantLine, wantErr := windows.UTF16FromString(windows.ComposeCommandLine(argv))
		if (err != nil) != (wantErr != nil) {
			t.Fatalf("err mismatch: got %v, want %v for %q", err, wantErr, argv)
		}
		if err == nil && got != len(wantLine) {
			t.Fatalf("units = %d, x/sys/windows = %d for %q", got, len(wantLine), argv)
		}
	})
}

func TestCheckCommandLineMatchesPlatformIndependentAt32767(t *testing.T) {
	atLimit := []string{"codex", "--", strings.Repeat("a", codexstart.WindowsCommandLineLimit-10)}
	if err := codexstart.CheckCommandLine(atLimit); err != nil {
		t.Fatalf("exact 32767 failed CheckCommandLine: %v", err)
	}
	overLimit := []string{"codex", "--", strings.Repeat("a", codexstart.WindowsCommandLineLimit-9)}
	if err := codexstart.CheckCommandLine(overLimit); err == nil {
		t.Fatal("32768 passed CheckCommandLine")
	}
}
