package secgate

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func testShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func testRootAssign(dir string, quote func(string) string) string {
	return "PERSONA_HOME=" + quote(dir) + " "
}

func TestNativeHookArgsSupportedVersionBoundary(t *testing.T) {
	supported := []string{
		"2.1.150",
		"2.1.151",
		"2.1.200",
		"2.1.318",
		"2.2.0",
		"3.0.0",
		"2.1.150+build.42",
		"2.1.151-beta.1",
		"2.2.0-rc.1+meta",
		"v2.1.150",
		"V2.1.150",
		" 2.1.150 (Claude Code) ",
	}
	for _, v := range supported {
		if !NativeHookArgsSupported(v) {
			t.Errorf("NativeHookArgsSupported(%q) = false, want true", v)
		}
		for _, goos := range []string{"linux", "darwin", "windows"} {
			if !UseNativePluginHooks(goos, v) {
				t.Errorf("UseNativePluginHooks(%q, %q) = false, want true", goos, v)
			}
		}
	}

	unsupported := []string{
		"",
		"   ",
		"unknown",
		"not-a-version",
		"2.1",
		"2.1.150.1",
		"2.1.149",
		"2.1.149+build.1",
		"2.1.150-alpha",
		"2.1.150-rc.1",
		"2.1.0",
		"2.0.99",
		"1.9.9",
		"+2.1.150",
		"2.+1.150",
		"2.1.+150",
		"-2.1.150",
		"2.1.-1",
		"v2.1.149",
		"2.1.149 (Claude Code)",
		"2.1.150 error",
	}
	for _, v := range unsupported {
		if NativeHookArgsSupported(v) {
			t.Errorf("NativeHookArgsSupported(%q) = true, want false", v)
		}
		for _, goos := range []string{"linux", "darwin"} {
			if UseNativePluginHooks(goos, v) {
				t.Errorf("UseNativePluginHooks(%q, %q) = true, want false", goos, v)
			}
		}
		if !UseNativePluginHooks("windows", v) {
			t.Errorf("UseNativePluginHooks(windows, %q) = false, want true", v)
		}
	}
}

func TestPluginHooksVsSettingsHooksSplit(t *testing.T) {
	const (
		homeFlag          = "--persona-home"
		resultContextFlag = "--result-context"
		cuaMatcher        = "mcp__.*cua.*__.*"
		psEnv             = "CLAUDE_CODE_USE_POWERSHELL_TOOL"
	)

	bin := "/opt/my apps/personad"
	for _, dir := range []string{"", `/tmp/persona home/dir with 'quotes' & $VAR`} {
		cmd := HookCmd(bin, dir, "hook", testShellQuote, testRootAssign)
		for _, goos := range []string{"linux", "darwin"} {
			settings := HookSettingsForOS(goos, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher, psEnv)
			settingsHooks := settings["hooks"].(map[string]any)
			shellPlugin := PluginHooksForOS(goos, false, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher)
			nativePlugin := PluginHooksForOS(goos, true, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher)

			// Settings and <2.1.150 shell plugin must match identically and keep shell form with no args.
			if !reflect.DeepEqual(shellPlugin, settingsHooks) {
				t.Fatalf("%s dir=%q: shell plugin hooks differ from settings hooks", goos, dir)
			}
			for event, raw := range settingsHooks {
				for _, block := range raw.([]any) {
					for _, rh := range block.(map[string]any)["hooks"].([]any) {
						h := rh.(map[string]any)
						if _, hasArgs := h["args"]; hasArgs {
							t.Fatalf("%s settings %s unexpectedly emitted args: %#v", goos, event, h)
						}
						wantCmd := cmd
						if event == "PermissionRequest" {
							wantCmd = cmd + " " + resultContextFlag
						}
						if h["command"] != wantCmd {
							t.Fatalf("%s settings %s command = %q, want %q", goos, event, h["command"], wantCmd)
						}
					}
				}
			}

			// >=2.1.150 native plugin must use command+args on every single event (including darwin cuaMatcher).
			if len(nativePlugin) != len(settingsHooks) {
				t.Fatalf("%s native plugin event count = %d, want %d", goos, len(nativePlugin), len(settingsHooks))
			}
			baseArgs := []string{"hook"}
			if dir != "" {
				baseArgs = append(baseArgs, homeFlag, dir)
			}
			for event, raw := range nativePlugin {
				sBlocks := settingsHooks[event].([]any)
				nBlocks := raw.([]any)
				if len(nBlocks) != len(sBlocks) {
					t.Fatalf("%s %s block count = %d, want %d", goos, event, len(nBlocks), len(sBlocks))
				}
				for i := range nBlocks {
					sb := sBlocks[i].(map[string]any)
					nb := nBlocks[i].(map[string]any)
					if sb["matcher"] != nb["matcher"] {
						t.Fatalf("%s %s[%d] matcher = %v, want %v", goos, event, i, nb["matcher"], sb["matcher"])
					}
					shs := sb["hooks"].([]any)
					nhs := nb["hooks"].([]any)
					if len(nhs) != len(shs) {
						t.Fatalf("%s %s[%d] hooks len = %d, want %d", goos, event, i, len(nhs), len(shs))
					}
					for j := range nhs {
						sh := shs[j].(map[string]any)
						nh := nhs[j].(map[string]any)
						if nh["type"] != "command" || nh["timeout"] != sh["timeout"] {
							t.Fatalf("%s %s[%d][%d] metadata mismatch: got %#v, want type=command timeout=%v", goos, event, i, j, nh, sh["timeout"])
						}
						if nh["command"] != bin {
							t.Fatalf("%s %s[%d][%d] command = %q, want verbatim bin %q", goos, event, i, j, nh["command"], bin)
						}
						wantArgs := slices.Clone(baseArgs)
						if event == "PermissionRequest" {
							wantArgs = append(wantArgs, resultContextFlag)
						}
						gotArgs, ok := nh["args"].([]string)
						if !ok || !slices.Equal(gotArgs, wantArgs) {
							t.Fatalf("%s %s[%d][%d] args = %#v, want %#v", goos, event, i, j, nh["args"], wantArgs)
						}
					}
				}
			}
		}
	}
}

func TestReadonlyPreToolEntryNativeAndShellPreserveOnFailureBlock(t *testing.T) {
	const (
		homeFlag     = "--persona-home"
		readonlyFlag = "--dispatch-readonly"
	)
	bin := "/opt/tool dir/personad"
	dir := `/tmp/work; $(touch /tmp/pwn) 'quoted'`
	cmd := HookCmd(bin, dir, "hook "+readonlyFlag, testShellQuote, testRootAssign)

	// Settings path (ReadonlyPreToolEntry) keeps shell form on POSIX with onFailure=block.
	for _, goos := range []string{"linux", "darwin"} {
		settingsEntry := ReadonlyPreToolEntry(goos, bin, dir, cmd, homeFlag, readonlyFlag)
		sh := settingsEntry["hooks"].([]any)[0].(map[string]any)
		if settingsEntry["matcher"] != DispatchMatcher || sh["onFailure"] != "block" || sh["timeout"] != 86400 || sh["type"] != "command" {
			t.Fatalf("%s settings readonly entry corrupted: %#v", goos, settingsEntry)
		}
		if _, hasArgs := sh["args"]; hasArgs || sh["command"] != cmd {
			t.Fatalf("%s settings readonly entry must stay shell form: %#v", goos, sh)
		}

		// >=2.1.150 plugin uses native command+args and preserves matcher="*", onFailure="block", timeout=86400.
		nativeEntry := ReadonlyPreToolEntryFor(goos, true, bin, dir, cmd, homeFlag, readonlyFlag)
		nh := nativeEntry["hooks"].([]any)[0].(map[string]any)
		if nativeEntry["matcher"] != DispatchMatcher || nh["onFailure"] != "block" || nh["timeout"] != 86400 || nh["type"] != "command" {
			t.Fatalf("%s native readonly entry lost fail-closed protocol: %#v", goos, nativeEntry)
		}
		wantArgs := []string{"hook", homeFlag, dir, readonlyFlag}
		if nh["command"] != bin || !slices.Equal(nh["args"].([]string), wantArgs) {
			t.Fatalf("%s native readonly entry = command %q args %#v, want %q %#v", goos, nh["command"], nh["args"], bin, wantArgs)
		}

		// Empty dir omits --persona-home while keeping --dispatch-readonly and onFailure="block".
		emptyDirEntry := ReadonlyPreToolEntryFor(goos, true, bin, "", cmd, homeFlag, readonlyFlag)
		eh := emptyDirEntry["hooks"].([]any)[0].(map[string]any)
		if eh["onFailure"] != "block" || !slices.Equal(eh["args"].([]string), []string{"hook", readonlyFlag}) {
			t.Fatalf("%s native readonly empty-dir entry = %#v", goos, eh)
		}
	}

	// ReadonlyPluginTarget routes >=2.1.150 native hooks vs <2.1.150 shell plugin hooks vs fail-safe empty.
	base := "/var/persona/claude-hooks"
	if d, native := ReadonlyPluginTarget(base, base, "linux"); d != filepath.Join(base, "readonly") || !native {
		t.Fatalf("native target = (%q, %v)", d, native)
	}
	shellDir := filepath.Join(base, ShellHooksSubdir)
	if d, native := ReadonlyPluginTarget(base, shellDir, "darwin"); d != filepath.Join(shellDir, "readonly") || native {
		t.Fatalf("shell fallback target = (%q, %v)", d, native)
	}
	if d, native := ReadonlyPluginTarget(base, "", "linux"); d != filepath.Join(base, "readonly") || native {
		t.Fatalf("empty hooksDir must fail-safe to shell on linux: (%q, %v)", d, native)
	}
	if d, native := ReadonlyPluginTarget(base, shellDir, "windows"); d != filepath.Join(base, "readonly") || !native {
		t.Fatalf("windows target = (%q, %v)", d, native)
	}
}

func TestNativeHookArgsDirectExecNoShellInjection(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX direct exec check")
	}
	root := t.TempDir()
	binDir := filepath.Join(root, "bin with spaces & 'quotes'")
	personaDir := filepath.Join(root, `state dir; $(touch "`+filepath.Join(root, "pwned")+`") $HOME `+"`id`")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(personaDir, 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(binDir, "personad")
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\0' \"$a\"; done\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	hooks := PluginHooksForOS(runtime.GOOS, true, bin, personaDir, "", "--persona-home", "--result-context", "mcp__.*cua.*__.*")
	perm := hooks["PermissionRequest"].([]any)[0].(map[string]any)["hooks"].([]any)[0].(map[string]any)
	out, err := exec.Command(perm["command"].(string), perm["args"].([]string)...).Output()
	if err != nil {
		t.Fatalf("direct exec failed: %v", err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	want := []string{"hook", "--persona-home", personaDir, "--result-context"}
	if !slices.Equal(got, want) {
		t.Fatalf("argv = %#v, want verbatim %#v", got, want)
	}
	if _, err := os.Stat(filepath.Join(root, "pwned")); !os.IsNotExist(err) {
		t.Fatalf("shell metacharacter in personaDir was evaluated: %v", err)
	}
}

func TestEnsureHooksPluginWritesAndFailsSafe(t *testing.T) {
	if got := EnsureHooksPlugin("relative/dir", "persona-hooks", "desc", map[string]any{}, json.Marshal, func(string, []byte) error { return nil }); got != "" {
		t.Fatalf("relative dir must fail safe to empty, got %q", got)
	}
	dir := filepath.Join(t.TempDir(), "claude-hooks", ShellHooksSubdir)
	hooksMap := PluginHooksForOS("linux", false, "/x/personad", "/tmp/p", HookCmd("/x/personad", "/tmp/p", "hook", testShellQuote, testRootAssign), "--persona-home", "--result-context", "mcp__.*cua.*__.*")
	got := EnsureHooksPlugin(dir, "persona-hooks", "desc", hooksMap, func(v any) ([]byte, error) {
		b, err := json.MarshalIndent(v, "", "  ")
		return append(b, '\n'), err
	}, func(p string, b []byte) error {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		return os.WriteFile(p, b, 0o600)
	})
	if got != dir {
		t.Fatalf("EnsureHooksPlugin = %q, want %q", got, dir)
	}
	for _, rel := range []string{filepath.Join(".claude-plugin", "plugin.json"), filepath.Join("hooks", "hooks.json")} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("missing written plugin file %s: %v", rel, err)
		}
	}
}

func TestSkipLiveRepliesForStartTruthTable(t *testing.T) {
	cases := []struct {
		requested, resumed, prevSkipped bool
		want                            bool
	}{
		{false, false, false, false},
		{false, false, true, false}, // new session ignores unrelated previous state
		{false, true, false, false},
		{false, true, true, true}, // resumed lightweight session stays lightweight
		{true, false, false, true},
		{true, false, true, true},
		{true, true, false, true},
		{true, true, true, true},
	}
	for _, tc := range cases {
		if got := SkipLiveRepliesForStart(tc.requested, tc.resumed, tc.prevSkipped); got != tc.want {
			t.Errorf("SkipLiveRepliesForStart(%v, %v, %v) = %v, want %v", tc.requested, tc.resumed, tc.prevSkipped, got, tc.want)
		}
	}
}

func TestLiveRepliesPluginDirGating(t *testing.T) {
	root := t.TempDir()
	liveDir := filepath.Join(root, "claude-live-replies")
	manifest := filepath.Join(liveDir, "hooks", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifest, []byte(`{"hooks":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	statCalls := 0
	countingStat := func(p string) (os.FileInfo, error) {
		statCalls++
		return os.Stat(p)
	}

	// Default: hooks plugin active, machine toggle on, session did not opt out -> returns live replies dir.
	if got := LiveRepliesPluginDir(root, "claude-live-replies", filepath.Join(root, "claude-hooks"), false, false, countingStat); got != liveDir {
		t.Fatalf("default LiveRepliesPluginDir = %q, want %q", got, liveDir)
	}
	if statCalls != 1 {
		t.Fatalf("default statCalls = %d, want 1", statCalls)
	}

	// Session opt-out suppresses MessageDisplay plugin without touching filesystem stat.
	statCalls = 0
	if got := LiveRepliesPluginDir(root, "claude-live-replies", filepath.Join(root, "claude-hooks"), false, true, countingStat); got != "" {
		t.Fatalf("sessionSkip LiveRepliesPluginDir = %q, want empty", got)
	}
	if statCalls != 0 {
		t.Fatalf("sessionSkip must short-circuit before stat, got %d calls", statCalls)
	}

	// Machine toggle off, missing hooks plugin, empty nodeDir/liveDir, nil stat, or missing manifest all return empty.
	if got := LiveRepliesPluginDir(root, "claude-live-replies", filepath.Join(root, "claude-hooks"), true, false, countingStat); got != "" {
		t.Fatalf("machineOff = %q, want empty", got)
	}
	if got := LiveRepliesPluginDir(root, "claude-live-replies", "", false, false, countingStat); got != "" {
		t.Fatalf("empty hooks = %q, want empty", got)
	}
	if got := LiveRepliesPluginDir("", "claude-live-replies", "/hooks", false, false, countingStat); got != "" {
		t.Fatalf("empty nodeDir = %q, want empty", got)
	}
	if got := LiveRepliesPluginDir(root, "", "/hooks", false, false, countingStat); got != "" {
		t.Fatalf("empty liveDir = %q, want empty", got)
	}
	if got := LiveRepliesPluginDir(root, "claude-live-replies", "/hooks", false, false, nil); got != "" {
		t.Fatalf("nil stat = %q, want empty", got)
	}
	if err := os.Remove(manifest); err != nil {
		t.Fatal(err)
	}
	if got := LiveRepliesPluginDir(root, "claude-live-replies", filepath.Join(root, "claude-hooks"), false, false, os.Stat); got != "" {
		t.Fatalf("missing manifest = %q, want empty", got)
	}
}
