package secgate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// NativeHookArgsMinVersion is the first Claude Code release that executes
// hook entries directly via command + args instead of wrapping command in a shell.
var NativeHookArgsMinVersion = [3]int{2, 1, 150}

// ShellHooksSubdir holds the shell-wrapped fallback hooks plugin under
// <kind>-hooks for Claude Code versions that support --plugin-dir (>=2.1.0)
// but predate native command+args (<2.1.150).
const ShellHooksSubdir = "shell"

// NativeHookArgsSupported reports whether version is a valid SemVer >= 2.1.150.
// Unparseable, empty, older, or exact-boundary prerelease versions fail safe to false.
func NativeHookArgsSupported(version string) bool {
	s := strings.TrimSpace(version)
	if s == "" {
		return false
	}
	if tok, rest, ok := strings.Cut(s, " "); ok {
		if strings.TrimSpace(rest) != "(Claude Code)" {
			return false
		}
		s = tok
	}
	if len(s) > 0 && (s[0] == 'v' || s[0] == 'V') {
		s = s[1:]
	}
	core, _, _ := strings.Cut(s, "+")
	core, pre, hasPre := strings.Cut(core, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	var nums [3]int
	for i, p := range parts {
		if p == "" {
			return false
		}
		for j := 0; j < len(p); j++ {
			if p[j] < '0' || p[j] > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return false
		}
		nums[i] = n
	}
	for i := 0; i < 3; i++ {
		if nums[i] != NativeHookArgsMinVersion[i] {
			return nums[i] > NativeHookArgsMinVersion[i]
		}
	}
	// Exact boundary prereleases (e.g. 2.1.150-rc.1) sort below 2.1.150 in SemVer; fail safe.
	return !hasPre || pre == ""
}

// UseNativePluginHooks reports whether plugin-form Claude hooks should use
// native command+args for the given OS and Claude Code version.
func UseNativePluginHooks(goos, claudeVersion string) bool {
	return goos == "windows" || NativeHookArgsSupported(claudeVersion)
}

// ClaudeNodeHookFor builds one Claude Code command hook entry. When native is true
// (or on Windows), it emits direct command+args with homeFlag instead of a shell command.
func ClaudeNodeHookFor(goos string, native bool, bin, dir, command, homeFlag string, timeout int) map[string]any {
	h := map[string]any{"type": "command", "command": command, "timeout": timeout}
	if goos == "windows" || native {
		args := []string{"hook"}
		if dir != "" {
			args = append(args, homeFlag, dir)
		}
		h["command"], h["args"] = bin, args
	}
	return h
}

func hookSettingsMap(goos string, native bool, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher, powerShellEnv string, includeEnv bool) map[string]any {
	hook := func(timeout int) map[string]any {
		return ClaudeNodeHookFor(goos, native, bin, dir, cmd, homeFlag, timeout)
	}
	blocking := func(matcher string) map[string]any {
		return map[string]any{"matcher": matcher, "hooks": []any{hook(86400)}}
	}
	notify := map[string]any{"hooks": []any{hook(10)}}
	permission := hook(86400)
	if args, ok := permission["args"].([]string); ok {
		permission["args"] = append(slices.Clone(args), resultContextFlag)
	} else {
		permission["command"] = cmd + " " + resultContextFlag
	}
	pre := []any{blocking("AskUserQuestion"), blocking("Bash"), blocking(ToolMatcher)}
	if goos == "darwin" {
		pre = append(pre, map[string]any{"matcher": cuaMatcher, "hooks": []any{hook(60)}})
	}
	settings := map[string]any{"hooks": map[string]any{
		"PreToolUse":         pre,
		"PostToolUse":        []any{notify},
		"PostToolUseFailure": []any{notify},
		"PermissionRequest":  []any{map[string]any{"matcher": "*", "hooks": []any{permission}}},
		"Elicitation":        []any{blocking("*")},
		"Notification":       []any{notify},
		"Stop":               []any{notify},
		"SubagentStop":       []any{notify},
		"UserPromptSubmit":   []any{notify},
		"PreCompact":         []any{map[string]any{"hooks": []any{hook(2)}}},
		"SessionStart":       []any{notify},
	}}
	if includeEnv && goos == "windows" {
		settings["env"] = map[string]any{powerShellEnv: "1"}
		settings["defaultShell"] = "powershell"
	}
	return settings
}

// PluginHooksForOS builds the ordinary Persona Claude Code hooks map for a
// plugin directory, emitting native command+args when native is true (or on
// Windows) and shell-wrapped commands otherwise.
func PluginHooksForOS(goos string, native bool, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher string) map[string]any {
	return hookSettingsMap(goos, native, bin, dir, cmd, homeFlag, resultContextFlag, cuaMatcher, "", false)["hooks"].(map[string]any)
}

// DisplayHooks builds the MessageDisplay hook block in direct command+args form.
func DisplayHooks(bin, dir, homeFlag string) []any {
	args := []string{"hook"}
	if dir != "" {
		args = append(args, homeFlag, dir)
	}
	return []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": bin, "args": args, "async": true, "timeout": 1}}}}
}

// SkipLiveRepliesForStart reports whether a Claude start should omit the
// MessageDisplay live replies plugin: true when explicitly requested for this
// start or inherited from a resumed session that was started without it.
func SkipLiveRepliesForStart(requested, resumed, prevSkipped bool) bool {
	return requested || (resumed && prevSkipped)
}

// LiveRepliesPluginDir resolves the live replies --plugin-dir for a Claude
// start. It returns "" when hooks plugins are inactive (hooks == ""), the
// machine-level claude_live_replies toggle is off, this session explicitly
// opted out (sessionSkip), or the plugin manifest is absent on disk.
func LiveRepliesPluginDir(nodeDir, liveDir, hooks string, machineOff, sessionSkip bool, stat func(string) (os.FileInfo, error)) string {
	if hooks == "" || machineOff || sessionSkip || nodeDir == "" || liveDir == "" || stat == nil {
		return ""
	}
	dir := filepath.Join(nodeDir, liveDir)
	if _, err := stat(filepath.Join(dir, "hooks", "hooks.json")); err != nil {
		return ""
	}
	return dir
}

// ReadonlyPreToolEntryFor builds the wildcard fail-closed PreToolUse hook block,
// emitting native command+args when native is true (or on Windows) and preserving
// onFailure="block" in every mode.
func ReadonlyPreToolEntryFor(goos string, native bool, bin, dir, command, homeFlag, readonlyFlag string) map[string]any {
	h := ClaudeNodeHookFor(goos, native, bin, dir, command, homeFlag, 86400)
	if args, ok := h["args"].([]string); ok {
		h["args"] = append(slices.Clone(args), readonlyFlag)
	}
	h["onFailure"] = "block"
	return map[string]any{"matcher": DispatchMatcher, "hooks": []any{h}}
}

// ReadonlyPluginTarget chooses the readonly hooks plugin directory and whether
// its PreToolUse entry uses native command+args, matching the session's hooksDir.
func ReadonlyPluginTarget(baseHooksDir, hooksDir, goos string) (dir string, native bool) {
	if goos == "windows" {
		return filepath.Join(baseHooksDir, "readonly"), true
	}
	if hooksDir == "" {
		return filepath.Join(baseHooksDir, "readonly"), false
	}
	clean := filepath.Clean(hooksDir)
	if filepath.Base(clean) == ShellHooksSubdir {
		return filepath.Join(clean, "readonly"), false
	}
	if clean == filepath.Clean(baseHooksDir) {
		return filepath.Join(baseHooksDir, "readonly"), true
	}
	return filepath.Join(baseHooksDir, "readonly"), false
}

// EnsureHooksPlugin writes a Claude hooks plugin (.claude-plugin/plugin.json and
// hooks/hooks.json) under dir when dir is absolute, returning dir on success or
// "" on failure so callers fail safe to --settings.
func EnsureHooksPlugin(dir, name, description string, hooks map[string]any, marshal func(any) ([]byte, error), write func(path string, content []byte) error) string {
	if dir == "" || !filepath.IsAbs(dir) || write == nil {
		return ""
	}
	if marshal == nil {
		marshal = json.Marshal
	}
	raw, err := json.Marshal(hooks)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	manifest, err := marshal(map[string]any{
		"name":        name,
		"version":     "1.0.0-" + hex.EncodeToString(sum[:6]),
		"description": description,
	})
	if err != nil {
		return ""
	}
	hooksJSON, err := marshal(map[string]any{"hooks": hooks})
	if err != nil {
		return ""
	}
	for _, f := range []struct {
		rel     string
		content []byte
	}{
		{filepath.Join(".claude-plugin", "plugin.json"), manifest},
		{filepath.Join("hooks", "hooks.json"), hooksJSON},
	} {
		if err := write(filepath.Join(dir, f.rel), f.content); err != nil {
			return ""
		}
	}
	return dir
}
