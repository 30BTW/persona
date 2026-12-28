package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"github.com/nwverse/persona/server/internal/transcript"
)

// FileStart maps a sessions/<pid>.json procStart field to the platform-specific
// process start mark used for PID-reuse verification.
func FileStart(procStart string) string {
	switch runtime.GOOS {
	case "linux":
		if procStart == "" {
			return ""
		}
		return "linux:" + procStart
	case "windows":
		if procStart == "" || strings.Trim(procStart, "0123456789") != "" {
			return ""
		}
		return "windows:" + procStart
	default:
		return ""
	}
}

// PermissionClass classifies a Claude permission mode into the peer-inbox
// attestation class ("bypass", "prompting", or "" when unknown/plan).
func PermissionClass(mode string) string {
	switch mode {
	case proto.ModeBypass:
		return peer.ModeBypass
	case proto.ModeDefault, "acceptEdits", "auto", "dontAsk":
		return peer.ModePrompting
	}
	return ""
}

// ArgsCanBypass reports whether the arguments name a flag that puts
// bypassPermissions in the shift+tab cycle: --dangerously-skip-permissions,
// --allow-dangerously-skip-permissions or --permission-mode bypassPermissions,
// before a "--" prompt separator.
func ArgsCanBypass(args []string) bool {
	for i, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--dangerously-skip-permissions", a == "--allow-dangerously-skip-permissions", a == "--permission-mode="+proto.ModeBypass:
			return true
		case a == "--permission-mode" && i+1 < len(args) && args[i+1] == proto.ModeBypass:
			return true
		}
	}
	return false
}

// ArgsPermissionMode returns the starting permission mode passed before "--" in
// a claude process's arguments, or "". Explicit --permission-mode takes
// precedence over --dangerously-skip-permissions; --allow-dangerously-skip-
// permissions only enables bypass in the shift+tab cycle and does not imply
// starting in bypassPermissions.
func ArgsPermissionMode(args []string) string {
	mode := ""
	skip := false
	for i, a := range args {
		switch {
		case a == "--":
			if mode != "" {
				return mode
			}
			if skip {
				return proto.ModeBypass
			}
			return ""
		case a == "--dangerously-skip-permissions":
			skip = true
		case strings.HasPrefix(a, "--permission-mode="):
			mode = strings.TrimPrefix(a, "--permission-mode=")
		case a == "--permission-mode" && i+1 < len(args):
			mode = args[i+1]
		}
	}
	if mode != "" {
		return mode
	}
	if skip {
		return proto.ModeBypass
	}
	return ""
}

// TuiFooterLines returns the lines under a real input box's bottom rule, or nil
// when no composer is visible. Two rules alone are not enough: question and
// permission dialogs draw them too, and their hints are not permission modes.
func TuiFooterLines(text string) []string {
	if screen.ParseDialog(text) != nil {
		return nil
	}
	lines := strings.Split(text, "\n")
	var rules []int
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "──") {
			rules = append(rules, i)
		}
	}
	for r := len(rules) - 1; r >= 1; r-- {
		end := rules[r]
		start := rules[r-1]
		if start+1 >= end {
			continue
		}
		prompt := strings.TrimSpace(lines[start+1])
		if strings.HasPrefix(prompt, "❯") || strings.HasPrefix(prompt, "!") {
			return lines[end+1:]
		}
	}
	return nil
}

// TuiComposerVisible reports whether the input box's bottom rule is visible,
// even when a draft or dialog hides the idle hint that would identify a
// specific mode.
func TuiComposerVisible(screenText string) bool {
	return TuiFooterLines(screenText) != nil
}

// TuiPromptingScreen reports a visible composer without a recognized bypass or
// plan mode. Other screens, including a status panel that exposes no current
// mode, do not override transcript evidence.
func TuiPromptingScreen(text string) bool {
	return TuiComposerVisible(text)
}

// ScreenMode is the permission mode a live screen proves, "" when it proves none.
func ScreenMode(text string) string {
	if mode := TuiMode(text); mode != "" || !TuiPromptingScreen(text) {
		return mode
	}
	return proto.ModeDefault
}

// TuiMode reads the permission mode off the TUI's footer: the lines under the
// input box's bottom rule.
func TuiMode(screenText string) string {
	footer := TuiFooterLines(screenText)
	if len(footer) == 0 {
		return ""
	}
	for _, l := range footer {
		switch {
		case strings.Contains(l, "accept edits on"):
			return "acceptEdits"
		case strings.Contains(l, "plan mode on"):
			return "plan"
		case strings.Contains(l, "auto mode on"):
			return "auto"
		case strings.Contains(l, "don't ask"):
			return "dontAsk"
		case strings.Contains(l, "bypass permissions on"):
			return "bypassPermissions"
		}
	}
	for _, l := range footer {
		if strings.Contains(l, "manual mode on") || strings.Contains(l, "? for shortcuts") || strings.Contains(l, "← for agents") {
			return "default"
		}
	}
	return ""
}

// SettingsDefaultMode reads permissions.defaultMode from Claude Code's
// effective settings hierarchy (managed files/dirs, --settings in args, project
// local/shared settings, and configDir's settings.json), returning only a known
// permission mode or "" and respecting disableBypassPermissionsMode.
func SettingsDefaultMode(managedFiles []string, managedDirs [][]string, args []string, cwd, configDir, home string) string {
	var files []string
	files = append(files, managedFiles...)
	for _, dirs := range managedDirs {
		for _, d := range dirs {
			if ents, err := os.ReadDir(d); err == nil {
				for _, e := range ents {
					if strings.HasSuffix(e.Name(), ".json") {
						files = append(files, filepath.Join(d, e.Name()))
					}
				}
			}
		}
	}
	if s := bgSettingsArg(args); s != "" {
		files = append(files, s)
	}
	if cwd != "" {
		files = append(files, filepath.Join(cwd, ".claude", "settings.local.json"), filepath.Join(cwd, ".claude", "settings.json"))
	}
	if configDir != "" {
		files = append(files, filepath.Join(configDir, "settings.json"))
	}
	mode := ""
	bypassDisabled := false
	modes := proto.PermissionModes
	for _, file := range files {
		defaultMode, disableBypass, err := readSettingsMode(file, cwd, home)
		if err != nil {
			continue
		}
		if strings.TrimSpace(disableBypass) == "disable" {
			bypassDisabled = true
		}
		if mode == "" {
			if m := strings.TrimSpace(defaultMode); m != "" && slices.Contains(modes, m) {
				mode = m
			}
		}
	}
	if mode == proto.ModeBypass && bypassDisabled {
		return ""
	}
	return mode
}

// readSettingsMode parses permissions.defaultMode and
// permissions.disableBypassPermissionsMode from a --settings argument (inline
// JSON object or file path, expanding ~/$HOME/${HOME} and resolving relative
// paths against cwd). Typed RawMessage decoding avoids map[string]any while
// matching non-object/non-string tolerance.
func readSettingsMode(arg, cwd, home string) (defaultMode, bypassDisabled string, err error) {
	s := strings.TrimSpace(arg)
	var b []byte
	if strings.HasPrefix(s, "{") {
		b = []byte(s)
	} else {
		path := shellHomePath(s, home)
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		b, err = os.ReadFile(path)
		if err != nil {
			return "", "", err
		}
	}
	var root map[string]json.RawMessage
	if err := json.Unmarshal(b, &root); err != nil {
		return "", "", errors.New("not a JSON object")
	}
	rawPerms := root["permissions"]
	if len(rawPerms) == 0 {
		return "", "", nil
	}
	var perms struct {
		DefaultMode                  json.RawMessage `json:"defaultMode"`
		DisableBypassPermissionsMode json.RawMessage `json:"disableBypassPermissionsMode"`
	}
	if err := json.Unmarshal(rawPerms, &perms); err != nil {
		return "", "", nil
	}
	_ = json.Unmarshal(perms.DefaultMode, &defaultMode)
	_ = json.Unmarshal(perms.DisableBypassPermissionsMode, &bypassDisabled)
	return defaultMode, bypassDisabled, nil
}

func shellHomePath(p, home string) string {
	for _, h := range []string{"${HOME}", "$HOME"} {
		if p == h || strings.HasPrefix(p, h+"/") {
			p = "~" + p[len(h):]
			break
		}
	}
	return proto.ExpandHome(p, home)
}

const (
	permissionModeScanReach int64 = 64 << 20
	permissionModeScanChunk int64 = 512 << 10
	permissionModeMaxLine         = 16 << 20
)

// LastTranscriptPermissionMode scans backwards from EOF (bounded by
// permissionModeScanReach) for the newest non-sidechain user or
// permission-mode record carrying a top-level permissionMode.
func LastTranscriptPermissionMode(path string, size int64) (string, time.Time) {
	if path == "" || size <= 0 {
		return "", time.Time{}
	}
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}
	}
	defer f.Close()
	floor := max(size-permissionModeScanReach, 0)
	buf := make([]byte, permissionModeScanChunk)
	var carry []byte
	for end := size; end > floor; {
		start := max(end-permissionModeScanChunk, floor)
		chunk := buf[:end-start]
		n, err := f.ReadAt(chunk, start)
		if err != nil && n < len(chunk) {
			break
		}
		chunk = chunk[:n]
		lines := bytes.Split(chunk, []byte("\n"))
		if len(carry) > 0 && len(lines) > 0 {
			last := len(lines) - 1
			if len(lines[last])+len(carry) <= permissionModeMaxLine {
				joined := make([]byte, len(lines[last])+len(carry))
				copy(joined, lines[last])
				copy(joined[len(lines[last]):], carry)
				lines[last] = joined
			} else {
				lines[last] = nil
			}
			carry = nil
		}
		firstComplete := 0
		if start > 0 {
			firstComplete = 1
		}
		for i := len(lines) - 1; i >= firstComplete; i-- {
			if mode, ts, ok := transcript.TopLevelPermissionMode(lines[i]); ok {
				return mode, ts
			}
		}
		if start > 0 && len(lines) > 0 && len(lines[0]) <= permissionModeMaxLine {
			carry = append(carry[:0], lines[0]...)
		} else {
			carry = nil
		}
		end = start
	}
	return "", time.Time{}
}

// OutsidePane returns the tmux pane ref an outside Claude runs in, or "".
func OutsidePane(tmux string, env map[string]string) string {
	socket := ""
	if env != nil {
		socket = termhost.TmuxSocket(env[bgTmuxEnv])
	}
	return termhost.TmuxPaneOf(tmux, socket)
}

// SetClaudeProcessWindow caps s.ContextWindow when the Claude process sets an
// explicit compaction or max-context environment threshold: Claude Desktop's
// meter uses the effective budget when its process sets an earlier threshold.
func SetClaudeProcessWindow(s *proto.Session, env map[string]string) {
	limit := compaction.SmallerCapacity(
		compaction.ContextLimit(env["CLAUDE_CODE_MAX_CONTEXT_TOKENS"]),
		compaction.ContextLimit(env["CLAUDE_CODE_AUTO_COMPACT_WINDOW"]),
	)
	if limit > 0 {
		s.ContextWindow = proto.Tokens32(compaction.SmallerCapacity(int(s.ContextWindow), limit))
	}
}
