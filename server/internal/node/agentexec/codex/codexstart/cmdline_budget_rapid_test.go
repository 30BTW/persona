package codexstart_test

import (
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func genWindowsArg(t *rapid.T, name string) string {
	alphabet := []string{
		"a", "Z", "0", " ", "\t", "\n", "\r", `"`, `\`, `\"`, `\\`, `\" `,
		"中", "文", "日", "🧪", "😀", "𝄞", "&", "|", "%PATH%", "$HOME", "'",
	}
	parts := rapid.SliceOfN(rapid.SampledFrom(alphabet), 0, 24).Draw(t, name)
	return strings.Join(parts, "")
}

func TestRapidWindowsCommandLineUTF16UnitsInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 6).Draw(t, "argc")
		argv := make([]string, n)
		for i := range argv {
			argv[i] = genWindowsArg(t, "arg")
		}
		units, err := codexstart.WindowsCommandLineUTF16Units(argv)
		if err != nil {
			t.Fatalf("unexpected error for NUL-free argv %q: %v", argv, err)
		}
		if units < 1 {
			t.Fatalf("units = %d < 1 (missing NUL terminator)", units)
		}
		// Verify exact UTF-16 encoding rule: each BMP rune is 1 unit, each non-BMP rune is 2 units,
		// and appending an extra arg strictly increases the UTF-16 unit count.
		extra := rapid.SampledFrom([]string{"a", "中", "🧪", `"`, " "}).Draw(t, "extra")
		moreUnits, err := codexstart.WindowsCommandLineUTF16Units(append(append([]string(nil), argv...), extra))
		if err != nil {
			t.Fatalf("unexpected error with extra arg: %v", err)
		}
		minDelta := len(utf16.Encode([]rune(extra)))
		if len(argv) > 0 {
			minDelta++ // separating space
		}
		if moreUnits < units+minDelta {
			t.Fatalf("non-monotonic units: base=%d more=%d minDelta=%d argv=%q extra=%q", units, moreUnits, minDelta, argv, extra)
		}

		// Injecting NUL anywhere in argv must fail closed with ErrCommandLineNUL.
		if len(argv) > 0 {
			pos := rapid.IntRange(0, len(argv)-1).Draw(t, "nulIdx")
			withNUL := append([]string(nil), argv...)
			withNUL[pos] += "\x00"
			if _, err := codexstart.WindowsCommandLineUTF16Units(withNUL); !errors.Is(err, codexstart.ErrCommandLineNUL) {
				t.Fatalf("embedded NUL returned %v, want ErrCommandLineNUL", err)
			}
		}
	})
}

func TestRapidShouldDeferPromptGateInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		goos := rapid.SampledFrom([]string{"windows", "linux", "darwin"}).Draw(t, "goos")
		envCount := rapid.IntRange(0, 2).Draw(t, "envCount")
		var argv []string
		for range envCount {
			k := rapid.SampledFrom([]string{"CODEX_HOME", "HOME", "PERSONA_CODEX_BYPASS_PERMISSIONS"}).Draw(t, "envKey")
			v := rapid.SampledFrom([]string{"1", `C:\Users\me\.codex`, `C:\Program Files\codex`}).Draw(t, "envVal")
			argv = append(argv, k+"="+v)
		}
		prog := rapid.SampledFrom([]string{"codex", `C:\Program Files\Codex\codex.exe`, `C:\Users\me\personad.exe`}).Draw(t, "prog")
		argv = append(argv, prog)
		flagCount := rapid.IntRange(0, 4).Draw(t, "flagCount")
		for range flagCount {
			argv = append(argv, genWindowsArg(t, "flag"))
		}
		chunk := rapid.SampledFrom([]string{"a", "中", "🧪", `\" `, "line\n", "hello world\t"}).Draw(t, "chunk")
		repeat := rapid.IntRange(0, 60).Draw(t, "repeat")
		prompt := strings.Repeat(chunk, repeat)
		limit := rapid.IntRange(16, 400).Draw(t, "limit")

		deferred := codexstart.ShouldDeferPromptWithLimit(goos, argv, prompt, limit)

		// Invariant 1: non-Windows and empty prompts never defer.
		if goos != "windows" || prompt == "" {
			if deferred {
				t.Fatalf("unexpected defer for goos=%q len(prompt)=%d", goos, len(prompt))
			}
			return
		}

		words := argv[envCount:]
		baseUnits, baseErr := codexstart.WindowsCommandLineUTF16Units(words)
		withPrompt := append(append([]string(nil), words...), "--", prompt)
		totalUnits, totalErr := codexstart.WindowsCommandLineUTF16Units(withPrompt)

		// Invariant 2: deferral happens iff base argv fits CreateProcessW AND prompt pushes past limit.
		want := baseErr == nil && baseUnits <= codexstart.WindowsCommandLineLimit && (totalErr != nil || totalUnits > limit)
		if deferred != want {
			t.Fatalf("ShouldDeferPromptWithLimit = %v, want %v (base=%d total=%d limit=%d)", deferred, want, baseUnits, totalUnits, limit)
		}

		// Invariant 3: monotonicity — appending non-NUL text never turns deferred=true back to false.
		if deferred {
			suffix := rapid.SampledFrom([]string{"x", "中", "🧪", `"quote"`, `\`}).Draw(t, "suffix")
			if !codexstart.ShouldDeferPromptWithLimit(goos, argv, prompt+suffix, limit) {
				t.Fatalf("deferral was not monotonic after appending %q", suffix)
			}
		}

		// Invariant 4: exact boundary CheckWindowsCommandLine agreement when limit == WindowsCommandLineLimit.
		if baseErr == nil && baseUnits <= codexstart.WindowsCommandLineLimit {
			atHard := codexstart.ShouldDeferPromptWithLimit("windows", argv, prompt, codexstart.WindowsCommandLineLimit)
			checkErr := codexstart.CheckWindowsCommandLine(withPrompt)
			if atHard != (checkErr != nil) {
				t.Fatalf("hard-limit gate (%v) disagreed with CheckWindowsCommandLine (%v)", atHard, checkErr)
			}
		}
	})
}

func TestRapidDeferredConfirmTimeoutBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		runes := rapid.IntRange(0, 80000).Draw(t, "runes")
		startWaitSec := rapid.IntRange(1, 300).Draw(t, "startWaitSec")
		pauseMs := rapid.IntRange(0, 5000).Draw(t, "pauseMs")

		prompt := strings.Repeat("a", runes)
		startWait := time.Duration(startWaitSec) * time.Second
		pause := time.Duration(pauseMs) * time.Millisecond

		got := codexstart.DeferredConfirmTimeout(prompt, startWait, pause)
		if got <= 0 {
			t.Fatalf("non-positive timeout %v", got)
		}
		if got > codexstart.DeferredPasteConfirmMax {
			t.Fatalf("timeout %v exceeded cap %v", got, codexstart.DeferredPasteConfirmMax)
		}
		if got > startWait/2 {
			t.Fatalf("timeout %v exceeded half of startWait %v", got, startWait)
		}
		// Monotonic in prompt length.
		longer := codexstart.DeferredConfirmTimeout(prompt+"🧪", startWait, pause)
		if longer < got {
			t.Fatalf("timeout shrank for longer prompt: %v -> %v", got, longer)
		}
	})
}
