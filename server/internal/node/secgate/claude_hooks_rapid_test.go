package secgate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestRapidNativeHookVersionGate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		maj := rapid.IntRange(0, 6).Draw(rt, "maj")
		min := rapid.IntRange(0, 10).Draw(rt, "min")
		pat := rapid.IntRange(0, 400).Draw(rt, "pat")
		prefix := rapid.SampledFrom([]string{"", "v", "V", "  "}).Draw(rt, "prefix")
		pre := rapid.SampledFrom([]string{"", "-alpha", "-beta.1", "-rc.2"}).Draw(rt, "pre")
		build := rapid.SampledFrom([]string{"", "+build.7", "+abc123"}).Draw(rt, "build")
		suffix := rapid.SampledFrom([]string{"", " (Claude Code)", "  "}).Draw(rt, "suffix")

		raw := fmt.Sprintf("%s%d.%d.%d%s%s%s", prefix, maj, min, pat, pre, build, suffix)
		gt := maj > 2 || (maj == 2 && (min > 1 || (min == 1 && pat > 150)))
		eq := maj == 2 && min == 1 && pat == 150
		want := gt || (eq && pre == "")

		if got := NativeHookArgsSupported(raw); got != want {
			rt.Fatalf("NativeHookArgsSupported(%q) = %v, want %v", raw, got, want)
		}
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "goos")
		wantUse := goos == "windows" || want
		if got := UseNativePluginHooks(goos, raw); got != wantUse {
			rt.Fatalf("UseNativePluginHooks(%q, %q) = %v, want %v", goos, raw, got, wantUse)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		bad := rapid.OneOf(
			rapid.Just(""),
			rapid.StringMatching(`[a-zA-Z_ ]{1,16}`),
			rapid.StringMatching(`[+-][0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,3}`),
			rapid.StringMatching(`[0-9]{1,2}\.[0-9]{1,2}`),
			rapid.StringMatching(`[0-9]{1,2}\.[0-9]{1,2}\.[0-9]{1,3}\.[0-9]{1,2}`),
		).Draw(rt, "bad")
		if NativeHookArgsSupported(bad) {
			rt.Fatalf("NativeHookArgsSupported(%q) = true, want false for malformed version", bad)
		}
	})
}

func TestRapidPluginHooksNativeVsShellInvariants(t *testing.T) {
	const (
		homeFlag          = "--persona-home"
		resultContextFlag = "--result-context"
		cuaMatcher        = "mcp__.*cua.*__.*"
		psEnv             = "CLAUDE_CODE_USE_POWERSHELL_TOOL"
	)

	rapid.Check(t, func(rt *rapid.T) {
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "goos")
		native := rapid.Bool().Draw(rt, "native")
		bin := rapid.StringMatching(`/[A-Za-z0-9_ .'"$;|&`+"`"+`-]{1,28}/personad`).Draw(rt, "bin")
		dir := rapid.OneOf(
			rapid.Just(""),
			rapid.StringMatching(`/[A-Za-z0-9_ .'"$;|&`+"`"+`-]{1,28}`),
		).Draw(rt, "dir")

		cmd := HookCmd(bin, dir, "hook", testShellQuote, testRootAssign)
		settings := HookSettingsForOS(goos, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher, psEnv)
		settingsHooks := settings["hooks"].(map[string]any)
		pluginHooks := PluginHooksForOS(goos, native, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher)

		if len(pluginHooks) != len(settingsHooks) {
			rt.Fatalf("event count mismatch: plugin=%d settings=%d", len(pluginHooks), len(settingsHooks))
		}
		expectNative := goos == "windows" || native
		baseArgs := []string{"hook"}
		if dir != "" {
			baseArgs = append(baseArgs, homeFlag, dir)
		}

		for event, raw := range settingsHooks {
			sBlocks := raw.([]any)
			pBlocks, ok := pluginHooks[event].([]any)
			if !ok || len(pBlocks) != len(sBlocks) {
				rt.Fatalf("%s block structure changed", event)
			}
			for i := range sBlocks {
				sb := sBlocks[i].(map[string]any)
				pb := pBlocks[i].(map[string]any)
				if sb["matcher"] != pb["matcher"] {
					rt.Fatalf("%s[%d] matcher mismatch: %v vs %v", event, i, pb["matcher"], sb["matcher"])
				}
				shs := sb["hooks"].([]any)
				phs := pb["hooks"].([]any)
				if len(shs) != len(phs) {
					rt.Fatalf("%s[%d] hooks count mismatch", event, i)
				}
				for j := range shs {
					sh := shs[j].(map[string]any)
					ph := phs[j].(map[string]any)
					if ph["type"] != "command" || ph["timeout"] != sh["timeout"] {
						rt.Fatalf("%s[%d][%d] hook metadata diverged", event, i, j)
					}
					if expectNative {
						wantArgs := slices.Clone(baseArgs)
						if event == "PermissionRequest" {
							wantArgs = append(wantArgs, resultContextFlag)
						}
						gotArgs, ok := ph["args"].([]string)
						if ph["command"] != bin || !ok || !slices.Equal(gotArgs, wantArgs) {
							rt.Fatalf("%s %s[%d][%d] native hook mismatch: command=%q args=%#v, want %q %#v", goos, event, i, j, ph["command"], ph["args"], bin, wantArgs)
						}
					} else {
						if _, hasArgs := ph["args"]; hasArgs {
							rt.Fatalf("%s %s[%d][%d] shell plugin unexpectedly has args", goos, event, i, j)
						}
						wantCmd := cmd
						if event == "PermissionRequest" {
							wantCmd = cmd + " " + resultContextFlag
						}
						if ph["command"] != wantCmd {
							rt.Fatalf("%s %s[%d][%d] shell command mismatch", goos, event, i, j)
						}
					}
					// Settings file on POSIX never emits native args regardless of plugin native flag.
					if goos != "windows" {
						if _, hasArgs := sh["args"]; hasArgs {
							rt.Fatalf("%s settings %s unexpectedly emitted args", goos, event)
						}
					}
				}
			}
		}
	})
}

func TestRapidReadonlyEntryPreservesFailClosedBlock(t *testing.T) {
	const (
		homeFlag     = "--persona-home"
		readonlyFlag = "--dispatch-readonly"
	)

	rapid.Check(t, func(rt *rapid.T) {
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "goos")
		native := rapid.Bool().Draw(rt, "native")
		bin := rapid.StringMatching(`/[A-Za-z0-9_ .'"$;|&`+"`"+`-]{1,24}/personad`).Draw(rt, "bin")
		dir := rapid.OneOf(
			rapid.Just(""),
			rapid.StringMatching(`/[A-Za-z0-9_ .'"$;|&`+"`"+`-]{1,24}`),
		).Draw(rt, "dir")
		cmd := HookCmd(bin, dir, "hook "+readonlyFlag, testShellQuote, testRootAssign)

		entry := ReadonlyPreToolEntryFor(goos, native, bin, dir, cmd, homeFlag, readonlyFlag)
		if entry["matcher"] != DispatchMatcher {
			rt.Fatalf("matcher = %v, want %q", entry["matcher"], DispatchMatcher)
		}
		hooks := entry["hooks"].([]any)
		if len(hooks) != 1 {
			rt.Fatalf("hooks len = %d, want 1", len(hooks))
		}
		h := hooks[0].(map[string]any)
		if h["type"] != "command" || h["timeout"] != 86400 || h["onFailure"] != "block" {
			rt.Fatalf("fail-closed protocol fields altered: %#v", h)
		}
		if goos == "windows" || native {
			wantArgs := []string{"hook"}
			if dir != "" {
				wantArgs = append(wantArgs, homeFlag, dir)
			}
			wantArgs = append(wantArgs, readonlyFlag)
			gotArgs, ok := h["args"].([]string)
			if h["command"] != bin || !ok || !slices.Equal(gotArgs, wantArgs) {
				rt.Fatalf("native readonly entry mismatch: cmd=%q args=%#v, want %q %#v", h["command"], h["args"], bin, wantArgs)
			}
		} else {
			if _, hasArgs := h["args"]; hasArgs || h["command"] != cmd {
				rt.Fatalf("shell readonly entry mismatch: %#v", h)
			}
		}

		base := "/var/persona/claude-hooks"
		useShellSubdir := rapid.Bool().Draw(rt, "shellSubdir")
		hooksDir := base
		if useShellSubdir {
			hooksDir = filepath.Join(base, ShellHooksSubdir)
		}
		gotDir, gotNative := ReadonlyPluginTarget(base, hooksDir, goos)
		if goos == "windows" {
			if gotDir != filepath.Join(base, "readonly") || !gotNative {
				rt.Fatalf("windows ReadonlyPluginTarget = (%q, %v)", gotDir, gotNative)
			}
		} else if useShellSubdir {
			if gotDir != filepath.Join(hooksDir, "readonly") || gotNative || !strings.HasSuffix(gotDir, filepath.Join(ShellHooksSubdir, "readonly")) {
				rt.Fatalf("shell ReadonlyPluginTarget = (%q, %v)", gotDir, gotNative)
			}
		} else if gotDir != filepath.Join(base, "readonly") || !gotNative {
			rt.Fatalf("native ReadonlyPluginTarget = (%q, %v)", gotDir, gotNative)
		}
	})
}

func TestRapidLiveRepliesPluginDirInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nodeDir := rapid.OneOf(
			rapid.Just(""),
			rapid.StringMatching(`/[a-z0-9_-]{1,12}/[a-z0-9_-]{1,12}`),
		).Draw(rt, "nodeDir")
		liveDir := rapid.OneOf(
			rapid.Just(""),
			rapid.Just("claude-live-replies"),
			rapid.StringMatching(`[a-z0-9_-]{1,16}`),
		).Draw(rt, "liveDir")
		hooksDir := rapid.OneOf(
			rapid.Just(""),
			rapid.Just("/var/persona/claude-hooks"),
			rapid.Just("/var/persona/claude-hooks/shell"),
		).Draw(rt, "hooksDir")
		machineOff := rapid.Bool().Draw(rt, "machineOff")
		requested := rapid.Bool().Draw(rt, "requested")
		resumed := rapid.Bool().Draw(rt, "resumed")
		prevSkipped := rapid.Bool().Draw(rt, "prevSkipped")
		manifestPresent := rapid.Bool().Draw(rt, "manifestPresent")

		skip := SkipLiveRepliesForStart(requested, resumed, prevSkipped)
		if !requested && !(resumed && prevSkipped) && skip {
			rt.Fatalf("default start unexpectedly skipped live replies")
		}
		if (requested || (resumed && prevSkipped)) && !skip {
			rt.Fatalf("explicit or inherited lightweight session failed to skip live replies")
		}

		statCalls := 0
		stat := func(path string) (os.FileInfo, error) {
			statCalls++
			wantPath := filepath.Join(nodeDir, liveDir, "hooks", "hooks.json")
			if path != wantPath {
				rt.Fatalf("stat path = %q, want %q", path, wantPath)
			}
			if !manifestPresent {
				return nil, errors.New("not found")
			}
			return nil, nil
		}

		got := LiveRepliesPluginDir(nodeDir, liveDir, hooksDir, machineOff, skip, stat)
		if skip {
			if got != "" || statCalls != 0 {
				rt.Fatalf("skip=true must return empty without stat, got (%q, calls=%d)", got, statCalls)
			}
			return
		}
		want := ""
		if hooksDir != "" && !machineOff && nodeDir != "" && liveDir != "" && manifestPresent {
			want = filepath.Join(nodeDir, liveDir)
		}
		if got != want {
			rt.Fatalf("LiveRepliesPluginDir = %q, want %q", got, want)
		}
	})
}
